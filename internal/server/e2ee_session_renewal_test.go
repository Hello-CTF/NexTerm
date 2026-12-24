package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// fromOldServer turns the live sessions of alice into those a server up to 2.0 issued, and returns their ids.
func (w *approvalWorld) fromOldServer(t *testing.T) []string {
	t.Helper()
	if _, err := w.db.Exec("UPDATE user_session SET native_app = 0, platform = '', e2ee_member = '' WHERE user_id = ? AND revoked_at IS NULL", w.userID); err != nil {
		t.Fatal(err)
	}
	return w.openSessions(t)
}

func (w *approvalWorld) openSessions(t *testing.T) []string {
	t.Helper()
	live := []string{}
	if err := w.database.GORM().Model(&store.UserSession{}).Where("user_id = ? AND revoked_at IS NULL", w.userID).Order("id").Pluck("id", &live).Error; err != nil {
		t.Fatal(err)
	}
	return live
}

func (w *approvalWorld) watch(t *testing.T) *seenRequests {
	seen := &seenRequests{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		seen.add(r)
		return next()
	})
	return seen
}

// requireRenewed expects one sign-in, a new session known as the app's, and the end of the old one.
func (w *approvalWorld) requireRenewed(t *testing.T, seen *seenRequests, old []string) {
	t.Helper()
	live := w.openSessions(t)
	if seen.count("POST /auth/login") != 1 || len(live) != 1 || slices.Contains(old, live[0]) {
		t.Fatalf("%d sign-ins, sessions %v, before %v", seen.count("POST /auth/login"), live, old)
	}
	var native bool
	if err := w.db.QueryRow("SELECT native_app FROM user_session WHERE id = ?", live[0]).Scan(&native); err != nil || !native {
		t.Fatalf("native = %v, %v", native, err)
	}
}

func TestSessionsFromAnOlderServerAreRenewed(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app := w.app(t, "alice")
	need(app.db.SnippetCreate(ctx, "one", "true", nil, 0))
	app.sync(t)
	w.prepareEnable(t, app)
	link := need(app.LinkGet(ctx))
	waiting := need(app.db.SnippetCreate(ctx, "not sent yet", "true", nil, 0))

	old := w.fromOldServer(t)
	seen := w.watch(t)
	if result := need(app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword})); !result.Done {
		t.Fatalf("start = %+v", result.Problem)
	}
	w.requireRenewed(t, seen, old)
	app.sync(t)
	member := app.memberID(t)
	if now := need(app.LinkGet(ctx)); now.URL != link.URL || now.Username != link.Username {
		t.Fatalf("link = %+v", now)
	}

	// The way back, with a session that an older server issued to the app in the meantime.
	if _, err := w.db.Exec("UPDATE user_session SET revoked_at = 1 WHERE user_id = ?", w.userID); err != nil {
		t.Fatal(err)
	}
	app = w.restart(app)
	app.sync(t)
	old, seen = w.fromOldServer(t), w.watch(t)
	w.server.accountThrottle.confirm.SetNowForTest(func() time.Time { return time.Now().Add(time.Hour) })
	prepared := need(app.E2EEDisablePrepare(ctx))
	if prepared.Problem != nil {
		t.Fatalf("prepare = %+v", prepared.Problem)
	}
	if app.memberID(t) != member {
		t.Fatal("the app is another device now")
	}
	if result := need(app.E2EEDisableStart(ctx, syncservice.E2EEDisableStartRequest{ID: prepared.ID, Password: e2eePassword})); !result.Done {
		t.Fatalf("disable = %+v", result.Problem)
	}
	w.requireRenewed(t, seen, old)
	other := w.app(t, "alice")
	other.sync(t)
	if _, err := other.db.SnippetGet(ctx, waiting.ID); err != nil {
		t.Fatalf("the change made before: %v", err)
	}
}

// Calls that are refused at the same time share one new sign-in.
func TestConcurrentCallsRenewASessionOnce(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	old, seen := w.fromOldServer(t), w.watch(t)
	failures := make(chan error, 8)
	for range cap(failures) {
		go func() {
			_, err := first.Remote().ListHostShares(ctx)
			failures <- err
		}()
	}
	for range cap(failures) {
		if err := <-failures; err != nil {
			t.Error(err)
		}
	}
	w.requireRenewed(t, seen, old)
}

// An idle app is linked to its device again by the next round, which every other command needs.
func TestSyncRenewsASessionFromAnOlderServer(t *testing.T) {
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	old, seen := w.fromOldServer(t), w.watch(t)
	first.sync(t)
	first.sync(t)
	w.requireRenewed(t, seen, old)
	w.approve(t, first, "second")
}

// With a second factor only the user can sign in. The old session goes on syncing, and the app does not try again.
func TestSessionThatOnlyTheUserCanRenew(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app := w.app(t, "alice")
	app.sync(t)
	w.prepareEnable(t, app)
	old, seen := w.fromOldServer(t), &seenRequests{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		seen.add(r)
		if r.URL.Path == "/auth/login" {
			return plainAnswer(http.StatusOK, "application/json", `{"ticket":"ticket","expires_at":1}`)
		}
		return next()
	})
	for range 3 {
		result := need(app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword}))
		if reasonOf(result.Problem) != syncservice.E2EEReasonSignInAgain {
			t.Fatalf("start = %+v", result.Problem)
		}
		app.sync(t)
	}
	if seen.count("POST /auth/login") != 1 || !slices.Equal(w.openSessions(t), old) {
		t.Fatalf("%d sign-ins, sessions %v, before %v", seen.count("POST /auth/login"), w.openSessions(t), old)
	}
	w.honest()
	password := e2eePassword
	need(app.LinkSet(ctx, syncservice.LinkPatch{Password: &password}))
	if result := need(app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword})); !result.Done {
		t.Fatalf("start = %+v", result.Problem)
	}
}

