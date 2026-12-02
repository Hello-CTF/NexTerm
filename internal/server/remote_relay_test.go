package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// dialInputFeed opens a remote shell's feed declaring relayed control (?input=1), as a stage C1 desktop does.
func dialInputFeed(t *testing.T, f *previewFixture, session *accountTestSession, shellID string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/share/remote-sessions/"+shellID+"/feed?input=1",
		&websocket.DialOptions{HTTPHeader: remoteFeedHeaders(session)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

// awaitFeedFrame reads the server's text frames on a feed until one of the type satisfies match.
func awaitFeedFrame(t *testing.T, conn *websocket.Conn, frameType string, match func(map[string]any) bool) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("awaiting feed %s frame: %v", frameType, err)
		}
		if kind != websocket.MessageText {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["type"] == frameType && (match == nil || match(decoded)) {
			return decoded
		}
	}
}

func writeFeedJSON(t *testing.T, conn *websocket.Conn, frame any) {
	t.Helper()
	payload, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(context.Background(), websocket.MessageText, payload); err != nil {
		t.Fatal(err)
	}
}

// relayFixture is a remote shell with an input feed and a writable link on it.
type relayFixture struct {
	*previewFixture
	alice   *accountTestSession
	shellID string
	linkID  string
	token   string
	feed    *websocket.Conn
}

func newRelayFixture(t *testing.T) *relayFixture {
	t.Helper()
	f := newPreviewFixture(t)
	f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	call := f.call(t, http.MethodPost, "/share/remote-sessions", map[string]any{"title": "relay", "cols": 80, "rows": 24}, alice, alice.csrf, nil)
	if call.status != http.StatusOK || call.body["input"] != true {
		t.Fatalf("shell create = %d %v, want 200 with input advertised", call.status, call.body)
	}
	shellID, _ := call.body["session_id"].(string)
	feed := dialInputFeed(t, f, alice, shellID)
	if hello := awaitFeedFrame(t, feed, "hello", nil); hello["input"] != true {
		t.Fatalf("hello = %v", hello)
	}
	linkID, token := createPreviewWithWrite(t, f, alice, shellID, true)
	return &relayFixture{previewFixture: f, alice: alice, shellID: shellID, linkID: linkID, token: token, feed: feed}
}

// TestRemoteRelayRoutesFrames pins the server half of relayed control: a viewer joining reaches the desktop with its
// identity, its input is forwarded only after revalidation and within the size cap, its name and sizing requests are
// forwarded, and the desktop's control and presence frames reach exactly the viewer they name, without the routing key.
func TestRemoteRelayRoutesFrames(t *testing.T) {
	r := newRelayFixture(t)
	viewer, viewerID := dialPreviewReady(t, r.previewFixture, r.token)
	join := awaitFeedFrame(t, r.feed, "viewer_join", nil)
	if join["viewer_id"] != viewerID || join["ordinal"] != float64(1) {
		t.Fatalf("viewer_join = %v, want viewer %s ordinal 1", join, viewerID)
	}

	writePreviewInput(t, viewer, strings.Repeat("x", relayInputMax+1))
	awaitPreviewFrame(t, viewer, "control", func(frame map[string]any) bool { return frame["state"] == "offline" }, 10*time.Second)
	writePreviewInput(t, viewer, "ls\n")
	input := awaitFeedFrame(t, r.feed, "input", nil)
	data, _ := base64.StdEncoding.DecodeString(input["data"].(string))
	if input["viewer_id"] != viewerID || input["link_id"] != r.linkID || string(data) != "ls\n" {
		t.Fatalf("input = %v (data %q), want the small frame only", input, data)
	}

	writePreviewText(t, viewer, `{"type":"name","name":"Bob"}`)
	if name := awaitFeedFrame(t, r.feed, "viewer_name", nil); name["viewer_id"] != viewerID || name["name"] != "Bob" {
		t.Fatalf("viewer_name = %v", name)
	}
	writePreviewText(t, viewer, `{"type":"fit_me","cols":100,"rows":30}`)
	if fit := awaitFeedFrame(t, r.feed, "fit_me", nil); fit["viewer_id"] != viewerID || fit["cols"] != float64(100) || fit["rows"] != float64(30) {
		t.Fatalf("fit_me = %v", fit)
	}
	writePreviewText(t, viewer, `{"type":"fit_host"}`)
	if fit := awaitFeedFrame(t, r.feed, "fit_host", nil); fit["viewer_id"] != viewerID {
		t.Fatalf("fit_host = %v", fit)
	}

	writeFeedJSON(t, r.feed, map[string]any{"type": "control", "viewer_id": "someone-else", "state": "guest", "reply": true})
	writeFeedJSON(t, r.feed, map[string]any{"type": "control", "viewer_id": viewerID, "state": "bogus"})
	writeFeedJSON(t, r.feed, map[string]any{"type": "control", "viewer_id": viewerID, "state": "guest", "reply": true, "lease_until": 42})
	reply := awaitPreviewControl(t, viewer, 10*time.Second)
	if reply["state"] != "guest" || reply["lease_until"] != float64(42) {
		t.Fatalf("routed reply = %v", reply)
	}
	if _, leaked := reply["viewer_id"]; leaked {
		t.Fatalf("routed frame kept the routing key: %v", reply)
	}
	writeFeedJSON(t, r.feed, map[string]any{
		"type": "presence", "viewer_id": viewerID,
		"viewers": []map[string]any{{"id": viewerID, "name": "Bob\u0007", "ordinal": 1, "controlling": true}},
	})
	presence := awaitPreviewFrame(t, viewer, "presence", nil, 10*time.Second)
	viewers, _ := presence["viewers"].([]any)
	first, _ := viewers[0].(map[string]any)
	if len(viewers) != 1 || first["name"] != "Bob" || first["controlling"] != true {
		t.Fatalf("routed presence = %v", presence)
	}
}

