package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// A server up to 2.0 answers a POST to a route it does not know with 405 when it serves the web page, and with 404
// otherwise. An unknown GET gets the page then.
func plainAnswer(status int, contentType, text string) *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	answer.Header().Set("Content-Type", contentType)
	answer.WriteHeader(status)
	_, _ = answer.WriteString(text)
	return answer
}

func newRoute(path string) bool {
	return strings.HasPrefix(path, "/sync/e2ee/") || strings.HasPrefix(path, "/auth/e2ee/")
}

func unknownRoute(r *http.Request, status int) *httptest.ResponseRecorder {
	if r.Method == http.MethodGet && status == http.StatusMethodNotAllowed {
		return plainAnswer(http.StatusOK, "text/html; charset=utf-8", "<html>app</html>")
	}
	return plainAnswer(status, "text/plain; charset=utf-8", "method not allowed\n")
}

// withoutMode removes what a server up to 2.0 does not say about an account.
func withoutMode(answer *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	body := map[string]any{}
	if json.Unmarshal(answer.Body.Bytes(), &body) == nil {
		delete(body, "e2ee_mode")
		answer.Body.Reset()
		_ = json.NewEncoder(answer.Body).Encode(body)
	}
	return answer
}

type seenRequests struct {
	mu    sync.Mutex
	paths []string
}

func (s *seenRequests) add(r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = append(s.paths, r.Method+" "+r.URL.Path)
}

func (s *seenRequests) count(want string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(s.paths), func(path string) bool { return path != want }))
}

func (s *seenRequests) requireNothingReadable(t *testing.T) {
	t.Helper()
	for _, path := range []string{"POST /sync/v2/push", "POST /sync/v2/delete", "POST /auth/dek", "POST /auth/password"} {
		if s.count(path) != 0 {
			t.Errorf("%s was sent for an encrypted account", path)
		}
	}
}

// oldServer makes the server behave like one up to 2.0 on the same database.
func (w *approvalWorld) oldServer(t *testing.T, status int) *seenRequests {
	seen := &seenRequests{}
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		seen.add(r)
		switch {
		case newRoute(r.URL.Path):
			return unknownRoute(r, status)
		case r.URL.Path == "/auth/me" || r.URL.Path == "/auth/login":
			return withoutMode(next())
		}
		return next()
	})
	return seen
}

func expectStopped(t *testing.T, name string, problem *syncservice.E2EEProblem, err error) {
	t.Helper()
	if err != nil || problem == nil || problem.State != syncservice.E2EEStateDowngraded {
		t.Errorf("%s = %+v, %v, want the state downgraded", name, problem, err)
	}
}

func TestEncryptedAccountOnAnOlderServer(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			ctx := context.Background()
			w := newApprovalWorld(t)
			first := w.firstApp(t)
			member := first.memberID(t)
			seen := w.oldServer(t, status)
			kept := need(first.db.SnippetCreate(ctx, "during the rollback", "true", nil, 0))
			// The app that keeps running, and the same app after a restart.
			for _, app := range []*nativeApp{first, w.restart(first)} {
				for range 2 {
					if _, err := app.Sync(ctx); err == nil || strings.Contains(err.Error(), "HTTP") {
						t.Fatalf("sync = %v", err)
					}
					if state := need(app.Status(ctx)); state.Encryption != syncservice.E2EEStateDowngraded || strings.Contains(state.LastError, "HTTP") {
						t.Fatalf("status = %q %q", state.Encryption, state.LastError)
					}
				}
				requests := need(app.E2EERequests(ctx))
				expectStopped(t, "requests", requests.Problem, nil)
				devices, err := app.E2EEDevices(ctx)
				expectStopped(t, "devices", devices.Problem, err)
				check, err := app.E2EEDisableCheck(ctx)
				expectStopped(t, "disable check", check.Problem, err)
				key, err := app.E2EENewAccountKey(ctx)
				expectStopped(t, "new key", key.Problem, err)
			}
			reset, err := first.E2EEResetPassword(ctx, syncservice.E2EEResetPasswordRequest{AccountKey: w.key.Text(), NewPassword: "another-password-1"})
			if err != nil || reset.Reset || reasonOf(reset.Problem) != syncservice.E2EEReasonServerOutdated {
				t.Errorf("reset = %+v, %v", reset, err)
			}
			seen.requireNothingReadable(t)

			w.honest()
			first.sync(t)
			second := w.approve(t, first, "second")
			second.sync(t)
			if first.memberID(t) != member {
				t.Error("the app is another device now")
			}
			if _, err := second.db.SnippetGet(ctx, kept.ID); err != nil {
				t.Errorf("the change made meanwhile: %v", err)
			}
		})
	}
}

