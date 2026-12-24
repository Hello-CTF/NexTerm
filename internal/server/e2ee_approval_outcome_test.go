package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// hideCommit takes the next commit, loses its answer and shows the account as it was before.
func (w *approvalWorld) hideCommit(t *testing.T) {
	var before atomic.Pointer[[]byte]
	hidden := atomic.Bool{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		switch {
		case r.URL.Path == "/sync/e2ee/commit":
			next()
			hidden.Store(true)
			return nil
		case r.URL.Path == "/sync/e2ee/state" && hidden.Load():
			answer := httptest.NewRecorder()
			_, _ = answer.Write(*before.Load())
			return answer
		case r.URL.Path == "/sync/e2ee/state":
			answer := next()
			body := bytes.Clone(answer.Body.Bytes())
			before.Store(&body)
			return answer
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
	expectPair(t, "finishing", "unconfirmed")(first.E2EEPairConfirm(ctx, first.flow))
	w.honest()
	key := w.newKey(t, first)
	w.relink(t, first, "bob")
	poll := expectPair(t, "failed", "unconfirmed")(first.E2EEPairPoll(ctx))
	if poll.Pairing.Problem.MemberID == "" || strings.Contains(poll.Pairing.Problem.Message, "both account keys") {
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
	expectPair(t, "done", "")(first.E2EEPairConfirm(ctx, first.flow))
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
		result := expectPair(t, "finishing", "unconfirmed")(first.E2EEPairConfirm(ctx, first.flow))
		if deliver {
			expectMember(t, result.Problem, "unconfirmed", w.newestMember(t))
		}
		return w, first, joiner
	}
	t.Run("cancelled", func(t *testing.T) {
		w, first, _ := lost(t, true)
		// The log cannot be read yet, so the flow stays.
		expectMember(t, expectPair(t, "finishing", "unconfirmed")(first.E2EEPairCancel(ctx, "")).Problem, "unconfirmed", w.newestMember(t))
		w.honest()
		expectMember(t, expectPair(t, "", "already_added")(first.E2EEPairCancel(ctx, "")).Problem, "already_added", w.newestMember(t))
		expectReason(t, "")(first.E2EERemoveDevice(ctx, w.newestMember(t), first.seen(), "", true))
	})
	t.Run("cancelled before it arrived", func(t *testing.T) {
		w, first, joiner := lost(t, false)
		w.honest()
		// It looks the same as a server that hides the entry it took.
		if result := expectPair(t, "", "unconfirmed")(first.E2EEPairCancel(ctx, "")); result.Problem.MemberID == "" {
			t.Fatalf("problem = %+v", result.Problem)
		}
		expectPair(t, "failed", "refused")(joiner.E2EEPairPoll(ctx))
		if w.logLength(t) != 1 {
			t.Fatal("the device was added")
		}
	})
	t.Run("cancelled while the server hides it", func(t *testing.T) {
		w := newApprovalWorld(t)
		first := w.firstApp(t)
		w.confirming(t, first)
		w.hideCommit(t)
		expectPair(t, "finishing", "offline")(first.E2EEPairConfirm(ctx, first.flow))
		result := expectPair(t, "", "unconfirmed")(first.E2EEPairCancel(ctx, ""))
		expectMember(t, result.Problem, "unconfirmed", w.newestMember(t))
	})
	t.Run("cancelled before anything was sent", func(t *testing.T) {
		w := newApprovalWorld(t)
		first := w.firstApp(t)
		w.confirming(t, first)
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			if r.URL.Path == "/sync/e2ee/state" {
				return nil
			}
			return next()
		})
		expectPair(t, "finishing", "offline")(first.E2EEPairConfirm(ctx, first.flow))
		expectPair(t, "", "")(first.E2EEPairCancel(ctx, ""))
	})
	t.Run("cancelled on the new device", func(t *testing.T) {
		w := newApprovalWorld(t)
		first := w.firstApp(t)
		joiner := w.confirming(t, first)
		expectPair(t, "done", "")(first.E2EEPairConfirm(ctx, first.flow))
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			if r.URL.Path == "/sync/e2ee/state" {
				return nil
			}
			return next()
		})
		expectPair(t, "finishing", "offline")(joiner.E2EEPairPoll(ctx))
		expectMember(t, expectPair(t, "", "already_added")(joiner.E2EEPairCancel(ctx, "")).Problem, "already_added", w.newestMember(t))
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
		result := expectPair(t, "failed", "already_added")(first.E2EEPairConfirm(ctx, first.flow))
		expectMember(t, result.Pairing.Problem, "already_added", w.newestMember(t))
	})
	t.Run("refused by the new device", func(t *testing.T) {
		w, first, joiner := lost(t, true)
		w.honest()
		expectPair(t, "", "")(joiner.E2EEPairCancel(ctx, ""))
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

// The flow a start command opened, as an interface that shows it knows it.
func (a *nativeApp) opened(result syncservice.E2EEPairResult, err error) (syncservice.E2EEPairResult, error) {
	if err == nil && result.Pairing != nil {
		a.flow = result.Pairing.ID
	}
	return result, err
}

func (a *nativeApp) E2EEPairShow(ctx context.Context, label string) (syncservice.E2EEPairResult, error) {
	return a.opened(a.Service.E2EEPairShow(ctx, label))
}

func (a *nativeApp) E2EEPairScan(ctx context.Context, text, label string) (syncservice.E2EEPairResult, error) {
	return a.opened(a.Service.E2EEPairScan(ctx, text, label))
}

func (a *nativeApp) E2EEPairCode(ctx context.Context, requestID, label string) (syncservice.E2EEPairResult, error) {
	return a.opened(a.Service.E2EEPairCode(ctx, requestID, label))
}

// seen are the members of the list an interface shows right now.
func (a *nativeApp) seen() []string {
	ids := []string{}
	if result, err := a.E2EEDevices(context.Background()); err == nil {
		for _, member := range result.Members {
			ids = append(ids, member.ID)
		}
	}
	return ids
}

// The name comes from the other side, so one that hides something is refused, and one that is taken is pointed out.
func TestNamesShownForApproval(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	joiner := w.loginAs(t, "alice", "desktop")
	joinAs := func(member e2ee.Member) {
		t.Helper()
		invite := need(e2ee.ParseInvite(expectPair(t, "waiting", "")(first.E2EEPairShow(ctx, "")).QRText))
		body := map[string]any{"step": "join", "message": invite.Join(member)}
		if call := w.call(t, http.MethodPost, "/auth/e2ee/requests/"+invite.RequestID, body, joiner, joiner.csrf, nil); call.status != http.StatusOK {
			t.Fatalf("join = %d %v", call.status, call.body)
		}
	}
	for _, name := range []string{"", " ", "\u202eenohp", "phone\n\nVerified by NexTerm", "\u3164"} {
		joinAs(attacker(name))
		if got := expectPair(t, "failed", "invalid_name")(first.E2EEPairPoll(ctx)); got.Pairing.Label != "" {
			t.Fatalf("shown = %+v", got.Pairing)
		}
		expectPair(t, "failed", "no_request")(first.E2EEPairConfirm(ctx, first.flow))
	}
	if w.logLength(t) != 1 {
		t.Fatal("a refused device was added")
	}
	for name, taken := range map[string]bool{"First ": true, "other": false} {
		member := attacker(name)
		joinAs(member)
		got := expectPair(t, "confirm_device", "")(first.E2EEPairPoll(ctx)).Pairing
		if got.NameTaken != taken || got.Fingerprint != member.Fingerprint() {
			t.Fatalf("%q = %+v", name, got)
		}
		need(first.E2EEPairCancel(ctx, ""))
	}

	// Both devices show the same fingerprint, and the list shows it afterwards. Code flow, with a name that needs cleaning.
	second := w.app(t, "alice")
	own := expectPair(t, "waiting", "")(second.E2EEPairCode(ctx, "", "my\n\u200bphone")).Pairing
	expectPair(t, "waiting", "")(first.E2EEPairCode(ctx, w.onlyRequest(t, first), ""))
	code := expectPair(t, "show_code", "")(second.E2EEPairPoll(ctx)).Pairing.Code
	expectPair(t, "enter_code", "")(first.E2EEPairPoll(ctx))
	done := expectPair(t, "done", "")(first.E2EEPairEnterCode(ctx, first.flow, code)).Pairing
	members := first.members(t)
	if newest := members[len(members)-1]; own.Label != "my phone" || own.Fingerprint == "" || done.Fingerprint != own.Fingerprint || newest.Fingerprint != own.Fingerprint || newest.Label != own.Label {
		t.Fatalf("new device %+v, approver %+v, list %+v", own, done, newest)
	}
}

// A press of a button that belongs to an earlier flow does nothing to the open one.
func TestConfirmationNamesItsFlow(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	w.confirming(t, first)
	earlier := first.flow
	need(first.E2EEPairCancel(ctx, ""))
	joiner := w.confirming(t, first)
	for _, id := range []string{"", earlier} {
		expectPair(t, "confirm_device", "no_request")(first.E2EEPairConfirm(ctx, id))
	}
	if w.logLength(t) != 1 {
		t.Fatal("another flow was confirmed")
	}
	need(first.E2EEPairCancel(ctx, ""))
	need(joiner.E2EEPairCancel(ctx, ""))

	expectPair(t, "waiting", "")(joiner.E2EEPairCode(ctx, "", "new"))
	expectPair(t, "waiting", "")(first.E2EEPairCode(ctx, w.onlyRequest(t, first), ""))
	code := expectPair(t, "show_code", "")(joiner.E2EEPairPoll(ctx)).Pairing.Code
	expectPair(t, "enter_code", "")(first.E2EEPairPoll(ctx))
	expectPair(t, "enter_code", "no_request")(first.E2EEPairEnterCode(ctx, earlier, code))
	expectPair(t, "done", "")(first.E2EEPairEnterCode(ctx, first.flow, code))
}

// Giving up a typed key after the answer to its entry was lost names the device that may be listed now.
func TestCancelledTypedKeyNamesItsDevice(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	w.firstApp(t)
	joiner := w.app(t, "alice")
	check, err := joiner.E2EEKeyJoinCheck(ctx, w.key.Text())
	if err != nil || check.Problem != nil {
		t.Fatalf("check = %+v, %v", check.Problem, err)
	}
	w.loseCommit(t, true)
	if result, err := joiner.E2EEKeyJoinConfirm(ctx, check.ID, ""); err != nil || result.Problem == nil {
		t.Fatalf("confirm = %+v, %v", result, err)
	}
	expectMember(t, need(joiner.E2EEKeyJoinCancel(ctx)), "unconfirmed", w.newestMember(t))
	expectReason(t, "")(joiner.E2EEKeyJoinCancel(ctx))
}

// A typed key that is dropped after its entry was sent names the device, and typing it again goes on with the same one.
func TestLostTypedJoinIsNamedOrContinued(t *testing.T) {
	ctx := context.Background()
	lost := func(t *testing.T) (*approvalWorld, *nativeApp, *nativeApp, string) {
		w := newApprovalWorld(t)
		first, joiner := w.firstApp(t), w.app(t, "alice")
		check := need(joiner.E2EEKeyJoinCheck(ctx, w.key.Text()))
		w.loseCommit(t, true)
		if result := need(joiner.E2EEKeyJoinConfirm(ctx, check.ID, "")); result.Problem == nil {
			t.Fatalf("confirm = %+v", result)
		}
		w.honest()
		return w, first, joiner, check.ID
	}
	t.Run("the key was replaced", func(t *testing.T) {
		w, first, joiner, id := lost(t)
		expectReason(t, "")(first.E2EEReplaceKey(ctx, w.newKey(t, first).ID))
		expectMember(t, need(joiner.E2EEKeyJoinConfirm(ctx, id, "")).Problem, "wrong_key", w.newestMember(t))
	})
	t.Run("the link changed", func(t *testing.T) {
		w, _, joiner, id := lost(t)
		// The link is saved although this device asks before it uses an ordinary account next to an encrypted one.
		bob := "bob"
		need(joiner.LinkSet(ctx, syncservice.LinkPatch{Username: &bob}))
		expectMember(t, need(joiner.E2EEKeyJoinConfirm(ctx, id, "")).Problem, "no_request", w.newestMember(t))
	})
	t.Run("typed again", func(t *testing.T) {
		w, _, joiner, _ := lost(t)
		check := need(joiner.E2EEKeyJoinCheck(ctx, w.key.Text()))
		if result := need(joiner.E2EEKeyJoinConfirm(ctx, check.ID, "")); !result.Joined || w.logLength(t) != 2 {
			t.Fatalf("confirm = %+v, key log %d", result, w.logLength(t))
		}
		expectReason(t, "")(joiner.E2EEKeyJoinCancel(ctx))
		joiner.sync(t)
	})
}

// The answer to a removal gets lost; doing it again succeeds, also in an app that started again.
func TestRemovalIsRepeatedAfterALostAnswer(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	id := w.approve(t, first, "second").memberID(t)
	seen := first.seen()
	w.loseCommit(t, true)
	expectReason(t, "unconfirmed")(first.E2EERemoveDevice(ctx, id, seen, "", true))
	w.honest()
	for _, app := range []*nativeApp{first, w.restart(first)} {
		expectReason(t, "")(app.E2EERemoveDevice(ctx, id, seen, "", true))
	}
	if w.logLength(t) != 3 {
		t.Fatalf("key log = %d entries, want 3", w.logLength(t))
	}
}

// A lost device can add another one before it is removed. The user has to see that one first.
func TestRemovalNoticesDevicesTheUserHasNotSeen(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	lost := w.approve(t, first, "lost")
	lostID, seen := lost.memberID(t), first.seen()
	helper := w.confirming(t, lost)
	key, raced := w.newKey(t, first), atomic.Bool{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/sync/e2ee/commit" && raced.CompareAndSwap(false, true) {
			expectPair(t, "done", "")(lost.E2EEPairConfirm(ctx, lost.flow))
		}
		return next()
	})
	expectReason(t, "members_changed")(first.E2EERemoveDevice(ctx, lostID, seen, key.ID, false))
	w.honest()
	expectReason(t, "members_changed")(first.E2EERemoveDevice(ctx, lostID, nil, key.ID, false))
	if got := labels(first.members(t)); got != "first,lost,new" {
		t.Fatalf("members = %s", got)
	}
	expectPair(t, "done", "")(helper.E2EEPairPoll(ctx))
	// With the list as it is now, the prepared key still counts.
	expectReason(t, "")(first.E2EERemoveDevice(ctx, lostID, first.seen(), key.ID, false))
}

