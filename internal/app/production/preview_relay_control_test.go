//go:build darwin || linux

package production

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/coder/websocket"
)

// relayTabObserver reads a local tab's output through its own spectator channel.
type relayTabObserver struct {
	receiver *hub.Receiver
	output   strings.Builder
}

func observeRelayTab(t *testing.T, sessions *session.Manager, tabID string) *relayTabObserver {
	t.Helper()
	channel := "observer-" + ids.New()
	if _, err := sessions.AttachSpectator(context.Background(), tabID, session.SpectateOptions{ChannelID: channel, ClientID: "observer"}); err != nil {
		t.Fatal(err)
	}
	receiver, err := sessions.Bind(channel)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = receiver.Close() })
	return &relayTabObserver{receiver: receiver}
}

// await reads output until want appears and fails if forbidden showed up first. Input is written to the PTY in the order
// the relay handles it, so a refused frame sent before an admitted one would have echoed before it.
func (o *relayTabObserver) await(t *testing.T, want string, forbidden ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for !strings.Contains(o.output.String(), want) {
		frame, err := o.receiver.Next(ctx)
		if err != nil {
			t.Fatalf("waiting for %q in tab output %q: %v", want, o.output.String(), err)
		}
		_ = o.receiver.Ack(frame.Sequence)
		if frame.Kind == hub.FrameBinary {
			o.output.Write(frame.Data)
		}
	}
	for _, bad := range forbidden {
		if strings.Contains(o.output.String(), bad) {
			t.Fatalf("refused input %q reached the tab: %q", bad, o.output.String())
		}
	}
}

func relayInputFrame(linkID, viewerID, data string) map[string]any {
	return map[string]any{"type": "input", "link_id": linkID, "viewer_id": viewerID, "data": base64.StdEncoding.EncodeToString([]byte(data))}
}

// relayFeedText decodes a text frame the relay wrote to the feed.
func relayFeedText(write relayTestWrite) map[string]any {
	if write.typ != websocket.MessageText {
		return nil
	}
	var decoded map[string]any
	if json.Unmarshal(write.data, &decoded) != nil {
		return nil
	}
	return decoded
}

// awaitFeedText waits for a text frame from the relay that matches, starting at index from, and returns its index.
func awaitFeedText(t *testing.T, feed *relayTestFeed, from int, match func(map[string]any) bool) (int, map[string]any) {
	t.Helper()
	index := feed.waitWrite(t, from, func(write relayTestWrite) bool {
		decoded := relayFeedText(write)
		return decoded != nil && match(decoded)
	})
	return index, relayFeedText(feed.writeAt(index))
}

func isRelayControl(viewerID, state string, reply bool) func(map[string]any) bool {
	return func(frame map[string]any) bool {
		isReply, _ := frame["reply"].(bool)
		return frame["type"] == "control" && frame["viewer_id"] == viewerID && frame["state"] == state && isReply == reply
	}
}

func newControlRelay(t *testing.T, write bool) (*previewRelayManager, *session.Manager, *relayTestRemote, *relayTestClock, *relayTestFeed, session.TabInfo, *previewShareCreateResult) {
	t.Helper()
	manager, sessions, remote, clock := newRelayTestRigWithClock(t)
	remote.input = true
	feed := newRelayTestFeed(1 << 30)
	manager.dialFeed = func(_ context.Context, _ string, input bool) (previewRelayFeed, error) {
		if !input {
			t.Error("relay dialed without input against a server that advertised it")
		}
		return feed, nil
	}
	tab := openRelayTestTab(t, sessions)
	result, err := manager.Create(context.Background(), tab.ID, 3_600_000, write)
	if err != nil {
		t.Fatal(err)
	}
	if result.Write != write || !result.CanWrite {
		t.Fatalf("create result = %+v, want write %v canWrite true", result, write)
	}
	return manager, sessions, remote, clock, feed, tab, result
}

// joinRelayViewer announces a viewer and waits until the relay forwards the first frame the local tab sends it.
func joinRelayViewer(t *testing.T, feed *relayTestFeed, viewerID string, ordinal int) {
	t.Helper()
	feed.serve(t, map[string]any{"type": "viewer_join", "viewer_id": viewerID, "name": "guest", "ordinal": ordinal})
	awaitFeedText(t, feed, 0, func(frame map[string]any) bool {
		return frame["type"] == "presence" && frame["viewer_id"] == viewerID
	})
}

