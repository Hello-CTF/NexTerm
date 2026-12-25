package server

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

type accountFixture struct {
	server   *Server
	http     *httptest.Server
	accounts *account.Accounts
	db       *sql.DB
	client   *http.Client
}

func newAccountFixture(t *testing.T, auth string) *accountFixture {
	t.Helper()
	return newAccountFixtureListen(t, auth, "127.0.0.1:0")
}

func newAccountFixtureListen(t *testing.T, auth, listen string) *accountFixture {
	t.Helper()
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return newAccountFixtureOn(t, database, auth, listen)
}

func newAccountFixtureOn(t *testing.T, database *store.Store, auth, listen string) *accountFixture {
	t.Helper()
	config := testConfig(t, false)
	config.Options.Auth = auth
	config.Options.Listen = listen
	accounts := account.New(database.GORM(), account.WithTOTPKeyFile(filepath.Join(t.TempDir(), "totp.key")), withTestTOTPClock())
	config.Accounts = accounts
	server, httpServer := newTestHTTP(t, config)
	return &accountFixture{
		server: server, http: httpServer, accounts: accounts, db: database.DB(),
		client: &http.Client{},
	}
}

type accountTestSession struct {
	cookie *http.Cookie
	csrf   string
	user   map[string]any
}

type accountCall struct {
	status  int
	body    map[string]any
	cookies []*http.Cookie
}

func (f *accountFixture) call(t *testing.T, method, path string, body any, session *accountTestSession, csrf string, headers map[string]string) accountCall {
	t.Helper()
	reader := strings.NewReader("")
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(encoded))
	}
	request, err := http.NewRequest(method, f.http.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if session != nil && session.cookie != nil {
		request.AddCookie(session.cookie)
	}
	if csrf != "" {
		request.Header.Set(csrfHeaderName, csrf)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := f.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var decoded map[string]any
	if strings.Contains(response.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(response.Body).Decode(&decoded); err != nil {
			t.Fatalf("decode %s %s response: %v", method, path, err)
		}
	}
	return accountCall{status: response.StatusCode, body: decoded, cookies: response.Cookies()}
}

func captureSession(t *testing.T, call accountCall) *accountTestSession {
	t.Helper()
	session := &accountTestSession{csrf: call.body["csrf_token"].(string), user: call.body["user"].(map[string]any)}
	for _, cookie := range call.cookies {
		if cookie.Name == sessionCookieName {
			session.cookie = cookie
		}
	}
	if session.cookie == nil {
		t.Fatal("response is missing session cookie")
	}
	if want := int(account.SessionAbsoluteTTL / time.Second); session.cookie.MaxAge != want {
		t.Fatalf("session cookie MaxAge = %d, want %d (aligned with absolute TTL so the client stays logged in across restarts)", session.cookie.MaxAge, want)
	}
	return session
}

func (f *accountFixture) login(t *testing.T, username, password string) *accountTestSession {
	t.Helper()
	call := f.call(t, http.MethodPost, "/auth/login", map[string]any{"username": username, "password": password}, nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("login status=%d body=%v", call.status, call.body)
	}
	return captureSession(t, call)
}

func envelopeBody(t *testing.T, password string) (map[string]any, string, []byte) {
	t.Helper()
	dek, envelopes, recoveryKey, err := vault.GenerateUserDEKEnvelopes(password)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"dek_envelope":      envelopes.DEKEnvelope,
		"kdf_salt":          envelopes.KDFSalt,
		"kdf_params":        envelopes.KDFParams,
		"recovery_envelope": envelopes.RecoveryEnvelope,
		"recovery_hash":     envelopes.RecoveryHash,
	}, recoveryKey, dek
}

func mergeBody(base map[string]any, extra map[string]any) map[string]any {
	merged := map[string]any{}
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range extra {
		merged[key] = value
	}
	return merged
}

func (f *accountFixture) initSuperadmin(t *testing.T, username, password string) (*accountTestSession, string) {
	t.Helper()
	code, err := f.accounts.GenerateInitCode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	envelopes, recoveryKey, _ := envelopeBody(t, password)
	initBody := mergeBody(envelopes, map[string]any{"code": code, "username": username, "password": password})
	call := f.call(t, http.MethodPost, "/auth/init", initBody, nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("init status=%d body=%v", call.status, call.body)
	}
	return captureSession(t, call), recoveryKey
}

func createUserViaCore(t *testing.T, fixture *accountFixture, username, password string) {
	t.Helper()
	code, err := fixture.accounts.GenerateInitCode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.accounts.InitSuperadmin(context.Background(), code, username, password); err != nil {
		t.Fatal(err)
	}
}

func TestAccountHTTPInitLifecycle(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)

	call := fixture.call(t, http.MethodGet, "/auth/status", nil, nil, "", nil)
	if call.status != http.StatusOK || call.body["initialized"] != false || call.body["registration_open"] != false || call.body["auth"] != AuthOn {
		t.Fatalf("uninitialized status=%d body=%v", call.status, call.body)
	}

	code, err := fixture.accounts.GenerateInitCode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	envelopes, _, _ := envelopeBody(t, "init-password-1")
	wrong := mergeBody(envelopes, map[string]any{"code": "wrong-code", "username": "root", "password": "init-password-1"})
	if call = fixture.call(t, http.MethodPost, "/auth/init", wrong, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("wrong init code status=%d body=%v", call.status, call.body)
	}

	initBody := mergeBody(envelopes, map[string]any{"code": code, "username": "root", "password": "init-password-1"})
	call = fixture.call(t, http.MethodPost, "/auth/init", initBody, nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("init status=%d body=%v", call.status, call.body)
	}
	session := captureSession(t, call)
	if session.user["role"] != string(account.RoleSuperadmin) {
		t.Fatalf("init user role=%v", session.user["role"])
	}

	call = fixture.call(t, http.MethodGet, "/auth/me", nil, session, "", nil)
	if call.status != http.StatusOK || call.body["user"].(map[string]any)["username"] != "root" {
		t.Fatalf("me status=%d body=%v", call.status, call.body)
	}

	call = fixture.call(t, http.MethodGet, "/auth/status", nil, nil, "", nil)
	if call.status != http.StatusOK || call.body["initialized"] != true {
		t.Fatalf("initialized status=%d body=%v", call.status, call.body)
	}

	if call = fixture.call(t, http.MethodPost, "/auth/init", initBody, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("re-init status=%d body=%v", call.status, call.body)
	}
}