func TestResetPasswordTakesTheAddressAsTyped(t *testing.T) {
	w := newApprovalWorld(t)
	w.firstApp(t)
	app := w.app(t, "bob")
	w.server.accountThrottle.login = account.NewLoginThrottle()
	// Without a scheme the address means HTTPS, which this server does not speak: the attempt fails on the connection.
	bare := syncservice.E2EEResetPasswordRequest{URL: strings.TrimPrefix(w.url, "http://"), Username: "alice", AccountKey: w.key.Text(), NewPassword: "another-password-1"}
	if result, err := app.E2EEResetPassword(context.Background(), bare); err != nil || reasonOf(result.Problem) != "offline" {
		t.Fatalf("reset without a scheme = %+v, %v", result.Problem, err)
	}
	blank := bare
	blank.URL, blank.Username = " ", " "
	if result, err := app.E2EEResetPassword(context.Background(), blank); err != nil || result.Reset || need(app.LinkGet(context.Background())).Username != "bob" {
		t.Fatalf("reset with blanks = %+v, %v", result, err) // it means the linked account, which has another key
	}
	w.server.accountThrottle.login = account.NewLoginThrottle()
	result, err := app.E2EEResetPassword(context.Background(), syncservice.E2EEResetPasswordRequest{
		URL: " " + w.url + " ", Username: " alice ", AccountKey: w.key.Text(), NewPassword: "another-password-1"})
	if err != nil || result.Problem != nil || !result.Reset || result.Link.URL != w.url || result.Link.Username != "alice" {
		t.Fatalf("reset = %+v, %v", result, err)
	}
}