// TestPreviewRelayEnforcesInput pins the desktop's own checks on relayed input: a frame for another link, from a viewer
// that never joined or larger than the cap never reaches the PTY, and admitted input does, with a guest reply.
func TestPreviewRelayEnforcesInput(t *testing.T) {
	_, sessions, _, _, feed, tab, _ := newControlRelay(t, true)
	observer := observeRelayTab(t, sessions, tab.ID)
	joinRelayViewer(t, feed, "v1", 1)

	feed.serve(t, relayInputFrame("link-other", "v1", "echo bad-link\n"))
	feed.serve(t, relayInputFrame("link-1", "ghost", "echo bad-viewer\n"))
	feed.serve(t, relayInputFrame("link-1", "v1", "echo bad-big "+strings.Repeat("x", previewRelayInputMax)+"\n"))
	feed.serve(t, relayInputFrame("link-1", "v1", "echo good-one\n"))
	observer.await(t, "good-one", "bad-link", "bad-viewer", "bad-big")
	awaitFeedText(t, feed, 0, isRelayControl("v1", "guest", true))
}

// TestPreviewRelayReadOnlyRefusesInput pins that a relay created read-only never writes, whatever the server forwards.
func TestPreviewRelayReadOnlyRefusesInput(t *testing.T) {
	_, sessions, _, _, feed, tab, _ := newControlRelay(t, false)
	observer := observeRelayTab(t, sessions, tab.ID)
	joinRelayViewer(t, feed, "v1", 1)
	feed.serve(t, relayInputFrame("link-1", "v1", "echo bad-readonly\n"))
	feed.serve(t, map[string]any{"type": "fit_me", "viewer_id": "v1", "cols": 50, "rows": 20})
	// The read loop handles frames in order; the join after them proves they were handled.
	joinRelayViewer(t, feed, "v2", 2)
	if err := sessions.Write(context.Background(), tab.ID, "owner", []byte("echo owner-mark\n")); err != nil {
		t.Fatal(err)
	}
	observer.await(t, "owner-mark", "bad-readonly")
	if info := mustRelayTab(t, sessions, tab.ID); info.GuestControl != "" || info.Cols != 80 {
		t.Fatalf("read-only relay let a viewer control the tab: %+v", info)
	}
}

// TestPreviewRelayRefusesAfterDeadline pins the local deadline: with the server reporting no expiry, input stops being
// admitted once the requested TTL has passed on the desktop's clock.
func TestPreviewRelayRefusesAfterDeadline(t *testing.T) {
	manager, sessions, remote, clock := newRelayTestRigWithClock(t)
	remote.input, remote.zeroExpiry = true, true
	feed := newRelayTestFeed(1 << 30)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return feed, nil }
	tab := openRelayTestTab(t, sessions)
	if _, err := manager.Create(context.Background(), tab.ID, 60_000, true); err != nil {
		t.Fatal(err)
	}
	observer := observeRelayTab(t, sessions, tab.ID)
	joinRelayViewer(t, feed, "v1", 1)
	clock.Advance(61 * time.Second)
	feed.serve(t, relayInputFrame("link-1", "v1", "echo bad-expired\n"))
	joinRelayViewer(t, feed, "v2", 2)
	if err := sessions.Write(context.Background(), tab.ID, "owner", []byte("echo owner-mark\n")); err != nil {
		t.Fatal(err)
	}
	observer.await(t, "owner-mark", "bad-expired")
}

// TestPreviewRelayRevokedFrameStopsInput pins the server's revoked notice: input after it is refused at once, and the
// relay retires (shell deleted, viewers released).
func TestPreviewRelayRevokedFrameStopsInput(t *testing.T) {
	manager, sessions, remote, _, feed, tab, result := newControlRelay(t, true)
	observer := observeRelayTab(t, sessions, tab.ID)
	joinRelayViewer(t, feed, "v1", 1)
	feed.serve(t, map[string]any{"type": "revoked", "link_id": "link-1"})
	feed.serve(t, relayInputFrame("link-1", "v1", "echo bad-revoked\n"))
	waitRelayDeleted(t, remote, result.SessionID)
	if err := sessions.Write(context.Background(), tab.ID, "owner", []byte("echo owner-mark\n")); err != nil {
		t.Fatal(err)
	}
	observer.await(t, "owner-mark", "bad-revoked")
	if relayViewerListed(sessions, tab.ID, "v1") {
		t.Fatal("relayed viewer still listed after the relay retired")
	}
	if active := manager.Active(context.Background(), tab.ID); active.SessionID != "" {
		t.Fatalf("active after revoke = %+v", active)
	}
}