// TestRemoteRelayKickRoundTrip pins the desktop's kick: the server ends that viewer's connection with a kicked frame
// and tells the desktop it left.
func TestRemoteRelayKickRoundTrip(t *testing.T) {
	r := newRelayFixture(t)
	viewer, viewerID := dialPreviewReady(t, r.previewFixture, r.token)
	awaitFeedFrame(t, r.feed, "viewer_join", nil)
	writeFeedJSON(t, r.feed, map[string]any{"type": "kick", "viewer_id": viewerID})
	expectPreviewError(t, viewer, "kicked", 10*time.Second)
	if leave := awaitFeedFrame(t, r.feed, "viewer_leave", nil); leave["viewer_id"] != viewerID {
		t.Fatalf("viewer_leave = %v", leave)
	}
}

// TestRemoteRelayFeedReconnectReplaysViewers pins feed loss: viewers learn that nobody holds control any more, and a
// new input feed gets hello and the current viewers again.
func TestRemoteRelayFeedReconnectReplaysViewers(t *testing.T) {
	r := newRelayFixture(t)
	viewer, viewerID := dialPreviewReady(t, r.previewFixture, r.token)
	awaitFeedFrame(t, r.feed, "viewer_join", nil)
	_ = r.feed.Close(websocket.StatusNormalClosure, "")
	awaitPreviewFrame(t, viewer, "control", func(frame map[string]any) bool { return frame["state"] == "owner" }, 10*time.Second)

	var feed *websocket.Conn
	deadline := time.Now().Add(10 * time.Second)
	for {
		// The old feed's slot is released when its handler returns.
		conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(r.http.URL, "http")+"/share/remote-sessions/"+r.shellID+"/feed?input=1",
			&websocket.DialOptions{HTTPHeader: remoteFeedHeaders(r.alice)})
		if err == nil {
			feed = conn
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("redial feed: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() { _ = feed.CloseNow() })
	awaitFeedFrame(t, feed, "hello", nil)
	if join := awaitFeedFrame(t, feed, "viewer_join", nil); join["viewer_id"] != viewerID {
		t.Fatalf("replayed join = %v", join)
	}
}

// TestRemoteRelayRevokeNotifiesFeed pins that revoking a link with relayed viewers tells the desktop at once.
func TestRemoteRelayRevokeNotifiesFeed(t *testing.T) {
	r := newRelayFixture(t)
	dialPreviewReady(t, r.previewFixture, r.token)
	awaitFeedFrame(t, r.feed, "viewer_join", nil)
	if call := r.call(t, http.MethodPost, "/share/previews/"+r.linkID+"/revoke", nil, r.alice, r.alice.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("revoke = %d %v", call.status, call.body)
	}
	if revoked := awaitFeedFrame(t, r.feed, "revoked", nil); revoked["link_id"] != r.linkID {
		t.Fatalf("revoked = %v", revoked)
	}
}

// TestRemoteRelayOldDesktopStaysReadOnly pins compatibility with a desktop that predates relayed control: its plain
// feed does not mark the shell, so writable links stay refused, the server never writes relay frames to it, and its
// viewers keep the server's own control frames.
func TestRemoteRelayOldDesktopStaysReadOnly(t *testing.T) {
	f := newPreviewFixture(t)
	f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	shellID := createRemoteViaAPI(t, f, alice, "old-desktop")
	feed, status := dialRemoteFeed(t, f.http.URL, shellID, remoteFeedHeaders(alice))
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("plain feed dial = %d", status)
	}
	t.Cleanup(func() { _ = feed.CloseNow() })
	if f.manager.RelayControl(shellID) {
		t.Fatal("plain feed marked the shell for relayed control")
	}
	refused := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": shellID, "ttl_ms": 60_000, "write": true}, alice, alice.csrf, nil)
	if refused.status != http.StatusBadRequest {
		t.Fatalf("write link on a plain-feed shell = %d %v, want 400", refused.status, refused.body)
	}
	// A desktop relay frame on a plain feed is an unknown frame, as before.
	_, token := createPreviewViaAPI(t, f, alice, shellID)
	viewer, _ := dialPreviewReady(t, f, token)
	awaitPreviewFrame(t, viewer, "control", func(frame map[string]any) bool { return frame["state"] == "owner" }, 10*time.Second)
	writeFeedJSON(t, feed, map[string]any{"type": "kick", "viewer_id": "x"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		kind, data, err := feed.Read(ctx)
		if err != nil {
			t.Fatalf("plain feed never got the bad_param error: %v", err)
		}
		if kind != websocket.MessageText {
			continue
		}
		var decoded map[string]any
		_ = json.Unmarshal(data, &decoded)
		if decoded["type"] != "error" || decoded["code"] != "bad_param" {
			t.Fatalf("plain feed got %v, want only the bad_param error", decoded)
		}
		return
	}
}

// TestRemoteRelayUndeliveredInputIsAnswered pins that relayed input which reaches no desktop stays visible to the
// viewer: oversized input and input while no input feed is attached are answered with an offline reply, and a
// desktop's own offline reply reaches the viewer it names.
func TestRemoteRelayUndeliveredInputIsAnswered(t *testing.T) {
	r := newRelayFixture(t)
	viewer, viewerID := dialPreviewReady(t, r.previewFixture, r.token)
	awaitFeedFrame(t, r.feed, "viewer_join", nil)

	writePreviewInput(t, viewer, strings.Repeat("x", relayInputMax+1))
	awaitPreviewFrame(t, viewer, "control", func(frame map[string]any) bool {
		return frame["state"] == "offline" && frame["reply"] == true && frame["reason"] == relayReasonTooLarge
	}, 10*time.Second)

	writeFeedJSON(t, r.feed, map[string]any{"type": "control", "viewer_id": viewerID, "state": "offline", "reply": true, "reason": "bogus"})
	routed := awaitPreviewFrame(t, viewer, "control", func(frame map[string]any) bool { return frame["state"] == "offline" }, 10*time.Second)
	if routed["reply"] != true || routed["reason"] != nil {
		t.Fatalf("routed offline reply = %v, want a reply without an unknown reason", routed)
	}

	_ = r.feed.Close(websocket.StatusNormalClosure, "")
	awaitPreviewFrame(t, viewer, "control", func(frame map[string]any) bool { return frame["state"] == "owner" }, 10*time.Second)
	writePreviewInput(t, viewer, "ls\n")
	offline := awaitPreviewFrame(t, viewer, "control", func(frame map[string]any) bool { return frame["state"] == "offline" }, 10*time.Second)
	if offline["reply"] != true || offline["reason"] != nil {
		t.Fatalf("offline reply without a feed = %v", offline)
	}
}

// TestRelayFeedOverflow pins the feed outbox bound: viewer input past it is refused (its viewer gets an offline reply
// from relayInput), while a roster or link frame that does not fit is never dropped silently: it breaks the feed, whose
// writer then closes the connection so the desktop redials and gets the roster again.
func TestRelayFeedOverflow(t *testing.T) {
	feed := newRelayFeed()
	big := relayInputFrame{Type: "input", Data: strings.Repeat("x", 60<<10)}
	queued := 0
	for feed.push(big, true) {
		queued++
	}
	if queued == 0 {
		t.Fatal("no input frame fit an empty outbox")
	}
	if frames, broken := feed.take(); len(frames) != queued || broken {
		t.Fatalf("take = %d frames broken=%v, want %d queued and a healthy feed", len(frames), broken, queued)
	}
	for feed.push(big, true) {
	}
	for feed.push(relayInputFrame{Type: "input"}, true) {
	}
	if feed.push(relayViewerFrame{Type: "viewer_leave", ViewerID: strings.Repeat("v", 100)}, false) {
		t.Fatal("a leave frame was queued past the bound")
	}
	if feed.push(relayViewerFrame{Type: "viewer_join", ViewerID: "v2"}, false) {
		t.Fatal("a broken feed queued another frame")
	}
	if frames, broken := feed.take(); !broken || len(frames) != 0 {
		t.Fatalf("take after overflow = %d frames broken=%v, want a broken, emptied feed", len(frames), broken)
	}
}