// The list tells apart devices with the same name and says when each was added, which only the key log decides.
func TestDeviceListDetails(t *testing.T) {
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	before := time.Now().UnixMilli()
	w.approve(t, first, "FIRST")
	w.approve(t, first, "other")
	members := first.members(t)
	if len(members) != 3 || !members[0].NameTaken || !members[1].NameTaken || members[2].NameTaken {
		t.Fatalf("members = %+v", members)
	}
	if members[0].AddedAt != 1 || members[1].AddedAt < before || members[2].AddedAt < members[1].AddedAt || members[2].AddedAt > time.Now().UnixMilli() {
		t.Fatalf("added at = %d, %d, %d", members[0].AddedAt, members[1].AddedAt, members[2].AddedAt)
	}
	if members[0].Platform != runtime.GOOS || members[1].Platform != runtime.GOOS {
		t.Fatalf("platforms = %q, %q", members[0].Platform, members[1].Platform)
	}
}

// Whatever fails after the server took the new password, the answer says that it is changed.
func TestResetPasswordSaysThatItWasChanged(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	w.firstApp(t)
	reset := func(app *nativeApp, password string, after func()) syncservice.E2EEResetPasswordResult {
		t.Helper()
		w.server.accountThrottle.login = account.NewLoginThrottle()
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			if r.URL.Path == "/auth/e2ee/reset" {
				answer := next()
				after()
				return answer
			}
			return next()
		})
		result, err := app.E2EEResetPassword(ctx, syncservice.E2EEResetPasswordRequest{URL: w.url, Username: "alice", AccountKey: w.key.Text(), NewPassword: password})
		if err != nil || !result.Reset || result.Problem == nil || result.Problem.Message == "" {
			t.Fatalf("reset = %+v, %v", result, err)
		}
		return result
	}
	app := w.app(t, "alice")
	result := reset(app, "another-password-1", func() {
		w.tamper(t, func(*http.Request, []byte, func() *httptest.ResponseRecorder) *httptest.ResponseRecorder { return nil })
	})
	if result.Problem.Reason != "sign_in_failed" || result.Link == nil {
		t.Fatalf("no connection = %+v", result.Problem)
	}
	result = reset(app, "another-password-2", func() { _ = app.db.Close() })
	if result.Problem.Reason != "sign_in_failed" || result.Link != nil {
		t.Fatalf("not saved = %+v", result.Problem)
	}
}

