package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	fslocal "github.com/Hello-CTF/NexTerm/internal/fs/local"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/sharing"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/local"
	"github.com/coder/websocket"
)

type previewFixture struct {
	*accountFixture
	manager  *session.Manager
	previews *sharing.Service
}

// newPreviewFixture assembles a full server with read-only previews: a real session Manager using a platform
// local shell, output channels via a hub adapter, and a real sharing.Service.
func newPreviewFixture(t *testing.T, mutate ...func(*Config)) *previewFixture {
	t.Helper()
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	accounts := account.New(database.GORM())
	previews, err := sharing.New(sharing.Config{DB: database.GORM(), Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	shell := "/bin/sh"
	if runtime.GOOS == "windows" {
		shell = "powershell.exe"
	}
	connector := session.ConnectorFunc(func(_ context.Context, _ session.Asset, _ uint64) (base.Transport, error) {
		return local.NewWithConfig(local.Config{Shell: shell}), nil
	})
	config := testConfig(t, false)
	config.Events = NewEventBroker()
	manager := session.NewManager(session.Config{Connector: connector, Emitter: session.AdaptEmitter(config.Events)})
	t.Cleanup(func() { _ = manager.Close() })

	config.Options.Auth = AuthOn
	config.Accounts = accounts
	config.Previews = previews
	config.Spectator = manager
	config.Channels = NewHubAdapter(manager.Hub())
	for _, apply := range mutate {
		apply(&config)
	}
	server, httpServer := newTestHTTP(t, config)
	return &previewFixture{
		accountFixture: &accountFixture{
			server: server, http: httpServer, accounts: accounts, db: database.DB(),
			client: &http.Client{},
		},
		manager:  manager,
		previews: previews,
	}
}

// openTab opens a real terminal tab with the platform local shell, returning the tab ID.
func (f *previewFixture) openTab(t *testing.T, ownerID string) string {
	t.Helper()
	tabID, _ := f.openTabWithChannel(t, ownerID)
	return tabID
}

// openTabWithChannel is like openTab, additionally returning the owner channel ID (detaching it leaves no owner
// attached, for tests of the guest control arbitration path).
func (f *previewFixture) openTabWithChannel(t *testing.T, ownerID string) (string, string) {
	t.Helper()
	connectCtx := ipc.WithUserID(context.Background(), ownerID)
	connected, err := f.manager.Connect(connectCtx, session.Asset{ID: "preview-asset-" + ownerID, Kind: session.KindLocal})
	if err != nil {
		t.Fatal(err)
	}
	channelID := "owner-" + ids.New()
	info, err := f.manager.OpenTab(context.Background(), session.OpenTabOptions{
		SessionID: connected.ID, ClientID: "owner", ChannelID: channelID, Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	return info.ID, channelID
}

func (f *previewFixture) createUser(t *testing.T, username string) string {
	t.Helper()
	user, err := f.accounts.CreateUser(context.Background(), username, "", "password-"+username)
	if err != nil {
		t.Fatal(err)
	}
	return user.ID
}

func TestPreviewManagementEndpoints(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	f.createUser(t, "bob")
	alice := f.login(t, "alice", "password-alice")
	bob := f.login(t, "bob", "password-bob")
	tabID := f.openTab(t, aliceID)

	// Not logged in 401; missing CSRF 403.
	if call := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": tabID}, nil, "", nil); call.status != http.StatusUnauthorized {
		t.Fatalf("anonymous create status = %d, want 401", call.status)
	}
	if call := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": tabID}, alice, "", nil); call.status != http.StatusForbidden {
		t.Fatalf("missing csrf status = %d, want 403", call.status)
	}
	// Someone else's terminal: bob 403.
	if call := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": tabID}, bob, bob.csrf, nil); call.status != http.StatusForbidden {
		t.Fatalf("non-owner create status = %d, want 403", call.status)
	}
	// Nonexistent tab: 404.
	if call := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": ids.New()}, alice, alice.csrf, nil); call.status != http.StatusNotFound {
		t.Fatalf("missing tab create status = %d, want 404", call.status)
	}

	call := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": tabID, "ttl_ms": 60_000}, alice, alice.csrf, nil)
	if call.status != http.StatusOK {
		t.Fatalf("create status = %d body = %v", call.status, call.body)
	}
	token, _ := call.body["token"].(string)
	linkID, _ := call.body["id"].(string)
	if token == "" || linkID == "" {
		t.Fatalf("create body missing token/id: %v", call.body)
	}
	if guest := f.call(t, http.MethodPost, "/rpc?token="+token, map[string]any{"cmd": "app_info", "args": map[string]any{}}, nil, "", nil); guest.status != http.StatusUnauthorized {
		t.Fatalf("preview token RPC status = %d, want 401", guest.status)
	}
	if call.body["session_id"] != tabID {
		t.Fatalf("create body = %v", call.body)
	}
	// write omitted defaults to read-only.
	if call.body["permission"] != "read" {
		t.Fatalf("default create permission = %v, want read", call.body["permission"])
	}

	// write: true explicitly grants read-write.
	writable := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": tabID, "ttl_ms": 60_000, "write": true}, alice, alice.csrf, nil)
	if writable.status != http.StatusOK {
		t.Fatalf("write create status = %d body = %v", writable.status, writable.body)
	}
	if writable.body["permission"] != "read_write" {
		t.Fatalf("write create permission = %v, want read_write", writable.body["permission"])
	}

	// List: alice has 2 entries with real permission and no token; bob has 0.
	list := f.call(t, http.MethodGet, "/share/previews", nil, alice, "", nil)
	if list.status != http.StatusOK || len(list.body["links"].([]any)) != 2 {
		t.Fatalf("alice list = %d %v", list.status, list.body)
	}
	permissions := map[string]bool{}
	for _, raw := range list.body["links"].([]any) {
		row := raw.(map[string]any)
		for _, forbidden := range []string{"token", "token_hash", "secret"} {
			if _, exists := row[forbidden]; exists {
				t.Fatalf("list view leaks %q: %v", forbidden, row)
			}
		}
		permission, _ := row["permission"].(string)
		permissions[permission] = true
	}
	if !permissions["read"] || !permissions["read_write"] {
		t.Fatalf("list permissions = %v, want read + read_write", permissions)
	}
	list = f.call(t, http.MethodGet, "/share/previews", nil, bob, "", nil)
	if list.status != http.StatusOK || len(list.body["links"].([]any)) != 0 {
		t.Fatalf("bob list = %d %v", list.status, list.body)
	}

	// Revoke: bob 403; alice 200; the token is unusable afterwards (WS handshake 403).
	if call := f.call(t, http.MethodPost, "/share/previews/"+linkID+"/revoke", nil, bob, bob.csrf, nil); call.status != http.StatusForbidden {
		t.Fatalf("non-owner revoke status = %d, want 403", call.status)
	}
	if call := f.call(t, http.MethodPost, "/share/previews/"+linkID+"/revoke", nil, alice, alice.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("owner revoke status = %d body = %v", call.status, call.body)
	}
	if status := dialPreviewStatus(t, f.http.URL, token); status != http.StatusForbidden {
		t.Fatalf("revoked token WS handshake = %d, want 403", status)
	}
}

// TestPreviewLinkCreateRefusesWriteOnRemoteShell pins that a desktop-relayed remote shell whose feeder never declared
// input (remote_relay.go) only accepts read-only links: write:true is refused with bad_param and creates no link, while
// write:false on the same shell still succeeds. A shell with an input feed accepts write (newRelayFixture).
func TestPreviewLinkCreateRefusesWriteOnRemoteShell(t *testing.T) {
	f := newPreviewFixture(t)
	f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	id := createRemoteViaAPI(t, f, alice, "alice-terminal")

	refused := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": id, "ttl_ms": 60_000, "write": true}, alice, alice.csrf, nil)
	if refused.status != http.StatusBadRequest {
		t.Fatalf("write create on remote shell status = %d body = %v, want 400", refused.status, refused.body)
	}
	if failure, _ := refused.body["error"].(map[string]any); failure["code"] != "bad_param" {
		t.Fatalf("write create on remote shell error = %v, want bad_param", refused.body["error"])
	}
	if list := f.call(t, http.MethodGet, "/share/previews", nil, alice, "", nil); len(list.body["links"].([]any)) != 0 {
		t.Fatalf("refused create left links = %v", list.body["links"])
	}

	call := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": id, "ttl_ms": 60_000}, alice, alice.csrf, nil)
	if call.status != http.StatusOK || call.body["permission"] != "read" {
		t.Fatalf("read-only create on remote shell = %d %v, want 200 read", call.status, call.body)
	}
}

