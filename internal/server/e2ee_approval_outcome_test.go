package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// loseCommit loses the answer to the next commit and everything after it until w.honest. The commit itself arrives only
// when deliver is set.
func (w *approvalWorld) loseCommit(t *testing.T, deliver bool) {
	down := atomic.Bool{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/sync/e2ee/commit" && !down.Swap(true) && deliver {
			next()
		}
		if down.Load() {
			return nil
		}
		return next()
	})
}

func (w *approvalWorld) relink(t *testing.T, app *nativeApp, username string) {
	t.Helper()
	w.server.accountThrottle.login = account.NewLoginThrottle()
	password := e2eePassword
	if result, err := app.LinkSet(context.Background(), syncservice.LinkPatch{URL: &w.url, Username: &username, Password: &password}); err != nil || result.Connect != syncservice.LinkConnectConnected {
		t.Fatalf("link = %+v, %v", result, err)
	}
}

// encryptBob makes app a device of the encrypted account of bob as well, and links alice again.
func (w *approvalWorld) encryptBob(t *testing.T, app *nativeApp) {
	t.Helper()
	var bob store.AppUser
	if err := w.database.GORM().Where("username = ?", "bob").First(&bob).Error; err != nil {
		t.Fatal(err)
	}
	first := w.encrypt(t, bob.ID, e2ee.NewAccountKey(), "bobfirst")
	w.relink(t, app, "bob")
	if err := app.E2EEInstallDevice(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	w.relink(t, app, "alice")
}

func expectMember(t *testing.T, problem *syncservice.E2EEProblem, reason syncservice.E2EEReason, id string) {
	t.Helper()
	if reasonOf(problem) != reason || problem.MemberID != id || id == "" {
		t.Fatalf("problem = %+v, want %s for %q", problem, reason, id)
	}
}

// confirming opens a flow on both devices up to the user's confirmation and returns the new device.
func (w *approvalWorld) confirming(t *testing.T, member *nativeApp) *nativeApp {
	t.Helper()
	joiner := w.app(t, "alice")
	shown := expectPair(t, "waiting", "")(joiner.E2EEPairShow(context.Background(), "new"))
	expectPair(t, "confirm_device", "")(member.E2EEPairScan(context.Background(), shown.QRText, ""))
	return joiner
}

func (w *approvalWorld) newestMember(t *testing.T) string {
	t.Helper()
	var entries [][]byte
	if err := w.database.GORM().Model(&store.UserE2EELog{}).Where("user_id = ?", w.userID).Order("idx").Pluck("entry", &entries).Error; err != nil {
		t.Fatal(err)
	}
	members := need(e2ee.OpenLog(entries)).Members()
	return members[len(members)-1].ID()
}

// What was started for one account never reaches the one that is linked afterwards.
func TestDeviceFlowsEndWithTheLink(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	w.encryptBob(t, first)

	w.confirming(t, first)
	w.loseCommit(t, false)
	expectPair(t, "finishing", "unconfirmed")(first.E2EEPairConfirm(ctx))
	w.honest()
	key := w.newKey(t, first)
	w.relink(t, first, "bob")
	poll := expectPair(t, "failed", "unconfirmed")(first.E2EEPairPoll(ctx))
	if poll.Pairing.Problem.MemberID == "" || strings.Contains(poll.Pairing.Problem.Message, "account key") {
		t.Fatalf("problem = %+v", poll.Pairing.Problem)
	}
	expectReason(t, "key_not_prepared")(first.E2EEReplaceKey(ctx, key.ID))
	if got := labels(first.members(t)); got != "bobfirst" {
		t.Fatalf("bob's devices = %s", got)
	}
	// Coming back does not revive the key either.
	w.relink(t, first, "alice")
	expectReason(t, "key_not_prepared")(first.E2EEReplaceKey(ctx, key.ID))

	// A flow without a decision is just cancelled.
	w.confirming(t, first)
	w.relink(t, first, "bob")
	expectPair(t, "failed", "cancelled")(first.E2EEPairPoll(ctx))
	w.relink(t, first, "alice")

	// The typed key as well.
	joiner := w.app(t, "alice")
	check, err := joiner.E2EEKeyJoinCheck(ctx, w.key.Text())
	if err != nil || check.Problem != nil {
		t.Fatalf("check = %+v, %v", check.Problem, err)
	}
	w.relink(t, joiner, "bob")
	w.relink(t, joiner, "alice")
	if result, err := joiner.E2EEKeyJoinConfirm(ctx, check.ID, ""); err != nil || reasonOf(result.Problem) != "no_request" {
		t.Fatalf("confirm = %+v, %v", result.Problem, err)
	}

	// The same account with its password saved again keeps the flow.
	joiner = w.confirming(t, first)
	password := e2eePassword
	if _, err := first.LinkSet(ctx, syncservice.LinkPatch{Password: &password}); err != nil {
		t.Fatal(err)
	}
	expectPair(t, "done", "")(first.E2EEPairConfirm(ctx))
	expectPair(t, "done", "")(joiner.E2EEPairPoll(ctx))
}

// A flow that ends after its approval was sent says whether the device is a member now.
func TestEndedFlowReportsAnAddedDevice(t *testing.T) {
	ctx := context.Background()
	lost := func(t *testing.T, deliver bool) (*approvalWorld, *nativeApp, *nativeApp) {
		w := newApprovalWorld(t)
		first := w.firstApp(t)
		joiner := w.confirming(t, first)
		w.loseCommit(t, deliver)
		result := expectPair(t, "finishing", "unconfirmed")(first.E2EEPairConfirm(ctx))
		if deliver {
			expectMember(t, result.Problem, "unconfirmed", w.newestMember(t))
		}
		return w, first, joiner
	}
	t.Run("cancelled", func(t *testing.T) {
		w, first, _ := lost(t, true)
		// The log cannot be read yet, so the flow stays.
		expectMember(t, expectPair(t, "finishing", "unconfirmed")(first.E2EEPairCancel(ctx)).Problem, "unconfirmed", w.newestMember(t))
		w.honest()
		expectMember(t, expectPair(t, "", "already_added")(first.E2EEPairCancel(ctx)).Problem, "already_added", w.newestMember(t))
		expectReason(t, "")(first.E2EERemoveDevice(ctx, w.newestMember(t), "", true))
	})
	t.Run("cancelled before it arrived", func(t *testing.T) {
		w, first, joiner := lost(t, false)
		w.honest()
		expectPair(t, "", "")(first.E2EEPairCancel(ctx))
		expectPair(t, "failed", "refused")(joiner.E2EEPairPoll(ctx))
		if w.logLength(t) != 1 {
			t.Fatal("the device was added")
		}
	})
	t.Run("last message refused", func(t *testing.T) {
		w := newApprovalWorld(t)
		first := w.firstApp(t)
		w.confirming(t, first)
		w.tamper(t, func(r *http.Request, body []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/auth/e2ee/requests/") {
				answer := httptest.NewRecorder()
				answer.WriteHeader(http.StatusConflict)
				return answer
			}
			return next()
		})
		result := expectPair(t, "failed", "already_added")(first.E2EEPairConfirm(ctx))
		expectMember(t, result.Pairing.Problem, "already_added", w.newestMember(t))
	})
	t.Run("refused by the new device", func(t *testing.T) {
		w, first, joiner := lost(t, true)
		w.honest()
		expectPair(t, "", "")(joiner.E2EEPairCancel(ctx))
		result := expectPair(t, "failed", "already_added")(first.E2EEPairPoll(ctx))
		expectMember(t, result.Pairing.Problem, "already_added", w.newestMember(t))
	})
}

// An app that signed in again is linked to its device when it needs to be.
func TestApprovalAfterANewSignIn(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first, joiner := w.firstApp(t), w.app(t, "alice")
	expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
	if err := w.database.GORM().Model(&store.UserSession{}).Where("user_id = ?", w.userID).Update("e2ee_member", "").Error; err != nil {
		t.Fatal(err)
	}
	expectReason(t, "")(first.E2EEPairRefuse(ctx, w.onlyRequest(t, first)))
	expectPair(t, "failed", "refused")(joiner.E2EEPairPoll(ctx))
	// The new device has no keys, so it can refuse nobody.
	expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
	expectReason(t, "not_member")(w.app(t, "alice").E2EEPairRefuse(ctx, w.onlyRequest(t, first)))
}
