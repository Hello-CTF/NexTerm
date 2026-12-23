package server

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

const switchPath = "/sync/e2ee/switch/"

// prepareEnable creates and confirms an account key for the app.
func (w *approvalWorld) prepareEnable(t *testing.T, app *nativeApp) {
	t.Helper()
	ctx := context.Background()
	prepared := need(app.E2EEEnablePrepare(ctx, "laptop"))
	if prepared.Problem != nil {
		t.Fatalf("prepare = %+v", prepared.Problem)
	}
	groups, typed := strings.Split(prepared.AccountKey, "-"), []string{}
	for _, group := range prepared.AskGroups {
		typed = append(typed, groups[group-1])
	}
	if problem := need(app.E2EEEnableConfirmKey(ctx, prepared.ID, typed)); problem != nil {
		t.Fatalf("confirm = %+v", problem)
	}
}

func TestEnableThroughTheServer(t *testing.T) {
	ctx := context.Background()
	w := newApprovalWorld(t)
	app, other := w.app(t, "alice"), w.app(t, "alice")
	bob := w.app(t, "bob")
	app.sync(t)
	browser := w.loginAs(t, "alice", "browser")
	w.prepareEnable(t, app)

	// A browser may look and cancel, and nothing else.
	if call := w.call(t, http.MethodPost, switchPath+"status", map[string]any{"protocol": 1}, browser, browser.csrf, nil); call.status != http.StatusOK || call.body["mode"] != "ordinary" {
		t.Fatalf("status = %d %v", call.status, call.body)
	}
	for _, action := range []string{"begin", "stage", "commit"} {
		if call := w.call(t, http.MethodPost, switchPath+action, map[string]any{"protocol": 1}, browser, browser.csrf, nil); call.status != http.StatusForbidden {
			t.Fatalf("%s from a browser = %d %v", action, call.status, call.body)
		}
	}
	if call := w.call(t, http.MethodPost, switchPath+"cancel", map[string]any{"protocol": 1}, browser, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("cancel without the CSRF token = %d", call.status)
	}

	start := func(password string) syncservice.E2EESwitchResult {
		t.Helper()
		return need(app.E2EEEnableStart(ctx, syncservice.E2EEEnableStartRequest{Password: password}))
	}
	if err := w.accounts.SetE2EEForbidden(ctx, true); err != nil {
		t.Fatal(err)
	}
	if reason := reasonOf(start(e2eePassword).Problem); reason != syncservice.E2EEReasonForbidden {
		t.Fatalf("forbidden by the operator: %q", reason)
	}
	if err := w.accounts.SetE2EEForbidden(ctx, false); err != nil {
		t.Fatal(err)
	}
	if reason := reasonOf(start("wrong").Problem); reason != syncservice.E2EEReasonWrongPassword {
		t.Fatalf("wrong password: %q", reason)
	}
	if reason := reasonOf(start(e2eePassword).Problem); reason != syncservice.E2EEReasonThrottled {
		t.Fatalf("right after a wrong password: %q", reason)
	}
	w.server.accountThrottle.mfa.SetNowForTest(func() time.Time { return time.Now().Add(time.Hour) })
	for len(w.ended) > 0 {
		<-w.ended
	}
	if result := start(e2eePassword); !result.Done {
		t.Fatalf("start = %+v", result.Problem)
	}
	if mode := need(w.accounts.E2EEMode(ctx, w.userID)); mode != account.E2EEActive {
		t.Fatalf("mode = %q", mode)
	}
	row := w.only(t, "e2ee_enable")
	if row.owner != w.userID || row.payload["sessions_ended"] != float64(2) {
		t.Fatalf("audit = %+v", row)
	}
	if ended := len(w.ended); ended < 2 {
		t.Fatalf("%d connections were closed, want those of 2 sessions", ended)
	}
	if !slices.Equal([]string{app.members(t)[0].Label}, []string{"laptop"}) || app.members(t)[0].Sessions != 1 {
		t.Fatalf("members = %+v", app.members(t))
	}
	if call := w.call(t, http.MethodGet, "/auth/me", nil, browser, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("the browser session still works: %d", call.status)
	}
	if _, err := other.Sync(ctx); err == nil {
		t.Fatal("the other app still syncs")
	}
	if status := need(other.Status(ctx)); status.Encryption != syncservice.E2EEStateNeedsApproval {
		t.Fatalf("other app = %q", status.Encryption)
	}
	app.sync(t)
	bob.sync(t)

	// The way back needs an app and the password too, but not the permission of the operator.
	web := w.loginAs(t, "bob", "browser")
	if call := w.call(t, http.MethodPost, switchPath+"disable", map[string]any{"protocol": 1}, web, web.csrf, nil); call.status != http.StatusForbidden {
		t.Fatalf("disable from a browser = %d", call.status)
	}
	if err := w.accounts.SetE2EEForbidden(ctx, true); err != nil {
		t.Fatal(err)
	}
	stop := func(password string) syncservice.E2EESwitchResult {
		t.Helper()
		prepared := need(app.E2EEDisablePrepare(ctx))
		if prepared.Problem != nil {
			t.Fatalf("prepare = %+v", prepared.Problem)
		}
		return need(app.E2EEDisableStart(ctx, syncservice.E2EEDisableStartRequest{ID: prepared.ID, Password: password}))
	}
	if reason := reasonOf(stop("wrong").Problem); reason != syncservice.E2EEReasonWrongPassword {
		t.Fatalf("wrong password: %q", reason)
	}
	w.server.accountThrottle.mfa.SetNowForTest(func() time.Time { return time.Now().Add(2 * time.Hour) })
	if result := stop(e2eePassword); !result.Done {
		t.Fatalf("disable = %+v", result.Problem)
	}
	if mode := need(w.accounts.E2EEMode(ctx, w.userID)); mode != account.E2EEOrdinary {
		t.Fatalf("mode = %q", mode)
	}
	if row := w.only(t, "e2ee_disable"); row.owner != w.userID {
		t.Fatalf("audit = %+v", row)
	}
	app.sync(t)
	// The browser works again.
	web = w.loginAs(t, "alice", "browser")
	if call := w.call(t, http.MethodGet, "/auth/me", nil, web, "", nil); call.status != http.StatusOK {
		t.Fatalf("browser after the way back = %d", call.status)
	}
}