func TestSharePreviewPageServesSPA(t *testing.T) {
	root := t.TempDir()
	index := "<html><head><title>NexTerm</title></head><body>app</body></html>"
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte(index), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newPreviewFixture(t, func(config *Config) { config.Options.WebRoot = root })

	response, err := f.client.Get(f.http.URL + "/share/preview/any-token")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "app") {
		t.Fatalf("plain GET = %d %q", response.StatusCode, body)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", response.Header.Get("Cache-Control"))
	}
	// A plain GET with an invalid token likewise serves the SPA directly (no token check).
	response, err = f.client.Get(f.http.URL + "/share/preview/not-a-token")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("plain GET invalid token = %d, want 200", response.StatusCode)
	}
	// Only the WS upgrade goes through token checks.
	if status := dialPreviewStatus(t, f.http.URL, "not-a-token"); status != http.StatusForbidden {
		t.Fatalf("invalid token WS handshake = %d, want 403", status)
	}
}

func dialPreviewStatus(t *testing.T, httpURL, token string) int {
	t.Helper()
	conn, handshake, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(httpURL, "http")+"/share/preview/"+token, nil)
	if err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return http.StatusSwitchingProtocols
	}
	if handshake == nil {
		t.Fatalf("dial: %v", err)
	}
	return handshake.StatusCode
}

type previewTestFrame struct {
	kind websocket.MessageType
	data []byte
}

func readPreviewFrame(t *testing.T, conn *websocket.Conn, timeout time.Duration) previewTestFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	kind, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return previewTestFrame{kind: kind, data: data}
}

// readPreviewOutputFrame reads the next frame that is not a stream-state frame (isPreviewStateFrame).
func readPreviewOutputFrame(t *testing.T, conn *websocket.Conn, timeout time.Duration) previewTestFrame {
	t.Helper()
	for {
		frame := readPreviewFrame(t, conn, timeout)
		if frame.kind == websocket.MessageText {
			var decoded map[string]any
			if err := json.Unmarshal(frame.data, &decoded); err == nil && isPreviewStateFrame(decoded) {
				continue
			}
		}
		return frame
	}
}

