//go:build darwin || linux

package production

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/session"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/local"
	"github.com/coder/websocket"
)

// relayTestClock is the manual clock shared by the fake remote (link expiry) and the manager (expiry judgement).
type relayTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *relayTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *relayTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// relayTestRemote is the in-memory implementation of previewRelayRemote: it records shell creation/link creation/deletion,
// and feed dialing is injected by tests via dialFeed with scripted fake connections. Shell ids come from a monotonic
// counter so a replacement shell never reuses a deleted shell's id (and token).
type relayTestRemote struct {
	mu         sync.Mutex
	clock      *relayTestClock
	shells     map[string]bool
	shellSeq   int
	deleted    []string
	links      []syncservice.RemotePreviewLink
	base       string
	createErr  error
	previewErr error
	listErr    error
	deleteSig  chan string
	// input makes shell creates advertise relayed control, like a server with stage C1; zeroExpiry makes links report
	// no expiry, leaving the relay's local deadline as the only bound.
	input      bool
	zeroExpiry bool
	// Device links: deviceErr fails device creates, deviceNoEcho answers without device_id; deviceCreates records the
	// requests and revoked the links revoked through RevokePreviewLink.
	deviceErr     error
	deviceNoEcho  bool
	deviceCreates []relayTestDeviceCreate
	revoked       []string
}

type relayTestDeviceCreate struct {
	sessionID string
	deviceID  string
	name      string
	ttlMS     int64
	write     bool
}

func newRelayTestRemote(clock *relayTestClock) *relayTestRemote {
	return &relayTestRemote{clock: clock, shells: map[string]bool{}, base: "http://relay.test", deleteSig: make(chan string, 16)}
}

func (r *relayTestRemote) RemoteSessionCreate(_ context.Context, _ string, _ string, cols, rows uint32) (*syncservice.RemoteSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.createErr != nil {
		return nil, r.createErr
	}
	r.shellSeq++
	id := fmt.Sprintf("shell-%d", r.shellSeq)
	r.shells[id] = true
	return &syncservice.RemoteSession{SessionID: id, Cols: cols, Rows: rows, Input: r.input}, nil
}

func (r *relayTestRemote) CreatePreviewLink(_ context.Context, sessionID string, ttlMS int64, write bool) (*syncservice.RemotePreviewLinkCreate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.previewErr != nil {
		return nil, r.previewErr
	}
	now := r.clock.Now()
	permission := "read"
	if write {
		permission = "read_write"
	}
	link := syncservice.RemotePreviewLink{
		ID: fmt.Sprintf("link-%d", len(r.links)+1), SessionID: sessionID, Permission: permission,
		CreatedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Duration(ttlMS) * time.Millisecond).UnixMilli(),
	}
	if r.zeroExpiry {
		link.ExpiresAt = 0
	}
	r.links = append(r.links, link)
	return &syncservice.RemotePreviewLinkCreate{RemotePreviewLink: link, Token: "tok-" + sessionID}, nil
}

func (r *relayTestRemote) ListPreviewLinks(context.Context) (*syncservice.RemotePreviewLinks, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listErr != nil {
		return nil, r.listErr
	}
	return &syncservice.RemotePreviewLinks{Links: append([]syncservice.RemotePreviewLink(nil), r.links...)}, nil
}

// revoke marks a link revoked the way the server's revoke endpoint does: the row stays listed with revoked_at set.
func (r *relayTestRemote) revoke(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index := range r.links {
		if r.links[index].ID == id {
			r.links[index].RevokedAt = r.clock.Now().UnixMilli()
		}
	}
}

func (r *relayTestRemote) setListErr(err error) {
	r.mu.Lock()
	r.listErr = err
	r.mu.Unlock()
}

func (r *relayTestRemote) linkCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.links)
}

func (r *relayTestRemote) RemoteSessionDelete(_ context.Context, id string) (syncservice.RemoteOK, error) {
	r.mu.Lock()
	delete(r.shells, id)
	r.deleted = append(r.deleted, id)
	r.mu.Unlock()
	r.deleteSig <- id
	return syncservice.RemoteOK{OK: true}, nil
}

