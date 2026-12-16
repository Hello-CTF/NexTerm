package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// fakeMCP stands in for the MCP endpoint: "Bearer nxm_good" opens a token, any other secret is reported as a wrong
// one like the real handler does, and the account hooks it receives are recorded.
type fakeMCP struct {
	mu      sync.Mutex
	revoked []string
	closed  []string
	lookups atomic.Int64
}

func (f *fakeMCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.lookups.Add(1)
	if r.Header.Get("Authorization") == "Bearer nxm_good" {
		w.WriteHeader(http.StatusOK)
		return
	}
	mcpserver.NoteRejectedToken(r.Context())
	http.Error(w, "invalid token", http.StatusUnauthorized)
}

func (f *fakeMCP) Bind(mcpserver.AccountBinding) {}

func (f *fakeMCP) CloseOwner(ownerID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, ownerID)
}

func (f *fakeMCP) CloseAll() {}

func (f *fakeMCP) AdminTokens(context.Context) ([]mcpserver.OwnedToken, error) { return nil, nil }

func (f *fakeMCP) AdminRevoke(context.Context, string) (mcpserver.OwnedToken, error) {
	return mcpserver.OwnedToken{}, mcpserver.ErrTokenNotFound
}

func (f *fakeMCP) RevokeOwner(_ context.Context, ownerID string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, ownerID)
	return 1, nil
}

func (f *fakeMCP) snapshot() (revoked, closed []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.revoked), slices.Clone(f.closed)
}

