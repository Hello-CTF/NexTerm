package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	fleetserver "github.com/Hello-CTF/NexTerm/internal/fleet/server"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/remotedesktop"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/sharing"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/coder/websocket"
)

type closedFixture struct {
	*authAuditFixture
	config  Config
	manager *session.Manager
	mcp     *fakeMCP
}

// newClosedFixture is a server with every optional feature mounted, so its mux holds every route.
func newClosedFixture(t *testing.T, mutate ...func(*Config)) *closedFixture {
	t.Helper()
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	accounts := account.New(database.GORM(), account.WithTOTPKeyFile(filepath.Join(t.TempDir(), "totp.key")), withTestTOTPClock())
	previews, err := sharing.New(sharing.Config{DB: database.GORM(), Accounts: accounts}, sharing.WithTranscriptStore(filepath.Join(t.TempDir(), "transcript-shares")))
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := fleetserver.New(fleetserver.Config{DB: database.GORM(), Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fleet.Close() })
	manager := session.NewManager(session.Config{Connector: session.ConnectorFunc(func(context.Context, session.Asset, uint64) (base.Transport, error) {
		return nil, errors.New("no hosts here")
	})})
	t.Cleanup(func() { _ = manager.Close() })
	config := testConfig(t, false)
	config.Options.Auth = AuthOn
	config.Accounts, config.Settings = accounts, database
	config.Previews, config.Spectator, config.Fleet = previews, manager, fleet
	config.Channels = NewHubAdapter(manager.Hub())
	config.SyncObjects = syncservice.NewObjectHandler(database.GORM(), testLogger())
	config.RemoteDesktop = &recordingRemoteDesktop{tickets: make(chan string, 8), idents: make(chan remotedesktop.Identity, 8)}
	config.Static = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("page")) })
	service := &fakeMCP{}
	config.MCP = service
	config.AuditFunc = func(ctx context.Context, source, kind string, payload map[string]any) error {
		return database.AuditInsert(ctx, store.AuditInput{Source: source, Kind: kind, Payload: payload})
	}
	for _, apply := range mutate {
		apply(&config)
	}
	server, httpServer := newTestHTTP(t, config)
	return &closedFixture{
		authAuditFixture: &authAuditFixture{
			accountFixture: &accountFixture{server: server, http: httpServer, accounts: accounts, db: database.DB(), client: &http.Client{}},
			database:       database,
		},
		config: config, manager: manager, mcp: service,
	}
}

func (f *closedFixture) loginAs(t *testing.T, username, client string) *accountTestSession {
	t.Helper()
	call := f.call(t, http.MethodPost, "/auth/login", oldLoginBody(username), nil, "", map[string]string{"X-NexTerm-Client": client, e2eeHeaderName: "1"})
	if call.status != http.StatusOK {
		t.Fatalf("login as %s = %d %v", client, call.status, call.body)
	}
	return captureSession(t, call)
}

func closedByEncryption(call accountCall) bool {
	failure, _ := call.body["error"].(map[string]any)
	return call.status == http.StatusForbidden && failure["code"] == string(ipc.CodeForbidden) && failure["message"] == account.ErrE2EEServerClosed.Message
}

var routeWildcard = regexp.MustCompile(`\{[^}]*\}`)

func splitPattern(pattern string) (method, path string) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		method, path = http.MethodPost, pattern
	}
	return method, routeWildcard.ReplaceAllString(path, "some-id")
}

// The allow-list is repeated here on purpose: opening a route to encrypted accounts takes a decision in two places.
var openToEncryptedAccounts = []string{
	"/", "GET /healthz", "GET /livez",
	"GET /auth/status", "POST /auth/init", "POST /auth/platform-session", "POST /auth/login", "POST /auth/totp/login",
	"POST /auth/register", "POST /auth/recovery/reset", "GET /auth/me", "POST /auth/logout", "POST /auth/logout-all",
	"GET /auth/sessions", "DELETE /auth/sessions/{id}", "POST /auth/password", "GET /auth/dek", "POST /auth/dek",
}