// signsInAs changes the platform the apps name at sign-in.
func (w *approvalWorld) signsInAs(t *testing.T, platform string) {
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/auth/login" {
			r.Header.Set("X-NexTerm-Platform", platform)
		}
		return next()
	})
}

// A waiting device and a member are told apart by what they say about themselves, which a server can change but not turn
// into text that must not be shown.
func TestDevicesSayWhatTheyAre(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	waiting := func() syncservice.E2EEWaiting {
		t.Helper()
		list := need(first.E2EERequests(ctx))
		if list.Problem != nil || len(list.Requests) != 1 {
			t.Fatalf("requests = %+v", list)
		}
		return list.Requests[0]
	}
	w.signsInAs(t, "ios")
	phone := w.app(t, "alice")
	w.honest()
	long := strings.Repeat("机", 60)
	for typed, want := range map[string]string{"my\n\u200bphone": "my phone", long: long[:126]} {
		expectPair(t, "waiting", "")(phone.E2EEPairCode(ctx, "", typed))
		if got := waiting(); got.Label != want || got.Platform != "ios" || got.Name != "NexTerm mobile" || got.CreatedAt == 0 {
			t.Fatalf("waiting = %+v", got)
		}
		need(phone.E2EEPairCancel(ctx, ""))
	}

	w.approveByCode(t, first, phone, "my phone")
	phone.sync(t) // links its sign-in to the device
	if members := first.members(t); members[1].Platform != "ios" || members[0].Platform != runtime.GOOS {
		t.Fatalf("members = %+v", members)
	}

	// An app or a server from before, or one that sends anything else.
	w.signsInAs(t, "<b>beos</b>")
	other := w.app(t, "alice")
	w.honest()
	expectPair(t, "waiting", "")(other.E2EEPairCode(ctx, "", "other"))
	if got := waiting(); got.Platform != "" || got.Name != "NexTerm desktop" || got.Label != "other" {
		t.Fatalf("waiting = %+v", got)
	}
	for _, label := range []string{"a\u202eb", strings.Repeat("x", 200), " "} {
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			answer := next()
			if r.URL.Path == "/auth/e2ee/requests" {
				quoted := string(need(json.Marshal(label)))
				answer.Body = bytes.NewBufferString(strings.Replace(answer.Body.String(), `"label":"other"`, `"platform":"\u202e","label":`+quoted, 1))
			}
			return answer
		})
		if got := waiting(); got.Label != "" || got.Platform != "" {
			t.Fatalf("label %q = %+v", label, got)
		}
	}
	need(other.E2EEPairCancel(ctx, ""))

	// The label of a device that shows a QR code is part of its proof only.
	w.tamper(t, func(r *http.Request, body []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.Method == http.MethodPost && bytes.Contains(body, []byte("label")) {
			t.Errorf("the server learns a label: %s", body)
		}
		return next()
	})
	expectPair(t, "waiting", "")(other.E2EEPairShow(ctx, "other"))
}