func newMCPFixture(t *testing.T) (*accountFixture, *fakeMCP) {
	t.Helper()
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	config := testConfig(t, false)
	config.Options.Auth = AuthOn
	accounts := account.New(database.GORM())
	config.Accounts = accounts
	config.Settings = database
	service := &fakeMCP{}
	config.MCP = service
	server, httpServer := newTestHTTP(t, config)
	if err := accounts.SetMCPEnabled(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	return &accountFixture{server: server, http: httpServer, accounts: accounts, db: database.DB(), client: &http.Client{}}, service
}

func mcpProbe(t *testing.T, fixture *accountFixture, authorization string) int {
	t.Helper()
	headers := map[string]string{}
	if authorization != "" {
		headers["Authorization"] = authorization
	}
	return fixture.call(t, http.MethodPost, mcpserver.Path, nil, nil, "", headers).status
}

func TestMCPThrottlesWrongSecretsButNeverValidOnes(t *testing.T) {
	fixture, _ := newMCPFixture(t)
	// A request without a secret is refused and is no guess.
	for range 100 {
		if status := mcpProbe(t, fixture, ""); status != http.StatusUnauthorized {
			t.Fatalf("no bearer = %d", status)
		}
	}
	if status := mcpProbe(t, fixture, "Bearer nxm_wrong"); status != http.StatusUnauthorized {
		t.Fatalf("a first wrong secret after requests without one = %d", status)
	}
	throttled := false
	for range 100 {
		status := mcpProbe(t, fixture, "Bearer nxm_wrong")
		if status == http.StatusTooManyRequests {
			throttled = true
			break
		}
		if status != http.StatusUnauthorized {
			t.Fatalf("a wrong secret = %d", status)
		}
	}
	if !throttled {
		t.Fatal("wrong secrets from one address were never answered 429")
	}
	// The address shares its throttle with everyone behind the same proxy or NAT: a valid secret still opens.
	if status := mcpProbe(t, fixture, "Bearer nxm_good"); status != http.StatusOK {
		t.Fatalf("a valid secret from the throttled address = %d", status)
	}
	if status := mcpProbe(t, fixture, "Bearer nxm_wrong"); status != http.StatusTooManyRequests {
		t.Fatalf("a wrong secret after a valid one = %d", status)
	}
}

func TestMCPThrottledKnownBadSecretsSkipTheLookup(t *testing.T) {
	fixture, service := newMCPFixture(t)
	for range 100 {
		if mcpProbe(t, fixture, "Bearer nxm_wrong") == http.StatusTooManyRequests {
			break
		}
	}
	if status := mcpProbe(t, fixture, "Bearer nxm_wrong"); status != http.StatusTooManyRequests {
		t.Fatalf("the address was never throttled: %d", status)
	}
	before := service.lookups.Load()
	for range 20 {
		if status := mcpProbe(t, fixture, "Bearer nxm_wrong"); status != http.StatusTooManyRequests {
			t.Fatalf("a known wrong secret while throttled = %d", status)
		}
	}
	if got := service.lookups.Load(); got != before {
		t.Fatalf("throttled known-bad secrets caused %d lookups", got-before)
	}
	// A secret never seen failing is still verified, so a valid one is not held back.
	if status := mcpProbe(t, fixture, "Bearer nxm_good"); status != http.StatusOK {
		t.Fatalf("a valid secret from the throttled address = %d", status)
	}
	if service.lookups.Load() != before+1 {
		t.Fatal("the valid secret was not verified")
	}
}

func TestMCPTokensAreRevokedWhenCredentialsChange(t *testing.T) {
	fixture, service := newMCPFixture(t)
	admin, _ := fixture.initSuperadmin(t, "root", "root-password1")
	ctx := context.Background()
	disabled, err := fixture.accounts.CreateUser(ctx, "disabled-user", "", "user-password1")
	if err != nil {
		t.Fatal(err)
	}
	reset, err := fixture.accounts.CreateUser(ctx, "reset-user", "", "user-password1")
	if err != nil {
		t.Fatal(err)
	}
	changer, err := fixture.accounts.CreateUser(ctx, "changer", "", "user-password1")
	if err != nil {
		t.Fatal(err)
	}
	signedOut, err := fixture.accounts.CreateUser(ctx, "signed-out", "", "user-password1")
	if err != nil {
		t.Fatal(err)
	}
	if call := fixture.call(t, http.MethodPost, "/admin/users/"+disabled.ID+"/disable", nil, admin, admin.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("disable = %d %v", call.status, call.body)
	}
	if call := fixture.call(t, http.MethodPost, "/admin/users/"+reset.ID+"/reset", nil, admin, admin.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("reset = %d %v", call.status, call.body)
	}
	session := fixture.login(t, "changer", "user-password1")
	body, _, _ := envelopeBody(t, "user-password2")
	if call := fixture.call(t, http.MethodPost, "/auth/password", mergeBody(body, map[string]any{
		"old_password": "user-password1", "new_password": "user-password2",
	}), session, session.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("password change = %d %v", call.status, call.body)
	}
	other := fixture.login(t, "signed-out", "user-password1")
	if call := fixture.call(t, http.MethodPost, "/auth/logout-all", nil, other, other.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("logout-all = %d %v", call.status, call.body)
	}
	revoked, _ := service.snapshot()
	for _, user := range []*account.User{disabled, reset, changer} {
		if !slices.Contains(revoked, user.ID) {
			t.Fatalf("%s's tokens were not revoked: %v", user.Username, revoked)
		}
	}
	if slices.Contains(revoked, signedOut.ID) {
		t.Fatal("signing out everywhere revoked the account's tokens")
	}
}

func TestMCPRequiringTwoFactorClosesAccountsWithoutIt(t *testing.T) {
	fixture, service := newMCPFixture(t)
	admin, _ := fixture.initSuperadmin(t, "root", "root-password1")
	user, err := fixture.accounts.CreateUser(context.Background(), "no-totp", "", "user-password1")
	if err != nil {
		t.Fatal(err)
	}
	if call := fixture.call(t, http.MethodPut, "/admin/settings", map[string]any{"registration_open": false, "mfa_required": false}, admin, admin.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("settings = %d %v", call.status, call.body)
	}
	if _, closed := service.snapshot(); len(closed) != 0 {
		t.Fatalf("closed without requiring two-factor: %v", closed)
	}
	if call := fixture.call(t, http.MethodPut, "/admin/settings", map[string]any{"registration_open": false, "mfa_required": true}, admin, admin.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("require two-factor = %d %v", call.status, call.body)
	}
	if _, closed := service.snapshot(); !slices.Contains(closed, user.ID) {
		t.Fatalf("the account without two-factor kept its MCP sessions: %v", closed)
	}
}

func TestMCPGoneAccountsAreRefusedAsGone(t *testing.T) {
	fixture, _ := newMCPFixture(t)
	ctx := context.Background()
	user, err := fixture.accounts.CreateUser(ctx, "leaving", "", "user-password1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.server.mcpAccountCheck(ctx, "no-such-account"); !strings.Contains(errString(err), "no longer exists") || !isGone(err) {
		t.Fatalf("a missing account = %v", err)
	}
	if _, err := fixture.accounts.BeginDeleteUser(ctx, user.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.server.mcpAccountCheck(ctx, user.ID); !isGone(err) {
		t.Fatalf("an account being deleted = %v", err)
	}
	if err := fixture.accounts.SetMFARequired(ctx, true); err != nil {
		t.Fatal(err)
	}
	other, err := fixture.accounts.CreateUser(ctx, "staying", "", "user-password1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.server.mcpAccountCheck(ctx, other.ID); err == nil || isGone(err) {
		t.Fatalf("an account without two-factor = %v", err)
	}
}

func isGone(err error) bool {
	return err != nil && errors.Is(err, mcpserver.ErrAccountGone) && errors.Is(err, mcpserver.ErrInvalidToken)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
