//go:build darwin || linux

package production

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/server"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/sharing"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/coder/websocket"
)

// previewRelayE2EServer assembles a real server with read-only previews: real account issuing/CSRF, a real
// sharing.Service, a real session.Manager as the remote shell host, with audience channels provided via a hub adapter.
func newPreviewRelayE2EServer(t *testing.T) (*httptest.Server, *session.Manager) {
	t.Helper()
	database, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	accounts := newRemoteTestAccounts(t, database)
	if err := accounts.createVerifiedUser(context.Background(), "alice", "alice-pw-123"); err != nil {
		t.Fatal(err)
	}
	previews, err := sharing.New(sharing.Config{DB: database.GORM(), Accounts: accounts.accounts})
	if err != nil {
		t.Fatal(err)
	}
	shells := session.NewManager(session.Config{})
	t.Cleanup(func() { _ = shells.Close() })
	realServer, err := server.New(server.Config{
		Options:    server.Options{Listen: "127.0.0.1:0", DataDir: t.TempDir(), Auth: server.AuthOn},
		Dispatcher: ipc.NewDispatcher(),
		Accounts:   accounts.accounts,
		Previews:   previews,
		Spectator:  shells,
		Channels:   server.NewHubAdapter(shells.Hub()),
		Version:    "9.9.9-e2e",
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = realServer.Close() })
	httpServer := httptest.NewServer(realServer.Handler())
	t.Cleanup(httpServer.Close)
	return httpServer, shells
}

func dialRelayE2EViewer(t *testing.T, httpURL, token string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(httpURL, "http")+"/share/preview/"+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func readRelayE2EFrame(t *testing.T, conn *websocket.Conn) (websocket.MessageType, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	kind, payload, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("viewer read: %v", err)
	}
	return kind, payload
}

func readRelayE2EText(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	kind, payload := readRelayE2EFrame(t, conn)
	if kind != websocket.MessageText {
		t.Fatalf("frame kind = %v payload = %q, want text", kind, payload)
	}
	var frame map[string]any
	if err := json.Unmarshal(payload, &frame); err != nil {
		t.Fatalf("frame json: %v", err)
	}
	return frame
}

// readRelayE2ESnapshot reads the viewer's snapshot frame. Pushed state frames (control, presence, resize) may arrive
// before it, because the desktop's control and presence pushes travel independently of the shell's snapshot.
func readRelayE2ESnapshot(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	for {
		frame := readRelayE2EText(t, conn)
		switch frame["type"] {
		case "control", "presence", "resize":
			continue
		case "snapshot":
			return frame
		default:
			t.Fatalf("frame before snapshot = %v", frame)
		}
	}
}

// readRelayE2EBinaryUntil reads frames until a binary output frame containing the marker appears.
func readRelayE2EBinaryUntil(t *testing.T, conn *websocket.Conn, marker string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		kind, payload := readRelayE2EFrame(t, conn)
		if kind == websocket.MessageBinary && strings.Contains(string(payload), marker) {
			return
		}
	}
	t.Fatalf("viewer never saw %q", marker)
}

