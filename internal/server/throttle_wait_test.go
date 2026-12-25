package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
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

// The first wrong password is free, the second starts the wait. The refusal says how long it is.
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
	if call := login("wrong"); call.status != http.StatusForbidden {
		t.Fatalf("first wrong password = %d %v", call.status, call.body)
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
	for _, throttle := range []*account.LoginThrottle{server.accountThrottle.login, server.accountThrottle.loginIP, server.accountThrottle.loginUser, server.accountThrottle.recovery, server.accountThrottle.recoveryIP} {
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
	if status := login("outdated"); status != http.StatusForbidden {
		t.Fatalf("the first wrong password = %d", status)
	}
	for second := 5; second <= 600; second += 5 {
		*now = now.Add(5 * time.Second)
		for range 2 {
			if status := login("outdated"); status != http.StatusForbidden && status != http.StatusTooManyRequests {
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
	*now = now.Add(time.Hour)
	if status := login("password-a1"); status != http.StatusOK {
		t.Fatalf("the owner = %d", status)
	}
	// Other passwords count, also between repeated ones; only the first is free.
	if status := login("guess"); status != http.StatusForbidden {
		t.Fatalf("free guess = %d", status)
	}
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

// signIn returns the status and the seconds a refusal names.
func (f *accountFixture) signIn(t *testing.T, user, password string) (int, any) {
	t.Helper()
	call := f.call(t, http.MethodPost, "/auth/login", map[string]any{"username": user, "password": password}, nil, "", nil)
	failure, _ := call.body["error"].(map[string]any)
	detail, _ := failure["detail"].(map[string]any)
	return call.status, detail["retry_after"]
}

// Somebody at the address of the owner cannot find out which password the owner's app tried.
func TestRefusalsDoNotTellAKnownPassword(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.createUser(t, "root", "password-a1")
	now := clocks(fixture.server)
	check := func(password string, status int, wait any) {
		t.Helper()
		if got, seconds := fixture.signIn(t, "root", password); got != status || seconds != wait {
			t.Fatalf("%s = %d, wait %v, want %d, %v", password, got, seconds, status, wait)
		}
	}
	check("outdated", http.StatusForbidden, nil)
	check("outdated", http.StatusForbidden, nil)
	check("typing error", http.StatusForbidden, nil)
	*now = now.Add(5 * time.Second)
	for i := range 40 {
		check("guess-"+strconv.Itoa(i), http.StatusTooManyRequests, 25.0)
	}
	check("outdated", http.StatusTooManyRequests, 25.0)
	check("probe", http.StatusTooManyRequests, 25.0) // the outdated one in the list changes nothing
	check("password-a1", http.StatusTooManyRequests, 25.0)
	*now = now.Add(25 * time.Second)
	check("outdated", http.StatusForbidden, nil)
	check("password-a1", http.StatusOK, nil)

	// The user name waits longer, because of guesses from other addresses.
	check("outdated", http.StatusForbidden, nil)
	for range 14 {
		fixture.server.accountThrottle.loginUser.RecordFailure(loginUserThrottleKey("root"))
	}
	*now = now.Add(5 * time.Second)
	for _, password := range []string{"outdated", "guess", "outdated", "guess"} {
		check(password, http.StatusTooManyRequests, 295.0)
	}
}

// An app that signed in with an outdated password does not make its owner wait, not even for a second. Guessing one
// password after another gets one more than without the free failure (31 in the first day), and second factors, setup codes and registrations get none.
func TestFirstWrongPasswordIsFree(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.createUser(t, "root", "password-a1")
	now := clocks(fixture.server)
	if status, _ := fixture.signIn(t, "root", "outdated"); status != http.StatusForbidden {
		t.Fatalf("outdated = %d", status)
	}
	if status, _ := fixture.signIn(t, "root", "password-a1"); status != http.StatusOK {
		t.Fatalf("the owner = %d", status)
	}
	checked := 0
	for minute := range 24 * 60 { // of an attacker who never waits longer than a minute
		*now = now.Add(time.Minute)
		if status, _ := fixture.signIn(t, "root", "guess-"+strconv.Itoa(minute)); status == http.StatusForbidden {
			checked++
		}
	}
	if checked > 31 {
		t.Fatalf("%d guesses of one address were checked in a day", checked)
	}
	throttles := &fixture.server.accountThrottle
	for name, throttle := range map[string]*account.LoginThrottle{"second factor": throttles.mfa, "setup code": throttles.init, "registration": throttles.register} {
		throttle.RecordFailure("key")
		if throttle.Allow("key") {
			t.Errorf("%s: the first failure is free", name)
		}
	}
}

// Every hash of a password counts for the address, also of a password that is known as wrong.
func TestRepeatedWrongPasswordsUseUpTheAddress(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	now := clocks(fixture.server)
	for i := range 40 {
		if i%25 == 0 {
			*now = now.Add(11 * time.Minute)
		}
		if status, _ := fixture.signIn(t, "nobody"+strconv.Itoa(i), "x"); status != http.StatusForbidden {
			t.Fatalf("first %d = %d", i, status)
		}
	}
	*now = now.Add(11 * time.Minute)
	checked := 0
	for range 2 {
		for i := range 40 {
			if status, _ := fixture.signIn(t, "nobody"+strconv.Itoa(i), "x"); status == http.StatusForbidden {
				checked++
			}
		}
		*now = now.Add(20 * time.Second)
	}
	if checked != account.LoginIPThrottlePolicy.WindowLimit {
		t.Fatalf("%d passwords of one address were checked in a minute", checked)
	}
}

// A failure of the database says nothing about the password.
func TestSignInWhileTheDatabaseFails(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.createUser(t, "root", "password-a1")
	clocks(fixture.server)
	rename := func(from, to string) {
		t.Helper()
		if _, err := fixture.db.Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
			t.Fatal(err)
		}
	}
	rename("app_user", "app_user_away")
	for range 3 {
		if status, _ := fixture.signIn(t, "root", "password-a1"); status != http.StatusInternalServerError {
			t.Fatalf("during the failure = %d", status)
		}
	}
	rename("app_user_away", "app_user")
	if status, _ := fixture.signIn(t, "root", "password-a1"); status != http.StatusOK {
		t.Fatalf("after the failure = %d", status)
	}
	if status, _ := fixture.signIn(t, "nobody", "password-a1"); status != http.StatusForbidden {
		t.Fatalf("unknown user = %d", status)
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

// The password was changed on another device. The app tries the saved one twice, not in every round, also after a restart.
func TestOutdatedPasswordIsTriedTwice(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app, other := w.app(t, "alice"), w.app(t, "alice")
	app.sync(t)
	now, clock := clocks(w.server), time.Now()
	restart := func() {
		app = w.restart(app)
		app.SetSignInClockForTest(func() time.Time { return clock })
	}
	app.SetSignInClockForTest(func() time.Time { return clock })
	const changed = "password-changed-1"
	need(other.Remote().ChangeMyPassword(ctx, e2eePassword, changed))
	need(app.db.SnippetCreate(ctx, "unsent", "true", nil, 0))

	// After a 429 nothing is sent before the time the server names, or a minute.
	var limited atomic.Int64 // counted by the handlers of the server
	limit := `{"error":{"code":"forbidden","message":"Too many sign-in attempts. Try again in 1 s.","detail":{"reason":"throttled","retry_after":1}}}`
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/auth/login" {
			limited.Add(1)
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
		if status := need(app.Status(ctx)); limited.Load() != int64(want) || status.SignInAgain {
			t.Fatalf("%d attempts, want %d, status %+v", limited.Load(), want, status)
		}
	}
	try(1)
	clock = clock.Add(time.Second)
	limit = `{"error":{"code":"forbidden","message":"Too many sign-in attempts. Try again later."}}`
	try(2)
	restart() // forgets the minute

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
		var tried atomic.Int64
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			if r.URL.Path == "/auth/login" {
				tried.Add(1)
				return answer(r)
			}
			return next()
		})
		for range 2 {
			if _, err := app.Sync(ctx); err == nil {
				t.Fatalf("%s: synced", name)
			}
		}
		if status := need(app.Status(ctx)); tried.Load() != 2 || status.SignInAgain {
			t.Fatalf("%s: %d attempts, status %+v", name, tried.Load(), status)
		}
	}
	w.honest()

	seen := w.watch(t)
	attempts := func(want int) {
		t.Helper()
		if tried := seen.count("POST /auth/login"); tried != want {
			t.Fatalf("%d automatic sign-ins with the outdated password, want %d", tried, want)
		}
	}
	// Servers up to 2.0.1 also say so when their database fails, so the first answer is not final.
	doubted := func() {
		t.Helper()
		for range 3 {
			if _, err := app.Sync(ctx); err == nil || !strings.Contains(err.Error(), "Incorrect username or password") {
				t.Fatalf("round = %v", err)
			}
			if _, err := app.Remote().ListDevices(ctx); err == nil {
				t.Fatal("listed devices")
			}
		}
		if status := need(app.Status(ctx)); status.SignInAgain || status.LoggedIn {
			t.Fatalf("status = %+v", status)
		}
	}
	doubted()
	restart()
	clock = clock.Add(10*time.Minute - time.Second)
	doubted()
	attempts(1)
	clock = clock.Add(time.Second)
	*now = now.Add(10 * time.Minute)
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
	restart()
	automatic(app)
	clock = clock.Add(time.Hour)
	automatic(app)
	attempts(2)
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

// A server of an earlier version gives the answer of a wrong password when its database fails.
func TestSavedPasswordRefusedByMistake(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app := w.app(t, "alice")
	clock, wrong := time.Now(), `{"error":{"code":"forbidden","message":"Incorrect username or password"}}`
	app.SetSignInClockForTest(func() time.Time { return clock })
	app.sync(t)
	w.prepareEnable(t, app)

	// The session is one of a browser for the server, so the app has to renew it. It goes on syncing in the meantime.
	w.fromOldServer(t)
	var tried atomic.Int64
	refuse := func() {
		w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
			if r.URL.Path == "/auth/login" {
				tried.Add(1)
				return refusal(http.StatusForbidden, wrong)
			}
			return next()
		})
	}
	refuse()
	start := func() (syncservice.E2EESwitchResult, error) {
		return app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: e2eePassword})
	}
	for range 3 {
		if result, err := start(); result.Done || reasonOf(result.Problem) == syncservice.E2EEReasonSignInAgain || err == nil && result.Problem == nil {
			t.Fatalf("start = %+v, %v", result, err)
		}
		app.sync(t)
	}
	if status := need(app.Status(ctx)); tried.Load() != 1 || status.SignInAgain || !status.LoggedIn {
		t.Fatalf("%d attempts, status %+v", tried.Load(), status)
	}
	w.honest()
	clock = clock.Add(10 * time.Minute)
	app = w.restart(app)
	app.SetSignInClockForTest(func() time.Time { return clock })
	if result, err := start(); err != nil || !result.Done {
		t.Fatalf("after the failure = %+v, %v", result, err)
	}
}

