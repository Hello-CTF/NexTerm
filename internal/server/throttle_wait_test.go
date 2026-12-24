package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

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
	login := func(password string) accountCall {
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