func TestSwitchIsNotForThePlatformAccount(t *testing.T) {
	f := newE2EEFixture(t, AuthPlatform)
	ctx := context.Background()
	owner := need(f.accounts.EnsurePlatformOwner(ctx))
	request := need(http.NewRequest(http.MethodPost, switchPath+"status", nil))
	authority := f.server.switchAuthority(request, &account.Identity{UserID: owner.ID})
	if reason := need(authority.Refusal(ctx)); reason != syncservice.E2EEReasonPlatformAccount {
		t.Fatalf("refusal = %q", reason)
	}
}

func TestAdminDecidesAboutEncryption(t *testing.T) {
	w := newClosedFixture(t)
	admin, _ := w.initSuperadmin(t, "root", "root-password-123")
	read := func() any {
		t.Helper()
		return w.call(t, http.MethodGet, "/admin/settings", nil, admin, "", nil).body["e2ee_allowed"]
	}
	if read() != true {
		t.Fatal("encryption is not allowed by default")
	}
	if call := w.call(t, http.MethodPut, "/admin/settings", map[string]any{"registration_open": false, "e2ee_allowed": false}, admin, admin.csrf, nil); call.status != http.StatusOK || read() != false {
		t.Fatalf("settings = %d %v", call.status, call.body)
	}
	if call := w.call(t, http.MethodPut, "/admin/settings", map[string]any{"registration_open": false}, admin, admin.csrf, nil); call.status != http.StatusOK || read() != false {
		t.Fatalf("a page without the setting changed it: %d %v", call.status, call.body)
	}
}