func refusal(status int, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	recorder.Header().Set("Content-Type", "application/json")
	recorder.WriteHeader(status)
	_, _ = recorder.WriteString(body)
	return recorder
}

// After a reset the server has the new password, so it is saved also when the sign-in that follows gets no answer.
func TestPasswordOfAResetIsSavedWithoutASignIn(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	first := w.firstApp(t)
	w.tamper(t, func(r *http.Request, _ []byte, next func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		if r.URL.Path == "/auth/login" {
			return nil
		}
		return next()
	})
	result := need(first.E2EEResetPassword(ctx, syncservice.E2EEResetPasswordRequest{AccountKey: w.key.Text(), NewPassword: "password-new-1"}))
	if !result.Reset || reasonOf(result.Problem) != syncservice.E2EEReasonSignInFailed {
		t.Fatalf("reset = %+v, %+v", result, result.Problem)
	}
	w.honest()
	first = w.restart(first)
	first.sync(t)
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

// MySQL and MariaDB find an account under its name with spaces at the end, which must not give fresh attempts.
func TestSpellingsOfANameShareTheirAttempts(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.createUser(t, "root", "password-a1")
	clocks(fixture.server)
	for _, guess := range []string{"guess-1", "guess-2"} {
		if status, _ := fixture.signIn(t, "root", guess); status != http.StatusForbidden {
			t.Fatalf("%s = %d", guess, status)
		}
	}
	if status, _ := fixture.signIn(t, "ROOT  ", "guess-3"); status != http.StatusTooManyRequests {
		t.Fatalf("another spelling = %d", status)
	}
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	if loginUserThrottleKey("root") != loginUserThrottleKey("Root ") || recoveryThrottleKey(request, "root") != recoveryThrottleKey(request, "Root ") {
		t.Fatal("another spelling has attempts of its own over all addresses or for recovery keys")
	}
}

// Older versions let two accounts whose names differ only in case into a SQLite database.
func TestAccountsThatDifferInCaseDoNotLiftEachOthersLimits(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.createUser(t, "Ünal", "password-a1")
	fixture.createUser(t, "other", "password-b1")
	if _, err := fixture.db.Exec("UPDATE app_user SET username = 'ünal' WHERE username = 'other'"); err != nil {
		t.Fatal(err)
	}
	now := clocks(fixture.server)
	checked := 0
	for minute := range 120 { // of the owner of ünal, who signs in to clear the failures of the guesses at Ünal
		*now = now.Add(time.Minute)
		if status, _ := fixture.signIn(t, "Ünal", "guess-"+strconv.Itoa(minute)); status == http.StatusForbidden {
			checked++
		}
		fixture.signIn(t, "ünal", "password-b1")
	}
	if checked > 12 {
		t.Errorf("%d guesses were checked in two hours", checked)
	}
	*now = now.Add(time.Hour)
	for range 2 {
		if status, _ := fixture.signIn(t, "Ünal", "password-a1"); status != http.StatusOK {
			t.Fatalf("the owner = %d", status)
		}
	}

	login := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "ünal", "password": "password-b1"}, nil, "", nil)
	request := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
	for _, cookie := range login.cookies {
		request.AddCookie(cookie)
	}
	if !fixture.server.loginDeviceKnown(request, "ünal") || fixture.server.loginDeviceKnown(request, "Ünal") {
		t.Error("the device of one account must be known to that account only")
	}
}

