package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// A typing error does not lock the account out of the switch, guessing does, from every session of the account.
func TestWrongPasswordsForASwitch(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app, other, bob := w.app(t, "alice"), w.app(t, "alice"), w.app(t, "bob")
	now := time.Now()
	w.server.accountThrottle.confirm.SetNowForTest(func() time.Time { return now })
	for _, one := range []*nativeApp{app, other, bob} {
		w.prepareEnable(t, one)
	}
	start := func(app *nativeApp, password string) syncservice.E2EESwitchResult {
		t.Helper()
		return need(app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: password}))
	}
	refused := func(result syncservice.E2EESwitchResult, seconds int, text string) {
		t.Helper()
		if problem := result.Problem; reasonOf(problem) != syncservice.E2EEReasonThrottled || problem.RetryAfter != seconds || !strings.Contains(problem.Message, text) {
			t.Fatalf("result = %+v", problem)
		}
	}
	for i := range 5 {
		if reason := reasonOf(start([]*nativeApp{app, other}[i%2], "wrong").Problem); reason != syncservice.E2EEReasonWrongPassword {
			t.Fatalf("wrong password %d: %q", i+1, reason)
		}
	}
	for _, one := range []*nativeApp{app, other} {
		refused(start(one, e2eePassword), 30, "in 30 s.")
	}
	now = now.Add(29*time.Second + time.Millisecond)
	refused(start(app, e2eePassword), 1, "in 1 s.")
	now = now.Add(time.Second)
	for range 3 {
		if reason := reasonOf(start(app, "wrong").Problem); reason != syncservice.E2EEReasonWrongPassword {
			t.Fatalf("after the wait: %q", reason)
		}
		now = now.Add(4 * time.Minute)
	}
	if reason := reasonOf(start(app, "wrong").Problem); reason != syncservice.E2EEReasonWrongPassword {
		t.Fatalf("after the wait: %q", reason)
	}
	refused(start(app, e2eePassword), 480, "in 8 min.")
	if result := start(bob, e2eePassword); !result.Done {
		t.Fatalf("another account = %+v", result.Problem)
	}
	now = now.Add(8 * time.Minute)
	if result := start(app, e2eePassword); !result.Done {
		t.Fatalf("start = %+v", result.Problem)
	}

	// Turning it off counts the same way.
	stop := func(password string) syncservice.E2EESwitchResult {
		t.Helper()
		return need(app.E2EEDisableStart(ctx, syncservice.E2EEDisableStartRequest{ID: need(app.E2EEDisablePrepare(ctx)).ID, Password: password}))
	}
	for range 5 {
		if reason := reasonOf(stop("wrong").Problem); reason != syncservice.E2EEReasonWrongPassword {
			t.Fatalf("disable with a wrong password: %q", reason)
		}
	}
	refused(stop(e2eePassword), 30, "in 30 s.")
	now = now.Add(time.Minute)
	if result := stop(e2eePassword); !result.Done {
		t.Fatalf("disable = %+v", result.Problem)
	}
}

// The policy of the sign-in is unchanged: the first wrong password starts the wait. The refusal says how long it is.
func TestSignInRefusalNamesTheWait(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.createUser(t, "root", "password-a1")
	now := time.Now()
	fixture.server.accountThrottle.login.SetNowForTest(func() time.Time { return now })
	attempt := 0
	login := func(password string) accountCall {
		if password == "wrong" {
			attempt++
			password = "wrong-" + strconv.Itoa(attempt)
		}
		return fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": password}, nil, "", nil)
	}
	for _, step := range []struct {
		wait    time.Duration
		seconds float64
		text    string
	}{{30 * time.Second, 30, "Too many sign-in attempts. Try again in 30 s."}, {time.Minute, 60, "Too many sign-in attempts. Try again in 60 s."},
		{2 * time.Minute, 120, "Too many sign-in attempts. Try again in 120 s."}, {4 * time.Minute, 240, "Too many sign-in attempts. Try again in 4 min."}} {
		if call := login("wrong"); call.status == http.StatusOK || call.status == http.StatusTooManyRequests {
			t.Fatalf("wrong password = %d %v", call.status, call.body)
		}
		call := login("password-a1")
		failure, _ := call.body["error"].(map[string]any)
		detail, _ := failure["detail"].(map[string]any)
		if call.status != http.StatusTooManyRequests || failure["message"] != step.text || detail["reason"] != "throttled" || detail["retry_after"] != step.seconds {
			t.Fatalf("refusal = %d %v", call.status, call.body)
		}
		now = now.Add(step.wait)
	}
	if call := login("password-a1"); call.status != http.StatusOK {
		t.Fatalf("after the wait = %d %v", call.status, call.body)
	}
}