func TestApprovalRequestLabelIsChecked(t *testing.T) {
	w := newApprovalWorld(t)
	w.firstApp(t)
	asker := w.loginAs(t, "alice", "desktop")
	create := func(id, kind, label string, message []byte) int {
		return w.call(t, http.MethodPost, "/auth/e2ee/requests", map[string]any{"id": strings.Repeat(id, 32), "kind": kind, "label": label, "message": message}, asker, asker.csrf, nil).status
	}
	for _, label := range []string{"a\u202eb", "a\nb", " ", strings.Repeat("x", 129)} {
		if status := create("a", "code", label, []byte("m")); status != http.StatusBadRequest {
			t.Errorf("label %q = %d", label, status)
		}
	}
	if status := create("a", "joiner_shown", "phone", []byte("m")); status != http.StatusBadRequest {
		t.Errorf("label of a QR code = %d", status)
	}
	if status := create("a", "code", strings.Repeat("x", 128), []byte("m")); status != http.StatusOK {
		t.Errorf("good label = %d", status)
	}
	if status := create("b", "code", "", []byte("m")); status != http.StatusOK {
		t.Errorf("no label = %d", status)
	}
}

// Skipping the certificate check is a choice for one address: a reset sends the account key's token elsewhere only after
// a real check or a new choice, and saves what it used.
func TestResetPasswordConnectsAsChosen(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	w.firstApp(t)
	serve := func() (*httptest.Server, *atomic.Int32) {
		resets := &atomic.Int32{}
		server := httptest.NewTLSServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/auth/e2ee/reset" {
				resets.Add(1)
			}
			w.server.Handler().ServeHTTP(out, r)
		}))
		server.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
		t.Cleanup(server.Close)
		return server, resets
	}
	home, homeResets := serve()
	other, otherResets := serve()
	app := w.app(t, "alice")
	password, yes, no := e2eePassword, true, false
	link := need(app.LinkSet(ctx, syncservice.LinkPatch{URL: &home.URL, Password: &password, Insecure: &yes}))
	if link.Connect != syncservice.LinkConnectConnected {
		t.Fatalf("link = %+v", link)
	}
	reset := func(address string, insecure *bool, proxy *syncservice.LinkProxyPatch, password string) syncservice.E2EEResetPasswordResult {
		t.Helper()
		w.server.accountThrottle.recovery, w.server.accountThrottle.login = account.NewLoginThrottle(), account.NewLoginThrottle()
		return need(app.E2EEResetPassword(ctx, syncservice.E2EEResetPasswordRequest{
			URL: address, AccountKey: w.key.Text(), NewPassword: password, Insecure: insecure, Proxy: proxy}))
	}
	refused := func(name string, result syncservice.E2EEResetPasswordResult) {
		t.Helper()
		saved := need(app.LinkGet(ctx))
		if result.Reset || reasonOf(result.Problem) != "offline" || saved.URL != home.URL || !saved.Insecure {
			t.Fatalf("%s = %+v, link %+v", name, result.Problem, saved)
		}
	}
	done := func(name string, result syncservice.E2EEResetPasswordResult, address string, insecure bool) {
		t.Helper()
		if !result.Reset || result.Problem != nil || result.Link.Connect != syncservice.LinkConnectConnected || result.Link.URL != address || result.Link.Insecure != insecure {
			t.Fatalf("%s = %+v, %+v", name, result.Problem, result.Link)
		}
	}
	refused("another address", reset(other.URL, nil, nil, "another-password-1"))
	refused("no skipping asked", reset("", &no, nil, "another-password-1"))
	refused("dead proxy", reset("", nil, &syncservice.LinkProxyPatch{Type: "http", Host: "127.0.0.1", Port: 1}, "another-password-1"))
	if homeResets.Load() != 0 || otherResets.Load() != 0 {
		t.Fatal("a refused reset arrived")
	}
	done("saved address", reset(home.URL+"/", nil, nil, "another-password-1"), home.URL+"/", true)
	done("chosen anew", reset(other.URL, &yes, nil, "another-password-2"), other.URL, true)
	done("back to a checked address", reset(w.url, nil, nil, "another-password-3"), w.url, false)

	proxied := atomic.Int32{}
	proxy := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.server.Handler().ServeHTTP(out, r)
	}))
	t.Cleanup(proxy.Close)
	address := need(url.Parse(proxy.URL))
	port := need(strconv.Atoi(address.Port()))
	result := reset("", nil, &syncservice.LinkProxyPatch{Type: "http", Host: address.Hostname(), Port: port}, "another-password-4")
	done("proxy", result, w.url, false)
	if proxied.Load() < 2 || result.Link.Proxy.Port != port {
		t.Fatalf("proxy used %d times, link %+v", proxied.Load(), result.Link)
	}
}