func TestAccountHTTPLoginThrottle(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.initSuperadmin(t, "root", "password-a1")

	for _, password := range []string{"wrong", "wrong-2"} { // the first failure is free
		if call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": password}, nil, "", nil); call.status != http.StatusForbidden {
			t.Fatalf("%s password status=%d", password, call.status)
		}
	}
	if call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": "password-a1"}, nil, "", nil); call.status != http.StatusTooManyRequests {
		t.Fatalf("throttled login status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "other", "password": "x"}, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("independent throttle key status=%d", call.status)
	}
}

func TestAccountHTTPLogoutAndLogoutAll(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.initSuperadmin(t, "root", "password-a2")

	session := fixture.login(t, "root", "password-a2")
	second := fixture.login(t, "root", "password-a2")
	if session.cookie.Value == second.cookie.Value {
		t.Fatal("each login must issue a new session")
	}

	if call := fixture.call(t, http.MethodPost, "/auth/logout", nil, session, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("logout without csrf status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/auth/logout", nil, session, session.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("logout status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, session, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("me after logout status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": "password-a2"}, session, "", nil); call.status != http.StatusOK {
		t.Fatalf("re-login with stale cookie status=%d", call.status)
	}

	if call := fixture.call(t, http.MethodPost, "/auth/logout-all", nil, second, "garbage", nil); call.status != http.StatusForbidden {
		t.Fatalf("logout-all with bad csrf status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/auth/logout-all", nil, second, second.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("logout-all status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, second, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("initiator session after logout-all status=%d", call.status)
	}
	third := fixture.login(t, "root", "password-a2")
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, third, "", nil); call.status != http.StatusOK {
		t.Fatalf("fresh login after logout-all status=%d", call.status)
	}
}

func TestAccountHTTPCookieSecurityAttributes(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	code, err := fixture.accounts.GenerateInitCode(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	payload, _ := json.Marshal(map[string]any{"username": "root", "password": "password-b1", "code": code})
	request, err := http.NewRequest(http.MethodPost, fixture.http.URL+"/auth/init", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := fixture.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("init without envelopes status=%d", response.StatusCode)
	}

	envelopes, _, _ := envelopeBody(t, "password-b1")
	initBody := mergeBody(envelopes, map[string]any{"code": code, "username": "root", "password": "password-b1"})
	encoded, _ := json.Marshal(initBody)
	request, err = http.NewRequest(http.MethodPost, fixture.http.URL+"/auth/init", strings.NewReader(string(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err = fixture.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("init status=%d", response.StatusCode)
	}
	var cookie *http.Cookie
	for _, candidate := range response.Cookies() {
		if candidate.Name == sessionCookieName {
			cookie = candidate
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" || cookie.Secure {
		t.Fatalf("cookie attributes do not match: %+v", cookie)
	}

	tlsConfig := testConfig(t, false)
	tlsConfig.Options.Auth = AuthOn
	tlsConfig.Accounts = fixture.accounts
	tlsServer, err := New(tlsConfig)
	if err != nil {
		t.Fatal(err)
	}
	tlsHTTP := httptest.NewTLSServer(tlsServer.Handler())
	defer tlsHTTP.Close()
	request, err = http.NewRequest(http.MethodPost, tlsHTTP.URL+"/auth/login", strings.NewReader(`{"username":"root","password":"password-b1"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	tlsResponse, err := tlsHTTP.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer tlsResponse.Body.Close()
	if tlsResponse.StatusCode != http.StatusOK {
		t.Fatalf("tls login status=%d", tlsResponse.StatusCode)
	}
	secure := false
	for _, candidate := range tlsResponse.Cookies() {
		if candidate.Name == sessionCookieName && candidate.Secure {
			secure = true
		}
	}
	if !secure {
		t.Fatal("session cookie must have Secure under TLS")
	}

	proxyConfig := testConfig(t, false)
	proxyConfig.Options.Auth = AuthOn
	proxyConfig.Options.TrustedProxyCIDRs = []string{"127.0.0.1/32"}
	proxyConfig.Accounts = fixture.accounts
	proxyServer, err := New(proxyConfig)
	if err != nil {
		t.Fatal(err)
	}
	proxyHTTP := httptest.NewServer(proxyServer.Handler())
	defer proxyHTTP.Close()
	request, err = http.NewRequest(http.MethodPost, proxyHTTP.URL+"/auth/login", strings.NewReader(`{"username":"root","password":"password-b1"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Forwarded-Proto", "https")
	proxyResponse, err := fixture.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer proxyResponse.Body.Close()
	if proxyResponse.StatusCode != http.StatusOK {
		t.Fatalf("proxy login status=%d", proxyResponse.StatusCode)
	}
	if len(proxyResponse.Cookies()) == 0 {
		t.Fatal("trusted HTTPS proxy login set no cookies")
	}
	for _, cookie := range proxyResponse.Cookies() {
		if !cookie.Secure {
			t.Fatalf("trusted HTTPS proxy login cookie %s = %+v, want Secure", cookie.Name, cookie)
		}
	}
}

func TestAccountCookieTrustsOnlyConfiguredProxyHTTPS(t *testing.T) {
	config := testConfig(t, false)
	config.Options.TrustedProxyCIDRs = []string{"127.0.0.1/32"}
	server, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct {
		name       string
		remoteAddr string
		proto      string
		secure     bool
	}{
		{name: "trusted HTTPS proxy", remoteAddr: "127.0.0.1:4321", proto: "https", secure: true},
		{name: "trusted HTTP proxy", remoteAddr: "127.0.0.1:4321", proto: "http"},
		{name: "untrusted spoofed header", remoteAddr: "192.0.2.10:4321", proto: "https"},
		{name: "ambiguous forwarded chain", remoteAddr: "127.0.0.1:4321", proto: "https,http"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
			request.RemoteAddr = testCase.remoteAddr
			request.Header.Set("X-Forwarded-Proto", testCase.proto)
			for _, clearing := range []bool{false, true} {
				response := httptest.NewRecorder()
				if clearing {
					server.clearSessionCookie(response, request)
				} else {
					server.setSessionCookie(response, request, "session-token")
				}
				cookies := response.Result().Cookies()
				if len(cookies) != 1 || cookies[0].Secure != testCase.secure || !cookies[0].HttpOnly || cookies[0].Path != "/" || cookies[0].SameSite != http.SameSiteLaxMode {
					t.Fatalf("clearing=%v cookies=%+v, want secure=%v", clearing, cookies, testCase.secure)
				}
				if clearing && cookies[0].MaxAge >= 0 {
					t.Fatalf("cleared cookie max age = %d", cookies[0].MaxAge)
				}
			}
		})
	}
	config.Options.TrustedProxyCIDRs = []string{"not-a-cidr"}
	if _, err := New(config); err == nil {
		t.Fatal("invalid trusted proxy CIDR was accepted")
	}
}

func TestAccountHTTPCSRFAndOriginRules(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	session, _ := fixture.initSuperadmin(t, "root", "password-c1")

	if call := fixture.call(t, http.MethodPost, "/auth/logout", nil, session, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("csrf missing status=%d", call.status)
	} else if message, _ := call.body["error"].(map[string]any)["message"].(string); !strings.Contains(message, "CSRF") {
		t.Fatalf("csrf missing message=%q, want CSRF keyword", message)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, session, "", nil); call.status != http.StatusOK {
		t.Fatalf("read exempt from csrf status=%d", call.status)
	}

	call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": "password-c1"}, nil, "", map[string]string{"Origin": "http://evil.example"})
	if call.status != http.StatusForbidden {
		t.Fatalf("cross-origin login status=%d", call.status)
	}
	host := strings.TrimPrefix(fixture.http.URL, "http://")
	call = fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": "password-c1"}, nil, "", map[string]string{"Origin": "http://" + host})
	if call.status != http.StatusOK {
		t.Fatalf("same-origin login status=%d", call.status)
	}
}

func TestAccountHTTPRegistrationClosedByDefault(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	adminSession, _ := fixture.initSuperadmin(t, "root", "password-d1")

	envelopes, _, _ := envelopeBody(t, "password-d2")
	registerBody := mergeBody(envelopes, map[string]any{"username": "alice", "password": "password-d2"})
	if call := fixture.call(t, http.MethodPost, "/auth/register", registerBody, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("closed registration status=%d body=%v", call.status, call.body)
	}

	if call := fixture.call(t, http.MethodPut, "/admin/settings", map[string]any{"registration_open": true}, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("open registration status=%d", call.status)
	}
	call := fixture.call(t, http.MethodPost, "/auth/register", registerBody, nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("register status=%d body=%v", call.status, call.body)
	}
	alice := captureSession(t, call)
	if alice.user["role"] != string(account.RoleUser) || alice.user["username"] != "alice" {
		t.Fatalf("registered user=%v", alice.user)
	}

	if call := fixture.call(t, http.MethodPost, "/auth/register", registerBody, nil, "", nil); call.status != http.StatusBadRequest {
		t.Fatalf("duplicate register status=%d", call.status)
	}

	if call := fixture.call(t, http.MethodPut, "/admin/settings", map[string]any{"registration_open": false}, alice, alice.csrf, nil); call.status != http.StatusForbidden {
		t.Fatalf("non-admin settings status=%d", call.status)
	}
	call = fixture.call(t, http.MethodGet, "/admin/settings", nil, adminSession, "", nil)
	if call.status != http.StatusOK || call.body["registration_open"] != true {
		t.Fatalf("settings after non-admin put status=%d body=%v", call.status, call.body)
	}
}

func TestAccountHTTPAdminUserLifecycle(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	adminSession, _ := fixture.initSuperadmin(t, "root", "password-e1")

	call := fixture.call(t, http.MethodPost, "/admin/users", map[string]any{"username": "bob", "password": "password-e2"}, adminSession, adminSession.csrf, nil)
	if call.status != http.StatusOK {
		t.Fatalf("admin create status=%d body=%v", call.status, call.body)
	}
	bob := fixture.login(t, "bob", "password-e2")

	if call := fixture.call(t, http.MethodGet, "/admin/users", nil, bob, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("user list as non-admin status=%d", call.status)
	}
	call = fixture.call(t, http.MethodGet, "/admin/users", nil, adminSession, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("admin list status=%d", call.status)
	}
	if users := call.body["users"].([]any); len(users) != 2 {
		t.Fatalf("admin list users=%v", users)
	}

	bobID := bob.user["id"].(string)
	if call := fixture.call(t, http.MethodPost, "/admin/users/"+bobID+"/disable", nil, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("disable status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, bob, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("disabled session must be revoked immediately, status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "bob", "password": "password-e2"}, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("disabled login status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/admin/users/"+adminSession.user["id"].(string)+"/disable", nil, adminSession, adminSession.csrf, nil); call.status != http.StatusBadRequest {
		t.Fatalf("self disable status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/admin/users/nonexistent/disable", nil, adminSession, adminSession.csrf, nil); call.status != http.StatusNotFound {
		t.Fatalf("disable unknown status=%d", call.status)
	}

	if call := fixture.call(t, http.MethodPost, "/admin/users", map[string]any{"username": "carol", "password": "password-e3"}, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("create carol status=%d", call.status)
	}
	carol := fixture.login(t, "carol", "password-e3")
	carolID := carol.user["id"].(string)
	if call := fixture.call(t, http.MethodPost, "/admin/users/"+carolID+"/reset", nil, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("reset status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, carol, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("reset must revoke sessions, status=%d", call.status)
	}
	call = fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "carol", "password": "password-e3"}, nil, "", nil)
	if call.status != http.StatusOK || call.body["user"].(map[string]any)["must_change_password"] != true {
		t.Fatalf("reset login status=%d body=%v", call.status, call.body)
	}
}

func TestAccountHTTPPasswordChange(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	session, _ := fixture.initSuperadmin(t, "root", "password-f1")
	other := fixture.login(t, "root", "password-f1")

	oldSalt := currentDEKSalt(t, fixture, session)
	wrongBody, _, _ := envelopeBody(t, "password-f2")
	wrongBody = mergeBody(wrongBody, map[string]any{"old_password": "wrong", "new_password": "password-f2"})
	if call := fixture.call(t, http.MethodPost, "/auth/password", wrongBody, session, session.csrf, nil); call.status != http.StatusForbidden {
		t.Fatalf("wrong old password status=%d", call.status)
	}

	changeBody, _, _ := envelopeBody(t, "password-f2")
	changeBody = mergeBody(changeBody, map[string]any{"old_password": "password-f1", "new_password": "password-f2"})
	if call := fixture.call(t, http.MethodPost, "/auth/password", changeBody, session, session.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("password change status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, other, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("other session after password change status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, session, "", nil); call.status != http.StatusOK {
		t.Fatalf("current session after password change status=%d", call.status)
	}
	fixture.login(t, "root", "password-f2")

	newSalt := currentDEKSalt(t, fixture, session)
	if oldSalt == newSalt {
		t.Fatal("password change must rewrap the data key")
	}
}

func currentDEKSalt(t *testing.T, fixture *accountFixture, session *accountTestSession) string {
	t.Helper()
	call := fixture.call(t, http.MethodGet, "/auth/dek", nil, session, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("dek get status=%d body=%v", call.status, call.body)
	}
	salt, err := base64.StdEncoding.DecodeString(call.body["kdf_salt"].(string))
	if err != nil || len(salt) == 0 {
		t.Fatalf("dek salt invalid: %v", err)
	}
	return call.body["kdf_salt"].(string)
}

func TestAccountHTTPRecoveryReset(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.initSuperadmin(t, "root", "password-g1")

	resetBody, _, _ := envelopeBody(t, "password-g2")
	resetBody = mergeBody(resetBody, map[string]any{"username": "root", "recovery_key": "WRONG-KEY", "new_password": "password-g2"})
	for range 5 { // four typing errors are free
		if call := fixture.call(t, http.MethodPost, "/auth/recovery/reset", resetBody, nil, "", nil); call.status != http.StatusForbidden {
			t.Fatalf("wrong recovery key status=%d", call.status)
		}
	}
	if call := fixture.call(t, http.MethodPost, "/auth/recovery/reset", resetBody, nil, "", nil); call.status != http.StatusTooManyRequests {
		t.Fatalf("recovery throttle status=%d", call.status)
	}

	other := newAccountFixture(t, AuthOn)
	otherSession, otherKey := other.initSuperadmin(t, "root", "password-g1")
	resetBody, _, _ = envelopeBody(t, "password-g2")
	resetBody = mergeBody(resetBody, map[string]any{"username": "root", "recovery_key": otherKey, "new_password": "password-g2"})
	if call := other.call(t, http.MethodPost, "/auth/recovery/reset", resetBody, nil, "", nil); call.status != http.StatusOK {
		t.Fatalf("recovery reset status=%d", call.status)
	}
	if call := other.call(t, http.MethodGet, "/auth/me", nil, otherSession, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("session after recovery reset status=%d", call.status)
	}
	other.login(t, "root", "password-g2")
	if call := other.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": "password-g1"}, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("old password after recovery status=%d", call.status)
	}
}

func TestAccountHTTPDeviceListRevoke(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	session, _ := fixture.initSuperadmin(t, "root", "password-h1")

	device, err := fixture.accounts.RegisterDevice(context.Background(), session.user["id"].(string), "laptop", "desktop")
	if err != nil {
		t.Fatal(err)
	}

	deviceSession := loginWithDevice(t, fixture, "root", "password-h1", device.ID)
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, deviceSession, "", nil); call.status != http.StatusOK {
		t.Fatalf("device session status=%d", call.status)
	}
	call := fixture.call(t, http.MethodGet, "/auth/devices", nil, session, "", nil)
	if call.status != http.StatusOK || len(call.body["devices"].([]any)) != 1 {
		t.Fatalf("device list status=%d body=%v", call.status, call.body)
	}

	if call := fixture.call(t, http.MethodDelete, "/auth/devices/"+device.ID, nil, session, session.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("device revoke status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, deviceSession, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("session on revoked device status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodDelete, "/auth/devices/"+device.ID, nil, session, session.csrf, nil); call.status != http.StatusForbidden {
		t.Fatalf("double revoke status=%d", call.status)
	}
}

func TestAccountHTTPSessionsListAndRevoke(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	createUserViaCore(t, fixture, "session-user", "synthetic-password-1")
	desktopCall := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{
		"username": "session-user", "password": "synthetic-password-1",
	}, nil, "", map[string]string{"X-NexTerm-Client": "desktop"})
	if desktopCall.status != http.StatusOK {
		t.Fatalf("desktop login = %d %v", desktopCall.status, desktopCall.body)
	}
	desktop := captureSession(t, desktopCall)
	browserCall := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{
		"username": "session-user", "password": "synthetic-password-1",
	}, nil, "", map[string]string{"User-Agent": "Mozilla/5.0 Chrome/120.0"})
	if browserCall.status != http.StatusOK {
		t.Fatalf("browser login = %d %v", browserCall.status, browserCall.body)
	}
	browser := captureSession(t, browserCall)
	userID := desktop.user["id"].(string)
	if _, _, err := fixture.accounts.IssueSession(context.Background(), userID, ""); err != nil {
		t.Fatal(err)
	}
	listed := fixture.call(t, http.MethodGet, "/auth/sessions", nil, desktop, "", nil)
	if listed.status != http.StatusOK {
		t.Fatalf("session list = %d %v", listed.status, listed.body)
	}
	rows, ok := listed.body["sessions"].([]any)
	if !ok || len(rows) != 3 {
		t.Fatalf("session rows = %v", listed.body["sessions"])
	}
	var desktopID, browserID string
	unknownFound := false
	for _, value := range rows {
		row := value.(map[string]any)
		if row["last_seen_at"].(float64) <= 0 || row["created_at"].(float64) <= 0 {
			t.Fatalf("missing activity timestamp: %v", row)
		}
		switch row["name"] {
		case "NexTerm desktop":
			desktopID = row["id"].(string)
			if row["current"] != true || row["origin"] == "Unknown source" {
				t.Fatalf("desktop metadata = %v", row)
			}
		case "Chrome browser":
			browserID = row["id"].(string)
			if row["current"] != false {
				t.Fatalf("browser marked current: %v", row)
			}
		case "Unrecognized session":
			unknownFound = row["origin"] == "Unknown source"
		}
	}
	if desktopID == "" || browserID == "" || !unknownFound {
		t.Fatalf("expected desktop, browser and legacy sessions: %v", rows)
	}
	if call := fixture.call(t, http.MethodDelete, "/auth/sessions/"+browserID, nil, desktop, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("session revoke without CSRF = %d", call.status)
	}
	if call := fixture.call(t, http.MethodDelete, "/auth/sessions/"+browserID, nil, desktop, desktop.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("browser session revoke = %d %v", call.status, call.body)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, browser, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("revoked browser cookie remained valid: %d", call.status)
	}
	self := fixture.call(t, http.MethodDelete, "/auth/sessions/"+desktopID, nil, desktop, desktop.csrf, nil)
	if self.status != http.StatusOK {
		t.Fatalf("self revoke = %d %v", self.status, self.body)
	}
	cleared := false
	for _, cookie := range self.cookies {
		if cookie.Name == sessionCookieName && cookie.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("self revoke did not clear cookie: %+v", self.cookies)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, desktop, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("self-revoked cookie remained valid: %d", call.status)
	}
}

func loginWithDevice(t *testing.T, fixture *accountFixture, username, password, deviceID string) *accountTestSession {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{"username": username, "password": password, "device_id": deviceID})
	request, err := http.NewRequest(http.MethodPost, fixture.http.URL+"/auth/login", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := fixture.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("device login status=%d", response.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return captureSession(t, accountCall{status: response.StatusCode, body: body, cookies: response.Cookies()})
}

func TestAccountHTTPAuthOffBounds(t *testing.T) {
	fixture := newAccountFixture(t, AuthOff)

	if call := fixture.call(t, http.MethodGet, "/auth/status", nil, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("auth=off status route status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "x", "password": "y"}, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("auth=off login status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/admin/users", nil, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("auth=off admin status=%d", call.status)
	}

	status, body := postRPC(t, fixture.client, fixture.http.URL+"/rpc", "app_info", nil)
	if status != http.StatusOK || !body.OK {
		t.Fatalf("auth=off legacy rpc status=%d body=%v", status, body)
	}

	if err := ValidateAuthOffBounds(context.Background(), fixture.accounts); err != nil {
		t.Fatalf("auth=off without users must start: %v", err)
	}
	createUserViaCore(t, fixture, "root", "password-i1")
	if err := ValidateAuthOffBounds(context.Background(), fixture.accounts); err == nil {
		t.Fatal("auth=off with any user present must refuse startup")
	}
}

// TestAccountStatusLoopbackUninitialized guards the M196 contract: a fresh loopback instance is login-free before initialization
// (status reports loopback, /rpc anonymously usable), but account routes still require a session; the mode is unchanged after initialization.
// Loopback mode listening on a non-loopback address equals on: status must no longer report loopback, and anonymous /rpc is always 401.
func TestAccountStatusLoopbackUninitialized(t *testing.T) {
	fixture := newAccountFixture(t, AuthLoopback)

	call := fixture.call(t, http.MethodGet, "/auth/status", nil, nil, "", nil)
	if call.status != http.StatusOK || call.body["initialized"] != false || call.body["auth"] != AuthLoopback {
		t.Fatalf("fresh loopback status=%d body=%v", call.status, call.body)
	}
	if status, body := postRPC(t, fixture.client, fixture.http.URL+"/rpc", "app_info", nil); status != http.StatusOK || !body.OK {
		t.Fatalf("fresh loopback anonymous rpc status=%d body=%v", status, body)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, nil, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("fresh loopback me without session status=%d", call.status)
	}

	fixture.initSuperadmin(t, "root", "password-loop-1")
	call = fixture.call(t, http.MethodGet, "/auth/status", nil, nil, "", nil)
	if call.status != http.StatusOK || call.body["initialized"] != true || call.body["auth"] != AuthLoopback {
		t.Fatalf("initialized loopback status=%d body=%v", call.status, call.body)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, nil, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("initialized loopback me without session status=%d", call.status)
	}

	exposed := newAccountFixtureListen(t, AuthLoopback, "0.0.0.0:0")
	call = exposed.call(t, http.MethodGet, "/auth/status", nil, nil, "", nil)
	if call.status != http.StatusOK || call.body["auth"] != AuthOn {
		t.Fatalf("loopback on non-loopback listen status=%d body=%v", call.status, call.body)
	}
	if status, _ := postRPC(t, exposed.client, exposed.http.URL+"/rpc", "app_info", nil); status != http.StatusUnauthorized {
		t.Fatalf("loopback on non-loopback listen anonymous rpc status=%d", status)
	}
}

func TestAccountHTTPSessionAcceptedOnLegacyRPC(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	session, _ := fixture.initSuperadmin(t, "root", "password-j1")

	postRPCWithCookie := func(csrf string) int {
		t.Helper()
		request, err := http.NewRequest(http.MethodPost, fixture.http.URL+"/rpc", strings.NewReader(`{"cmd":"app_info","args":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.AddCookie(session.cookie)
		if csrf != "" {
			request.Header.Set(csrfHeaderName, csrf)
		}
		response, err := fixture.client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}

	if status := postRPCWithCookie(""); status != http.StatusForbidden {
		t.Fatalf("cookie write without csrf status=%d", status)
	}
	if status := postRPCWithCookie("garbage"); status != http.StatusForbidden {
		t.Fatalf("cookie write with bad csrf status=%d", status)
	}
	if status := postRPCWithCookie(session.csrf); status != http.StatusOK {
		t.Fatalf("cookie write with csrf status=%d", status)
	}

	status, _ := postRPC(t, fixture.client, fixture.http.URL+"/rpc", "app_info", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("no credential status=%d", status)
	}
}

func TestAccountHTTPNoRawDEK(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	code, err := fixture.accounts.GenerateInitCode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	envelopes, _, dek := envelopeBody(t, "password-k1")
	initBody := mergeBody(envelopes, map[string]any{"code": code, "username": "root", "password": "password-k1"})
	call := fixture.call(t, http.MethodPost, "/auth/init", initBody, nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("init status=%d body=%v", call.status, call.body)
	}
	session := captureSession(t, call)

	call = fixture.call(t, http.MethodGet, "/auth/dek", nil, session, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("dek get status=%d body=%v", call.status, call.body)
	}
	raw := base64.StdEncoding.EncodeToString(dek)
	encoded, _ := json.Marshal(call.body)
	if strings.Contains(string(encoded), raw) {
		t.Fatal("response must not contain plaintext DEK")
	}
	if strings.Contains(string(encoded), "password_hash") {
		t.Fatal("response must not contain password hash")
	}
	envelope, err := base64.StdEncoding.DecodeString(call.body["dek_envelope"].(string))
	if err != nil || len(envelope) == 0 {
		t.Fatalf("dek envelope invalid: %v", err)
	}
}

func TestAccountHTTPDEKUploadOnce(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	adminSession, _ := fixture.initSuperadmin(t, "root", "password-l1")

	call := fixture.call(t, http.MethodPost, "/admin/users", map[string]any{"username": "dave", "password": "password-l2"}, adminSession, adminSession.csrf, nil)
	if call.status != http.StatusOK {
		t.Fatalf("admin create status=%d body=%v", call.status, call.body)
	}
	dave := fixture.login(t, "dave", "password-l2")

	if call := fixture.call(t, http.MethodGet, "/auth/dek", nil, dave, "", nil); call.status != http.StatusNotFound {
		t.Fatalf("dek before upload status=%d", call.status)
	}
	upload, _, _ := envelopeBody(t, "password-l2")
	if call := fixture.call(t, http.MethodPost, "/auth/dek", upload, dave, dave.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("dek upload status=%d body=%v", call.status, call.body)
	}
	if call := fixture.call(t, http.MethodPost, "/auth/dek", upload, dave, dave.csrf, nil); call.status != http.StatusConflict {
		t.Fatalf("dek re-upload status=%d", call.status)
	} else if failure := call.body["error"].(map[string]any); failure["code"] != "bad_param" || !strings.Contains(failure["message"].(string), "The data key already exists") {
		t.Fatalf("dek re-upload failure=%v", failure)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/dek", nil, dave, "", nil); call.status != http.StatusOK {
		t.Fatalf("dek after upload status=%d", call.status)
	}
}

func TestAccountHTTPConfigValidation(t *testing.T) {
	config := testConfig(t, false)
	config.Options.Auth = AuthOn
	config.Accounts = nil
	if _, err := New(config); err == nil {
		t.Fatal("auth=on without account service must fail")
	}

	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	config = testConfig(t, false)
	config.Options.Auth = AuthOn
	config.Accounts = account.New(database.GORM())
	server, err := New(config)
	if err != nil {
		t.Fatalf("auth=on with accounts only must start: %v", err)
	}
	_ = server.Close()
}

func TestAccountHTTPResetRecoveryFlow(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	adminSession, _ := fixture.initSuperadmin(t, "root", "password-m1")

	if call := fixture.call(t, http.MethodPost, "/admin/users", map[string]any{"username": "dave", "password": "password-m2"}, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("create dave status=%d body=%v", call.status, call.body)
	}
	dave := fixture.login(t, "dave", "password-m2")
	daveID := dave.user["id"].(string)

	if call := fixture.call(t, http.MethodPost, "/admin/users/"+daveID+"/reset", nil, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("reset status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, dave, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("pre-reset session must be revoked, status=%d", call.status)
	}

	call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "dave", "password": "password-m2"}, nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("reset login status=%d body=%v", call.status, call.body)
	}
	dave = captureSession(t, call)
	if dave.user["must_change_password"] != true || dave.user["state"] != string(account.StateResetRequired) {
		t.Fatalf("reset login user=%v", dave.user)
	}

	call = fixture.call(t, http.MethodGet, "/auth/me", nil, dave, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("reset session me status=%d body=%v", call.status, call.body)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/devices", nil, dave, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("reset session devices must be locked, status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/dek", nil, dave, "", nil); call.status != http.StatusNotFound {
		t.Fatalf("reset session dek must be gone, status=%d", call.status)
	}

	resetBody, _, _ := envelopeBody(t, "password-m3")
	resetBody = mergeBody(resetBody, map[string]any{"old_password": "password-m2", "new_password": "password-m3"})
	if call := fixture.call(t, http.MethodPost, "/auth/password", resetBody, dave, dave.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("reset password change status=%d body=%v", call.status, call.body)
	}

	call = fixture.call(t, http.MethodGet, "/auth/me", nil, dave, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("post-reset me status=%d body=%v", call.status, call.body)
	}
	if user := call.body["user"].(map[string]any); user["state"] != string(account.StateActive) || user["must_change_password"] != false {
		t.Fatalf("post-reset user=%v", user)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/dek", nil, dave, "", nil); call.status != http.StatusOK {
		t.Fatalf("post-reset dek status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/devices", nil, dave, "", nil); call.status != http.StatusOK {
		t.Fatalf("post-reset devices status=%d", call.status)
	}

	if call := fixture.call(t, http.MethodPost, "/admin/users", map[string]any{"username": "erin", "password": "password-m5"}, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("create erin status=%d", call.status)
	}
	erin := fixture.login(t, "erin", "password-m5")
	erinID := erin.user["id"].(string)
	if call := fixture.call(t, http.MethodPost, "/admin/users/"+erinID+"/disable", nil, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("disable status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/admin/users/"+erinID+"/reset", nil, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("reset disabled user status=%d", call.status)
	}
	call = fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "erin", "password": "password-m5"}, nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("disabled-via-reset login status=%d body=%v", call.status, call.body)
	}
	erin = captureSession(t, call)
	rebody, _, _ := envelopeBody(t, "password-m6")
	rebody = mergeBody(rebody, map[string]any{"old_password": "password-m5", "new_password": "password-m6"})
	if call := fixture.call(t, http.MethodPost, "/auth/password", rebody, erin, erin.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("disabled-via-reset password change status=%d body=%v", call.status, call.body)
	}
	if call := fixture.call(t, http.MethodGet, "/auth/me", nil, erin, "", nil); call.status != http.StatusOK {
		t.Fatalf("recovered me status=%d", call.status)
	}
	fixture.login(t, "erin", "password-m6")

	if call := fixture.call(t, http.MethodPost, "/admin/users/"+erinID+"/disable", nil, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("re-disable status=%d", call.status)
	}
	if call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "erin", "password": "password-m6"}, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("re-disabled login status=%d", call.status)
	}
}

func TestAccountHTTPCSRFLegacyBlobWrites(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	session, _ := fixture.initSuperadmin(t, "root", "password-n1")

	postBlob := func(csrf string) int {
		t.Helper()
		request, err := http.NewRequest(http.MethodPost, fixture.http.URL+"/files/blob", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.AddCookie(session.cookie)
		if csrf != "" {
			request.Header.Set(csrfHeaderName, csrf)
		}
		response, err := fixture.client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}

	if status := postBlob(""); status != http.StatusForbidden {
		t.Fatalf("blob write without csrf status=%d", status)
	}
	if status := postBlob("garbage"); status != http.StatusForbidden {
		t.Fatalf("blob write with bad csrf status=%d", status)
	}
	if status := postBlob(session.csrf); status == http.StatusForbidden {
		t.Fatalf("blob write with csrf must pass auth gate, status=%d", status)
	}
}

func TestAccountHTTPCORSDevFrontend(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.initSuperadmin(t, "root", "password-o1")
	const devOrigin = "http://localhost:1420"
	fixture.server.options.AllowedOrigins = []string{devOrigin}

	preflight, err := http.NewRequest(http.MethodOptions, fixture.http.URL+"/admin/settings", nil)
	if err != nil {
		t.Fatal(err)
	}
	preflight.Header.Set("Origin", devOrigin)
	preflight.Header.Set("Access-Control-Request-Method", http.MethodPut)
	preflight.Header.Set("Access-Control-Request-Headers", "x-nexterm-csrf")
	response, err := fixture.client.Do(preflight)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status=%d", response.StatusCode)
	}
	if methods := response.Header.Get("Access-Control-Allow-Methods"); !strings.Contains(methods, http.MethodPut) {
		t.Fatalf("preflight methods=%q", methods)
	}
	if headers := response.Header.Get("Access-Control-Allow-Headers"); !strings.Contains(strings.ToLower(headers), strings.ToLower(csrfHeaderName)) {
		t.Fatalf("preflight headers=%q", headers)
	}
	if response.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatal("preflight must allow credentials")
	}
	if response.Header.Get("Access-Control-Allow-Origin") != devOrigin {
		t.Fatalf("preflight origin=%q", response.Header.Get("Access-Control-Allow-Origin"))
	}

	evil, err := http.NewRequest(http.MethodOptions, fixture.http.URL+"/admin/settings", nil)
	if err != nil {
		t.Fatal(err)
	}
	evil.Header.Set("Origin", "http://evil.example")
	evil.Header.Set("Access-Control-Request-Method", http.MethodPut)
	evilResponse, err := fixture.client.Do(evil)
	if err != nil {
		t.Fatal(err)
	}
	evilResponse.Body.Close()
	if evilResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("evil preflight status=%d", evilResponse.StatusCode)
	}

	session := fixture.login(t, "root", "password-o1")
	call := fixture.call(t, http.MethodPost, "/auth/logout", nil, session, session.csrf, map[string]string{"Origin": devOrigin})
	if call.status != http.StatusOK {
		t.Fatalf("dev-origin csrf write status=%d body=%v", call.status, call.body)
	}
}

func TestAccountHTTPDEKUploadConcurrent(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	adminSession, _ := fixture.initSuperadmin(t, "root", "password-p1")

	if call := fixture.call(t, http.MethodPost, "/admin/users", map[string]any{"username": "erin", "password": "password-p2"}, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("create erin status=%d body=%v", call.status, call.body)
	}
	erin := fixture.login(t, "erin", "password-p2")

	first, _, _ := envelopeBody(t, "password-p2")
	second, _, _ := envelopeBody(t, "password-p2")
	statuses := make(chan int, 2)
	var wait sync.WaitGroup
	for _, body := range []map[string]any{first, second} {
		wait.Add(1)
		go func(body map[string]any) {
			defer wait.Done()
			request, err := http.NewRequest(http.MethodPost, fixture.http.URL+"/auth/dek", strings.NewReader(mustAccountJSON(t, body)))
			if err != nil {
				t.Error(err)
				return
			}
			request.Header.Set("Content-Type", "application/json")
			request.AddCookie(erin.cookie)
			request.Header.Set(csrfHeaderName, erin.csrf)
			response, err := fixture.client.Do(request)
			if err != nil {
				t.Error(err)
				return
			}
			defer response.Body.Close()
			statuses <- response.StatusCode
		}(body)
	}
	wait.Wait()
	close(statuses)
	oks, conflicts := 0, 0
	for status := range statuses {
		switch status {
		case http.StatusOK:
			oks++
		case http.StatusConflict:
			conflicts++
		}
	}
	if oks != 1 || conflicts != 1 {
		t.Fatalf("concurrent uploads must have exactly one success and one conflict: ok=%d conflict=%d", oks, conflicts)
	}
}

func mustAccountJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestAccountHTTPInitAtomicFailure(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	code, err := fixture.accounts.GenerateInitCode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.db.Exec(`CREATE TRIGGER fail_dek_insert BEFORE INSERT ON user_dek
BEGIN
	SELECT RAISE(ABORT, 'injected dek failure');
END`); err != nil {
		t.Fatal(err)
	}

	envelopes, _, _ := envelopeBody(t, "password-q1")
	initBody := mergeBody(envelopes, map[string]any{"code": code, "username": "root", "password": "password-q1"})
	if call := fixture.call(t, http.MethodPost, "/auth/init", initBody, nil, "", nil); call.status != http.StatusInternalServerError {
		t.Fatalf("init with failing dek insert status=%d body=%v", call.status, call.body)
	}
	if _, err := fixture.db.Exec("DROP TRIGGER fail_dek_insert"); err != nil {
		t.Fatal(err)
	}

	call := fixture.call(t, http.MethodGet, "/auth/status", nil, nil, "", nil)
	if call.status != http.StatusOK || call.body["initialized"] != false {
		t.Fatalf("failure must not leave a partial account: status=%d body=%v", call.status, call.body)
	}
	call = fixture.call(t, http.MethodPost, "/auth/init", initBody, nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("initialization code must be retryable: status=%d body=%v", call.status, call.body)
	}
	adminSession := captureSession(t, call)

	if _, err := fixture.db.Exec(`CREATE TRIGGER fail_dek_insert BEFORE INSERT ON user_dek
BEGIN
	SELECT RAISE(ABORT, 'injected dek failure');
END`); err != nil {
		t.Fatal(err)
	}
	if call := fixture.call(t, http.MethodPut, "/admin/settings", map[string]any{"registration_open": true}, adminSession, adminSession.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("open registration status=%d", call.status)
	}
	registerBody, _, _ := envelopeBody(t, "password-q2")
	registerBody = mergeBody(registerBody, map[string]any{"username": "alice", "password": "password-q2"})
	if call := fixture.call(t, http.MethodPost, "/auth/register", registerBody, nil, "", nil); call.status != http.StatusInternalServerError {
		t.Fatalf("register with failing dek insert status=%d body=%v", call.status, call.body)
	}
	if _, err := fixture.db.Exec("DROP TRIGGER fail_dek_insert"); err != nil {
		t.Fatal(err)
	}
	if call := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "alice", "password": "password-q2"}, nil, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("failure must not leave a login-capable account: status=%d", call.status)
	}
	call = fixture.call(t, http.MethodPost, "/auth/register", registerBody, nil, "", nil)
	if call.status != http.StatusOK {
		t.Fatalf("register retry status=%d body=%v", call.status, call.body)
	}
}

// The session tag stays the same for one login session and differs between
// sessions, and it does not expose the session ID.
func TestAccountSessionTagIdentifiesSession(t *testing.T) {
	fixture := newAccountFixture(t, AuthOn)
	fixture.initSuperadmin(t, "root", "password-t1")
	first := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": "password-t1"}, nil, "", nil)
	session := captureSession(t, first)
	tag, _ := first.body["session_tag"].(string)
	me := fixture.call(t, http.MethodGet, "/auth/me", nil, session, "", nil)
	if tag == "" || me.body["session_tag"] != tag {
		t.Fatalf("session tag login=%q me=%v", tag, me.body["session_tag"])
	}
	second := fixture.call(t, http.MethodPost, "/auth/login", map[string]any{"username": "root", "password": "password-t1"}, nil, "", nil)
	if second.body["session_tag"] == tag {
		t.Fatal("two login sessions share a session tag")
	}
	identity, err := fixture.accounts.ValidateSession(context.Background(), session.cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tag, identity.SessionID) {
		t.Fatal("session tag exposes the session ID")
	}
}