// clocks moves the sign-in throttles of the server.
func clocks(server *Server) *time.Time {
	now := time.Now()
	for _, throttle := range []*account.LoginThrottle{server.accountThrottle.login, server.accountThrottle.loginIP, server.accountThrottle.loginUser, server.accountThrottle.recovery} {
		throttle.SetNowForTest(func() time.Time { return now })
	}
	return &now
}

// An app of an earlier version repeats its outdated password every few seconds. That must not keep the owner out.
func TestRepeatedWrongPasswordCountsOnce(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.createUser(t, "root", "password-a1")
	now := clocks(fixture.server)
	login := func(password string) int {
		return fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": password}, nil, "", nil).status
	}
	if login("outdated") != http.StatusForbidden || login("password-a1") != http.StatusTooManyRequests {
		t.Fatal("the first wrong password starts no wait")
	}
	checked := 0
	for second := 5; second <= 600; second += 5 {
		*now = now.Add(5 * time.Second)
		for range 2 {
			switch status := login("outdated"); status {
			case http.StatusForbidden:
				checked++
			case http.StatusTooManyRequests:
			default:
				t.Fatalf("repeated = %d", status)
			}
		}
		if second%100 != 0 && second != 5 {
			continue
		}
		// The owner gets in at any time, and the next wrong password of the app starts over.
		if status := login("password-a1"); status != http.StatusOK {
			t.Fatalf("the owner after %d s = %d", second, status)
		}
	}
	if checked > 30 {
		t.Fatalf("the repeated password was checked %d times in 10 minutes", checked)
	}

	*now = now.Add(time.Hour)
	if status := login("password-a1"); status != http.StatusOK {
		t.Fatalf("the owner = %d", status)
	}
	// Other passwords count, also between repeated ones.
	for i, wait := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute} {
		if status := login("guess-" + strconv.Itoa(i)); status != http.StatusForbidden {
			t.Fatalf("guess = %d", status)
		}
		*now = now.Add(wait - time.Second)
		if status := login("password-a1"); status != http.StatusTooManyRequests {
			t.Fatalf("before the end of the wait after guess %d = %d", i+1, status)
		}
		*now = now.Add(time.Second)
	}
}

// Repeating passwords gives a guesser one guess more, once.
func TestRepeatingDoesNotHelpAGuesser(t *testing.T) {
	guesses := func(repeat bool) int {
		fixture := newAccountFixture(t, AuthOn)
		fixture.createUser(t, "root", "password-a1")
		now := clocks(fixture.server)
		checked, last := 0, ""
		for second := 0; second < 1000; second += 5 {
			for i := range 3 {
				if repeat && last != "" {
					fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": last}, nil, "", nil)
				}
				guess := strconv.Itoa(second) + "-" + strconv.Itoa(i)
				if fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": guess}, nil, "", nil).status == http.StatusForbidden {
					checked, last = checked+1, guess
				}
			}
			*now = now.Add(5 * time.Second)
		}
		return checked
	}
	if plain, repeated := guesses(false), guesses(true); plain == 0 || repeated > plain+1 {
		t.Fatalf("%d guesses, %d with repeating", plain, repeated)
	}
}