func (r *relayTestRemote) RemoteSessionFeedDial(context.Context, string, bool) (*websocket.Conn, error) {
	return nil, errors.New("unit tests inject previewRelayManager.dialFeed")
}

func (r *relayTestRemote) ServerBaseURL(context.Context) (string, error) {
	return r.base, nil
}

// CreateDevicePreviewLink fakes a server holding the device terminal: it lists a device link on the durable ID, or
// fails with deviceErr, or (deviceNoEcho) answers like a server that ignored the device fields.
func (r *relayTestRemote) CreateDevicePreviewLink(_ context.Context, sessionID string, ttlMS int64, write bool, deviceID, deviceName string) (*syncservice.RemotePreviewLinkCreate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deviceCreates = append(r.deviceCreates, relayTestDeviceCreate{sessionID: sessionID, deviceID: deviceID, name: deviceName, ttlMS: ttlMS, write: write})
	if r.deviceErr != nil {
		return nil, r.deviceErr
	}
	now := r.clock.Now()
	permission := "read"
	if write {
		permission = "read_write"
	}
	link := syncservice.RemotePreviewLink{
		ID: fmt.Sprintf("link-%d", len(r.links)+1), SessionID: sessionID, Permission: permission,
		CreatedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Duration(ttlMS) * time.Millisecond).UnixMilli(),
	}
	if !r.deviceNoEcho {
		link.DeviceID = deviceID
	}
	r.links = append(r.links, link)
	return &syncservice.RemotePreviewLinkCreate{RemotePreviewLink: link, Token: "tok-" + link.ID}, nil
}

func (r *relayTestRemote) RevokePreviewLink(_ context.Context, id string) (syncservice.RemoteOK, error) {
	r.revoke(id)
	r.mu.Lock()
	r.revoked = append(r.revoked, id)
	r.mu.Unlock()
	return syncservice.RemoteOK{OK: true}, nil
}

func (r *relayTestRemote) PreviewDeviceOwnerDial(context.Context, string) (*websocket.Conn, error) {
	return nil, errors.New("unit tests inject previewRelayManager.dialOwner")
}

func (r *relayTestRemote) shellCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.shells)
}

// relayTestFeed is a scripted fake feed connection: it records all written frames, and writes start failing after failAfter
// successes. Reads return the frames a test sends with serve, and fail once the connection is closed.
type relayTestFeed struct {
	mu        sync.Mutex
	writes    []relayTestWrite
	failed    []relayTestWrite
	succeeded int
	failAfter int
	closeNow  bool
	changed   chan struct{}
	incoming  chan []byte
	closed    chan struct{}
	closeOnce sync.Once
}

type relayTestWrite struct {
	typ  websocket.MessageType
	data []byte
}

func newRelayTestFeed(failAfter int) *relayTestFeed {
	return &relayTestFeed{failAfter: failAfter, changed: make(chan struct{}), incoming: make(chan []byte, 64), closed: make(chan struct{})}
}

// serve queues a server text frame for the relay's read loop.
func (f *relayTestFeed) serve(t *testing.T, frame any) {
	t.Helper()
	payload, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case f.incoming <- payload:
	case <-time.After(5 * time.Second):
		t.Fatal("feed read loop not draining server frames")
	}
}

func (f *relayTestFeed) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case payload := <-f.incoming:
		return websocket.MessageText, payload, nil
	case <-f.closed:
		return 0, nil, errors.New("feed closed")
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

func (f *relayTestFeed) signalLocked() {
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *relayTestFeed) Write(_ context.Context, messageType websocket.MessageType, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closeNow {
		return errors.New("feed closed")
	}
	if f.succeeded >= f.failAfter {
		f.failed = append(f.failed, relayTestWrite{typ: messageType, data: append([]byte(nil), data...)})
		return errors.New("scripted write failure")
	}
	f.succeeded++
	f.writes = append(f.writes, relayTestWrite{typ: messageType, data: append([]byte(nil), data...)})
	f.signalLocked()
	return nil
}