// The same answers from something in front of a server that knows the account as encrypted change nothing.
func TestForeignAnswersDoNotEndEncryption(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			ctx := context.Background()
			w := newApprovalWorld(t)
			first := w.firstApp(t)
			seen := &seenRequests{}
			w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
				seen.add(r)
				if newRoute(r.URL.Path) {
					return unknownRoute(r, status)
				}
				return next()
			})
			need(first.db.SnippetCreate(ctx, "waits", "true", nil, 0))
			for _, app := range []*nativeApp{first, w.restart(first)} {
				if _, err := app.Sync(ctx); err == nil {
					t.Fatal("sync succeeded without the server")
				}
				if state := need(app.Status(ctx)); state.Encryption != syncservice.E2EEStateActive {
					t.Fatalf("state = %q", state.Encryption)
				}
				if problem, err := app.E2EEEnableCancel(ctx); problem == nil && err == nil {
					t.Fatal("cancelled something")
				}
			}
			seen.requireNothingReadable(t)
			w.honest()
			first.sync(t)
			first.members(t)
		})
	}
}

func TestEnableOnAnOlderServer(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			ctx := context.Background()
			w := newApprovalWorld(t)
			app, waiting := w.app(t, "alice"), w.app(t, "alice")
			app.sync(t)
			w.prepareEnable(t, app)
			shown := need(waiting.E2EEEnablePrepare(ctx, "shown"))
			w.oldServer(t, status)

			outdated := func(name string, problem *syncservice.E2EEProblem, err error) {
				t.Helper()
				if err != nil || reasonOf(problem) != syncservice.E2EEReasonServerOutdated {
					t.Errorf("%s = %+v, %v", name, problem, err)
				}
			}
			fresh := w.app(t, "alice")
			outdated("status", need(fresh.E2EESwitchStatus(ctx)).Refusal, nil)
			check, err := fresh.E2EEEnableCheck(ctx)
			outdated("check", check.Problem, err)
			prepared, err := fresh.E2EEEnablePrepare(ctx, "laptop")
			outdated("prepare", prepared.Problem, err)
			if prepared.AccountKey != "" || prepared.ID != "" {
				t.Error("a key was shown that cannot be used")
			}
			started, err := app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword})
			outdated("start", started.Problem, err)

			// What was only prepared goes without the server, confirmed or not.
			for _, one := range []*nativeApp{app, waiting} {
				if problem, err := one.E2EEEnableCancel(ctx); problem != nil || err != nil {
					t.Fatalf("cancel = %+v, %v", problem, err)
				}
				if left := need(one.E2EESwitchStatus(ctx)); left.Phase != "" || left.Started {
					t.Fatalf("status = %+v", left)
				}
			}
			if problem := need(waiting.E2EEEnableConfirmKey(ctx, shown.ID, []string{"", "", ""})); reasonOf(problem) != syncservice.E2EEReasonKeyNotPrepared {
				t.Fatalf("the dropped key = %+v", problem)
			}
			outdatedAgain, err := app.E2EEEnableCancel(ctx)
			outdated("nothing to cancel", outdatedAgain, err)
			need(app.db.SnippetCreate(ctx, "goes on", "true", nil, 0))
			app.sync(t)

			w.honest()
			w.prepareEnable(t, app)
			if result := need(app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword})); !result.Done {
				t.Fatalf("start = %+v", result.Problem)
			}
		})
	}
}