// TestPreviewRelayEndToEnd pins the desktop read-only preview full path: login -> open local tab ->
// preview_share_create (shell + link + relay) -> anonymous viewer gets ready/snapshot -> local output
// arrives live -> output after the relay starts lands in the shell model (visible in new viewer snapshots) -> tab exits ->
// end+DELETE: the shell disappears from the server, the viewer receives ended, Active is cleared.
func TestPreviewRelayEndToEnd(t *testing.T) {
	httpServer, shells := newPreviewRelayE2EServer(t)
	production := newUpdateTestProduction(t, true, nil)
	production.Services.previewRelay.pollInterval = 20 * time.Millisecond

	response := dispatchHostKeyTest(t, production, "sync_link_set",
		`{"args":{"url":"`+httpServer.URL+`","username":"alice","password":"alice-pw-123"}}`)
	var link struct {
		Connect string `json:"connect"`
	}
	requireStoreTestResponse(t, response, &link)
	if link.Connect != "connected" {
		t.Fatalf("link connect = %q, want connected", link.Connect)
	}

	connected, err := production.Services.Sessions.Connect(context.Background(), session.Asset{
		ID: "e2e-local-" + ids.New(), Kind: session.KindLocal, Name: "e2e-host",
	})
	if err != nil {
		t.Fatal(err)
	}
	tab, err := production.Services.Sessions.OpenTab(context.Background(), session.OpenTabOptions{
		SessionID: connected.ID, ClientID: "owner", ChannelID: "owner-" + ids.New(), Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatal(err)
	}

	response = dispatchHostKeyTest(t, production, "preview_share_create",
		`{"args":{"tabId":"`+tab.ID+`","ttlMs":3600000}}`)
	var created struct {
		Token     string `json:"token"`
		URL       string `json:"url"`
		SessionID string `json:"sessionId"`
	}
	requireStoreTestResponse(t, response, &created)
	if created.Token == "" || created.SessionID == "" {
		t.Fatalf("created = %+v", created)
	}
	if created.URL != httpServer.URL+"/share/preview/"+created.Token {
		t.Fatalf("url = %q, want %s/share/preview/%s", created.URL, httpServer.URL, created.Token)
	}

	viewer := dialRelayE2EViewer(t, httpServer.URL, created.Token)
	ready := readRelayE2EText(t, viewer)
	if ready["type"] != "ready" || ready["session_id"] != created.SessionID {
		t.Fatalf("ready = %v", ready)
	}
	readRelayE2ESnapshot(t, viewer)

	marker := "e2e-marker-" + ids.New()
	if err := production.Services.Sessions.Write(context.Background(), tab.ID, "owner", []byte("echo "+marker+"\n")); err != nil {
		t.Fatal(err)
	}
	readRelayE2EBinaryUntil(t, viewer, marker)

	// The bytes the relay pushed have built up the shell's screen model: a new viewer's first-frame snapshot should contain the marker.
	secondViewer := dialRelayE2EViewer(t, httpServer.URL, created.Token)
	if ready := readRelayE2EText(t, secondViewer); ready["type"] != "ready" {
		t.Fatalf("second ready = %v", ready)
	}
	snapshot := readRelayE2ESnapshot(t, secondViewer)
	lines, _ := snapshot["lines"].([]any)
	joined := ""
	for _, line := range lines {
		if text, ok := line.(string); ok {
			joined += text + "\n"
		}
	}
	if !strings.Contains(joined, marker) {
		t.Fatalf("snapshot lines missing %q: %q", marker, joined)
	}
	_ = secondViewer.CloseNow()

	if err := production.Services.Sessions.Write(context.Background(), tab.ID, "owner", []byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := shells.RemoteSessionInfo(created.SessionID); errors.Is(err, session.ErrTabNotFound) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := shells.RemoteSessionInfo(created.SessionID); !errors.Is(err, session.ErrTabNotFound) {
		t.Fatalf("remote shell still present after tab exit: %v", err)
	}
	for {
		kind, payload := readRelayE2EFrame(t, viewer)
		if kind != websocket.MessageText {
			// Residual output frames such as the exit echo; skip them and wait for the termination frame.
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal(payload, &frame); err != nil {
			t.Fatalf("frame json: %v", err)
		}
		if frame["type"] == "error" {
			if frame["code"] != "ended" {
				t.Fatalf("viewer terminal frame = %v, want ended", frame)
			}
			break
		}
	}
	if active := production.Services.previewRelay.Active(context.Background(), tab.ID); active.SessionID != "" {
		t.Fatalf("active after exit = %+v", active)
	}
}

// readRelayE2ETextUntil reads frames until a text frame matching the condition appears, returning it; output frames
// are appended to output.
func readRelayE2ETextUntil(t *testing.T, conn *websocket.Conn, output *strings.Builder, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		kind, payload := readRelayE2EFrame(t, conn)
		if kind == websocket.MessageBinary {
			output.WriteString(string(payload))
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal(payload, &frame); err != nil {
			t.Fatalf("frame json: %v", err)
		}
		if frame["type"] == "error" {
			t.Fatalf("viewer got error frame %v", frame)
		}
		if match(frame) {
			return frame
		}
	}
	t.Fatal("viewer never saw the expected frame")
	return nil
}

// TestPreviewRelayEndToEndInput pins relayed control through a real server: a writable link is created through the
// relay, the viewer appears among the desktop tab's viewers, its keystrokes reach the local PTY, the desktop's guest
// reply comes back to it, and the owner's take-back and kick through the terminal IPC reach it as a revoked control frame
// and a kicked termination.
func TestPreviewRelayEndToEndInput(t *testing.T) {
	httpServer, _ := newPreviewRelayE2EServer(t)
	production := newUpdateTestProduction(t, true, nil)
	production.Services.previewRelay.pollInterval = 20 * time.Millisecond
	response := dispatchHostKeyTest(t, production, "sync_link_set",
		`{"args":{"url":"`+httpServer.URL+`","username":"alice","password":"alice-pw-123"}}`)
	requireStoreTestResponse(t, response, &struct{}{})

	sessions := production.Services.Sessions
	connected, err := sessions.Connect(context.Background(), session.Asset{ID: "e2e-input-" + ids.New(), Kind: session.KindLocal, Name: "e2e-host"})
	if err != nil {
		t.Fatal(err)
	}
	tab, err := sessions.OpenTab(context.Background(), session.OpenTabOptions{
		SessionID: connected.ID, ClientID: "owner", ChannelID: "owner-" + ids.New(), Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatal(err)
	}

	response = dispatchHostKeyTest(t, production, "preview_share_create", `{"args":{"tabId":"`+tab.ID+`","ttlMs":3600000,"write":true}}`)
	var created struct {
		Token    string `json:"token"`
		Write    bool   `json:"write"`
		CanWrite bool   `json:"canWrite"`
	}
	requireStoreTestResponse(t, response, &created)
	if !created.Write || !created.CanWrite {
		t.Fatalf("created = %+v, want a writable link", created)
	}

	viewer := dialRelayE2EViewer(t, httpServer.URL, created.Token)
	ready := readRelayE2EText(t, viewer)
	viewerID, _ := ready["viewer_id"].(string)
	if ready["type"] != "ready" || ready["permission"] != "read_write" || viewerID == "" {
		t.Fatalf("ready = %v", ready)
	}
	var output strings.Builder
	// The desktop registered the viewer once its own presence frame comes back through the server.
	readRelayE2ETextUntil(t, viewer, &output, func(frame map[string]any) bool {
		viewers, _ := frame["viewers"].([]any)
		return frame["type"] == "presence" && len(viewers) == 1
	})
	if listed, ok := sessions.PreviewViewer(tab.ID, "preview-"+relayLinkID(t, production, tab.ID)+"-"+viewerID); !ok || listed.ID != viewerID {
		t.Fatalf("desktop tab viewer = %+v %v", listed, ok)
	}

	marker := "e2e-typed-" + ids.New()
	if err := viewer.Write(context.Background(), websocket.MessageBinary, []byte("echo "+marker+"\n")); err != nil {
		t.Fatal(err)
	}
	reply := readRelayE2ETextUntil(t, viewer, &output, func(frame map[string]any) bool { return frame["type"] == "control" && frame["reply"] == true })
	if reply["state"] != "guest" {
		t.Fatalf("reply = %v, want guest", reply)
	}
	for !strings.Contains(output.String(), marker+"\r\n") {
		kind, payload := readRelayE2EFrame(t, viewer)
		if kind == websocket.MessageBinary {
			output.Write(payload)
		}
	}
	tabState, err := sessions.Tab(tab.ID)
	if err != nil {
		t.Fatal(err)
	}
	if guest := tabState.Info().GuestControl; !strings.HasSuffix(guest, "-"+viewerID) {
		t.Fatalf("desktop guest control = %q, want the viewer", guest)
	}

	// The owner badge's controls go through the terminal IPC, which must accept the desktop tab of a relayed viewer.
	if response := dispatchHostKeyTest(t, production, "terminal_guest_take_back", `{"tabId":"`+tab.ID+`"}`); !response.OK {
		t.Fatalf("take back = %+v", response.Error)
	}
	revoked := readRelayE2ETextUntil(t, viewer, &output, func(frame map[string]any) bool {
		return frame["type"] == "control" && frame["state"] == "revoked"
	})
	if until, _ := revoked["until"].(float64); until <= 0 {
		t.Fatalf("revoked frame = %v, want until", revoked)
	}
	if response := dispatchHostKeyTest(t, production, "terminal_viewer_kick", `{"tabId":"`+tab.ID+`","viewerId":"`+viewerID+`"}`); !response.OK {
		t.Fatalf("kick = %+v", response.Error)
	}
	for {
		kind, payload := readRelayE2EFrame(t, viewer)
		if kind != websocket.MessageText {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal(payload, &frame); err != nil {
			t.Fatal(err)
		}
		if frame["type"] == "error" {
			if frame["code"] != "kicked" {
				t.Fatalf("terminal frame = %v, want kicked", frame)
			}
			break
		}
	}
}

// relayLinkID reads the link ID of the tab's active relay.
func relayLinkID(t *testing.T, production *Production, tabID string) string {
	t.Helper()
	relay := production.Services.previewRelay
	relay.mu.Lock()
	defer relay.mu.Unlock()
	active := relay.relays[tabID]
	if active == nil {
		t.Fatal("no active relay")
	}
	return active.linkID
}