func (f *relayTestFeed) Close(websocket.StatusCode, string) error {
	f.closeOnce.Do(func() { close(f.closed) })
	return nil
}

func (f *relayTestFeed) CloseNow() error {
	f.mu.Lock()
	f.closeNow = true
	f.signalLocked()
	f.mu.Unlock()
	f.closeOnce.Do(func() { close(f.closed) })
	return nil
}

// waitWrite waits for a write frame matching the condition to appear, returning its index (starting from from).
func (f *relayTestFeed) waitWrite(t *testing.T, from int, match func(relayTestWrite) bool) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.mu.Lock()
		for index := from; index < len(f.writes); index++ {
			if match(f.writes[index]) {
				f.mu.Unlock()
				return index
			}
		}
		changed := f.changed
		f.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for feed write (writes=%d)", len(f.writes))
		}
		select {
		case <-changed:
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// waitBinaryStream waits until the concatenated binary payloads contain want. PTY reads split output at arbitrary
// points (even mid-word), so a marker is only guaranteed to appear in the stream, not inside a single frame.
func (f *relayTestFeed) waitBinaryStream(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.mu.Lock()
		var stream strings.Builder
		for _, write := range f.writes {
			if write.typ == websocket.MessageBinary {
				stream.Write(write.data)
			}
		}
		changed := f.changed
		f.mu.Unlock()
		if strings.Contains(stream.String(), want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q in feed stream %q", want, stream.String())
		}
		select {
		case <-changed:
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (f *relayTestFeed) failedWrites() []relayTestWrite {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]relayTestWrite(nil), f.failed...)
}

func (f *relayTestFeed) writeAt(index int) relayTestWrite {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes[index]
}

func isEndFrame(write relayTestWrite) bool {
	if write.typ != websocket.MessageText {
		return false
	}
	var frame struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(write.data, &frame) == nil && frame.Type == "end"
}

// newRelayTestRig assembles the unit-test relay: a real session.Manager (local /bin/sh) + an in-memory
// remote surface; dialFeed is injected by each test with a scripted connection.
func newRelayTestRig(t *testing.T) (*previewRelayManager, *session.Manager, *relayTestRemote) {
	t.Helper()
	manager, sessions, remote, _ := newRelayTestRigWithClock(t)
	return manager, sessions, remote
}

// newRelayTestRigWithClock also returns the manual clock that drives link expiry on both the fake server and the manager.
func newRelayTestRigWithClock(t *testing.T) (*previewRelayManager, *session.Manager, *relayTestRemote, *relayTestClock) {
	t.Helper()
	connector := session.ConnectorFunc(func(_ context.Context, _ session.Asset, _ uint64) (base.Transport, error) {
		return local.NewWithConfig(local.Config{Shell: "/bin/sh"}), nil
	})
	sessions := session.NewManager(session.Config{Connector: connector})
	t.Cleanup(func() { _ = sessions.Close() })
	clock := &relayTestClock{now: time.Unix(1_800_000_000, 0)}
	remote := newRelayTestRemote(clock)
	manager := newPreviewRelayManager(sessions, remote, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	manager.now = clock.Now
	manager.pollInterval = 20 * time.Millisecond
	manager.redialBudget = time.Second
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	return manager, sessions, remote, clock
}

func openRelayTestTab(t *testing.T, sessions *session.Manager) session.TabInfo {
	t.Helper()
	connected, err := sessions.Connect(context.Background(), session.Asset{
		ID: "relay-asset-" + ids.New(), Kind: session.KindLocal, Name: "relay-host",
	})
	if err != nil {
		t.Fatal(err)
	}
	tab, err := sessions.OpenTab(context.Background(), session.OpenTabOptions{
		SessionID: connected.ID, ClientID: "owner", ChannelID: "owner-" + ids.New(), Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

// TestPreviewRelayLifecycle pins the relay's main path: create shell + link -> snapshot frame not forwarded -> incremental
// output binary frames flow upstream -> tab exits -> end control frame + shell delete -> Active cleared.
func TestPreviewRelayLifecycle(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	feed := newRelayTestFeed(1 << 30)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return feed, nil }
	tab := openRelayTestTab(t, sessions)

	result, err := manager.Create(context.Background(), tab.ID, 3_600_000, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID != "shell-1" || result.Token != "tok-shell-1" {
		t.Fatalf("result = %+v", result)
	}
	if result.URL != "http://relay.test/share/preview/tok-shell-1" {
		t.Fatalf("url = %q", result.URL)
	}
	if active := manager.Active(context.Background(), tab.ID); active.SessionID != "shell-1" {
		t.Fatalf("active = %+v", active)
	}

	if err := sessions.Write(context.Background(), tab.ID, "owner", []byte("echo relay-unit-marker\n")); err != nil {
		t.Fatal(err)
	}
	feed.waitBinaryStream(t, "relay-unit-marker\r\n")

	if err := sessions.Write(context.Background(), tab.ID, "owner", []byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	end := feed.waitWrite(t, 0, isEndFrame)
	for earlier := 0; earlier < end; earlier++ {
		if write := feed.writeAt(earlier); write.typ != websocket.MessageBinary {
			t.Fatalf("write #%d = %+v, snapshot and other JSON frames must not be forwarded", earlier, write)
		}
	}
	select {
	case deleted := <-remote.deleteSig:
		if deleted != "shell-1" {
			t.Fatalf("deleted = %q", deleted)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for remote session delete")
	}
	if active := manager.Active(context.Background(), tab.ID); active.SessionID != "" {
		t.Fatalf("active after exit = %+v", active)
	}
}

// TestPreviewRelayDuplicateCreate pins the duplicate-create semantics: a single tab has only one active relay at a time,
// and a repeated create with the same TTL returns the live link directly without creating a new shell/link (also when the
// link list cannot be read: a transient probe failure keeps the relay).
func TestPreviewRelayDuplicateCreate(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	feed := newRelayTestFeed(1 << 30)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return feed, nil }
	tab := openRelayTestTab(t, sessions)

	first, err := manager.Create(context.Background(), tab.ID, 3_600_000, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.Create(context.Background(), tab.ID, 3_600_000, false)
	if err != nil {
		t.Fatal(err)
	}
	if *first != *second {
		t.Fatalf("duplicate create = %+v, want %+v", second, first)
	}
	remote.setListErr(errors.New("server unreachable"))
	third, err := manager.Create(context.Background(), tab.ID, 3_600_000, false)
	if err != nil {
		t.Fatal(err)
	}
	if *first != *third {
		t.Fatalf("create with failing link list = %+v, want %+v", third, first)
	}
	if remote.shellCount() != 1 || remote.linkCount() != 1 {
		t.Fatalf("shells = %d links = %d, want 1/1", remote.shellCount(), remote.linkCount())
	}
}

// waitRelayDeleted waits for the fake server to see the given shell deleted.
func waitRelayDeleted(t *testing.T, remote *relayTestRemote, shellID string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case deleted := <-remote.deleteSig:
			if deleted == shellID {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for remote session %s delete", shellID)
		}
	}
}

// assertRelayReplaced checks that create handed out a fresh link on a fresh shell, the old shell is gone, and the new relay is active.
func assertRelayReplaced(t *testing.T, manager *previewRelayManager, remote *relayTestRemote, tabID string, old, fresh *previewShareCreateResult) {
	t.Helper()
	if fresh.Token == old.Token || fresh.URL == old.URL || fresh.SessionID == old.SessionID {
		t.Fatalf("create after dead link = %+v, want a new link on a new shell (old %+v)", fresh, old)
	}
	waitRelayDeleted(t, remote, old.SessionID)
	if active := manager.Active(context.Background(), tabID); active.SessionID != fresh.SessionID {
		t.Fatalf("active = %+v, want %s", active, fresh.SessionID)
	}
	if remote.shellCount() != 1 {
		t.Fatalf("live shells = %d, want 1", remote.shellCount())
	}
}

// TestPreviewRelayCreateReplacesRevokedLink pins that a create after the link was revoked returns a new working link
// instead of the dead cached one, and the old relay's shell is deleted.
func TestPreviewRelayCreateReplacesRevokedLink(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return newRelayTestFeed(1 << 30), nil }
	tab := openRelayTestTab(t, sessions)
	first, err := manager.Create(context.Background(), tab.ID, 3_600_000, false)
	if err != nil {
		t.Fatal(err)
	}
	remote.revoke("link-1")
	second, err := manager.Create(context.Background(), tab.ID, 3_600_000, false)
	if err != nil {
		t.Fatal(err)
	}
	assertRelayReplaced(t, manager, remote, tab.ID, first, second)
}

// TestPreviewRelayCreateReplacesExpiredLink pins that a create after the link's expiry returns a new link.
func TestPreviewRelayCreateReplacesExpiredLink(t *testing.T) {
	manager, sessions, remote, clock := newRelayTestRigWithClock(t)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return newRelayTestFeed(1 << 30), nil }
	tab := openRelayTestTab(t, sessions)
	first, err := manager.Create(context.Background(), tab.ID, 60_000, false)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(61 * time.Second)
	second, err := manager.Create(context.Background(), tab.ID, 60_000, false)
	if err != nil {
		t.Fatal(err)
	}
	assertRelayReplaced(t, manager, remote, tab.ID, first, second)
}

// TestPreviewRelayCreateReplacesOnTTLChange pins that a create asking for a different TTL gets a link issued for that TTL
// rather than the cached link with the old expiry.
func TestPreviewRelayCreateReplacesOnTTLChange(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return newRelayTestFeed(1 << 30), nil }
	tab := openRelayTestTab(t, sessions)
	first, err := manager.Create(context.Background(), tab.ID, 3_600_000, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.Create(context.Background(), tab.ID, 60_000, false)
	if err != nil {
		t.Fatal(err)
	}
	assertRelayReplaced(t, manager, remote, tab.ID, first, second)
}

// TestPreviewRelayTearsDownOnDeadLink pins that a running relay retires itself (shell deleted, Active cleared) once its
// link is revoked or has expired, without waiting for another create.
func TestPreviewRelayTearsDownOnDeadLink(t *testing.T) {
	for _, kill := range []struct {
		name string
		do   func(*relayTestRemote, *relayTestClock)
	}{
		{"revoked", func(remote *relayTestRemote, _ *relayTestClock) { remote.revoke("link-1") }},
		{"expired", func(_ *relayTestRemote, clock *relayTestClock) { clock.Advance(61 * time.Second) }},
	} {
		t.Run(kill.name, func(t *testing.T) {
			manager, sessions, remote, clock := newRelayTestRigWithClock(t)
			manager.linkCheckInterval = 0
			feed := newRelayTestFeed(1 << 30)
			manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return feed, nil }
			tab := openRelayTestTab(t, sessions)
			if _, err := manager.Create(context.Background(), tab.ID, 60_000, false); err != nil {
				t.Fatal(err)
			}
			kill.do(remote, clock)
			waitRelayDeleted(t, remote, "shell-1")
			feed.waitWrite(t, 0, isEndFrame)
			if active := manager.Active(context.Background(), tab.ID); active.SessionID != "" {
				t.Fatalf("active after dead link = %+v", active)
			}
		})
	}
}

// TestPreviewRelayTabCloseDeletesShell pins the tab-close linkage: the subscription channel errors out on close,
// and the relay finishes on its own (end + shell delete + Active cleared).
func TestPreviewRelayTabCloseDeletesShell(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	feed := newRelayTestFeed(1 << 30)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return feed, nil }
	tab := openRelayTestTab(t, sessions)
	if _, err := manager.Create(context.Background(), tab.ID, 3_600_000, false); err != nil {
		t.Fatal(err)
	}

	if err := sessions.CloseTab(tab.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case deleted := <-remote.deleteSig:
		if deleted != "shell-1" {
			t.Fatalf("deleted = %q", deleted)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for remote session delete")
	}
	if active := manager.Active(context.Background(), tab.ID); active.SessionID != "" {
		t.Fatalf("active after close = %+v", active)
	}
}

// TestPreviewRelayReconnect pins resume-after-disconnect: a write failure triggers backoff redial, frames not successfully
// written are resent to the new connection (no loss, no duplication), output keeps flowing upstream afterwards, and the
// finishing frame lands on the new connection.
func TestPreviewRelayReconnect(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	first := newRelayTestFeed(1) // writes start failing after the first frame succeeds
	second := newRelayTestFeed(1 << 30)
	var dials atomic.Int64
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) {
		if dials.Add(1) == 1 {
			return first, nil
		}
		return second, nil
	}
	tab := openRelayTestTab(t, sessions)
	if _, err := manager.Create(context.Background(), tab.ID, 3_600_000, false); err != nil {
		t.Fatal(err)
	}

	// Keep producing output until the redial happens: frames whose writes failed before the redial are resent to the new connection.
	deadline := time.Now().Add(10 * time.Second)
	for dials.Load() < 2 && time.Now().Before(deadline) {
		_ = sessions.Write(context.Background(), tab.ID, "owner", []byte("echo reconnect-marker\n"))
		time.Sleep(50 * time.Millisecond)
	}
	if dials.Load() < 2 {
		t.Fatal("feed write failure did not trigger redial")
	}
	// The frame whose write failed must be the first output frame on the new connection, byte for byte: nothing lost and
	// nothing already delivered to the old connection repeated. Its content depends on how the PTY chunked the output, so
	// it is compared with what the old connection rejected rather than with a marker.
	failed := first.failedWrites()
	if len(failed) != 1 || failed[0].typ != websocket.MessageBinary {
		t.Fatalf("old feed failed writes = %+v, want exactly one output frame", failed)
	}
	resent := second.waitWrite(t, 0, func(write relayTestWrite) bool { return write.typ == websocket.MessageBinary })
	if got := second.writeAt(resent).data; string(got) != string(failed[0].data) {
		t.Fatalf("first frame on new feed = %q, want the failed frame %q", got, failed[0].data)
	}
	_ = sessions.Write(context.Background(), tab.ID, "owner", []byte("echo after-reconnect\n"))
	second.waitBinaryStream(t, "after-reconnect\r\n")

	if err := sessions.Write(context.Background(), tab.ID, "owner", []byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	second.waitWrite(t, 0, isEndFrame)
	select {
	case <-remote.deleteSig:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for remote session delete")
	}
}

// TestPreviewRelayRedialBudgetExhausted pins redial budget exhaustion: persistently failing to dial finishes the relay
// (shell delete + Active cleared), never letting backpressure block the local terminal long-term.
func TestPreviewRelayRedialBudgetExhausted(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	manager.redialBudget = 1200 * time.Millisecond
	first := newRelayTestFeed(0) // writes fail immediately
	manager.dialFeed = func() func(context.Context, string, bool) (previewRelayFeed, error) {
		dialed := false
		return func(context.Context, string, bool) (previewRelayFeed, error) {
			if !dialed {
				dialed = true
				return first, nil
			}
			return nil, errors.New("server unreachable")
		}
	}()
	tab := openRelayTestTab(t, sessions)
	if _, err := manager.Create(context.Background(), tab.ID, 3_600_000, false); err != nil {
		t.Fatal(err)
	}
	_ = sessions.Write(context.Background(), tab.ID, "owner", []byte("echo budget\n"))
	select {
	case deleted := <-remote.deleteSig:
		if deleted != "shell-1" {
			t.Fatalf("deleted = %q", deleted)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for relay teardown after redial budget exhausted")
	}
	if active := manager.Active(context.Background(), tab.ID); active.SessionID != "" {
		t.Fatalf("active after give-up = %+v", active)
	}
}

// TestPreviewRelayCreateFailureCleansUpShell pins cleanup after any post-shell step fails: preview creation failure -> the shell
// must be deleted; dial failure -> the shell must be deleted.
func TestPreviewRelayCreateFailureCleansUpShell(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return nil, errors.New("dial refused") }
	tab := openRelayTestTab(t, sessions)
	if _, err := manager.Create(context.Background(), tab.ID, 3_600_000, false); err == nil {
		t.Fatal("dial failure must fail create")
	}
	select {
	case <-remote.deleteSig:
	case <-time.After(5 * time.Second):
		t.Fatal("shell must be deleted when dial fails")
	}
	if remote.shellCount() != 0 {
		t.Fatalf("shells = %d, want 0", remote.shellCount())
	}

	remote.previewErr = errors.New("preview refused")
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return newRelayTestFeed(1 << 30), nil }
	if _, err := manager.Create(context.Background(), tab.ID, 3_600_000, false); err == nil {
		t.Fatal("preview failure must fail create")
	}
	select {
	case <-remote.deleteSig:
	case <-time.After(5 * time.Second):
		t.Fatal("shell must be deleted when preview create fails")
	}
	if remote.shellCount() != 0 {
		t.Fatalf("shells = %d, want 0", remote.shellCount())
	}
}

// TestPreviewRelayExitedTabRejected pins create rejection for an exited terminal (no shell is produced).
func TestPreviewRelayExitedTabRejected(t *testing.T) {
	manager, sessions, remote := newRelayTestRig(t)
	manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return newRelayTestFeed(1 << 30), nil }
	tab := openRelayTestTab(t, sessions)
	if err := sessions.Write(context.Background(), tab.ID, "owner", []byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		tabState, err := sessions.Tab(tab.ID)
		if err == nil && tabState.Info().Exited {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	tabState, err := sessions.Tab(tab.ID)
	if err != nil || !tabState.Info().Exited {
		t.Fatalf("tab exited = %v, %v", tabState.Info().Exited, err)
	}
	if _, err := manager.Create(context.Background(), tab.ID, 3_600_000, false); err == nil {
		t.Fatal("exited tab must be rejected")
	}
	if remote.shellCount() != 0 {
		t.Fatalf("shells = %d, want 0", remote.shellCount())
	}
}

// TestPreviewShareCommandArgsRejected pins preview_share_create/active argument validation: missing fields or empty nested args
// return bad_param without touching the relay (when the whole args envelope is missing, the input decodes to zero values and takes the same rejection).
func TestPreviewShareCommandArgsRejected(t *testing.T) {
	production := newUpdateTestProduction(t, true, nil)
	response := dispatchHostKeyTest(t, production, "preview_share_create", `{"args":{"tabId":"","ttlMs":0}}`)
	if response.OK || response.Error == nil || response.Error.Code != "bad_param" || response.Error.Message != "tabId/ttlMs 不能为空" {
		t.Fatalf("empty create args = %+v, want bad_param tabId/ttlMs", response.Error)
	}
	response = dispatchHostKeyTest(t, production, "preview_share_create", `{"tabId":"tab-1","ttlMs":3600000}`)
	if response.OK || response.Error == nil || response.Error.Code != "bad_param" {
		t.Fatalf("flat args = %+v, want bad_param (nested envelope required)", response.Error)
	}
	response = dispatchHostKeyTest(t, production, "preview_share_active", `{"args":{"tabId":""}}`)
	if response.OK || response.Error == nil || response.Error.Code != "bad_param" || response.Error.Message != "tabId 不能为空" {
		t.Fatalf("empty active args = %+v, want bad_param tabId", response.Error)
	}
}
