package sync

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func linkPatch(url, username, password string) LinkPatch {
	return LinkPatch{URL: testPtr(url), Username: testPtr(username), Password: testPtr(password)}
}

func TestLinkSetConnectedCachesSession(t *testing.T) {
	fixture := newRemoteAPIFixture(t)
	fixture.createUser(t, "alice", "alice-pw-123")
	instance := newTestInstance(t, true)

	result, err := instance.service.LinkSet(context.Background(), linkPatch(fixture.URL, "alice", "alice-pw-123"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Connect != LinkConnectConnected {
		t.Fatalf("connect = %q, want connected", result.Connect)
	}
	if result.VerifiedAt == 0 || result.LastError != "" {
		t.Fatalf("probe not recorded: %+v", result.Link)
	}

	// The session was already established during LinkSet: remote calls do not re-login.
	if _, err := instance.service.Remote().ListDevices(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := fixture.logins.Load(); got != 1 {
		t.Fatalf("logins = %d, want 1 (LinkSet probe session reused)", got)
	}
}

func TestLinkSetBadPasswordRecordsError(t *testing.T) {
	fixture := newRemoteAPIFixture(t)
	fixture.createUser(t, "alice", "alice-pw-123")
	instance := newTestInstance(t, true)

	// Save first, verify second: a failed probe does not roll back the save and does not error; the state is empty and LastError is persisted.
	result, err := instance.service.LinkSet(context.Background(), linkPatch(fixture.URL, "alice", "wrong-pw"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Connect != "" || result.LastError == "" {
		t.Fatalf("result = %+v, want empty connect with recorded error", result)
	}

	link, err := instance.service.LinkGet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !link.IsConfigured() || link.LastError == "" {
		t.Fatalf("link = %+v, want configured with recorded error", link)
	}
}

func TestLinkMFAFlow(t *testing.T) {
	fixture := newRemoteAPIFixture(t)
	fixture.createUser(t, "alice", "alice-pw-123")
	secret := fixture.bindTOTP(t, "alice", "alice-pw-123")
	instance := newTestInstance(t, true)
	ctx := context.Background()

	result, err := instance.service.LinkSet(ctx, linkPatch(fixture.URL, "alice", "alice-pw-123"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Connect != LinkConnectMFARequired || result.MFATicket == "" || result.MFAExpiresAt == 0 {
		t.Fatalf("connect = %+v, want mfa_required with ticket", result)
	}

	// A wrong code is rejected without consuming the ticket: retrying the same ticket with the correct TOTP code must succeed (same semantics as the server).
	if _, err := instance.service.LinkMFA(ctx, "000000"); err == nil {
		t.Fatal("wrong TOTP code must fail")
	} else {
		requireCode(t, err, ipc.CodeForbidden)
	}
	result, err = instance.service.LinkMFA(ctx, testTOTPCode(t, secret, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if result.Connect != LinkConnectConnected {
		t.Fatalf("connect = %q, want connected", result.Connect)
	}

	// The session (cookie+CSRF) is held in memory: remote reads and CSRF writes work directly, with no re-login.
	if _, err := instance.service.Remote().ListDevices(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := instance.service.Remote().PutBaseURLs(ctx, []RemoteBaseURLEntry{{URL: "https://a.example.com"}}); err != nil {
		t.Fatal(err)
	}
	if got := fixture.logins.Load(); got != 1 {
		t.Fatalf("logins = %d, want 1 (MFA completion reuses the ticket session without re-login)", got)
	}
}

func TestLinkResetRequiredFlow(t *testing.T) {
	fixture := newRemoteAPIFixture(t)
	userID := fixture.createUser(t, "alice", "temp-pw-123")
	if err := fixture.accounts.AdminResetUser(context.Background(), userID); err != nil {
		t.Fatal(err)
	}
	instance := newTestInstance(t, true)
	ctx := context.Background()

	result, err := instance.service.LinkSet(ctx, linkPatch(fixture.URL, "alice", "temp-pw-123"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Connect != LinkConnectResetRequired {
		t.Fatalf("connect = %q, want reset_required", result.Connect)
	}

	// Forced-password-change onboarding: a brand-new DEK envelope is issued with the new password, and the recovery key is delivered only once in the response.
	result, err = instance.service.LinkResetPassword(ctx, "brand-new-pw-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Connect != LinkConnectConnected || result.RecoveryKey == "" {
		t.Fatalf("connect = %+v, want connected with one-shot recovery key", result)
	}

	// The restricted session is kept by the server as a formal session: reads and CSRF writes work directly, with exactly one login in the whole flow.
	if _, err := instance.service.Remote().ListDevices(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := instance.service.Remote().PutBaseURLs(ctx, []RemoteBaseURLEntry{{URL: "https://a.example.com"}}); err != nil {
		t.Fatal(err)
	}
	if got := fixture.logins.Load(); got != 1 {
		t.Fatalf("logins = %d, want 1 (reset completion reuses the restricted session without re-login)", got)
	}

	// The intermediate state is consumed: submitting a new password again must be rejected.
	if _, err := instance.service.LinkResetPassword(ctx, "another-pw-1"); err == nil {
		t.Fatal("consumed reset state must reject a second password")
	} else {
		requireCode(t, err, ipc.CodeBadParam)
	}

	// The saved password was updated to the new one: re-saving without a password (merging the existing password) must be connected directly.
	link, err := instance.service.LinkGet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if link.VerifiedAt == 0 {
		t.Fatalf("probe not recorded after reset: %+v", link)
	}
	result, err = instance.service.LinkSet(ctx, LinkPatch{URL: testPtr(fixture.URL), Username: testPtr("alice")})
	if err != nil {
		t.Fatal(err)
	}
	if result.Connect != LinkConnectConnected {
		t.Fatalf("re-connect = %q, want connected with updated password", result.Connect)
	}
}

func TestRemoteProxyRequiresDesktop(t *testing.T) {
	fixture := newRemoteAPIFixture(t)
	fixture.createUser(t, "alice", "alice-pw-123")
	instance := newTestInstance(t, true, WithMetadata("test", false))

	if _, err := instance.service.LinkSet(context.Background(), linkPatch(fixture.URL, "alice", "alice-pw-123")); err != nil {
		t.Fatal(err)
	}
	_, err := instance.service.Remote().ListDevices(context.Background())
	requireCode(t, err, ipc.CodeUnsupported)
}

func TestRemoteCallLongWaitDoesNotBlockOtherRemoteCalls(t *testing.T) {
	fixture := newRemoteAPIFixture(t)
	fixture.createUser(t, "alice", "alice-pw-123")
	const callers = 6
	slowStarted := make(chan struct{}, callers)
	releaseSlow := make(chan struct{})
	var releaseSlowOnce sync.Once
	releaseSlowCalls := func() { releaseSlowOnce.Do(func() { close(releaseSlow) }) }
	defer releaseSlowCalls()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/login", fixture.serveLogin)
	mux.Handle("GET /auth/me", fixture.session(http.HandlerFunc(fixture.serveMe)))
	mux.Handle("GET /auth/dek", fixture.session(http.HandlerFunc(fixture.serveDEK)))
	mux.Handle("GET /slow", fixture.session(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowStarted <- struct{}{}
		select {
		case <-releaseSlow:
		case <-r.Context().Done():
			return
		}
		writeSyncJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	mux.Handle("GET /fast", fixture.session(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeSyncJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	device := newTestDevice(t)
	ctx := context.Background()
	config := RemoteConfig{URL: server.URL, Username: "alice", Password: "alice-pw-123"}

	var wg sync.WaitGroup
	slowErrs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out map[string]bool
			slowErrs <- device.engine.remoteCall(ctx, config, func(ctx context.Context, client *remoteClient) error {
				return client.get(ctx, "/slow", &out)
			})
		}()
	}
	for i := 0; i < callers; i++ {
		select {
		case <-slowStarted:
		case <-time.After(3 * time.Second):
			t.Fatalf("only %d/%d concurrent remoteCalls entered the slow handler", i, callers)
		}
	}

	fastErrs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func() {
			var out map[string]bool
			fastErrs <- device.engine.remoteCall(ctx, config, func(ctx context.Context, client *remoteClient) error {
				return client.get(ctx, "/fast", &out)
			})
		}()
	}
	for i := 0; i < callers; i++ {
		select {
		case err := <-fastErrs:
			if err != nil {
				t.Fatalf("fast remoteCall failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("fast remoteCall blocked behind an in-flight slow remoteCall")
		}
	}
	releaseSlowCalls()
	wg.Wait()
	close(slowErrs)
	for err := range slowErrs {
		if err != nil {
			t.Fatalf("slow remoteCall failed: %v", err)
		}
	}
	if got := fixture.logins.Load(); got != 1 {
		t.Fatalf("logins = %d, want 1 shared login across concurrent cold-start calls", got)
	}
}

func TestRemoteCallConcurrent401SharesSingleRelogin(t *testing.T) {
	fixture := newRemoteAPIFixture(t)
	fixture.createUser(t, "alice", "alice-pw-123")
	const callers = 8
	var staleCookie atomic.Value
	staleStarted := make(chan struct{}, callers)
	releaseStale := make(chan struct{})
	var releaseStaleOnce sync.Once
	releaseStaleCalls := func() { releaseStaleOnce.Do(func() { close(releaseStale) }) }
	defer releaseStaleCalls()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/login", fixture.serveLogin)
	mux.Handle("GET /auth/me", fixture.session(http.HandlerFunc(fixture.serveMe)))
	mux.Handle("GET /auth/dek", fixture.session(http.HandlerFunc(fixture.serveDEK)))
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil || cookie.Value == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if cookie.Value == staleCookie.Load() {
			staleStarted <- struct{}{}
			<-releaseStale
			writeSyncError(w, http.StatusUnauthorized, ipc.NewError(ipc.CodeForbidden, "The session is invalid or missing; sign in again"))
			return
		}
		fixture.session(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeSyncJSON(w, http.StatusOK, map[string]bool{"ok": true})
		})).ServeHTTP(w, r)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	device := newTestDevice(t)
	ctx := context.Background()
	config := RemoteConfig{URL: server.URL, Username: "alice", Password: "alice-pw-123"}
	session := device.engine.cachedSession(config)
	if session != nil {
		t.Fatal("unexpected session before connect")
	}
	if _, err := device.engine.Connect(ctx, config); err != nil {
		t.Fatal(err)
	}
	fixture.requireDevice.Store(true)
	session = device.engine.cachedSession(config)
	if session == nil {
		t.Fatal("session missing after connect")
	}
	staleCookie.Store(session.client.cookieValue())

	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out map[string]bool
			errs <- device.engine.remoteCall(ctx, config, func(ctx context.Context, client *remoteClient) error {
				_ = client.relaySession()
				_ = hostShareSessionGeneration(client)
				_, _ = client.sessionTokens()
				return client.get(ctx, "/probe", &out)
			})
		}()
	}
	for i := 0; i < callers; i++ {
		select {
		case <-staleStarted:
		case <-time.After(3 * time.Second):
			t.Fatalf("only %d/%d concurrent remoteCalls used the stale session", i, callers)
		}
	}
	releaseStaleCalls()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("remoteCall after shared re-login failed: %v", err)
		}
	}
	if got := fixture.logins.Load(); got != 2 {
		t.Fatalf("logins = %d, want 2 (initial + one shared re-login for %d concurrent 401s)", got, callers)
	}
	if refreshed := device.engine.cachedSession(config); refreshed == nil || refreshed == session {
		t.Fatal("session was not replaced after 401 re-login")
	}
}

func TestRemoteCall401WaitsForSyncBeforeClearingDEK(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	deviceA := newTestDevice(t)
	deviceB := newTestDevice(t)
	ctx := context.Background()
	config := deviceA.config(server, "alice", "alice-pw-123")

	remoteSnippet := ids.New()
	putDeviceSnippet(t, deviceB, remoteSnippet, "from-b", "uptime", 100)
	syncDevice(t, deviceB, server, "alice", "alice-pw-123")
	localSnippet := ids.New()
	putDeviceSnippet(t, deviceA, localSnippet, "from-a", "hostname", 100)
	syncDevice(t, deviceA, server, "alice", "alice-pw-123")

	held := deviceA.engine.cachedSession(config)
	if held == nil {
		t.Fatal("session missing after initial sync")
	}
	wantDEK := bytes.Clone(held.credentialKey())

	idsReached := make(chan struct{})
	releaseSync := make(chan struct{})
	server.afterIDs = func() {
		close(idsReached)
		<-releaseSync
	}
	syncDone := make(chan error, 1)
	go func() {
		_, err := deviceA.engine.Sync(ctx, config)
		syncDone <- err
	}()
	select {
	case <-idsReached:
	case <-time.After(3 * time.Second):
		t.Fatal("sync round did not reach ids")
	}

	var calls atomic.Int32
	callRan := make(chan struct{}, 1)
	remoteDone := make(chan error, 1)
	go func() {
		remoteDone <- deviceA.engine.remoteCall(ctx, config, func(_ context.Context, client *remoteClient) error {
			if calls.Add(1) == 1 {
				callRan <- struct{}{}
				return errSessionExpired
			}
			return client.get(ctx, "/auth/me", &accountSessionView{})
		})
	}()
	select {
	case <-callRan:
	case <-time.After(3 * time.Second):
		t.Fatal("remoteCall did not run")
	}
	if !bytes.Equal(held.credentialKey(), wantDEK) {
		t.Fatal("remoteCall cleared the session DEK while a sync round was still using it")
	}

	close(releaseSync)
	if err := <-syncDone; err != nil {
		t.Fatalf("sync round failed: %v", err)
	}
	if err := <-remoteDone; err != nil {
		t.Fatalf("remoteCall failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("remoteCall fn calls = %d, want 2", calls.Load())
	}
	refreshed := deviceA.engine.cachedSession(config)
	if refreshed == nil || refreshed == held || !bytes.Equal(refreshed.credentialKey(), wantDEK) {
		t.Fatal("re-login did not restore a valid session with the account DEK")
	}
}