func openForEncrypted(pattern string) bool {
	_, path, ok := strings.Cut(pattern, " ")
	if !ok {
		path = pattern
	}
	return slices.Contains(openToEncryptedAccounts, pattern) || strings.HasPrefix(path, "/auth/totp") || strings.HasPrefix(path, "/auth/devices") ||
		pattern == "GET /share/transcripts" || pattern == "POST /share/transcripts/{id}/revoke" ||
		path == "/auth/e2ee/reset" || strings.HasPrefix(path, "/sync/e2ee/") || strings.HasPrefix(path, "/sync/v2/") || strings.HasPrefix(path, "/admin/")
}

func TestEveryRouteHasAnEncryptionPolicy(t *testing.T) {
	full := newClosedFixture(t)
	syncOnly := testConfig(t, true)
	syncOnly.Accounts, syncOnly.SyncObjects, syncOnly.PeerDispatcher = full.accounts, full.config.SyncObjects, ipc.NewDispatcher()
	syncServer, _ := newTestHTTP(t, syncOnly)
	patterns := append(full.server.routes(full.config).patterns, syncServer.routes(syncOnly).patterns...)
	if len(patterns) < 60 {
		t.Fatalf("only %d routes found; the walk misses some", len(patterns))
	}
	for _, pattern := range patterns {
		policy, decided := routePolicyFor(pattern)
		if !decided {
			t.Errorf("nobody decided whether %q is open to end-to-end encrypted accounts; it is closed until routePolicies says otherwise", pattern)
		}
		if policy == routeOpen && !openForEncrypted(pattern) {
			t.Errorf("%q is open to encrypted accounts but not on the allow-list of this test", pattern)
		}
	}
	for pattern := range routePolicies {
		if !slices.Contains(patterns, pattern) {
			t.Errorf("routePolicies names %q, which no server mounts", pattern)
		}
	}
}

func TestEncryptedAccountIsRefusedOnEveryClosedRoute(t *testing.T) {
	fixture := newClosedFixture(t)
	patterns := fixture.server.routes(fixture.config).patterns
	for _, mode := range []string{"active", "disabling", "from-a-later-version"} {
		t.Run(mode, func(t *testing.T) {
			name := "user-" + mode
			userID, _ := fixture.createKeyedUser(t, name)
			// Signed in before the switch, so the sessions exist when the account becomes encrypted.
			web, app := fixture.loginAs(t, name, "browser"), fixture.loginAs(t, name, "desktop")
			fixture.setMode(t, userID, mode)
			closed, native := 0, 0
			for _, pattern := range patterns {
				policy, _ := routePolicyFor(pattern)
				if policy != routeClosed && policy != routeNative {
					continue
				}
				method, path := splitPattern(pattern)
				var body any
				if method == http.MethodPost {
					body = map[string]any{}
				}
				if call := fixture.call(t, method, path, body, web, web.csrf, nil); !closedByEncryption(call) {
					t.Errorf("%s from the web page = %d %v, want the refusal", pattern, call.status, call.body)
				}
				// A header on the request is not what the session said when it signed in.
				if call := fixture.call(t, method, path, body, web, web.csrf, map[string]string{"X-NexTerm-Client": "desktop"}); !closedByEncryption(call) {
					t.Errorf("%s with an app header = %d %v, want the refusal", pattern, call.status, call.body)
				}
				call := fixture.call(t, method, path, body, app, app.csrf, nil)
				if policy == routeNative {
					native++
					if closedByEncryption(call) {
						t.Errorf("%s from the app was refused", pattern)
					}
				} else {
					closed++
					if !closedByEncryption(call) {
						t.Errorf("%s from the app = %d %v, want the refusal", pattern, call.status, call.body)
					}
				}
			}
			if closed == 0 || native == 0 {
				t.Fatalf("walked %d closed and %d native routes", closed, native)
			}
			for _, path := range []string{"/auth/me", "/auth/status", "/auth/sessions", "/auth/totp", "/healthz", "/"} {
				if call := fixture.call(t, http.MethodGet, path, nil, web, "", nil); call.status != http.StatusOK {
					t.Errorf("GET %s = %d %v, want 200", path, call.status, call.body)
				}
			}
		})
	}
}