// TestPreviewRelayOwnerControls pins the arbitration on the desktop for relayed guests: owner input preempts the guest
// (pushed state owner), take-back pushes revoked and turns the guest's next write back with a revoked reply, and a kick
// from the owner reaches the server as a kick frame.
func TestPreviewRelayOwnerControls(t *testing.T) {
	_, sessions, _, _, feed, tab, _ := newControlRelay(t, true)
	joinRelayViewer(t, feed, "v1", 1)
	feed.serve(t, relayInputFrame("link-1", "v1", "x"))
	at, _ := awaitFeedText(t, feed, 0, isRelayControl("v1", "guest", true))
	if info := mustRelayTab(t, sessions, tab.ID); info.GuestControl != "preview-link-1-v1" {
		t.Fatalf("guest control = %q", info.GuestControl)
	}

	if err := sessions.Write(context.Background(), tab.ID, "owner", []byte("y")); err != nil {
		t.Fatal(err)
	}
	at, _ = awaitFeedText(t, feed, at, isRelayControl("v1", "owner", false))

	if err := sessions.TakeBackGuest(tab.ID); err != nil {
		t.Fatal(err)
	}
	at, revoked := awaitFeedText(t, feed, at, isRelayControl("v1", "revoked", false))
	if until, _ := revoked["until"].(float64); until <= 0 {
		t.Fatalf("revoked frame = %v, want until", revoked)
	}
	// The cooldown lasts 30 seconds, so the refusal is not a race with the clock.
	feed.serve(t, relayInputFrame("link-1", "v1", "z"))
	at, _ = awaitFeedText(t, feed, at, isRelayControl("v1", "revoked", true))

	if err := sessions.KickViewer(tab.ID, "v1"); err != nil {
		t.Fatal(err)
	}
	awaitFeedText(t, feed, at, func(frame map[string]any) bool { return frame["type"] == "kick" && frame["viewer_id"] == "v1" })
	if relayViewerListed(sessions, tab.ID, "v1") {
		t.Fatal("kicked viewer still listed")
	}
}

// TestPreviewRelayFeedDropReleasesGuests pins feed loss: the controlling relayed guest loses control and every relayed
// viewer is removed, and the viewers the server replays on the new feed are registered again.
func TestPreviewRelayFeedDropReleasesGuests(t *testing.T) {
	manager, sessions, remote, _ := newRelayTestRigWithClock(t)
	remote.input = true
	first, second := newRelayTestFeed(1<<30), newRelayTestFeed(1<<30)
	dialed := make(chan struct{}, 2)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) {
		dialed <- struct{}{}
		if len(dialed) == 1 {
			return first, nil
		}
		return second, nil
	}
	tab := openRelayTestTab(t, sessions)
	if _, err := manager.Create(context.Background(), tab.ID, 3_600_000, true); err != nil {
		t.Fatal(err)
	}
	joinRelayViewer(t, first, "v1", 1)
	first.serve(t, relayInputFrame("link-1", "v1", "x"))
	awaitFeedText(t, first, 0, isRelayControl("v1", "guest", true))

	_ = first.CloseNow()
	joinRelayViewer(t, second, "v1", 1)
	if info := mustRelayTab(t, sessions, tab.ID); info.GuestControl != "" {
		t.Fatalf("guest kept control across a feed drop: %q", info.GuestControl)
	}
	if !relayViewerListed(sessions, tab.ID, "v1") {
		t.Fatal("replayed viewer not registered again")
	}
}