func readPreviewJSON(t *testing.T, conn *websocket.Conn, timeout time.Duration) map[string]any {
	t.Helper()
	frame := readPreviewFrame(t, conn, timeout)
	if frame.kind != websocket.MessageText {
		t.Fatalf("frame kind = %v, want text: %q", frame.kind, frame.data)
	}
	var decoded map[string]any
	if err := json.Unmarshal(frame.data, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

// expectPreviewError reads frames until an error frame appears (live output frames may interleave), checking the termination code.
func expectPreviewError(t *testing.T, conn *websocket.Conn, code string, timeout time.Duration) {
	t.Helper()
	expectPreviewErrorFrame(t, conn, code, "", timeout)
}

// expectPreviewErrorFrame is like expectPreviewError, additionally pinning the message text
// (when message is empty, only the code is checked).
func expectPreviewErrorFrame(t *testing.T, conn *websocket.Conn, code, message string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		frame := readPreviewFrame(t, conn, timeout)
		if frame.kind != websocket.MessageText {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal(frame.data, &decoded); err != nil {
			t.Fatal(err)
		}
		if isPreviewStateFrame(decoded) {
			continue
		}
		if decoded["type"] != "error" || decoded["code"] != code {
			t.Fatalf("error frame = %v, want code %q", decoded, code)
		}
		if message != "" && decoded["message"] != message {
			t.Fatalf("error message = %v, want %q", decoded["message"], message)
		}
		return
	}
	t.Fatalf("no error frame with code %q within %s", code, timeout)
}

// isPreviewStateFrame reports the frames that describe the stream rather than answer a request: ready, snapshot, and
// the resize, presence and control frames the session pushes on every change (a control frame answering an input
// carries reply).
func isPreviewStateFrame(decoded map[string]any) bool {
	switch decoded["type"] {
	case "ready", "snapshot", "resize", "presence":
		return true
	case "control":
		return decoded["reply"] != true
	}
	return false
}

func dialPreviewViewer(t *testing.T, httpURL, token string) *websocket.Conn {
	t.Helper()
	conn, handshake, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(httpURL, "http")+"/share/preview/"+token, &websocket.DialOptions{CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		status := 0
		if handshake != nil {
			status = handshake.StatusCode
		}
		t.Fatalf("viewer dial: %v (status %d)", err, status)
	}
	if got := handshake.Header.Get("Sec-WebSocket-Extensions"); !strings.Contains(got, "permessage-deflate") {
		t.Fatalf("compression extensions = %q, want permessage-deflate", got)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	return conn
}

func createPreviewViaAPI(t *testing.T, f *previewFixture, session *accountTestSession, tabID string) (string, string) {
	t.Helper()
	return createPreviewWithWrite(t, f, session, tabID, false)
}

func createPreviewWithWrite(t *testing.T, f *previewFixture, session *accountTestSession, tabID string, write bool) (string, string) {
	t.Helper()
	call := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": tabID, "ttl_ms": 3_600_000, "write": write}, session, session.csrf, nil)
	if call.status != http.StatusOK {
		t.Fatalf("create status = %d body = %v", call.status, call.body)
	}
	token, _ := call.body["token"].(string)
	linkID, _ := call.body["id"].(string)
	return linkID, token
}

// TestSharePreviewTerminalEndToEnd pins the read-only subscription's full data plane: the ready frame declares
// read and lease_ms, followed by the current screen snapshot frame, then live output arriving as binary; read-only
// links install no input handling, the viewer's upstream bytes are discarded by the read loop and never reach the terminal, and output is unaffected.
func TestSharePreviewTerminalEndToEnd(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	_, token := createPreviewViaAPI(t, f, alice, tabID)

	conn := dialPreviewViewer(t, f.http.URL, token)
	ready := readPreviewJSON(t, conn, 10*time.Second)
	if ready["type"] != "ready" || ready["permission"] != "read" || ready["session_id"] != tabID {
		t.Fatalf("ready frame = %v", ready)
	}
	if ready["lease_ms"] != float64(3000) {
		t.Fatalf("ready lease_ms = %v, want 3000", ready["lease_ms"])
	}
	snapshot := readPreviewJSON(t, conn, 10*time.Second)
	if snapshot["type"] != "snapshot" {
		t.Fatalf("second frame = %v, want snapshot", snapshot)
	}
	lines, ok := snapshot["lines"].([]any)
	if !ok || snapshot["cols"].(float64) != 80 || snapshot["rows"].(float64) != 24 {
		t.Fatalf("snapshot frame = %v", snapshot)
	}
	_ = lines

	// Viewer upstream input: dropped at the protocol layer, never reaching the terminal.
	if err := conn.Write(context.Background(), websocket.MessageBinary, []byte("echo nope-42\r")); err != nil {
		t.Fatal(err)
	}
	// The owner's normal output should keep arriving at the viewer.
	if err := f.manager.Write(context.Background(), tabID, "owner", []byte("echo after-42\r")); err != nil {
		t.Fatal(err)
	}
	expectPreviewBinaryMarker(t, conn, "after-42", "nope-42", 10*time.Second)
}

func TestSharePreviewBinaryMarkerAcrossFrames(t *testing.T) {
	bound := make(chan string, 1)
	f := newPreviewFixture(t, func(config *Config) {
		channels := config.Channels
		config.Channels = ChannelBinderFunc(func(id string) (ChannelReceiver, error) {
			receiver, err := channels.BindChannel(id)
			if err == nil {
				bound <- id
			}
			return receiver, err
		})
	})
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	_, token := createPreviewViaAPI(t, f, alice, tabID)

	conn := dialPreviewViewer(t, f.http.URL, token)
	readPreviewJSON(t, conn, 10*time.Second)
	readPreviewJSON(t, conn, 10*time.Second)
	channelID := <-bound
	for _, fragment := range []string{"owner-flow-", "across-", "frames"} {
		if err := f.manager.Hub().SendBinary(context.Background(), channelID, []byte(fragment)); err != nil {
			t.Fatal(err)
		}
	}
	expectPreviewBinaryMarker(t, conn, "owner-flow-across-frames", "", 10*time.Second)
}

func TestSharePreviewRevokeStopsStream(t *testing.T) {
	f := newPreviewFixture(t)
	f.server.previewRevalidateInterval = 100 * time.Millisecond
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	linkID, token := createPreviewViaAPI(t, f, alice, tabID)

	conn := dialPreviewViewer(t, f.http.URL, token)
	readPreviewJSON(t, conn, 10*time.Second)
	readPreviewJSON(t, conn, 10*time.Second)

	if call := f.call(t, http.MethodPost, "/share/previews/"+linkID+"/revoke", nil, alice, alice.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("revoke: HTTP %d %v", call.status, call.body)
	}
	expectPreviewError(t, conn, "revoked", 10*time.Second)
}

func TestSharePreviewExpiryStopsStream(t *testing.T) {
	f := newPreviewFixture(t)
	f.server.previewRevalidateInterval = 100 * time.Millisecond
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	_, token := createPreviewViaAPI(t, f, alice, tabID)

	conn := dialPreviewViewer(t, f.http.URL, token)
	readPreviewJSON(t, conn, 10*time.Second)
	readPreviewJSON(t, conn, 10*time.Second)

	if _, err := f.db.ExecContext(context.Background(), "UPDATE share_preview_link SET expires_at = ?", time.Now().UnixMilli()-1000); err != nil {
		t.Fatal(err)
	}
	expectPreviewError(t, conn, "expired", 10*time.Second)
}

// TestSharePreviewTabCloseEndsStream: after the tab closes, the subscription channel terminates and the viewer receives
// an ended error frame.
func TestSharePreviewTabCloseEndsStream(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	_, token := createPreviewViaAPI(t, f, alice, tabID)

	conn := dialPreviewViewer(t, f.http.URL, token)
	readPreviewJSON(t, conn, 10*time.Second)
	readPreviewJSON(t, conn, 10*time.Second)

	if err := f.manager.CloseTab(tabID); err != nil {
		t.Fatal(err)
	}
	expectPreviewError(t, conn, "ended", 10*time.Second)
}

func TestSharePreviewResolveRateLimited(t *testing.T) {
	f := newPreviewFixture(t)
	if status := dialPreviewStatus(t, f.http.URL, "not-a-token"); status != http.StatusForbidden {
		t.Fatalf("first invalid token = %d, want 403", status)
	}
	if status := dialPreviewStatus(t, f.http.URL, "not-a-token"); status != http.StatusTooManyRequests {
		t.Fatalf("second invalid token = %d, want 429", status)
	}
}

func TestSharePreviewAbsentInSyncOnly(t *testing.T) {
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	accounts := account.New(database.GORM())
	previews, err := sharing.New(sharing.Config{DB: database.GORM(), Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	config := testConfig(t, true)
	config.Options.Auth = AuthOn
	config.Accounts = accounts
	config.Previews = previews
	config.Spectator = session.NewManager(session.Config{})
	_, httpServer := newTestHTTP(t, config)

	for _, path := range []string{"/share/previews", "/share/preview/x"} {
		response, err := httpServer.Client().Get(httpServer.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s (sync-only) status = %d, want 404", path, response.StatusCode)
		}
	}
}

// awaitPreviewControl reads frames until a control frame appears (binary output frames may interleave), returning the decoded frame.
// previewHeldOutput keeps the terminal output awaitPreviewControl read past, per connection: the echo of guest input
// can arrive before the control frame, and expectPreviewBinaryMarker must still see it.
var previewHeldOutput sync.Map

func awaitPreviewControl(t *testing.T, conn *websocket.Conn, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		frame := readPreviewFrame(t, conn, timeout)
		if frame.kind == websocket.MessageBinary {
			held, _ := previewHeldOutput.Load(conn)
			previous, _ := held.([]byte)
			previewHeldOutput.Store(conn, append(previous, frame.data...))
			continue
		}
		if frame.kind != websocket.MessageText {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal(frame.data, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["type"] == "control" && decoded["reply"] == true {
			return decoded
		}
		if decoded["type"] == "error" {
			t.Fatalf("unexpected error frame while awaiting control: %v", decoded)
		}
	}
	t.Fatal("no control frame before deadline")
	return nil
}

// awaitPreviewFrame reads frames until a text frame of the type satisfies match (binary output is held for
// expectPreviewBinaryMarker), returning the decoded frame.
func awaitPreviewFrame(t *testing.T, conn *websocket.Conn, frameType string, match func(map[string]any) bool, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		frame := readPreviewFrame(t, conn, timeout)
		if frame.kind == websocket.MessageBinary {
			held, _ := previewHeldOutput.Load(conn)
			previous, _ := held.([]byte)
			previewHeldOutput.Store(conn, append(previous, frame.data...))
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal(frame.data, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["type"] == frameType && (match == nil || match(decoded)) {
			return decoded
		}
		if decoded["type"] == "error" {
			t.Fatalf("unexpected error frame while awaiting %s: %v", frameType, decoded)
		}
	}
	t.Fatalf("no %s frame before deadline", frameType)
	return nil
}

// expectPreviewBinaryMarker reads the binary output stream until it contains the marker, including across frame boundaries;
// it fails if forbidden bytes (echo of rejected input) or an error frame appear meanwhile, pinning "rejected input never reaches the terminal and the connection stays open".
func expectPreviewBinaryMarker(t *testing.T, conn *websocket.Conn, marker, forbidden string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var output []byte
	if held, ok := previewHeldOutput.LoadAndDelete(conn); ok {
		output, _ = held.([]byte)
		if forbidden != "" && bytes.Contains(output, []byte(forbidden)) {
			t.Fatalf("rejected input reached terminal output: %q", output)
		}
		if bytes.Contains(output, []byte(marker)) {
			return
		}
	}
	for time.Now().Before(deadline) {
		frame := readPreviewFrame(t, conn, timeout)
		if frame.kind == websocket.MessageBinary {
			output = append(output, frame.data...)
		}
		if forbidden != "" && bytes.Contains(output, []byte(forbidden)) {
			t.Fatalf("rejected input reached terminal output: %q", output)
		}
		if frame.kind == websocket.MessageText {
			var decoded map[string]any
			if err := json.Unmarshal(frame.data, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded["type"] == "error" {
				t.Fatalf("unexpected terminal error frame: %v", decoded)
			}
		}
		if frame.kind == websocket.MessageBinary && bytes.Contains(output, []byte(marker)) {
			return
		}
	}
	t.Fatalf("no binary output containing %q within %s", marker, timeout)
}

func writePreviewInput(t *testing.T, conn *websocket.Conn, data string) {
	t.Helper()
	if err := conn.Write(context.Background(), websocket.MessageBinary, []byte(data)); err != nil {
		t.Fatal(err)
	}
}

func previewTabGuestControl(t *testing.T, f *previewFixture, tabID string) string {
	t.Helper()
	tab, err := f.manager.Tab(tabID)
	if err != nil {
		t.Fatal(err)
	}
	return tab.Info().GuestControl
}

// TestSharePreviewWriteInputReachesTerminal pins the writable preview's full input direction: ready
// declares read_write and lease_ms, viewer binary input wins control via arbitration (guest control
// frame carries lease_until), bytes land in the terminal and come back to the viewer as echo output.
func TestSharePreviewWriteInputReachesTerminal(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID, ownerChannel := f.openTabWithChannel(t, aliceID)
	if err := f.manager.DetachChannel(ownerChannel); err != nil {
		t.Fatal(err)
	}
	linkID, token := createPreviewWithWrite(t, f, alice, tabID, true)

	conn := dialPreviewViewer(t, f.http.URL, token)
	ready := readPreviewJSON(t, conn, 10*time.Second)
	if ready["type"] != "ready" || ready["permission"] != "read_write" || ready["session_id"] != tabID {
		t.Fatalf("ready frame = %v", ready)
	}
	if ready["lease_ms"] != float64(3000) {
		t.Fatalf("ready lease_ms = %v, want 3000", ready["lease_ms"])
	}
	viewerID, _ := ready["viewer_id"].(string)
	if viewerID == "" || ready["cols"] != float64(80) || ready["rows"] != float64(24) {
		t.Fatalf("ready frame = %v, want a viewer_id and the 80x24 PTY size", ready)
	}
	if snapshot := readPreviewJSON(t, conn, 10*time.Second); snapshot["type"] != "snapshot" {
		t.Fatalf("second frame = %v, want snapshot", snapshot)
	}

	writePreviewInput(t, conn, "echo guest-rw-42\r")
	control := awaitPreviewControl(t, conn, 10*time.Second)
	if control["state"] != "guest" {
		t.Fatalf("control frame = %v, want guest", control)
	}
	if leaseUntil, ok := control["lease_until"].(float64); !ok || leaseUntil <= 0 {
		t.Fatalf("guest control lease_until = %v, want positive epoch ms", control["lease_until"])
	}
	if guest := previewTabGuestControl(t, f, tabID); guest != "preview-"+linkID+"-"+viewerID {
		t.Fatalf("guest control = %q, want preview-%s-%s", guest, linkID, viewerID)
	}
	expectPreviewBinaryMarker(t, conn, "guest-rw-42", "", 10*time.Second)
}

// dialPreviewReady opens a viewer connection, reads its ready and snapshot frames and returns the viewer ID.
func dialPreviewReady(t *testing.T, f *previewFixture, token string) (*websocket.Conn, string) {
	t.Helper()
	conn := dialPreviewViewer(t, f.http.URL, token)
	ready := readPreviewJSON(t, conn, 10*time.Second)
	viewerID, _ := ready["viewer_id"].(string)
	if ready["type"] != "ready" || viewerID == "" {
		t.Fatalf("ready frame = %v", ready)
	}
	if snapshot := readPreviewJSON(t, conn, 10*time.Second); snapshot["type"] != "snapshot" {
		t.Fatalf("second frame = %v, want snapshot", snapshot)
	}
	return conn, viewerID
}

// TestSharePreviewWriteOwnerControls pins free input with the owner attached: guest input is admitted while the owner's
// client stays attached without typing; owner input takes control back, and guest input right after it is turned back
// with an owner reply and never reaches the terminal. The superseded version expected every guest write to be refused
// while the owner was attached, so control never worked for a sharer with the tab open.
func TestSharePreviewWriteOwnerControls(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	_, token := createPreviewWithWrite(t, f, alice, tabID, true)

	conn, _ := dialPreviewReady(t, f, token)
	writePreviewInput(t, conn, "echo guest-ow-1\r")
	if control := awaitPreviewControl(t, conn, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("control frame = %v, want guest while the owner is attached but idle", control)
	}
	expectPreviewBinaryMarker(t, conn, "guest-ow-1", "", 10*time.Second)

	if err := f.manager.Write(context.Background(), tabID, "owner", []byte("echo owner-flow-1\r")); err != nil {
		t.Fatal(err)
	}
	if guest := previewTabGuestControl(t, f, tabID); guest != "" {
		t.Fatalf("guest control = %q after owner input", guest)
	}
	awaitPreviewFrame(t, conn, "control", func(frame map[string]any) bool { return frame["state"] == "owner" }, 10*time.Second)
	writePreviewInput(t, conn, "echo denied-ow-1\r")
	if control := awaitPreviewControl(t, conn, 10*time.Second); control["state"] != "owner" {
		t.Fatalf("control frame = %v, want owner right after owner input", control)
	}
	expectPreviewBinaryMarker(t, conn, "owner-flow-1", "denied-ow-1", 10*time.Second)
}

// TestSharePreviewWriteGuestBusy pins guest-to-guest arbitration at the preview protocol: while one viewer holds control,
// another viewer's input is turned back with a busy reply, and the pushed control frame names the holder.
func TestSharePreviewWriteGuestBusy(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID, ownerChannel := f.openTabWithChannel(t, aliceID)
	if err := f.manager.DetachChannel(ownerChannel); err != nil {
		t.Fatal(err)
	}
	_, token := createPreviewWithWrite(t, f, alice, tabID, true)

	connA, viewerA := dialPreviewReady(t, f, token)
	connB, _ := dialPreviewReady(t, f, token)
	writePreviewInput(t, connA, "echo a-1\r")
	if control := awaitPreviewControl(t, connA, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("guest A control = %v, want guest", control)
	}
	busy := awaitPreviewFrame(t, connB, "control", func(frame map[string]any) bool { return frame["state"] == "busy" }, 10*time.Second)
	if holder, _ := busy["holder"].(map[string]any); holder["id"] != viewerA {
		t.Fatalf("busy frame = %v, want holder %s", busy, viewerA)
	}
	writePreviewInput(t, connB, "echo denied-b-1\r")
	if control := awaitPreviewControl(t, connB, 10*time.Second); control["state"] != "busy" {
		t.Fatalf("control frame = %v, want busy", control)
	}
}

// TestSharePreviewShrinkToReadRejectsInput pins permission shrink taking effect on the input side: after a read_write
// connection is established, the link is changed to read; subsequent input is re-checked against the current row and rejected,
// delivering only a non-terminal read_only error frame, the connection stays open, and bytes never reach the terminal.
func TestSharePreviewShrinkToReadRejectsInput(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID, ownerChannel := f.openTabWithChannel(t, aliceID)
	if err := f.manager.DetachChannel(ownerChannel); err != nil {
		t.Fatal(err)
	}
	_, token := createPreviewWithWrite(t, f, alice, tabID, true)

	conn := dialPreviewViewer(t, f.http.URL, token)
	if ready := readPreviewJSON(t, conn, 10*time.Second); ready["permission"] != "read_write" {
		t.Fatalf("ready frame = %v, want read_write", ready)
	}
	readPreviewJSON(t, conn, 10*time.Second)

	if _, err := f.db.ExecContext(context.Background(), "UPDATE share_preview_link SET permission = 'read'"); err != nil {
		t.Fatal(err)
	}
	writePreviewInput(t, conn, "echo denied-ro-1\r")
	expectPreviewErrorFrame(t, conn, "read_only", "The preview is read-only", 10*time.Second)

	// Non-terminal: the connection continues, the owner's output keeps arriving, and the rejected input never reached the terminal.
	if err := f.manager.Write(context.Background(), tabID, "owner", []byte("echo after-ro-1\r")); err != nil {
		t.Fatal(err)
	}
	expectPreviewBinaryMarker(t, conn, "after-ro-1", "denied-ro-1", 10*time.Second)
}

// TestSharePreviewDisconnectReleasesGuest pins ReleaseGuest at WS end: after guest A disconnects, its control and lease are
// explicitly released (rather than left to expire), and guest B on another link can then take control with its first write.
func TestSharePreviewDisconnectReleasesGuest(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID, ownerChannel := f.openTabWithChannel(t, aliceID)
	if err := f.manager.DetachChannel(ownerChannel); err != nil {
		t.Fatal(err)
	}
	linkA, tokenA := createPreviewWithWrite(t, f, alice, tabID, true)
	linkB, tokenB := createPreviewWithWrite(t, f, alice, tabID, true)

	connA, viewerA := dialPreviewReady(t, f, tokenA)
	writePreviewInput(t, connA, "x")
	if control := awaitPreviewControl(t, connA, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("guest A control = %v, want guest", control)
	}
	if controller := previewTabGuestControl(t, f, tabID); controller != "preview-"+linkA+"-"+viewerA {
		t.Fatalf("guest control = %q, want preview-%s-%s", controller, linkA, viewerA)
	}
	if err := connA.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	// ReleaseGuest clears guest control and lease together before the preview receiver closes.
	waitFor(t, func() bool {
		tab, err := f.manager.Tab(tabID)
		return err == nil && tab.Info().GuestControl == ""
	})

	connB, viewerB := dialPreviewReady(t, f, tokenB)
	writePreviewInput(t, connB, "true\r")
	if control := awaitPreviewControl(t, connB, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("guest B control = %v, want guest", control)
	}
	if controller := previewTabGuestControl(t, f, tabID); controller != "preview-"+linkB+"-"+viewerB {
		t.Fatalf("guest control = %q, want preview-%s-%s", controller, linkB, viewerB)
	}
}

// TestSharePreviewViewersOnOneLinkAreDistinct pins per-viewer identity on one link: each connection gets its own viewer
// ID and presence entry, and one viewer disconnecting does not release the control another viewer holds.
func TestSharePreviewViewersOnOneLinkAreDistinct(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	linkID, token := createPreviewWithWrite(t, f, alice, tabID, true)

	connA, viewerA := dialPreviewReady(t, f, token)
	connB, viewerB := dialPreviewReady(t, f, token)
	if viewerA == viewerB {
		t.Fatalf("two connections share viewer ID %q", viewerA)
	}
	awaitPreviewFrame(t, connA, "presence", func(frame map[string]any) bool {
		viewers, _ := frame["viewers"].([]any)
		return len(viewers) == 2
	}, 10*time.Second)

	writePreviewInput(t, connA, "x")
	if control := awaitPreviewControl(t, connA, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("guest A control = %v, want guest", control)
	}
	if err := connB.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	awaitPreviewFrame(t, connA, "presence", func(frame map[string]any) bool {
		viewers, _ := frame["viewers"].([]any)
		return len(viewers) == 1
	}, 10*time.Second)
	if controller := previewTabGuestControl(t, f, tabID); controller != "preview-"+linkID+"-"+viewerA {
		t.Fatalf("guest control after B left = %q, want viewer A", controller)
	}
}

// TestSharePreviewResizeAndFitMe pins the size protocol: a PTY resize reaches viewers as a resize frame; fit_me is
// honoured only for the viewer holding control, and owner input gives the size back to the owner.
func TestSharePreviewResizeAndFitMe(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	linkID, token := createPreviewWithWrite(t, f, alice, tabID, true)
	connA, viewerA := dialPreviewReady(t, f, token)
	connB, _ := dialPreviewReady(t, f, token)

	if err := f.manager.Resize(context.Background(), tabID, "owner", 100, 30); err != nil {
		t.Fatal(err)
	}
	awaitPreviewFrame(t, connB, "resize", func(frame map[string]any) bool { return frame["cols"] == float64(100) && frame["rows"] == float64(30) }, 10*time.Second)

	writePreviewText(t, connB, `{"type":"fit_me","cols":50,"rows":20}`)
	writePreviewInput(t, connA, "x")
	if control := awaitPreviewControl(t, connA, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("guest A control = %v, want guest", control)
	}
	writePreviewText(t, connA, `{"type":"fit_me","cols":60,"rows":20}`)
	awaitPreviewFrame(t, connA, "control", func(frame map[string]any) bool { return frame["state"] == "guest" && frame["fit"] == true }, 10*time.Second)
	awaitPreviewFrame(t, connB, "resize", func(frame map[string]any) bool { return frame["cols"] == float64(60) }, 10*time.Second)
	tab, err := f.manager.Tab(tabID)
	if err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.SizeOwner != "preview-"+linkID+"-"+viewerA || info.Cols != 60 || info.Rows != 20 {
		t.Fatalf("after fit_me: size owner %q %dx%d", info.SizeOwner, info.Cols, info.Rows)
	}

	if err := f.manager.Write(context.Background(), tabID, "owner", []byte("true\r")); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.SizeOwner != "owner" || info.GuestControl != "" {
		t.Fatalf("after owner input: size owner %q guest %q", info.SizeOwner, info.GuestControl)
	}
	awaitPreviewFrame(t, connA, "control", func(frame map[string]any) bool { return frame["state"] == "owner" }, 10*time.Second)
}

// TestSharePreviewKickedViewer pins the owner's kick at the preview protocol: the kicked viewer gets a kicked
// termination and the other viewer stays.
func TestSharePreviewKickedViewer(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	_, token := createPreviewViaAPI(t, f, alice, tabID)
	connA, viewerA := dialPreviewReady(t, f, token)
	connB, _ := dialPreviewReady(t, f, token)
	awaitPreviewFrame(t, connB, "presence", func(frame map[string]any) bool {
		viewers, _ := frame["viewers"].([]any)
		return len(viewers) == 2
	}, 10*time.Second)

	if err := f.manager.KickViewer(tabID, viewerA); err != nil {
		t.Fatal(err)
	}
	expectPreviewError(t, connA, "kicked", 10*time.Second)
	awaitPreviewFrame(t, connB, "presence", func(frame map[string]any) bool {
		viewers, _ := frame["viewers"].([]any)
		return len(viewers) == 1
	}, 10*time.Second)
}

// TestSharePreviewViewerName pins the name request: any viewer, read-only included, may set a display name, which
// reaches the presence list sanitized.
func TestSharePreviewViewerName(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	_, token := createPreviewViaAPI(t, f, alice, tabID)
	conn, viewerID := dialPreviewReady(t, f, token)

	writePreviewText(t, conn, `{"type":"name","name":"  Bob\u0007 "}`)
	awaitPreviewFrame(t, conn, "presence", func(frame map[string]any) bool {
		viewers, _ := frame["viewers"].([]any)
		if len(viewers) != 1 {
			return false
		}
		viewer, _ := viewers[0].(map[string]any)
		return viewer["id"] == viewerID && viewer["name"] == "Bob"
	}, 10*time.Second)
}

// TestSharePreviewViewerNameKeepsLatest pins the name throttle: changes inside the interval are not dropped, the latest
// one is applied when the interval ends.
func TestSharePreviewViewerNameKeepsLatest(t *testing.T) {
	f := newPreviewFixture(t)
	f.server.previewNameInterval = 200 * time.Millisecond
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	_, token := createPreviewViaAPI(t, f, alice, tabID)
	conn, viewerID := dialPreviewReady(t, f, token)

	for _, name := range []string{"Ann", "Bea", "Cid"} {
		writePreviewText(t, conn, `{"type":"name","name":"`+name+`"}`)
	}
	awaitPreviewFrame(t, conn, "presence", func(frame map[string]any) bool {
		viewers, _ := frame["viewers"].([]any)
		if len(viewers) != 1 {
			return false
		}
		viewer, _ := viewers[0].(map[string]any)
		return viewer["id"] == viewerID && viewer["name"] == "Cid"
	}, 10*time.Second)
}

// staleViewSpectator reports every viewer as attached, as a PreviewViewer check made just before a kick does.
type staleViewSpectator struct{ *session.Manager }

func (staleViewSpectator) PreviewViewer(string, string) (session.PreviewViewer, bool) {
	return session.PreviewViewer{ID: "stale", Ordinal: 1}, true
}

// TestSharePreviewKickedViewerInputTakesNoControl pins the race between a viewer's input and the owner's kick: input
// that passed the handler's viewer check before the kick is refused by the session and takes no control.
func TestSharePreviewKickedViewerInputTakesNoControl(t *testing.T) {
	f := newPreviewFixture(t, func(config *Config) {
		config.Spectator = staleViewSpectator{config.Spectator.(*session.Manager)}
	})
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID, ownerChannel := f.openTabWithChannel(t, aliceID)
	if err := f.manager.DetachChannel(ownerChannel); err != nil {
		t.Fatal(err)
	}
	_, token := createPreviewWithWrite(t, f, alice, tabID, true)
	grant, err := f.previews.ResolvePreview(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	grant.ViewerID = "kicked-viewer"
	client := "preview-" + grant.ShareID + "-" + grant.ViewerID
	if _, err := f.manager.AttachSpectator(context.Background(), tabID, session.SpectateOptions{ChannelID: "kicked-channel", ClientID: client, ViewerID: grant.ViewerID}); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.KickViewer(tabID, grant.ViewerID); err != nil {
		t.Fatal(err)
	}
	queue := &previewSendQueue{}
	handler := &previewViewerHandler{s: f.server, grant: grant, guest: client, queue: queue, writable: true}
	handler.input(context.Background(), []byte("x"))
	if guest := previewTabGuestControl(t, f, tabID); guest != "" {
		t.Fatalf("guest control after a kicked viewer's input = %q, want none", guest)
	}
	for payload := queue.pop(); payload != nil; payload = queue.pop() {
		if strings.Contains(string(payload), `"guest"`) {
			t.Fatalf("kicked viewer got %s", payload)
		}
	}
}

// TestSharePreviewInputAuditFlushedOnDisconnect pins that a viewer leaving inside its input audit window keeps its
// count: the row written when its connection ends carries the inputs the window held back.
func TestSharePreviewInputAuditFlushedOnDisconnect(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID := f.openTab(t, aliceID)
	_, token := createPreviewWithWrite(t, f, alice, tabID, true)
	conn, viewerID := dialPreviewReady(t, f, token)
	const inputs = 5
	for range inputs {
		writePreviewInput(t, conn, "x")
		awaitPreviewControl(t, conn, 10*time.Second)
	}
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		rows, err := f.db.QueryContext(context.Background(), "SELECT payload_json FROM audit_log WHERE kind = 'share_preview_input'")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var payload string
			if err := rows.Scan(&payload); err != nil {
				t.Fatal(err)
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded["viewer_id"] == viewerID && decoded["suppressed"] == float64(inputs-1) {
				return true
			}
		}
		return false
	})
}

func writePreviewText(t *testing.T, conn *websocket.Conn, data string) {
	t.Helper()
	if err := conn.Write(context.Background(), websocket.MessageText, []byte(data)); err != nil {
		t.Fatal(err)
	}
}

// TestSharePreviewRevokeTerminatesWritable pins revocation terminating a writable connection: the termination frame matches the
// read-only path (revoked), and guest control is released at WS end.
func TestSharePreviewRevokeTerminatesWritable(t *testing.T) {
	f := newPreviewFixture(t)
	f.server.previewRevalidateInterval = 100 * time.Millisecond
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID, ownerChannel := f.openTabWithChannel(t, aliceID)
	if err := f.manager.DetachChannel(ownerChannel); err != nil {
		t.Fatal(err)
	}
	linkID, token := createPreviewWithWrite(t, f, alice, tabID, true)

	conn := dialPreviewViewer(t, f.http.URL, token)
	readPreviewJSON(t, conn, 10*time.Second)
	readPreviewJSON(t, conn, 10*time.Second)
	writePreviewInput(t, conn, "x")
	if control := awaitPreviewControl(t, conn, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("control = %v, want guest", control)
	}

	if call := f.call(t, http.MethodPost, "/share/previews/"+linkID+"/revoke", nil, alice, alice.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("revoke: HTTP %d %v", call.status, call.body)
	}
	expectPreviewError(t, conn, "revoked", 10*time.Second)
	waitFor(t, func() bool {
		tab, err := f.manager.Tab(tabID)
		return err == nil && tab.Info().GuestControl == ""
	})
}

// TestSharePreviewTextFrameDropped pins invalid upstream frame handling: a text frame is a request, never input, and an
// unknown request is silently discarded with no error frame at all (not even read_only); the connection stays open and
// subsequent valid binary input is admitted normally.
func TestSharePreviewTextFrameDropped(t *testing.T) {
	f := newPreviewFixture(t)
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID, ownerChannel := f.openTabWithChannel(t, aliceID)
	if err := f.manager.DetachChannel(ownerChannel); err != nil {
		t.Fatal(err)
	}
	_, token := createPreviewWithWrite(t, f, alice, tabID, true)

	conn := dialPreviewViewer(t, f.http.URL, token)
	readPreviewJSON(t, conn, 10*time.Second)
	readPreviewJSON(t, conn, 10*time.Second)

	if err := conn.Write(context.Background(), websocket.MessageText, []byte(`{"type":"input","data":"nope"}`)); err != nil {
		t.Fatal(err)
	}
	writePreviewInput(t, conn, "echo text-ok-1\r")
	// Any response to a text frame would arrive before the control frame of the binary input (the read loop processes in order,
	// queue is FIFO); awaitPreviewControl fails on error frames, pinning the silent-discard semantics.
	if control := awaitPreviewControl(t, conn, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("control frame = %v, want guest", control)
	}
	expectPreviewBinaryMarker(t, conn, "text-ok-1", "nope", 10*time.Second)
}

// TestSharePreviewRevokedInputFrame pins the input frame mapping after revocation: after a read_write connection is established,
// the link is revoked, and input re-checked against the current row is rejected with a non-terminal revoked frame (same code and text
// as the output-side termination frame), never misreported as read_only; before the output-side periodic recheck terminates
// (set to 1 hour in this test, not firing), the connection continues and rejected input never reaches the terminal.
func TestSharePreviewRevokedInputFrame(t *testing.T) {
	f := newPreviewFixture(t)
	f.server.previewRevalidateInterval = time.Hour
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID, ownerChannel := f.openTabWithChannel(t, aliceID)
	if err := f.manager.DetachChannel(ownerChannel); err != nil {
		t.Fatal(err)
	}
	linkID, token := createPreviewWithWrite(t, f, alice, tabID, true)

	conn := dialPreviewViewer(t, f.http.URL, token)
	readPreviewJSON(t, conn, 10*time.Second)
	readPreviewJSON(t, conn, 10*time.Second)

	if call := f.call(t, http.MethodPost, "/share/previews/"+linkID+"/revoke", nil, alice, alice.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("revoke: HTTP %d %v", call.status, call.body)
	}
	writePreviewInput(t, conn, "echo denied-rev-1\r")
	expectPreviewErrorFrame(t, conn, "revoked", "The share link has been revoked", 10*time.Second)

	// Non-terminal: the connection continues, the owner's output keeps arriving, and the rejected input never reached the terminal.
	if err := f.manager.Write(context.Background(), tabID, "owner", []byte("echo after-rev-1\r")); err != nil {
		t.Fatal(err)
	}
	expectPreviewBinaryMarker(t, conn, "after-rev-1", "denied-rev-1", 10*time.Second)
}

// TestSharePreviewExpiredInputFrame pins the input frame mapping after expiry: after a read_write connection is established,
// the link expires, and input re-checked against the current row is rejected with a non-terminal expired frame, never misreported
// as read_only; the connection continues until the output-side periodic recheck (not fired in this test) terminates it.
func TestSharePreviewExpiredInputFrame(t *testing.T) {
	f := newPreviewFixture(t)
	f.server.previewRevalidateInterval = time.Hour
	aliceID := f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	tabID, ownerChannel := f.openTabWithChannel(t, aliceID)
	if err := f.manager.DetachChannel(ownerChannel); err != nil {
		t.Fatal(err)
	}
	_, token := createPreviewWithWrite(t, f, alice, tabID, true)

	conn := dialPreviewViewer(t, f.http.URL, token)
	readPreviewJSON(t, conn, 10*time.Second)
	readPreviewJSON(t, conn, 10*time.Second)

	if _, err := f.db.ExecContext(context.Background(), "UPDATE share_preview_link SET expires_at = ?", time.Now().UnixMilli()-1000); err != nil {
		t.Fatal(err)
	}
	writePreviewInput(t, conn, "echo denied-exp-1\r")
	expectPreviewErrorFrame(t, conn, "expired", "The share link has expired", 10*time.Second)

	if err := f.manager.Write(context.Background(), tabID, "owner", []byte("echo after-exp-1\r")); err != nil {
		t.Fatal(err)
	}
	expectPreviewBinaryMarker(t, conn, "after-exp-1", "denied-exp-1", 10*time.Second)
}

func TestAccountChannelOwnerCheckedBeforeUpgrade(t *testing.T) {
	f := newPreviewFixture(t)
	admin, _ := f.initSuperadmin(t, "admin", "password-admin")
	ownerID := f.createUser(t, "u1")
	f.createUser(t, "u2")
	owner := f.login(t, "u1", "password-u1")
	peer := f.login(t, "u1", "password-u1")
	other := f.login(t, "u2", "password-u2")
	tabID, channelID := f.openTabWithChannel(t, ownerID)
	channelURL := "ws" + strings.TrimPrefix(f.http.URL, "http") + "/ws/channel/" + channelID

	for index, test := range []struct {
		name    string
		session *accountTestSession
	}{
		{name: "owner", session: owner},
		{name: "same-account-second-client", session: peer},
	} {
		t.Run(test.name, func(t *testing.T) {
			allowedChannelID := channelID + "-" + string(rune('a'+index))
			if _, err := f.manager.AttachTab(ipc.WithUserID(context.Background(), ownerID), tabID, session.AttachOptions{
				ChannelID: allowedChannelID, ClientID: "boundary-" + string(rune('a'+index)), ReplayBytes: 4096,
			}); err != nil {
				t.Fatal(err)
			}
			conn, status := dialAccountWebSocket(t, "ws"+strings.TrimPrefix(f.http.URL, "http")+"/ws/channel/"+allowedChannelID, test.session)
			if status != http.StatusSwitchingProtocols {
				t.Fatalf("handshake status = %d, want 101", status)
			}
			defer conn.CloseNow()
			if frame := readPreviewFrame(t, conn, 3*time.Second); len(frame.data) == 0 {
				t.Fatal("owner channel returned an empty first frame")
			}
		})
	}

	t.Run("superadmin-own-channel", func(t *testing.T) {
		adminID, _ := admin.user["id"].(string)
		_, adminChannelID := f.openTabWithChannel(t, adminID)
		conn, status := dialAccountWebSocket(t, "ws"+strings.TrimPrefix(f.http.URL, "http")+"/ws/channel/"+adminChannelID, admin)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("handshake status = %d, want 101", status)
		}
		defer conn.CloseNow()
		if frame := readPreviewFrame(t, conn, 3*time.Second); len(frame.data) == 0 {
			t.Fatal("superadmin channel returned an empty first frame")
		}
	})

	for _, test := range []struct {
		name    string
		session *accountTestSession
		want    int
	}{
		{name: "anonymous-known-channel", want: http.StatusUnauthorized},
		{name: "other-account-known-channel", session: other, want: http.StatusForbidden},
		{name: "superadmin-known-channel", session: admin, want: http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, status := dialAccountWebSocket(t, channelURL, test.session)
			if conn != nil {
				_ = conn.CloseNow()
			}
			if status != test.want {
				t.Fatalf("handshake status = %d, want %d", status, test.want)
			}
		})
	}

	_, token := createPreviewViaAPI(t, f, owner, tabID)
	guest := dialPreviewViewer(t, f.http.URL, token)
	defer guest.CloseNow()
	if ready := readPreviewJSON(t, guest, 3*time.Second); ready["type"] != "ready" || ready["session_id"] != tabID {
		t.Fatalf("legal anonymous preview grant = %v", ready)
	}
}

func TestAccountEventOwnerLiveAndReplay(t *testing.T) {
	f := newPreviewFixture(t)
	admin, _ := f.initSuperadmin(t, "admin", "password-admin")
	ownerID := f.createUser(t, "u1")
	f.createUser(t, "u2")
	owner := f.login(t, "u1", "password-u1")
	peer := f.login(t, "u1", "password-u1")
	other := f.login(t, "u2", "password-u2")
	tabID := f.openTab(t, ownerID)
	actors := []struct {
		name    string
		session *accountTestSession
		allow   bool
	}{
		{name: "owner", session: owner, allow: true},
		{name: "same-account-second-client", session: peer, allow: true},
		{name: "other-account", session: other},
		{name: "superadmin", session: admin},
	}
	eventsURL := "ws" + strings.TrimPrefix(f.http.URL, "http") + "/ws/events"
	connections := make(map[string]*websocket.Conn)
	for _, actor := range actors {
		conn, status := dialAccountWebSocket(t, eventsURL, actor.session)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("%s events handshake = %d, want 101", actor.name, status)
		}
		connections[actor.name] = conn
	}
	waitFor(t, func() bool { return f.server.Events().SubscriberCount() == len(actors) })

	const liveTitle = "s1b2-live-owner-title"
	if _, err := f.manager.RenameTab(context.Background(), tabID, liveTitle); err != nil {
		t.Fatal(err)
	}
	const liveBarrier = "s1b2-live-barrier"
	if err := f.server.Events().Emit(context.Background(), ipc.Event{Event: ipc.TopicAppError, Payload: ipc.AppErrorEvent{Code: "test", Message: liveBarrier}}); err != nil {
		t.Fatal(err)
	}
	for _, actor := range actors {
		t.Run("live-"+actor.name, func(t *testing.T) {
			frames, found := readWebSocketUntil(connections[actor.name], liveBarrier, 2*time.Second)
			if !found {
				t.Fatalf("live barrier was not delivered; frames = %q", frames)
			}
			foundTitle := false
			for _, frame := range frames {
				foundTitle = foundTitle || strings.Contains(string(frame), liveTitle)
				if strings.Contains(string(frame), "ownerId") || strings.Contains(string(frame), "ownerID") {
					t.Fatalf("owner metadata leaked on wire: %s", frame)
				}
			}
			if foundTitle != actor.allow {
				t.Fatalf("live visibility = %v, want %v; frames = %q", foundTitle, actor.allow, frames)
			}
		})
	}
	const malformedMarker = "s1b2-malformed-sensitive"
	const unknownMarker = "s1b2-unknown-sensitive"
	const progressMarker = "s1b2-fs-progress"
	const publicMarker = "s1b2-public-app-error"
	if err := f.server.Events().Emit(ipc.WithUserID(context.Background(), ownerID), ipc.Event{
		Event: ipc.TopicFSProgress, Payload: fslocal.Progress{TaskID: progressMarker},
	}); err != nil {
		t.Fatal(err)
	}
	for _, event := range []ipc.Event{
		{Event: ipc.TopicTerminalControl, Payload: map[string]any{"tabId": malformedMarker}, OwnerID: ownerID},
		{Event: ipc.Topic("unknown://sensitive"), Payload: map[string]any{"marker": unknownMarker}, OwnerID: ownerID},
		{Event: ipc.TopicAppError, Payload: ipc.AppErrorEvent{Code: "test", Message: publicMarker}},
	} {
		if err := f.server.Events().Emit(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}
	for _, actor := range actors {
		t.Run("allowlist-"+actor.name, func(t *testing.T) {
			frames, found := readWebSocketUntil(connections[actor.name], publicMarker, 2*time.Second)
			if !found {
				t.Fatalf("public event was not delivered; frames = %q", frames)
			}
			foundProgress := false
			for _, frame := range frames {
				foundProgress = foundProgress || strings.Contains(string(frame), progressMarker)
				if strings.Contains(string(frame), malformedMarker) || strings.Contains(string(frame), unknownMarker) {
					t.Fatalf("malformed or unknown event delivered to %s: %s", actor.name, frame)
				}
			}
			if foundProgress != actor.allow {
				t.Fatalf("file progress visibility = %v, want %v; frames = %q", foundProgress, actor.allow, frames)
			}
		})
	}
	for _, conn := range connections {
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
	waitFor(t, func() bool { return f.server.Events().SubscriberCount() == 0 })

	const ownerlessMarker = "s1b2-ownerless-sensitive"
	if err := f.server.Events().Emit(context.Background(), ipc.Event{Event: ipc.TopicTerminalControl, Payload: session.ControlEvent{TabID: ownerlessMarker}}); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.CloseTab(tabID); err != nil {
		t.Fatal(err)
	}
	for _, actor := range actors {
		t.Run("deleted-replay-"+actor.name, func(t *testing.T) {
			conn, status := dialAccountWebSocket(t, eventsURL+"?since=0", actor.session)
			if status != http.StatusSwitchingProtocols {
				t.Fatalf("replay handshake = %d, want 101", status)
			}
			defer conn.CloseNow()
			frames, found := readWebSocketUntil(conn, publicMarker, 2*time.Second)
			if !found {
				t.Fatalf("public replay was not delivered; frames = %q", frames)
			}
			foundTitle := false
			foundProgress := false
			for _, frame := range frames {
				foundTitle = foundTitle || strings.Contains(string(frame), liveTitle)
				foundProgress = foundProgress || strings.Contains(string(frame), progressMarker)
				if strings.Contains(string(frame), malformedMarker) || strings.Contains(string(frame), unknownMarker) {
					t.Fatalf("malformed or unknown replay delivered to %s: %s", actor.name, frame)
				}
			}
			if foundTitle != actor.allow {
				t.Fatalf("replay visibility before deletion = %v, want %v; frames = %q", foundTitle, actor.allow, frames)
			}
			if foundProgress != actor.allow {
				t.Fatalf("file progress replay visibility = %v, want %v; frames = %q", foundProgress, actor.allow, frames)
			}
			frames, found = readWebSocketUntil(conn, tabID, 2*time.Second)
			if found != actor.allow {
				t.Fatalf("deleted replay visibility = %v, want %v; frames = %q", found, actor.allow, frames)
			}
			for _, frame := range frames {
				if strings.Contains(string(frame), ownerlessMarker) {
					t.Fatalf("ownerless sensitive event delivered to %s: %s", actor.name, frame)
				}
			}
		})
	}
}

func TestOpenEventAndChannelAccessRemainAvailable(t *testing.T) {
	f := newPreviewFixture(t, func(config *Config) { config.Options.Auth = AuthOff })
	tabID, channelID := f.openTabWithChannel(t, "")
	baseURL := "ws" + strings.TrimPrefix(f.http.URL, "http")
	conn, status := dialAccountWebSocket(t, baseURL+"/ws/channel/"+channelID, nil)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("open channel handshake = %d, want 101", status)
	}
	if frame := readPreviewFrame(t, conn, 3*time.Second); len(frame.data) == 0 {
		t.Fatal("open channel returned an empty first frame")
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")

	events, status := dialAccountWebSocket(t, baseURL+"/ws/events", nil)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("open events handshake = %d, want 101", status)
	}
	defer events.CloseNow()
	waitFor(t, func() bool { return f.server.Events().SubscriberCount() == 1 })
	const title = "s1b2-open-ownerless"
	if _, err := f.manager.RenameTab(context.Background(), tabID, title); err != nil {
		t.Fatal(err)
	}
	if frames, found := readWebSocketUntil(events, title, 2*time.Second); !found {
		t.Fatalf("open deployment filtered ownerless event: %q", frames)
	}
}

func TestAccountLayoutAndSyncEventContracts(t *testing.T) {
	f := newPreviewFixture(t)
	admin, _ := f.initSuperadmin(t, "admin", "password-admin")
	ownerID := f.createUser(t, "u1")
	f.createUser(t, "u2")
	owner := f.login(t, "u1", "password-u1")
	peer := f.login(t, "u1", "password-u1")
	other := f.login(t, "u2", "password-u2")
	actors := []struct {
		name    string
		session *accountTestSession
		allow   bool
	}{
		{name: "owner", session: owner, allow: true},
		{name: "same-account-second-client", session: peer, allow: true},
		{name: "other-account", session: other},
		{name: "superadmin", session: admin},
	}
	eventsURL := "ws" + strings.TrimPrefix(f.http.URL, "http") + "/ws/events"
	connections := make(map[string]*websocket.Conn)
	for _, actor := range actors {
		conn, status := dialAccountWebSocket(t, eventsURL, actor.session)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("%s events handshake = %d, want 101", actor.name, status)
		}
		connections[actor.name] = conn
	}
	waitFor(t, func() bool { return f.server.Events().SubscriberCount() == len(actors) })

	const layoutRevision = 918273
	const malformedLayout = "s1b2-malformed-layout"
	const malformedSync = "s1b2-malformed-sync"
	const malformedRound = "s1b2-malformed-round"
	for _, event := range []ipc.Event{
		{Event: ipc.TopicLayoutChanged, Payload: ipc.LayoutChangedEvent{Revision: layoutRevision}, OwnerID: ownerID},
		{Event: ipc.TopicLayoutChanged, Payload: map[string]any{"marker": malformedLayout}, OwnerID: ownerID},
		{Event: ipc.TopicSyncStatus, Payload: ipc.SyncStatusEvent{OwnerID: ownerID}},
		{Event: ipc.TopicSyncStatus, Payload: ipc.SyncStatusEvent{}},
		{Event: ipc.TopicSyncStatus, Payload: map[string]any{"marker": malformedSync}},
		{Event: ipc.Topic("sync://round-complete"), Payload: map[string]any{"marker": malformedRound}},
		{Event: ipc.TopicSyncStatus, Payload: struct{}{}},
		{Event: ipc.Topic("sync://round-complete"), Payload: struct{}{}},
	} {
		if err := f.server.Events().Emit(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}

	assertFrames := func(t *testing.T, actorName string, allow bool, frames [][]byte) {
		t.Helper()
		layoutVisible := false
		syncStatuses := 0
		roundCompletes := 0
		for _, frame := range frames {
			text := string(frame)
			if strings.Contains(text, malformedLayout) || strings.Contains(text, malformedSync) || strings.Contains(text, malformedRound) {
				t.Fatalf("%s received malformed event: %s", actorName, frame)
			}
			if strings.Contains(text, `"event":"layout://changed"`) && strings.Contains(text, `"revision":918273`) {
				layoutVisible = true
			}
			if strings.Contains(text, `"event":"sync://status"`) {
				syncStatuses++
			}
			if strings.Contains(text, `"event":"sync://round-complete"`) {
				roundCompletes++
			}
		}
		if layoutVisible != allow {
			t.Fatalf("%s layout visibility = %v, want %v; frames = %q", actorName, layoutVisible, allow, frames)
		}
		wantSyncStatuses := 0
		if allow {
			wantSyncStatuses = 1
		}
		if syncStatuses != wantSyncStatuses {
			t.Fatalf("%s sync status count = %d, want %d; frames = %q", actorName, syncStatuses, wantSyncStatuses, frames)
		}
		if roundCompletes != 1 {
			t.Fatalf("%s round-complete count = %d, want 1; frames = %q", actorName, roundCompletes, frames)
		}
	}
	for _, actor := range actors {
		t.Run("live-"+actor.name, func(t *testing.T) {
			frames, found := readWebSocketUntil(connections[actor.name], `"event":"sync://round-complete"`, 2*time.Second)
			if !found {
				t.Fatalf("round-complete was not delivered; frames = %q", frames)
			}
			assertFrames(t, actor.name, actor.allow, frames)
		})
	}
	for _, conn := range connections {
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
	waitFor(t, func() bool { return f.server.Events().SubscriberCount() == 0 })

	for _, actor := range actors {
		t.Run("replay-"+actor.name, func(t *testing.T) {
			conn, status := dialAccountWebSocket(t, eventsURL+"?since=0", actor.session)
			if status != http.StatusSwitchingProtocols {
				t.Fatalf("replay handshake = %d, want 101", status)
			}
			defer conn.CloseNow()
			frames, found := readWebSocketUntil(conn, `"event":"sync://round-complete"`, 2*time.Second)
			if !found {
				t.Fatalf("round-complete replay was not delivered; frames = %q", frames)
			}
			assertFrames(t, actor.name, actor.allow, frames)
		})
	}
}

func dialAccountWebSocket(t *testing.T, url string, session *accountTestSession) (*websocket.Conn, int) {
	t.Helper()
	options := &websocket.DialOptions{}
	if session != nil {
		options.HTTPHeader = http.Header{"Cookie": []string{sessionCookieName + "=" + session.cookie.Value}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, response, err := websocket.Dial(ctx, url, options)
	if err != nil {
		if response == nil {
			t.Fatalf("websocket dial: %v", err)
		}
		response.Body.Close()
		return nil, response.StatusCode
	}
	return conn, http.StatusSwitchingProtocols
}

func readWebSocketUntil(conn *websocket.Conn, marker string, timeout time.Duration) ([][]byte, bool) {
	deadline := time.Now().Add(timeout)
	var frames [][]byte
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return frames, false
		}
		ctx, cancel := context.WithTimeout(context.Background(), remaining)
		_, data, err := conn.Read(ctx)
		cancel()
		if err != nil {
			return frames, false
		}
		frames = append(frames, data)
		if strings.Contains(string(data), marker) {
			return frames, true
		}
	}
}
