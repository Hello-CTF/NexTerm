package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/coder/websocket"
)

type fakeHoldCall struct {
	userID, deviceID, name, durableID string
}

// fakeDeviceHolder stands in for production.DeviceTerminalHolder: instead of recovering a durable device terminal it
// opens a local shell tab under the durable ID, owned by the requesting account (or by tabOwner), and its release
// closes that tab, as releasing a hold the server recovered drops the server's record.
type fakeDeviceHolder struct {
	manager  *session.Manager
	released chan string

	mu       sync.Mutex
	calls    []fakeHoldCall
	err      error
	tabOwner string
	// dead makes DeviceTerminalLive report the held terminal's session stopped; outstanding counts unreleased holds
	// per terminal, and the tab closes with the last one, as release(true) drops the server's record.
	dead        bool
	outstanding map[string]int
}

func (h *fakeDeviceHolder) DeviceTerminalLive(string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.dead
}

func (h *fakeDeviceHolder) HoldDeviceTerminal(_ context.Context, userID, deviceID, name, durableID string) (func(), error) {
	h.mu.Lock()
	h.calls = append(h.calls, fakeHoldCall{userID: userID, deviceID: deviceID, name: name, durableID: durableID})
	err, owner := h.err, h.tabOwner
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if owner == "" {
		owner = userID
	}
	if _, err := h.manager.Tab(durableID); errors.Is(err, session.ErrTabNotFound) {
		ctx := ipc.WithUserID(context.Background(), owner)
		connected, err := h.manager.Connect(ctx, session.Asset{ID: "device/" + deviceID, Kind: session.KindLocal})
		if err != nil {
			return nil, err
		}
		if _, err := h.manager.OpenTab(ctx, session.OpenTabOptions{
			TabID: durableID, SessionID: connected.ID, Detached: true, Cols: 80, Rows: 24,
		}); err != nil {
			return nil, err
		}
	}
	h.mu.Lock()
	if h.outstanding == nil {
		h.outstanding = make(map[string]int)
	}
	h.outstanding[durableID]++
	h.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			h.outstanding[durableID]--
			last := h.outstanding[durableID] == 0
			h.mu.Unlock()
			if last {
				_ = h.manager.CloseTab(durableID)
			}
			h.released <- durableID
		})
	}, nil
}

func (h *fakeDeviceHolder) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func (h *fakeDeviceHolder) lastCall() fakeHoldCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[len(h.calls)-1]
}

func (h *fakeDeviceHolder) set(err error, tabOwner string) {
	h.mu.Lock()
	h.err, h.tabOwner = err, tabOwner
	h.mu.Unlock()
}