// TestPreviewRelayOldServerStaysReadOnly pins a desktop facing a server without relayed control: it dials without
// input, a requested write yields a read-only link reported as such, and the menu learns canWrite false.
func TestPreviewRelayOldServerStaysReadOnly(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	if active := manager.Active(context.Background(), "no-tab"); !active.CanWrite {
		t.Fatalf("active before any create = %+v, want canWrite (server not asked yet)", active)
	}
	feed := newRelayTestFeed(1 << 30)
	manager.dialFeed = func(_ context.Context, _ string, input bool) (previewRelayFeed, error) {
		if input {
			t.Error("relay declared input to a server that did not advertise it")
		}
		return feed, nil
	}
	tab := openRelayTestTab(t, sessions)
	result, err := manager.Create(context.Background(), tab.ID, 3_600_000, true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Write || result.CanWrite {
		t.Fatalf("create against an old server = %+v, want a read-only link", result)
	}
	links, _ := remote.ListPreviewLinks(context.Background())
	if len(links.Links) != 1 || links.Links[0].Permission != "read" {
		t.Fatalf("links = %+v, want one read-only link", links.Links)
	}
	if active := manager.Active(context.Background(), tab.ID); active.CanWrite {
		t.Fatalf("active = %+v, want canWrite false", active)
	}
	if active := manager.Active(context.Background(), "other-tab"); active.CanWrite {
		t.Fatalf("active without relay after an old server answered = %+v, want canWrite false", active)
	}
	// The same request again is the same effective link, not a replacement.
	again, err := manager.Create(context.Background(), tab.ID, 3_600_000, true)
	if err != nil {
		t.Fatal(err)
	}
	if *again != *result {
		t.Fatalf("repeated create = %+v, want %+v", again, result)
	}
}

// TestPreviewRelayCreateReplacesOnWriteChange pins the reuse key: asking for control on a tab with a read-only relay
// replaces its link, and the same request again reuses it.
func TestPreviewRelayCreateReplacesOnWriteChange(t *testing.T) {
	manager, _, remote, _, _, tab, first := newControlRelay(t, false)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return newRelayTestFeed(1 << 30), nil }
	second, err := manager.Create(context.Background(), tab.ID, 3_600_000, true)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Write {
		t.Fatalf("second = %+v, want a writable link", second)
	}
	assertRelayReplaced(t, manager, remote, tab.ID, first, second)
	third, err := manager.Create(context.Background(), tab.ID, 3_600_000, true)
	if err != nil {
		t.Fatal(err)
	}
	if *third != *second {
		t.Fatalf("third = %+v, want reuse of %+v", third, second)
	}
}

func mustRelayTab(t *testing.T, sessions *session.Manager, tabID string) session.TabInfo {
	t.Helper()
	tab, err := sessions.Tab(tabID)
	if err != nil {
		t.Fatal(err)
	}
	return tab.Info()
}

// relayViewerListed reports whether the local tab lists the relayed viewer.
func relayViewerListed(sessions *session.Manager, tabID, viewerID string) bool {
	_, ok := sessions.PreviewViewer(tabID, "preview-link-1-"+viewerID)
	return ok
}

func activeRelay(t *testing.T, manager *previewRelayManager, tabID string) *previewRelay {
	t.Helper()
	manager.mu.Lock()
	defer manager.mu.Unlock()
	relay := manager.relays[tabID]
	if relay == nil {
		t.Fatal("no active relay")
	}
	return relay
}

// newRedialRelay is a writable relay whose feed redials from first to second.
func newRedialRelay(t *testing.T) (*previewRelayManager, *session.Manager, session.TabInfo, *relayTestFeed, *relayTestFeed) {
	t.Helper()
	manager, sessions, remote, _ := newRelayTestRigWithClock(t)
	remote.input = true
	first, second := newRelayTestFeed(1<<30), newRelayTestFeed(1<<30)
	dialed := make(chan struct{}, 2)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) {
		dialed <- struct{}{}
		if len(dialed) == 1 {
			return first, nil
		}
		return second, nil
	}
	tab := openRelayTestTab(t, sessions)
	if _, err := manager.Create(context.Background(), tab.ID, 3_600_000, true); err != nil {
		t.Fatal(err)
	}
	return manager, sessions, tab, first, second
}

func isRelayKick(viewerID string) func(map[string]any) bool {
	return func(frame map[string]any) bool { return frame["type"] == "kick" && frame["viewer_id"] == viewerID }
}