// The answers must not tell whether a name is an account.
func TestSpellingsAreLimitedAlikeWithoutAnAccount(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.createUser(t, "Ünal", "password-a1")
	clocks(fixture.server)
	for _, spellings := range [][]string{{"Ünal", "ünal", "ÜNAL"}, {"Örs", "örs", "ÖRS"}} {
		for i, want := range []int{http.StatusForbidden, http.StatusForbidden, http.StatusTooManyRequests} {
			if status, _ := fixture.signIn(t, spellings[i], "guess-"+strconv.Itoa(i)); status != want {
				t.Errorf("guess %d as %s = %d, want %d", i+1, spellings[i], status, want)
			}
		}
	}
}

func TestRecoveryIsLimitedPerAddress(t *testing.T) {
	for path, secret := range map[string]string{"/auth/recovery/reset": "recovery_key", "/auth/e2ee/reset": "reset_token"} {
		t.Run(secret, func(t *testing.T) {
			fixture := newAccountFixture(t, AuthOn)
			now := clocks(fixture.server)
			body := map[string]any{}
			if secret == "recovery_key" {
				body, _, _ = envelopeBody(t, "password-a2")
			}
			reset := func(i int) accountCall {
				t.Helper()
				return fixture.call(t, http.MethodPost, path, mergeBody(body, map[string]any{"username": "é" + strconv.Itoa(i), secret: "wrong", "new_password": "password-a2"}), nil, "", nil)
			}
			for i := range 31 { // several people behind one address
				if call := reset(i); call.status != http.StatusForbidden {
					t.Fatalf("reset %d = %d %v", i+1, call.status, call.body)
				}
			}
			if call := reset(31); call.status != http.StatusTooManyRequests {
				t.Fatalf("a new name from the same address = %d", call.status)
			}
			*now = now.Add(time.Minute)
			if call := reset(32); call.status != http.StatusForbidden {
				t.Fatalf("after the wait = %d", call.status)
			}
		})
	}
}
