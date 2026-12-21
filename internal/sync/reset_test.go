package sync

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// logoutFixture serves the account fixture plus POST /auth/logout, which revokes the session like the server
// does, or answers 500 while refuse is set.
type logoutFixture struct {
	*remoteAPIFixture
	server  *httptest.Server
	refuse  atomic.Bool
	logouts atomic.Int64
}

func newLogoutFixture(t *testing.T) *logoutFixture {
	t.Helper()
	fixture := &logoutFixture{remoteAPIFixture: newRemoteAPIFixture(t)}
	fixture.createUser(t, "alice", "alice-pw-123")
	mux := http.NewServeMux()
	mux.Handle("POST /auth/logout", fixture.session(fixture.csrf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.logouts.Add(1)
		if fixture.refuse.Load() {
			writeSyncError(w, http.StatusInternalServerError, ipc.NewError(ipc.CodeInternal, "logout storage failed"))
			return
		}
		if err := fixture.accounts.RevokeSession(r.Context(), fixture.identity(r).SessionID); err != nil {
			writeSyncError(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))))
	mux.Handle("/", fixture.Server.Config.Handler)
	fixture.server = httptest.NewServer(mux)
	t.Cleanup(fixture.server.Close)
	return fixture
}

func signedInInstance(t *testing.T, fixture *logoutFixture) (*testInstance, string) {
	t.Helper()
	instance := newTestInstance(t, true)
	result, err := instance.service.LinkSet(context.Background(), linkPatch(fixture.server.URL, "alice", "alice-pw-123"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Connect != LinkConnectConnected {
		t.Fatalf("connect = %q (%s)", result.Connect, result.LastError)
	}
	instance.service.engine.sessionMu.Lock()
	cookie := instance.service.engine.session.client.cookieValue()
	instance.service.engine.sessionMu.Unlock()
	return instance, cookie
}

func requireSignedOutLocally(t *testing.T, instance *testInstance) {
	t.Helper()
	ctx := context.Background()
	for _, key := range []string{settingLink, settingLinkSession, settingLinkDevice} {
		if _, found, err := instance.db.SettingGet(ctx, key); err != nil || found {
			t.Fatalf("setting %s after erase sign-out: found=%v err=%v", key, found, err)
		}
	}
	instance.service.engine.sessionMu.Lock()
	session := instance.service.engine.session
	instance.service.engine.sessionMu.Unlock()
	if session != nil {
		t.Fatal("in-memory session kept after erase sign-out")
	}
}

func TestSignOutForEraseRevokesTheServerSession(t *testing.T) {
	fixture := newLogoutFixture(t)
	instance, cookie := signedInInstance(t, fixture)
	ctx := context.Background()

	result, err := instance.service.SignOutForErase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Remote != RemoteSignOutRevoked || result.RemoteErr != nil {
		t.Fatalf("result = %+v, want revoked", result)
	}
	if _, err := fixture.accounts.ValidateSession(ctx, cookie); err == nil {
		t.Fatal("server session still valid after the erase sign-out")
	}
	requireSignedOutLocally(t, instance)
}

func TestSignOutForEraseRevokesAPersistedSessionAfterRestart(t *testing.T) {
	fixture := newLogoutFixture(t)
	instance, cookie := signedInInstance(t, fixture)
	ctx := context.Background()
	// A restarted app holds only the persisted session, not an in-memory one.
	instance.service.engine.resetSession()

	result, err := instance.service.SignOutForErase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Remote != RemoteSignOutRevoked {
		t.Fatalf("result = %+v, want revoked", result)
	}
	if _, err := fixture.accounts.ValidateSession(ctx, cookie); err == nil {
		t.Fatal("persisted server session still valid after the erase sign-out")
	}
	requireSignedOutLocally(t, instance)
}

func TestSignOutForEraseReportsARefusedLogoutAndStillSignsOutLocally(t *testing.T) {
	fixture := newLogoutFixture(t)
	instance, cookie := signedInInstance(t, fixture)
	ctx := context.Background()
	fixture.refuse.Store(true)

	result, err := instance.service.SignOutForErase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Remote != RemoteSignOutFailed || result.RemoteErr == nil {
		t.Fatalf("result = %+v, want a reported failure", result)
	}
	if fixture.logouts.Load() == 0 {
		t.Fatal("the server logout was not attempted")
	}
	if _, err := fixture.accounts.ValidateSession(ctx, cookie); err != nil {
		t.Fatalf("the refused logout should leave the server session valid: %v", err)
	}
	requireSignedOutLocally(t, instance)
}

func TestSignOutForEraseReportsAnUnreachableServer(t *testing.T) {
	fixture := newLogoutFixture(t)
	instance, _ := signedInInstance(t, fixture)
	fixture.server.Close()

	result, err := instance.service.SignOutForErase(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var appErr *ipc.Error
	if result.Remote != RemoteSignOutFailed || !errors.As(result.RemoteErr, &appErr) || appErr.Code != ipc.CodeDisconnected {
		t.Fatalf("result = %+v, want a disconnected failure", result)
	}
	requireSignedOutLocally(t, instance)
}

func TestSignOutForEraseWithoutASessionTouchesNoServer(t *testing.T) {
	instance := newTestInstance(t, true)
	result, err := instance.service.SignOutForErase(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Remote != RemoteSignOutNone || result.RemoteErr != nil {
		t.Fatalf("result = %+v, want none", result)
	}
}

func TestSignOutForEraseIsDesktopOnly(t *testing.T) {
	instance := newTestInstance(t, true, WithMetadata("test", false))
	_, err := instance.service.SignOutForErase(context.Background())
	var appErr *ipc.Error
	if !errors.As(err, &appErr) || appErr.Code != ipc.CodeUnsupported {
		t.Fatalf("err = %v, want unsupported", err)
	}
}