// TestPreviewRelayKickSurvivesRedial pins that a kick is never lost to a feed drop: the relay resends it on the new
// feed, and a replayed join for the kicked viewer is refused with the kick again instead of re-admitting it.
func TestPreviewRelayKickSurvivesRedial(t *testing.T) {
	_, sessions, tab, first, second := newRedialRelay(t)
	joinRelayViewer(t, first, "v1", 1)
	if err := sessions.KickViewer(tab.ID, "v1"); err != nil {
		t.Fatal(err)
	}
	awaitFeedText(t, first, 0, isRelayKick("v1"))

	_ = first.CloseNow()
	at, _ := awaitFeedText(t, second, 0, isRelayKick("v1"))
	second.serve(t, map[string]any{"type": "viewer_join", "viewer_id": "v1", "name": "guest", "ordinal": 1})
	awaitFeedText(t, second, at+1, isRelayKick("v1"))
	if relayViewerListed(sessions, tab.ID, "v1") {
		t.Fatal("a replayed join re-admitted the kicked viewer")
	}
}

// TestPreviewRelayOverflowForcesResync pins that a frame the outbox cannot take is not dropped silently: the feed is
// redialed, and the viewers the server replays are registered afresh, so their control and presence are sent again.
func TestPreviewRelayOverflowForcesResync(t *testing.T) {
	manager, sessions, tab, first, second := newRedialRelay(t)
	joinRelayViewer(t, first, "v1", 1)
	relay := activeRelay(t, manager, tab.ID)
	relay.queue(relay.gen.Load(), make([]byte, previewRelayOutboxBytes+1))
	joinRelayViewer(t, second, "v1", 1)
	awaitFeedText(t, second, 0, isRelayControl("v1", "owner", false))
	if !relayViewerListed(sessions, tab.ID, "v1") {
		t.Fatal("replayed viewer not registered after the resync")
	}
}

// TestRelayOutboxLanes pins the outbox bound: a frame past it is refused, and kicks queue apart, go out first and
// survive the clear of a dropped feed.
func TestRelayOutboxLanes(t *testing.T) {
	var outbox relayOutbox
	if !outbox.push([]byte("control")) {
		t.Fatal("a small frame was refused")
	}
	if outbox.push(make([]byte, previewRelayOutboxBytes)) {
		t.Fatal("a frame past the bound was queued")
	}
	outbox.pushPriority([]byte("kick"))
	if got := string(outbox.pop()); got != "kick" {
		t.Fatalf("first frame = %q, want the kick", got)
	}
	outbox.pushPriority([]byte("kick-2"))
	outbox.clear()
	if got := string(outbox.pop()); got != "kick-2" {
		t.Fatalf("after clear = %q, want the kick kept", got)
	}
	if got := outbox.pop(); got != nil {
		t.Fatalf("after clear = %q, want nothing else", got)
	}
}

// TestPreviewRelayAnswersUnreachableInput pins that relayed input reaching no local arbitration is answered: input from
// a viewer the relay never registered, and input from a viewer the tab already removed while the relay still maps it
// (a kick racing its input), get an offline reply and take no control.
func TestPreviewRelayAnswersUnreachableInput(t *testing.T) {
	manager, sessions, _, _, feed, tab, _ := newControlRelay(t, true)
	observer := observeRelayTab(t, sessions, tab.ID)
	feed.serve(t, relayInputFrame("link-1", "ghost", "echo bad-ghost\n"))
	awaitFeedText(t, feed, 0, isRelayControl("ghost", "offline", true))

	relay := activeRelay(t, manager, tab.ID)
	relay.viewersMu.Lock()
	relay.viewers["v2"] = "preview-link-1-v2"
	relay.viewersMu.Unlock()
	feed.serve(t, relayInputFrame("link-1", "v2", "echo bad-removed\n"))
	awaitFeedText(t, feed, 0, isRelayControl("v2", "offline", true))
	if info := mustRelayTab(t, sessions, tab.ID); info.GuestControl != "" {
		t.Fatalf("guest control = %q after input from a removed viewer", info.GuestControl)
	}

	joinRelayViewer(t, feed, "v1", 1)
	feed.serve(t, relayInputFrame("link-1", "v1", "echo good-one\n"))
	observer.await(t, "good-one", "bad-ghost", "bad-removed")
}