func TestEncryptedAccountHasNoCommand(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "src", "ipc", "generated", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Commands map[string]json.RawMessage `json:"commands"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Commands) < 100 {
		t.Fatalf("the manifest names %d commands", len(manifest.Commands))
	}
	ran := make(chan string, 1)
	dispatcher := ipc.NewDispatcher()
	for command := range manifest.Commands {
		if err := dispatcher.RegisterRaw(command, func(context.Context, *ipc.Call) (any, error) {
			select {
			case ran <- command:
			default:
			}
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	fixture := newClosedFixture(t, func(config *Config) { config.Dispatcher = dispatcher })
	userID, _ := fixture.createKeyedUser(t, "alice")
	app := fixture.loginAs(t, "alice", "desktop")
	fixture.setMode(t, userID, "active")
	for command := range manifest.Commands {
		body := map[string]any{"cmd": command, "args": map[string]any{}}
		if call := fixture.call(t, http.MethodPost, "/rpc", body, app, app.csrf, nil); !closedByEncryption(call) {
			t.Errorf("%s = %d %v, want the refusal", command, call.status, call.body)
		}
	}
	select {
	case command := <-ran:
		t.Fatalf("%s ran for an encrypted account", command)
	default:
	}
}

func TestOrdinaryAndEnablingAccountsKeepEveryRoute(t *testing.T) {
	fixture := newClosedFixture(t)
	patterns := fixture.server.routes(fixture.config).patterns
	for _, mode := range []string{"", string(account.E2EEEnabling)} {
		name := "user-" + mode
		userID, _ := fixture.createKeyedUser(t, name)
		web := fixture.loginAs(t, name, "browser")
		if mode != "" {
			fixture.setMode(t, userID, mode)
		}
		for _, pattern := range patterns {
			if policy, _ := routePolicyFor(pattern); policy != routeClosed && policy != routeNative {
				continue
			}
			method, path := splitPattern(pattern)
			if call := fixture.call(t, method, path, nil, web, web.csrf, nil); closedByEncryption(call) || call.status == http.StatusUnauthorized {
				t.Errorf("mode %q: %s = %d %v", mode, pattern, call.status, call.body)
			}
		}
	}
}

func TestUndecidedRouteIsClosedToEncryptedAccounts(t *testing.T) {
	fixture := newClosedFixture(t)
	userID, _ := fixture.createKeyedUser(t, "alice")
	fixture.createKeyedUser(t, "bob")
	alice, bob := fixture.loginAs(t, "alice", "desktop"), fixture.loginAs(t, "bob", "desktop")
	fixture.setMode(t, userID, "active")
	mux := newRouteMux()
	mux.HandleFunc("GET /added/later", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	gate := fixture.server.encryptedGate(mux)
	for session, want := range map[*accountTestSession]int{alice: http.StatusForbidden, bob: http.StatusNoContent, nil: http.StatusNoContent} {
		request := httptest.NewRequest(http.MethodGet, "/added/later", nil)
		if session != nil {
			request.AddCookie(session.cookie)
		}
		response := httptest.NewRecorder()
		gate.ServeHTTP(response, request)
		if response.Code != want {
			t.Errorf("status = %d, want %d", response.Code, want)
		}
	}
}

func TestGateRefusesWhenTheModeCannotBeRead(t *testing.T) {
	fixture := newClosedFixture(t)
	fixture.createKeyedUser(t, "alice")
	alice := fixture.loginAs(t, "alice", "desktop")
	if err := fixture.database.GORM().Migrator().DropTable(&store.UserE2EE{}); err != nil {
		t.Fatal(err)
	}
	if call := fixture.call(t, http.MethodPost, "/rpc", map[string]any{"cmd": "app_info"}, alice, alice.csrf, nil); call.status < 400 {
		t.Fatalf("rpc without a readable mode = %d %v", call.status, call.body)
	}
}

func TestEncryptedOwnerClosesTokensAndLinks(t *testing.T) {
	fixture := newPreviewFixture(t)
	aliceID := fixture.createUser(t, "alice")
	alice := fixture.login(t, "alice", "password-alice")
	tabID := fixture.openTab(t, aliceID)
	call := fixture.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": tabID, "ttl_ms": 60_000}, alice, alice.csrf, nil)
	token, _ := call.body["token"].(string)
	if token == "" {
		t.Fatalf("create link = %d %v", call.status, call.body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	viewer, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(fixture.http.URL, "http")+"/share/preview/"+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.CloseNow()
	if _, err := fixture.server.mcpAccountCheck(ctx, aliceID); err != nil {
		t.Fatalf("MCP check of an ordinary account: %v", err)
	}

	markEncrypted(t, fixture.accountFixture, aliceID)
	if status := dialPreviewStatus(t, fixture.http.URL, token); status != http.StatusForbidden {
		t.Errorf("preview link of an encrypted account = %d, want 403", status)
	}
	if _, err := fixture.server.mcpAccountCheck(ctx, aliceID); err == nil {
		t.Error("an MCP token of an encrypted account was accepted")
	}
	// The link is refused, not removed.
	var links int
	if err := fixture.db.QueryRow(`SELECT COUNT(*) FROM share_preview_link WHERE revoked_at IS NULL`).Scan(&links); err != nil || links != 1 {
		t.Errorf("live links = %d, %v, want 1", links, err)
	}
	if err := fixture.server.StopAccount(ctx, aliceID); err != nil {
		t.Errorf("stop: %v", err)
	}
	for {
		if _, _, err := viewer.Read(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatal("the viewer of an encrypted account's terminal stayed connected")
			}
			break
		}
	}
}

func markEncrypted(t *testing.T, fixture *accountFixture, userID string) {
	t.Helper()
	if _, err := fixture.db.Exec(`INSERT INTO user_e2ee (user_id, mode, manifest, reset_token_hash, created_at, updated_at) VALUES (?, 'active', X'00', ?, 1, 1)`, userID, "hash-"+userID); err != nil {
		t.Fatal(err)
	}
}

// A replay is ciphertext for the server, so its link outlives the switch while making new ones does not.
func TestReplayLinkOfAnEncryptedAccountStaysOpen(t *testing.T) {
	f := newTranscriptShareFixture(t)
	var aliceID string
	if err := f.db.QueryRow(`SELECT id FROM app_user WHERE username = 'alice'`).Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	alice := f.login(t, "alice", "password-alice")
	envelope := sealedReplay(t)
	response := f.raw(t, http.MethodPost, createPath(ids.New(), 60*60_000), envelope, alice, alice.csrf)
	var created createdTranscriptLink
	if err := json.Unmarshal(response.body, &created); err != nil {
		t.Fatal(err)
	}
	markEncrypted(t, f.accountFixture, aliceID)
	if data := f.raw(t, http.MethodGet, "/share/replay/"+created.Token+"/data", nil, nil, ""); data.status != http.StatusOK || !bytes.Equal(data.body, envelope) {
		t.Errorf("replay = %d (%d bytes)", data.status, len(data.body))
	}
	if again := f.raw(t, http.MethodPost, createPath(ids.New(), 60*60_000), envelope, alice, alice.csrf); again.status != http.StatusForbidden {
		t.Errorf("a new link = %d, want 403", again.status)
	}
}

func TestEncryptedAccountCanStillSetUpTOTP(t *testing.T) {
	fixture := newClosedFixture(t)
	userID, _ := fixture.createKeyedUser(t, "alice")
	alice := fixture.loginAs(t, "alice", "browser")
	fixture.setMode(t, userID, "active")
	call := fixture.call(t, http.MethodPost, "/auth/totp/setup", map[string]any{}, alice, alice.csrf, nil)
	if secret, _ := call.body["secret"].(string); call.status != http.StatusOK || secret == "" {
		t.Fatalf("setup = %d %v", call.status, call.body)
	}
}