// A window that closes late ends only the flow it showed.
func TestCancelNamesItsFlow(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	expectPair(t, "", "no_request")(first.E2EEPairCancel(ctx, "unknown"))
	earlier := expectPair(t, "waiting", "")(first.E2EEPairShow(ctx, "")).Pairing.ID
	expectPair(t, "", "")(first.E2EEPairCancel(ctx, earlier))
	joiner := w.confirming(t, first)
	flow := first.flow
	if result := expectPair(t, "confirm_device", "no_request")(first.E2EEPairCancel(ctx, earlier)); result.Pairing.ID != flow {
		t.Fatalf("pairing = %+v", result.Pairing)
	}
	expectPair(t, "waiting", "")(joiner.E2EEPairPoll(ctx))
	expectPair(t, "", "")(first.E2EEPairCancel(ctx, flow))
	failed := expectPair(t, "failed", "refused")(joiner.E2EEPairPoll(ctx)).Pairing.ID
	expectPair(t, "failed", "no_request")(joiner.E2EEPairCancel(ctx, earlier))
	expectPair(t, "", "")(joiner.E2EEPairCancel(ctx, failed))
	w.confirming(t, first)
	expectPair(t, "", "")(first.E2EEPairCancel(ctx, ""))
}

// lostTyped types the account key on a new device and loses the answer to its entry. It returns the id of the check and
// that of the device the account lists since.
func (w *approvalWorld) lostTyped(t *testing.T, joiner *nativeApp) (checkID, memberID string) {
	t.Helper()
	ctx := context.Background()
	check := need(joiner.E2EEKeyJoinCheck(ctx, w.key.Text()))
	w.loseCommit(t, true)
	if result := need(joiner.E2EEKeyJoinConfirm(ctx, check.ID, "typed")); result.Problem == nil {
		t.Fatalf("confirm = %+v", result)
	}
	w.honest()
	return check.ID, w.newestMember(t)
}