func TestEncryptedSessionThatOnlyTheUserCanRenewStillSyncs(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	w.fromOldServer(t)
	seen := &seenRequests{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		seen.add(r)
		if r.URL.Path == "/auth/login" {
			return plainAnswer(http.StatusOK, "application/json", `{"ticket":"ticket","expires_at":1}`)
		}
		return next()
	})
	need(first.db.SnippetCreate(ctx, "one", "true", nil, 0))
	for range 3 {
		first.sync(t)
	}
	if requests := need(first.E2EERequests(ctx)); reasonOf(requests.Problem) != syncservice.E2EEReasonSignInAgain {
		t.Fatalf("requests = %+v", requests.Problem)
	}
	if seen.count("POST /auth/login") != 1 || seen.count("POST /sync/e2ee/commit") == 0 {
		t.Fatalf("requests = %v", seen.paths)
	}
}

// A server that goes on refusing, for example behind a proxy that removes the header, gets one new sign-in and no more.
func TestRenewingASessionDoesNotLoop(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	w.fromOldServer(t)
	seen := &seenRequests{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		seen.add(r)
		if r.URL.Path == "/auth/login" {
			r.Header.Del("X-NexTerm-Client")
		}
		return next()
	})
	for range 3 {
		first.sync(t)
		if requests, err := first.E2EERequests(ctx); err == nil && requests.Problem == nil {
			t.Fatal("the refused request succeeded")
		}
	}
	if got := seen.count("POST /auth/login"); got != 1 {
		t.Fatalf("%d sign-ins", got)
	}
	// A lost connection is no answer: sync goes on, and the next command tries again.
	w.honest()
	first = w.restart(first)
	first.sync(t)
	w.fromOldServer(t)
	lost := &seenRequests{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/auth/login" && lost.count("POST /auth/login") == 0 {
			lost.add(r)
			return nil
		}
		return next()
	})
	first.sync(t)
	if lost.count("POST /auth/login") != 1 {
		t.Fatal("the round did not try")
	}
	w.approve(t, first, "second")
}

// Every device of a user renews its session right after the upgrade, and the server limits sign-ins. That says nothing
// about the password: sync goes on, the answer names the reason, and the app waits before it tries again.
func TestRenewingWhileTheServerTakesNoSignIns(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			ctx := context.Background()
			w := newApprovalWorld(t)
			first := w.firstApp(t)
			w.fromOldServer(t)
			seen := &seenRequests{}
			w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
				seen.add(r)
				if r.URL.Path == "/auth/login" {
					return plainAnswer(status, "application/json", `{"ok":false,"error":{"code":"forbidden","message":"Try again later."}}`)
				}
				return next()
			})
			need(first.db.SnippetCreate(ctx, "one", "true", nil, 0))
			for range 3 {
				first.sync(t)
				requests, err := first.E2EERequests(ctx)
				if reasonOf(requests.Problem) == syncservice.E2EEReasonSignInAgain || err == nil && (requests.Problem == nil || !strings.Contains(requests.Problem.Message, "Try again later.")) {
					t.Fatalf("requests = %+v, %v", requests.Problem, err)
				}
			}
			if got := seen.count("POST /auth/login"); got != 1 {
				t.Fatalf("%d sign-ins", got)
			}
			// After a restart, as after the pause, the app tries again.
			w.honest()
			first = w.restart(first)
			first.sync(t)
			if requests, err := first.E2EERequests(ctx); err != nil || requests.Problem != nil {
				t.Fatalf("requests = %+v, %v", requests.Problem, err)
			}
		})
	}
}

// While the outcome of an enable request is open, the account cannot sync. Signing in works all the same, and the result
// says so; the state of the account is in the status.
func TestSigningInWhileAnEnableRequestIsOpen(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app := w.app(t, "alice")
	app.sync(t)
	w.prepareEnable(t, app)
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == switchPath+"commit" {
			return nil
		}
		return next()
	})
	if started, err := app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword}); err == nil && started.Done {
		t.Fatal("switched without the request")
	}
	requireOpen := func(link syncservice.LinkResult, err error) {
		t.Helper()
		if err != nil || link.Connect != syncservice.LinkConnectConnected || link.LastError == "" {
			t.Fatalf("sign-in = %+v, %v", link, err)
		}
		if status := need(app.E2EESwitchStatus(ctx)); status.Phase != "switching" || !status.Unconfirmed {
			t.Fatalf("switch status = %+v", status)
		}
		if status := need(app.Status(ctx)); !status.LoggedIn || status.Encryption != syncservice.E2EEStateSwitching {
			t.Fatalf("status = %+v", status)
		}
	}
	password := e2eePassword
	requireOpen(app.LinkSet(ctx, syncservice.LinkPatch{Password: &password}))

	secret := w.enableTOTP(t, w.loginAs(t, "alice", "browser"))
	if link, err := app.LinkSet(ctx, syncservice.LinkPatch{Password: &password}); err != nil || link.Connect != syncservice.LinkConnectMFARequired {
		t.Fatalf("sign-in = %+v, %v", link, err)
	}
	// The setup used the code of this moment.
	requireOpen(app.LinkMFA(ctx, testTOTPCode(t, secret, time.Now().Unix()+30)))
}