func (h *fakeDeviceHolder) awaitRelease(t *testing.T, tabID string) {
	t.Helper()
	select {
	case released := <-h.released:
		if released != tabID {
			t.Fatalf("released %s, want %s", released, tabID)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("hold of %s was not released", tabID)
	}
}

func (h *fakeDeviceHolder) requireNoRelease(t *testing.T) {
	t.Helper()
	select {
	case released := <-h.released:
		t.Fatalf("hold of %s released unexpectedly", released)
	default:
	}
}

type devicePreviewFixture struct {
	*previewFixture
	holder  *fakeDeviceHolder
	aliceID string
	alice   *accountTestSession
	bob     *accountTestSession
}

func newDevicePreviewFixture(t *testing.T) *devicePreviewFixture {
	t.Helper()
	holder := &fakeDeviceHolder{released: make(chan string, 16)}
	f := newPreviewFixture(t, func(config *Config) {
		holder.manager = config.Spectator.(*session.Manager)
		config.DeviceTerminals = holder
	})
	aliceID := f.createUser(t, "alice")
	f.createUser(t, "bob")
	return &devicePreviewFixture{
		previewFixture: f, holder: holder, aliceID: aliceID,
		alice: f.login(t, "alice", "password-alice"), bob: f.login(t, "bob", "password-bob"),
	}
}

func (f *devicePreviewFixture) createDeviceLink(t *testing.T, tabID string, write bool, ttlMS int64) accountCall {
	t.Helper()
	return f.call(t, http.MethodPost, "/share/previews", map[string]any{
		"session_id": tabID, "device_id": "dev-1", "device_name": "build-box", "ttl_ms": ttlMS, "write": write,
	}, f.alice, f.alice.csrf, nil)
}

func (f *devicePreviewFixture) mustCreateDeviceLink(t *testing.T, tabID string, write bool) (string, string) {
	t.Helper()
	call := f.createDeviceLink(t, tabID, write, 3_600_000)
	if call.status != http.StatusOK {
		t.Fatalf("device link create = %d %v", call.status, call.body)
	}
	if call.body["device_id"] != "dev-1" || call.body["session_id"] != tabID {
		t.Fatalf("device link create body = %v, want device dev-1 and session %s", call.body, tabID)
	}
	linkID, _ := call.body["id"].(string)
	token, _ := call.body["token"].(string)
	return linkID, token
}

func (f *devicePreviewFixture) revoke(t *testing.T, linkID string) {
	t.Helper()
	if call := f.call(t, http.MethodPost, "/share/previews/"+linkID+"/revoke", nil, f.alice, f.alice.csrf, nil); call.status != http.StatusOK {
		t.Fatalf("revoke = %d %v", call.status, call.body)
	}
}

func (f *devicePreviewFixture) dialOwner(t *testing.T, session *accountTestSession, tabID string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/share/previews/device-owner?session_id="+tabID,
		&websocket.DialOptions{HTTPHeader: remoteFeedHeaders(session)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func ownerStateViewers(frame map[string]any) []any {
	viewers, _ := frame["viewers"].([]any)
	return viewers
}

func TestDevicePreviewLinkHoldFollowsItsLiveLinks(t *testing.T) {
	f := newDevicePreviewFixture(t)
	tabID := ids.New()

	firstID, _ := f.mustCreateDeviceLink(t, tabID, false)
	if call := f.holder.lastCall(); call != (fakeHoldCall{userID: f.aliceID, deviceID: "dev-1", name: "build-box", durableID: tabID}) {
		t.Fatalf("hold call = %+v", call)
	}
	if !f.server.deviceHolds.held(tabID, f.aliceID) {
		t.Fatal("server does not record the hold")
	}
	if owner, err := f.manager.TabOwner(tabID); err != nil || owner != f.aliceID {
		t.Fatalf("held tab owner = %q, %v", owner, err)
	}
	secondID, _ := f.mustCreateDeviceLink(t, tabID, true)
	if calls := f.holder.callCount(); calls != 1 {
		t.Fatalf("a second link on a held terminal attached again: %d hold calls", calls)
	}

	list := f.call(t, http.MethodGet, "/share/previews", nil, f.alice, "", nil)
	links, _ := list.body["links"].([]any)
	if list.status != http.StatusOK || len(links) != 2 {
		t.Fatalf("list = %d %v", list.status, list.body)
	}
	for _, raw := range links {
		if row := raw.(map[string]any); row["device_id"] != "dev-1" {
			t.Fatalf("listed link = %v, want device dev-1", row)
		}
	}

	// Another account cannot revoke the link or drop the hold.
	if call := f.call(t, http.MethodPost, "/share/previews/"+firstID+"/revoke", nil, f.bob, f.bob.csrf, nil); call.status != http.StatusForbidden {
		t.Fatalf("non-owner revoke = %d, want 403", call.status)
	}
	f.revoke(t, firstID)
	f.holder.requireNoRelease(t)
	if !f.server.deviceHolds.held(tabID, f.aliceID) {
		t.Fatal("hold dropped while another live link names the terminal")
	}
	f.revoke(t, secondID)
	f.holder.awaitRelease(t, tabID)
	if f.server.deviceHolds.held(tabID, f.aliceID) {
		t.Fatal("hold kept after its last link was revoked")
	}
}

func TestDevicePreviewLinkReleasesTheHoldWhenItsLinksExpire(t *testing.T) {
	f := newDevicePreviewFixture(t)
	tabID := ids.New()
	f.mustCreateDeviceLink(t, tabID, false)

	f.server.releaseUnlinkedHold(context.Background(), tabID)
	f.holder.requireNoRelease(t)
	if _, err := f.db.ExecContext(context.Background(), "UPDATE share_preview_link SET expires_at = ?", time.Now().UnixMilli()-1000); err != nil {
		t.Fatal(err)
	}
	f.server.releaseUnlinkedHold(context.Background(), tabID)
	f.holder.awaitRelease(t, tabID)
	if f.server.deviceHolds.held(tabID, f.aliceID) {
		t.Fatal("hold kept after its links expired")
	}
}

func TestDevicePreviewLinkCreateFailures(t *testing.T) {
	f := newDevicePreviewFixture(t)
	for _, test := range []struct {
		err    error
		status int
	}{
		{session.ErrTabNotFound, http.StatusNotFound},
		{session.ErrForbidden, http.StatusForbidden},
		{session.ErrTabOpenElsewhere, http.StatusForbidden},
		{session.ErrDisconnected, http.StatusServiceUnavailable},
		{context.DeadlineExceeded, http.StatusServiceUnavailable},
	} {
		f.holder.set(test.err, "")
		if call := f.createDeviceLink(t, ids.New(), false, 3_600_000); call.status != test.status {
			t.Fatalf("hold error %v: create = %d %v, want %d", test.err, call.status, call.body, test.status)
		}
	}

	// A terminal the holder found under another account is refused and its hold released.
	f.holder.set(nil, "someone-else")
	tabID := ids.New()
	if call := f.createDeviceLink(t, tabID, false, 3_600_000); call.status != http.StatusForbidden {
		t.Fatalf("create on another account's terminal = %d %v, want 403", call.status, call.body)
	}
	f.holder.awaitRelease(t, tabID)
	f.holder.set(nil, "")

	// A TTL the link insert would refuse is rejected before the device is dialed.
	calls := f.holder.callCount()
	if call := f.createDeviceLink(t, ids.New(), false, 1_000); call.status != http.StatusBadRequest {
		t.Fatalf("create with a short TTL = %d %v, want 400", call.status, call.body)
	}
	if got := f.holder.callCount(); got != calls {
		t.Fatalf("hold calls after a short TTL = %d, want %d (no device dial)", got, calls)
	}

	if call := f.call(t, http.MethodPost, "/share/previews", map[string]any{"device_id": "dev-1"}, f.alice, f.alice.csrf, nil); call.status != http.StatusBadRequest {
		t.Fatalf("create without a terminal = %d, want 400", call.status)
	}
	list := f.call(t, http.MethodGet, "/share/previews", nil, f.alice, "", nil)
	if links, _ := list.body["links"].([]any); len(links) != 0 {
		t.Fatalf("failed creates left links: %v", list.body)
	}
}

func TestDevicePreviewLinkRefusedWithoutAHolder(t *testing.T) {
	f := newPreviewFixture(t)
	f.createUser(t, "alice")
	alice := f.login(t, "alice", "password-alice")
	call := f.call(t, http.MethodPost, "/share/previews", map[string]any{"session_id": ids.New(), "device_id": "dev-1"}, alice, alice.csrf, nil)
	if call.status != http.StatusBadRequest {
		t.Fatalf("device create without a holder = %d %v, want 400", call.status, call.body)
	}
}

// TestDevicePreviewViewerReattachesAfterTheHoldWasLost pins the restart path: the server lost its hold and its tab (as
// after a restart), and a viewer of a still-valid link makes the server hold the terminal again before it subscribes.
func TestDevicePreviewViewerReattachesAfterTheHoldWasLost(t *testing.T) {
	f := newDevicePreviewFixture(t)
	tabID := ids.New()
	_, token := f.mustCreateDeviceLink(t, tabID, false)
	f.server.releaseAllDeviceHolds()
	f.holder.awaitRelease(t, tabID)
	if _, err := f.manager.Tab(tabID); !errors.Is(err, session.ErrTabNotFound) {
		t.Fatalf("tab after the hold was lost = %v, want ErrTabNotFound", err)
	}

	conn := dialPreviewViewer(t, f.http.URL, token)
	ready := readPreviewJSON(t, conn, 10*time.Second)
	if ready["type"] != "ready" || ready["session_id"] != tabID {
		t.Fatalf("ready frame = %v", ready)
	}
	if calls := f.holder.callCount(); calls != 2 {
		t.Fatalf("hold calls = %d, want the viewer to attach again", calls)
	}
	if call := f.holder.lastCall(); call.userID != f.aliceID || call.deviceID != "dev-1" || call.durableID != tabID {
		t.Fatalf("re-attach call = %+v", call)
	}
	if !f.server.deviceHolds.held(tabID, f.aliceID) {
		t.Fatal("viewer connect did not restore the hold")
	}

	// A device that stays unreachable ends the viewer with an offline error.
	f.server.releaseAllDeviceHolds()
	f.holder.awaitRelease(t, tabID)
	f.holder.set(session.ErrDisconnected, "")
	expectPreviewError(t, dialPreviewViewer(t, f.http.URL, token), "offline", 10*time.Second)
}

func TestDevicePreviewOwnerChannelMirrorsAndControlsTheHeldTab(t *testing.T) {
	f := newDevicePreviewFixture(t)
	tabID := ids.New()
	_, token := f.mustCreateDeviceLink(t, tabID, true)
	viewer, viewerID := dialPreviewReady(t, f.previewFixture, token)
	writePreviewInput(t, viewer, "echo guest-device-1\r")
	if control := awaitPreviewControl(t, viewer, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("control frame = %v, want guest", control)
	}

	owner := f.dialOwner(t, f.alice, tabID)
	state := awaitFeedFrame(t, owner, "state", func(frame map[string]any) bool {
		return frame["held"] == true && frame["guest_control"] != ""
	})
	if viewers := ownerStateViewers(state); len(viewers) != 1 || viewers[0].(map[string]any)["id"] != viewerID {
		t.Fatalf("owner state = %v, want viewer %s", state, viewerID)
	}

	// The owner typing on the desktop takes control from the guest.
	writeFeedJSON(t, owner, map[string]any{"type": "owner_input"})
	awaitFeedFrame(t, owner, "state", func(frame map[string]any) bool { return frame["guest_control"] == "" })
	if guest := previewTabGuestControl(t, f.previewFixture, tabID); guest != "" {
		t.Fatalf("guest control after owner input = %q", guest)
	}
	writePreviewInput(t, viewer, "echo denied-device-1\r")
	if control := awaitPreviewControl(t, viewer, 10*time.Second); control["state"] != "owner" {
		t.Fatalf("control frame = %v, want owner right after the owner typed", control)
	}

	before := time.Now().UnixMilli()
	writeFeedJSON(t, owner, map[string]any{"type": "take_back"})
	awaitFeedFrame(t, owner, "state", func(frame map[string]any) bool {
		blocked, _ := frame["guest_blocked_until"].(float64)
		return int64(blocked) > before
	})

	writeFeedJSON(t, owner, map[string]any{"type": "kick", "viewer_id": viewerID})
	expectPreviewError(t, viewer, "kicked", 10*time.Second)
	awaitFeedFrame(t, owner, "state", func(frame map[string]any) bool { return len(ownerStateViewers(frame)) == 0 })
}

func TestDevicePreviewOwnerChannelRefusesOtherAccounts(t *testing.T) {
	f := newDevicePreviewFixture(t)
	tabID := ids.New()
	_, token := f.mustCreateDeviceLink(t, tabID, true)
	viewer, viewerID := dialPreviewReady(t, f.previewFixture, token)
	writePreviewInput(t, viewer, "echo guest-device-2\r")
	if control := awaitPreviewControl(t, viewer, 10*time.Second); control["state"] != "guest" {
		t.Fatalf("control frame = %v, want guest", control)
	}
	guest := previewTabGuestControl(t, f.previewFixture, tabID)

	intruder := f.dialOwner(t, f.bob, tabID)
	state := awaitFeedFrame(t, intruder, "state", nil)
	if state["held"] != false || len(ownerStateViewers(state)) != 0 || state["guest_control"] != "" {
		t.Fatalf("another account's state = %v, want nothing held", state)
	}
	writeFeedJSON(t, intruder, map[string]any{"type": "owner_input"})
	writeFeedJSON(t, intruder, map[string]any{"type": "take_back"})
	writeFeedJSON(t, intruder, map[string]any{"type": "kick", "viewer_id": viewerID})
	// The server reads the frames in order and handles each before reading on, so the pong to a later ping proves
	// the actions above were handled.
	pingCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	readCtx := intruder.CloseRead(pingCtx)
	if err := intruder.Ping(readCtx); err != nil {
		t.Fatal(err)
	}
	if got := previewTabGuestControl(t, f.previewFixture, tabID); got != guest {
		t.Fatalf("guest control = %q after another account's actions, want %q", got, guest)
	}
	tab, err := f.manager.Tab(tabID)
	if err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.Viewers != 1 {
		t.Fatalf("viewers = %d after another account's kick, want 1", info.Viewers)
	}
	if preview, err := f.manager.PreviewState(tabID); err != nil || preview.GuestBlockedUntil != 0 {
		t.Fatalf("preview state = %+v, %v; want no take-back block", preview, err)
	}

	// The owner of a terminal the server does not hold is told so.
	unheld := f.dialOwner(t, f.alice, ids.New())
	if state := awaitFeedFrame(t, unheld, "state", nil); state["held"] != false {
		t.Fatalf("state of an unheld terminal = %v, want held false", state)
	}
}

func TestDevicePreviewViewerReattachesWhenTheHeldSessionStopped(t *testing.T) {
	f := newDevicePreviewFixture(t)
	tabID := ids.New()
	_, token := f.mustCreateDeviceLink(t, tabID, false)
	// The account disconnected the device session the hold sits on: the next viewer must not attach to the dead tab.
	f.holder.mu.Lock()
	f.holder.dead = true
	f.holder.mu.Unlock()
	conn := dialPreviewViewer(t, f.http.URL, token)
	ready := readPreviewJSON(t, conn, 10*time.Second)
	if ready["type"] != "ready" || ready["session_id"] != tabID {
		t.Fatalf("ready frame = %v", ready)
	}
	f.holder.awaitRelease(t, tabID)
	if calls := f.holder.callCount(); calls != 2 {
		t.Fatalf("hold calls = %d, want the viewer to attach again", calls)
	}
	if !f.server.deviceHolds.held(tabID, f.aliceID) {
		t.Fatal("viewer connect did not restore the hold")
	}
}