// A removed device never comes back, so the user who removes the one that may have been added joins with new keys.
func TestTypedKeyAfterItsDeviceWasRemoved(t *testing.T) {
	ctx := context.Background()
	for _, again := range []bool{true, false} {
		t.Run(fmt.Sprintf("typed again %t", again), func(t *testing.T) {
			w := newApprovalWorld(t)
			first, joiner := w.firstApp(t), w.app(t, "alice")
			id, lost := w.lostTyped(t, joiner)
			expectReason(t, "")(first.E2EERemoveDevice(ctx, lost, []string{first.memberID(t), lost}, "", true))
			if again {
				check := need(joiner.E2EEKeyJoinCheck(ctx, w.key.Text()))
				if check.Problem != nil || len(check.UnconfirmedIDs) != 0 {
					t.Fatalf("check = %+v", check)
				}
				expectReason(t, "")(joiner.E2EEKeyJoinCancel(ctx)) // nothing is left behind
				id = need(joiner.E2EEKeyJoinCheck(ctx, w.key.Text())).ID
			} else {
				changed := need(joiner.E2EEKeyJoinConfirm(ctx, id, "typed"))
				if reasonOf(changed.Problem) != "members_changed" || w.logLength(t) != 3 {
					t.Fatalf("confirm = %+v", changed.Problem)
				}
				id = changed.ID
			}
			result, err := joiner.E2EEKeyJoinConfirm(ctx, id, "typed")
			if err != nil || !result.Joined || w.newestMember(t) == lost {
				t.Fatalf("confirm = %+v, %v", result, err)
			}
			expectReason(t, "")(joiner.E2EEKeyJoinCancel(ctx))
			joiner.sync(t)
		})
	}
}