// The password was changed on another device. The app tries the saved one once, not in every round, also after a restart.
func TestOutdatedPasswordIsTriedOnce(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app, other := w.app(t, "alice"), w.app(t, "alice")
	app.sync(t)
	now := clocks(w.server)
	const changed = "password-changed-1"
	need(other.Remote().ChangeMyPassword(ctx, e2eePassword, changed))
	need(app.db.SnippetCreate(ctx, "unsent", "true", nil, 0))

	// After a 429 nothing is sent before the time the server names, or a minute.
	limited, limit := 0, `{"error":{"code":"forbidden","message":"Too many sign-in attempts. Try again in 1 s.","detail":{"reason":"throttled","retry_after":1}}}`
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/auth/login" {
			limited++
			return refusal(http.StatusTooManyRequests, limit)
		}
		return next()
	})
	try := func(want int) {
		t.Helper()
		for range 3 {
			if _, err := app.Sync(ctx); err == nil {
				t.Fatal("synced")
			}
			if _, err := app.Remote().ListDevices(ctx); err == nil {
				t.Fatal("listed devices")
			}
		}
		if status := need(app.Status(ctx)); limited != want || status.SignInAgain {
			t.Fatalf("%d attempts, want %d, status %+v", limited, want, status)
		}
	}
	try(1)
	time.Sleep(1100 * time.Millisecond)
	limit = `{"error":{"code":"forbidden","message":"Too many sign-in attempts. Try again later."}}`
	try(2)
	app = w.restart(app) // forgets the minute

	// Answers that say nothing about the password do not stop anything.
	for name, answer := range map[string]func(r *http.Request) *httptest.ResponseRecorder{
		"no connection": func(*http.Request) *httptest.ResponseRecorder { return nil },
		"server error":  func(*http.Request) *httptest.ResponseRecorder { return refusal(http.StatusBadGateway, "bad gateway") },
		"foreign answer": func(*http.Request) *httptest.ResponseRecorder {
			return refusal(http.StatusForbidden, "<html>blocked</html>")
		},
		"other refusal": func(*http.Request) *httptest.ResponseRecorder {
			return refusal(http.StatusForbidden, `{"error":{"code":"forbidden","message":"The account is disabled"}}`)
		},
	} {
		tried := 0
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			if r.URL.Path == "/auth/login" {
				tried++
				return answer(r)
			}
			return next()
		})
		for range 2 {
			if _, err := app.Sync(ctx); err == nil {
				t.Fatalf("%s: synced", name)
			}
		}
		if status := need(app.Status(ctx)); tried != 2 || status.SignInAgain {
			t.Fatalf("%s: %d attempts, status %+v", name, tried, status)
		}
	}
	w.honest()

	seen := w.watch(t)
	automatic := func(app *nativeApp) {
		t.Helper()
		for range 3 {
			if _, err := app.Sync(ctx); err == nil || !strings.Contains(err.Error(), "Sign in again") {
				t.Fatalf("round = %v", err)
			}
			*now = now.Add(time.Minute)
		}
		if _, err := app.Remote().ListDevices(ctx); err == nil {
			t.Fatal("listed devices")
		}
		if _, err := app.Remote().ListPreviewLinks(ctx); err == nil {
			t.Fatal("listed shares")
		}
		if prepared, err := app.E2EEEnablePrepare(ctx, "laptop"); err == nil && reasonOf(prepared.Problem) != syncservice.E2EEReasonSignInAgain {
			t.Fatalf("prepare = %+v", prepared)
		}
		if status := need(app.Status(ctx)); !status.SignInAgain || status.LoggedIn || !strings.Contains(status.LastError, "Sign in again") {
			t.Fatalf("status = %+v", status)
		}
	}
	automatic(app)
	app = w.restart(app)
	automatic(app)
	if tried := seen.count("POST /auth/login"); tried != 1 {
		t.Fatalf("%d automatic sign-ins with the outdated password", tried)
	}
	if browser := w.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "alice", "password": changed}, nil, "", nil); browser.status != http.StatusOK {
		t.Fatalf("the owner = %d %v", browser.status, browser.body)
	}

	// Pressing connect tries again, a wrong new password does not lift the stop, the right one goes on where it stopped.
	set := func(password string) syncservice.LinkResult {
		t.Helper()
		*now = now.Add(time.Hour)
		return need(app.LinkSet(ctx, syncservice.LinkPatch{Password: &password}))
	}
	for _, password := range []string{e2eePassword, "password-typo"} {
		before := seen.count("POST /auth/login")
		if result := set(password); result.Connect != "" || result.LastError == "" {
			t.Fatalf("link = %+v", result)
		}
		automatic(app)
		if tried := seen.count("POST /auth/login") - before; tried != 1 {
			t.Fatalf("%d sign-ins after the user tried a wrong password", tried)
		}
	}
	if result := set(changed); result.Connect != syncservice.LinkConnectConnected {
		t.Fatalf("link = %+v", result)
	}
	if status := need(app.Status(ctx)); status.SignInAgain || !status.LoggedIn {
		t.Fatalf("status = %+v", status)
	}
	if report := need(app.Sync(ctx)); report.Pushed == 0 {
		t.Fatalf("the unsent change was not sent: %+v", report)
	}
}

func refusal(status int, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	recorder.Header().Set("Content-Type", "application/json")
	recorder.WriteHeader(status)
	_, _ = recorder.WriteString(body)
	return recorder
}

// A typing error in the account key does not refuse the right one, guessing does.
func TestWrongAccountKeysForAReset(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	now := clocks(w.server)
	reset := func(key string) *syncservice.E2EEProblem {
		t.Helper()
		result := need(first.E2EEResetPassword(ctx, syncservice.E2EEResetPasswordRequest{AccountKey: key, NewPassword: "password-new-1"}))
		if result.Reset != (result.Problem == nil) {
			t.Fatalf("reset = %+v", result)
		}
		return result.Problem
	}
	for i := range 5 {
		if problem := reset(e2ee.NewAccountKey().Text()); reasonOf(problem) != "wrong_key" {
			t.Fatalf("wrong key %d = %+v", i+1, problem)
		}
	}
	if problem := reset(w.key.Text()); reasonOf(problem) != syncservice.E2EEReasonTooManyRequests || problem.RetryAfter != 30 || !strings.Contains(problem.Message, "in 30 s.") {
		t.Fatalf("after five wrong keys = %+v", problem)
	}
	*now = now.Add(30 * time.Second)
	if problem := reset(w.key.Text()); problem != nil {
		t.Fatalf("after the wait = %+v", problem)
	}
}