// Keys that no request has used can be dropped without a connection, confirmed or not. An attempt that has begun cannot.
func TestCancelWithoutAConnection(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	offline := func() {
		w.tamper(t, func(*http.Request, []byte, func() *httptest.ResponseRecorder) *httptest.ResponseRecorder { return nil })
	}
	app, shown := w.app(t, "alice"), w.app(t, "alice")
	need(shown.E2EEEnablePrepare(ctx, "shown"))
	w.prepareEnable(t, app)
	offline()
	for _, one := range []*nativeApp{shown, w.restart(app)} {
		if problem, err := one.E2EEEnableCancel(ctx); problem != nil || err != nil {
			t.Fatalf("cancel = %+v, %v", problem, err)
		}
		if left := need(one.E2EESwitchStatus(ctx)); left.Phase != "" {
			t.Fatalf("status = %+v", left)
		}
	}
	if problem, err := app.E2EEEnableCancel(ctx); problem == nil && err == nil {
		t.Fatal("cancelled something without a connection")
	}

	w.honest()
	need(app.db.SnippetCreate(ctx, "one", "true", nil, 0))
	app.sync(t)
	w.prepareEnable(t, app)
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == switchPath+"stage" {
			return nil
		}
		return next()
	})
	if result, err := app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword}); err == nil && result.Done {
		t.Fatal("switched without the copy")
	}
	offline()
	if problem, err := app.E2EEEnableCancel(ctx); problem == nil && err == nil {
		t.Fatal("cancelled an attempt the server knows")
	}
	if left := need(app.E2EESwitchStatus(ctx)); left.Phase != "prepared" {
		t.Fatalf("status = %+v", left)
	}
	w.honest()
	if problem, err := app.E2EEEnableCancel(ctx); problem != nil || err != nil {
		t.Fatalf("cancel = %+v, %v", problem, err)
	}
}

// A server that knows encryption can refuse it, too. The user must not save a key for it either.
func TestNoAccountKeyWhenTheServerRefusesEncryption(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app := w.app(t, "alice")
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		answer := next()
		if r.URL.Path == switchPath+"status" {
			body := map[string]any{}
			if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
				t.Error(err)
			}
			body["refusal"] = syncservice.E2EEReasonForbidden
			answer.Body.Reset()
			_ = json.NewEncoder(answer.Body).Encode(body)
		}
		return answer
	})
	prepared := need(app.E2EEEnablePrepare(ctx, "laptop"))
	if reasonOf(prepared.Problem) != syncservice.E2EEReasonForbidden || prepared.AccountKey != "" {
		t.Fatalf("prepare = %+v", prepared.Problem)
	}
}

// A foreign answer to the request itself says nothing about its outcome.
func TestForeignAnswerToTheSwitchRequest(t *testing.T) {
	for _, delivered := range []bool{false, true} {
		t.Run("delivered="+strconv.FormatBool(delivered), func(t *testing.T) {
			ctx := context.Background()
			w := newApprovalWorld(t)
			app := w.app(t, "alice")
			need(app.db.SnippetCreate(ctx, "one", "true", nil, 0))
			app.sync(t)
			w.prepareEnable(t, app)
			seen := &seenRequests{}
			foreign := func(action string) {
				w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
					seen.add(r)
					if r.URL.Path != switchPath+action {
						return next()
					}
					if delivered {
						next()
					}
					return unknownRoute(r, http.StatusMethodNotAllowed)
				})
			}
			foreign("commit")
			before := seen.count("POST /sync/v2/push")
			result := need(app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword}))
			if result.Done != delivered {
				t.Fatalf("start = %+v", result.Problem)
			}
			if !delivered {
				if status := need(app.E2EESwitchStatus(ctx)); status.Phase != "switching" || !status.Unconfirmed {
					t.Fatalf("status = %+v", status)
				}
				if problem, err := app.E2EEEnableCancel(ctx); problem == nil && err == nil {
					t.Fatal("keys that were sent were dropped")
				}
				need(app.db.SnippetCreate(ctx, "two", "true", nil, 0))
				if _, err := app.Sync(ctx); err == nil {
					t.Fatal("synced while the outcome is open")
				}
				w.honest()
				if resumed := need(app.E2EESwitchResume(ctx)); !resumed.Done {
					t.Fatalf("resume = %+v", resumed.Problem)
				}
			}
			if seen.count("POST /sync/v2/push") != before {
				t.Fatal("something readable was sent")
			}
			app.sync(t)

			w.server.accountThrottle.confirm.SetNowForTest(func() time.Time { return time.Now().Add(time.Hour) })
			foreign("disable")
			prepared := need(app.E2EEDisablePrepare(ctx))
			result = need(app.E2EEDisableStart(ctx, syncservice.E2EEDisableStartRequest{ID: prepared.ID, Password: e2eePassword}))
			if delivered {
				if !result.Done {
					t.Fatalf("disable = %+v", result.Problem)
				}
				return
			}
			if reasonOf(result.Problem) != syncservice.E2EEReasonUnconfirmed || !need(app.E2EESwitchStatus(ctx)).Unconfirmed {
				t.Fatalf("disable = %+v", result.Problem)
			}
			w.honest()
			if again := need(app.E2EESwitchResume(ctx)); reasonOf(again.Problem) != syncservice.E2EEReasonStillEncrypted {
				t.Fatalf("resume = %+v", again.Problem)
			}
		})
	}
}