// Every device a typed key may have left behind is named until the user was told or the log shows that it is gone.
func TestEveryLostTypedJoinIsNamed(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first, joiner := w.firstApp(t), w.app(t, "alice")
	unconfirmed := func(want ...string) string {
		t.Helper()
		check := need(joiner.E2EEKeyJoinCheck(ctx, w.key.Text()))
		if check.Problem != nil || !slices.Equal(check.UnconfirmedIDs, want) {
			t.Fatalf("check = %+v, want %v", check, want)
		}
		return check.ID
	}
	start := func() { // the typed key is forgotten, as when its time is up
		bob, alice := "bob", "alice"
		need(joiner.LinkSet(ctx, syncservice.LinkPatch{Username: &bob}))
		w.relink(t, joiner, alice)
	}
	_, one := w.lostTyped(t, joiner)
	start()
	unconfirmed(one)
	_, two := w.lostTyped(t, joiner)
	start()
	unconfirmed(one, two)
	_, three := w.lostTyped(t, joiner)
	expectMember(t, need(joiner.E2EEKeyJoinCancel(ctx)), "unconfirmed", three)
	unconfirmed(one, two)
	expectReason(t, "")(first.E2EERemoveDevice(ctx, one, append([]string{one, two, three}, first.memberID(t)), "", true))
	id := unconfirmed(two)
	result := need(joiner.E2EEKeyJoinConfirm(ctx, id, "typed"))
	if !result.Joined || !slices.Equal(result.UnconfirmedIDs, []string{two}) {
		t.Fatalf("confirm = %+v", result)
	}
	expectReason(t, "")(joiner.E2EEKeyJoinCancel(ctx))
}
