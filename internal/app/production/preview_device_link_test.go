//go:build darwin || linux

package production

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/local"
	"github.com/coder/websocket"
)

// deviceTestRig is a relay manager whose test tab counts as a durable device terminal, with a scripted owner channel
// and the control events of the local manager.
type deviceTestRig struct {
	manager  *previewRelayManager
	sessions *session.Manager
	remote   *relayTestRemote
	clock    *relayTestClock
	tab      session.TabInfo
	feeds    chan *relayTestFeed
	dials    chan string
	control  chan session.ControlEvent

	mu      sync.Mutex
	devices map[string]bool
	// dialGate, when set, holds owner channel dials until it is closed.
	dialGate chan struct{}
}

// deviceTestStatus is a settable account state.
type deviceTestStatus struct {
	mu     sync.Mutex
	status syncservice.Status
}

func (s *deviceTestStatus) Status(context.Context) (syncservice.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, nil
}

func (s *deviceTestStatus) set(status syncservice.Status) {
	s.mu.Lock()
	s.status = status
	s.mu.Unlock()
}

// newDeviceTestRig builds the rig; prepare runs before Start (links the server lists from the beginning).
func newDeviceTestRig(t *testing.T, prepare func(rig *deviceTestRig)) *deviceTestRig {
	t.Helper()
	rig := &deviceTestRig{
		feeds: make(chan *relayTestFeed, 16), dials: make(chan string, 16),
		control: make(chan session.ControlEvent, 1024), devices: map[string]bool{},
	}
	connector := session.ConnectorFunc(func(_ context.Context, _ session.Asset, _ uint64) (base.Transport, error) {
		return local.NewWithConfig(local.Config{Shell: "/bin/sh"}), nil
	})
	emitter := session.EmitterFunc(func(_ context.Context, event session.Event) error {
		if control, ok := event.Payload.(session.ControlEvent); ok && event.Topic == session.TopicTerminalControl {
			select {
			case rig.control <- control:
			default:
			}
		}
		return nil
	})
	rig.sessions = session.NewManager(session.Config{Connector: connector, Emitter: emitter})
	t.Cleanup(func() { _ = rig.sessions.Close() })
	rig.clock = &relayTestClock{now: time.Unix(1_800_000_000, 0)}
	rig.remote = newRelayTestRemote(rig.clock)
	rig.manager = newPreviewRelayManager(rig.sessions, rig.remote, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rig.manager.now = rig.clock.Now
	rig.manager.pollInterval = 20 * time.Millisecond
	rig.manager.redialBudget = time.Second
	rig.manager.ownerInputInterval = 300 * time.Millisecond
	rig.tab = openRelayTestTab(t, rig.sessions)
	rig.devices[rig.tab.ID] = true
	rig.manager.deviceTabTarget = func(tabID string) (previewDeviceTarget, bool) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		if !rig.devices[tabID] {
			return previewDeviceTarget{}, false
		}
		return previewDeviceTarget{deviceID: "dev-1", name: "web-01"}, true
	}
	rig.manager.dialOwner = func(ctx context.Context, tabID string) (previewRelayFeed, error) {
		rig.mu.Lock()
		gate := rig.dialGate
		rig.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		feed := newRelayTestFeed(1 << 30)
		rig.dials <- tabID
		rig.feeds <- feed
		return feed, nil
	}
	if prepare != nil {
		prepare(rig)
	}
	if err := rig.manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rig.manager.Shutdown(context.Background()) })
	return rig
}

func (rig *deviceTestRig) nextFeed(t *testing.T) *relayTestFeed {
	t.Helper()
	select {
	case feed := <-rig.feeds:
		return feed
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for an owner channel dial")
		return nil
	}
}

// waitControl waits for a control event of the rig's tab that matches.
func (rig *deviceTestRig) waitControl(t *testing.T, match func(session.ControlEvent) bool) session.ControlEvent {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case event := <-rig.control:
			if event.TabID == rig.tab.ID && match(event) {
				return event
			}
		case <-deadline:
			t.Fatal("timed out waiting for a control event")
		}
	}
}

func ownerFrameType(write relayTestWrite) string {
	var frame previewOwnerFrame
	if write.typ != websocket.MessageText || json.Unmarshal(write.data, &frame) != nil {
		return ""
	}
	return frame.Type
}

func countOwnerFrames(feed *relayTestFeed, kind string) int {
	feed.mu.Lock()
	defer feed.mu.Unlock()
	count := 0
	for _, write := range feed.writes {
		if ownerFrameType(write) == kind {
			count++
		}
	}
	return count
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestPreviewDeviceCreate pins the device route: a durable device tab gets a link to the server's own attachment
// (no relay shell, the durable ID as session id), a repeat create with the same TTL and permission reuses it, and a
// different permission revokes it for a new one.
func TestPreviewDeviceCreate(t *testing.T) {
	rig := newDeviceTestRig(t, nil)
	ctx := context.Background()

	// Before a link exists a create may still fall back to the relay, so nothing claims device mode yet.
	if active := rig.manager.Active(ctx, rig.tab.ID); active.Mode != previewDeviceModeRelay || active.SessionID != rig.tab.ID || !active.CanWrite {
		t.Fatalf("active before any link = %+v", active)
	}

	first, err := rig.manager.Create(ctx, rig.tab.ID, 3_600_000, true)
	if err != nil {
		t.Fatal(err)
	}
	if first.Mode != previewDeviceModeDevice || first.SessionID != rig.tab.ID || !first.Write || !first.CanWrite {
		t.Fatalf("device result = %+v", first)
	}
	if first.URL != "http://relay.test/share/preview/"+first.Token || first.Token == "" {
		t.Fatalf("device url = %q token = %q", first.URL, first.Token)
	}
	if rig.remote.shellCount() != 0 {
		t.Fatal("a device link must not register a relay shell")
	}
	rig.remote.mu.Lock()
	request := rig.remote.deviceCreates[0]
	rig.remote.mu.Unlock()
	if request != (relayTestDeviceCreate{sessionID: rig.tab.ID, deviceID: "dev-1", name: "web-01", ttlMS: 3_600_000, write: true}) {
		t.Fatalf("device create request = %+v", request)
	}
	if active := rig.manager.Active(ctx, rig.tab.ID); active.Mode != previewDeviceModeDevice || active.SessionID != rig.tab.ID || !active.CanWrite {
		t.Fatalf("active = %+v", active)
	}

	again, err := rig.manager.Create(ctx, rig.tab.ID, 3_600_000, true)
	if err != nil {
		t.Fatal(err)
	}
	if again.Token != first.Token || rig.remote.linkCount() != 1 {
		t.Fatalf("repeat create = %+v, links = %d; want the same link", again, rig.remote.linkCount())
	}

	readOnly, err := rig.manager.Create(ctx, rig.tab.ID, 3_600_000, false)
	if err != nil {
		t.Fatal(err)
	}
	if readOnly.Token == first.Token || readOnly.Write || readOnly.Mode != previewDeviceModeDevice {
		t.Fatalf("replacement = %+v", readOnly)
	}
	rig.remote.mu.Lock()
	revoked := slices.Clone(rig.remote.revoked)
	rig.remote.mu.Unlock()
	if !slices.Equal(revoked, []string{"link-1"}) {
		t.Fatalf("revoked = %v, want the replaced link", revoked)
	}

	// A link revoked elsewhere (the menu's revoke goes straight to the server) is not handed back.
	rig.remote.revoke("link-2")
	fresh, err := rig.manager.Create(ctx, rig.tab.ID, 3_600_000, false)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Token == readOnly.Token {
		t.Fatal("a revoked device link was reused")
	}
}

// TestPreviewDeviceFallback pins the fallback to the relay: an older server (bad_param naming the unknown device
// field, or an answer without the device echo, whose stray link is revoked) is remembered and not asked again until
// the memory expires, while any other refusal (a rejected value, not_found, forbidden) is asked again on the next
// create, and a device link then retires the relay.
func TestPreviewDeviceFallback(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(remote *relayTestRemote)
		remember bool
	}{
		{"unknown field", func(remote *relayTestRemote) {
			remote.deviceErr = ipc.NewError(ipc.CodeBadParam, `参数错误: 请求体不是合法 JSON: json: unknown field "device_id"`)
		}, true},
		{"bad value", func(remote *relayTestRemote) {
			remote.deviceErr = ipc.NewError(ipc.CodeBadParam, "参数错误: ttl_ms 超出范围")
		}, false},
		{"missing echo", func(remote *relayTestRemote) { remote.deviceNoEcho = true }, true},
		{"not_found", func(remote *relayTestRemote) { remote.deviceErr = ipc.NewError(ipc.CodeNotFound, "no terminal") }, false},
		{"forbidden", func(remote *relayTestRemote) { remote.deviceErr = ipc.NewError(ipc.CodeForbidden, "terminal disabled") }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newDeviceTestRig(t, nil)
			feed := newRelayTestFeed(1 << 30)
			rig.manager.dialFeed = func(context.Context, string, bool) (previewRelayFeed, error) { return feed, nil }
			ctx := context.Background()
			rig.remote.mu.Lock()
			tc.setup(rig.remote)
			rig.remote.mu.Unlock()

			result, err := rig.manager.Create(ctx, rig.tab.ID, 3_600_000, false)
			if err != nil {
				t.Fatal(err)
			}
			if result.Mode != previewDeviceModeRelay || result.SessionID != "shell-1" {
				t.Fatalf("fallback result = %+v", result)
			}
			if active := rig.manager.Active(ctx, rig.tab.ID); active.Mode != previewDeviceModeRelay || active.SessionID != "shell-1" {
				t.Fatalf("active with a fallback relay = %+v", active)
			}
			rig.remote.mu.Lock()
			if tc.name == "missing echo" && !slices.Equal(rig.remote.revoked, []string{"link-1"}) {
				t.Errorf("stray link not revoked: %v", rig.remote.revoked)
			}
			rig.remote.deviceErr, rig.remote.deviceNoEcho = nil, false
			rig.remote.mu.Unlock()

			// A different TTL replaces the relay's link and asks the server again unless it is known to lack device links.
			next, err := rig.manager.Create(ctx, rig.tab.ID, 900_000, false)
			if err != nil {
				t.Fatal(err)
			}
			rig.remote.mu.Lock()
			creates := len(rig.remote.deviceCreates)
			rig.remote.mu.Unlock()
			if tc.remember {
				if next.Mode != previewDeviceModeRelay || creates != 1 {
					t.Fatalf("remembered server: result = %+v, device creates = %d", next, creates)
				}
				// The memory expires, so a server upgraded meanwhile gets device links.
				rig.clock.Advance(previewDeviceUnsupportedTTL + time.Second)
				later, err := rig.manager.Create(ctx, rig.tab.ID, 3_600_000, false)
				if err != nil {
					t.Fatal(err)
				}
				rig.remote.mu.Lock()
				creates = len(rig.remote.deviceCreates)
				rig.remote.mu.Unlock()
				if later.Mode != previewDeviceModeDevice || creates != 2 {
					t.Fatalf("after the memory expired: result = %+v, device creates = %d", later, creates)
				}
				return
			}
			if next.Mode != previewDeviceModeDevice || creates != 2 {
				t.Fatalf("retried server: result = %+v, device creates = %d", next, creates)
			}
			select {
			case deleted := <-rig.remote.deleteSig:
				if deleted != "shell-1" {
					t.Fatalf("deleted = %q", deleted)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the relay was not retired after a device link")
			}
			if active := rig.manager.Active(ctx, rig.tab.ID); active.Mode != previewDeviceModeDevice {
				t.Fatalf("active after device link = %+v", active)
			}
		})
	}
}

// TestPreviewDeviceOwnerChannel pins the owner channel of a tab with a live device link: server viewers are mirrored
// onto the local tab, owner input is reported at most once per interval, take-back and kicks are forwarded, and a
// revoked link (held false) clears the mirror and closes the channel.
func TestPreviewDeviceOwnerChannel(t *testing.T) {
	rig := newDeviceTestRig(t, nil)
	ctx := context.Background()
	if _, err := rig.manager.Create(ctx, rig.tab.ID, 3_600_000, true); err != nil {
		t.Fatal(err)
	}
	feed := rig.nextFeed(t)

	feed.serve(t, map[string]any{
		"type": "state", "held": true, "guest_control": "preview-guest",
		"viewers": []map[string]any{{"id": "v-1", "name": "Ann", "ordinal": 1, "controlling": true}},
	})
	rig.waitControl(t, func(event session.ControlEvent) bool {
		return len(event.PreviewViewers) == 1 && event.PreviewViewers[0].ID == "v-1" && event.PreviewViewers[0].Controlling
	})

	if err := rig.sessions.Write(ctx, rig.tab.ID, "owner", []byte("a")); err != nil {
		t.Fatal(err)
	}
	feed.waitWrite(t, 0, func(write relayTestWrite) bool { return ownerFrameType(write) == "owner_input" })
	for range 3 {
		if err := rig.sessions.Write(ctx, rig.tab.ID, "owner", []byte("b")); err != nil {
			t.Fatal(err)
		}
	}
	rig.clock.Advance(300 * time.Millisecond)
	waitUntil(t, "the throttled owner input", func() bool { return countOwnerFrames(feed, "owner_input") >= 2 })

	if !rig.manager.OwnerTakeBack(rig.tab.ID) || !rig.manager.OwnerKick(rig.tab.ID, "v-1") {
		t.Fatal("take-back/kick not queued for a tab with an owner channel")
	}
	kick := feed.waitWrite(t, 0, func(write relayTestWrite) bool { return ownerFrameType(write) == "kick" })
	var kickFrame previewOwnerFrame
	if err := json.Unmarshal(feed.writeAt(kick).data, &kickFrame); err != nil || kickFrame.ViewerID != "v-1" {
		t.Fatalf("kick frame = %s", feed.writeAt(kick).data)
	}
	if countOwnerFrames(feed, "take_back") != 1 {
		t.Fatal("take_back frame missing before the kick")
	}
	// Every input was noted before the clock moved, so the second notice drained them all.
	if got := countOwnerFrames(feed, "owner_input"); got != 2 {
		t.Fatalf("owner_input frames = %d, want 2", got)
	}
	if rig.manager.OwnerKick("other-tab", "v-1") {
		t.Fatal("a kick for a tab without an owner channel must not be queued")
	}

	rig.remote.revoke("link-1")
	feed.serve(t, map[string]any{"type": "state", "held": false, "viewers": []any{}})
	rig.waitControl(t, func(event session.ControlEvent) bool { return len(event.PreviewViewers) == 0 })
	select {
	case <-feed.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("owner channel kept open after its link was revoked")
	}
	waitUntil(t, "the owner channel to stop", func() bool { return rig.manager.ownerChannel(rig.tab.ID) == nil })
}

// TestPreviewDeviceRediscovery pins links outliving the desktop: a live device link the server lists for a local tab
// (created before a restart, so not known here) gets an owner channel and shows in Active, a link of another tab or
// one without a device does not, and closing the tab stops the channel.
func TestPreviewDeviceRediscovery(t *testing.T) {
	rig := newDeviceTestRig(t, func(rig *deviceTestRig) {
		now := rig.clock.Now()
		rig.remote.links = []syncservice.RemotePreviewLink{
			{ID: "old-1", SessionID: rig.tab.ID, DeviceID: "dev-1", ExpiresAt: now.Add(time.Hour).UnixMilli()},
			{ID: "old-2", SessionID: "other-durable", DeviceID: "dev-1", ExpiresAt: now.Add(time.Hour).UnixMilli()},
			{ID: "old-3", SessionID: "shell-9", ExpiresAt: now.Add(time.Hour).UnixMilli()},
		}
	})
	select {
	case tabID := <-rig.dials:
		if tabID != rig.tab.ID {
			t.Fatalf("owner channel dialed for %q", tabID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no owner channel for a rediscovered device link")
	}
	feed := rig.nextFeed(t)
	if active := rig.manager.Active(context.Background(), rig.tab.ID); active.Mode != previewDeviceModeDevice || active.SessionID != rig.tab.ID {
		t.Fatalf("active = %+v", active)
	}

	if err := rig.sessions.CloseTab(rig.tab.ID); err != nil {
		t.Fatal(err)
	}
	rig.manager.pokeDeviceSync()
	select {
	case <-feed.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("owner channel kept open after its tab closed")
	}
	waitUntil(t, "the owner channel to stop", func() bool { return rig.manager.ownerChannel(rig.tab.ID) == nil })
	select {
	case tabID := <-rig.dials:
		t.Fatalf("unexpected owner channel dial for %q", tabID)
	default:
	}
}

// TestPreviewDeviceOwnerRedial pins the owner channel coming back after the server drops it, with a take-back queued
// while it was down, and the mirror cleared meanwhile.
func TestPreviewDeviceOwnerRedial(t *testing.T) {
	rig := newDeviceTestRig(t, nil)
	if _, err := rig.manager.Create(context.Background(), rig.tab.ID, 3_600_000, false); err != nil {
		t.Fatal(err)
	}
	feed := rig.nextFeed(t)
	feed.serve(t, map[string]any{"type": "state", "held": true, "viewers": []map[string]any{{"id": "v-1", "ordinal": 1}}})
	rig.waitControl(t, func(event session.ControlEvent) bool { return len(event.PreviewViewers) == 1 })

	_ = feed.CloseNow()
	rig.waitControl(t, func(event session.ControlEvent) bool { return len(event.PreviewViewers) == 0 })
	if !rig.manager.OwnerTakeBack(rig.tab.ID) {
		t.Fatal("take-back not queued while the owner channel redials")
	}
	next := rig.nextFeed(t)
	next.waitWrite(t, 0, func(write relayTestWrite) bool { return ownerFrameType(write) == "take_back" })
}

// TestPreviewDeviceOwnerDropsStaleFrames pins that a take-back or kick that waited out a redial is sent only while
// fresh: a take-back older than its bound would revoke a grant the owner never saw, so it is dropped, while a kick
// within its longer bound still goes out.
func TestPreviewDeviceOwnerDropsStaleFrames(t *testing.T) {
	rig := newDeviceTestRig(t, nil)
	if _, err := rig.manager.Create(context.Background(), rig.tab.ID, 3_600_000, false); err != nil {
		t.Fatal(err)
	}
	feed := rig.nextFeed(t)
	feed.serve(t, map[string]any{"type": "state", "held": true, "viewers": []map[string]any{{"id": "v-1", "ordinal": 1}}})
	rig.waitControl(t, func(event session.ControlEvent) bool { return len(event.PreviewViewers) == 1 })

	gate := make(chan struct{})
	rig.mu.Lock()
	rig.dialGate = gate
	rig.mu.Unlock()
	_ = feed.CloseNow()
	rig.waitControl(t, func(event session.ControlEvent) bool { return len(event.PreviewViewers) == 0 })
	if !rig.manager.OwnerTakeBack(rig.tab.ID) || !rig.manager.OwnerKick(rig.tab.ID, "v-1") {
		t.Fatal("take-back/kick not queued while the owner channel redials")
	}
	rig.clock.Advance(previewOwnerTakeBackMaxAge + time.Second)
	close(gate)

	next := rig.nextFeed(t)
	next.waitWrite(t, 0, func(write relayTestWrite) bool { return ownerFrameType(write) == "kick" })
	if got := countOwnerFrames(next, "take_back"); got != 0 {
		t.Fatalf("stale take_back frames sent = %d", got)
	}
	if got := countOwnerFrames(feed, "take_back"); got != 0 {
		t.Fatalf("take_back reached the closed connection: %d", got)
	}
}

// TestPreviewDeviceOwnerSignOut pins that signing out stops the owner channels and clears their mirrors instead of
// redialing, and that they come back once the account is signed in again.
func TestPreviewDeviceOwnerSignOut(t *testing.T) {
	status := &deviceTestStatus{status: syncservice.Status{Configured: true, LoggedIn: true, Username: "ann"}}
	rig := newDeviceTestRig(t, func(rig *deviceTestRig) { rig.manager.syncStatus = status })
	ctx := context.Background()
	if _, err := rig.manager.Create(ctx, rig.tab.ID, 3_600_000, false); err != nil {
		t.Fatal(err)
	}
	feed := rig.nextFeed(t)
	feed.serve(t, map[string]any{"type": "state", "held": true, "viewers": []map[string]any{{"id": "v-1", "ordinal": 1}}})
	rig.waitControl(t, func(event session.ControlEvent) bool { return len(event.PreviewViewers) == 1 })

	status.set(syncservice.Status{Configured: true, Username: "ann"})
	rig.manager.pokeDeviceSync()
	rig.waitControl(t, func(event session.ControlEvent) bool { return len(event.PreviewViewers) == 0 })
	select {
	case <-feed.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("owner channel kept open after sign-out")
	}
	waitUntil(t, "the owner channel to stop", func() bool { return rig.manager.ownerChannel(rig.tab.ID) == nil })
	select {
	case <-rig.feeds:
		t.Fatal("owner channel redialed while signed out")
	default:
	}

	status.set(syncservice.Status{Configured: true, LoggedIn: true, Username: "ann"})
	rig.manager.pokeDeviceSync()
	rig.nextFeed(t)
}

// TestPreviewDeviceOwnerNoRedialSignedOut pins that an owner channel dropped after sign-out does not redial (which
// would try a background login) even before the next poll: it stops instead.
func TestPreviewDeviceOwnerNoRedialSignedOut(t *testing.T) {
	status := &deviceTestStatus{status: syncservice.Status{Configured: true, LoggedIn: true, Username: "ann"}}
	rig := newDeviceTestRig(t, func(rig *deviceTestRig) { rig.manager.syncStatus = status })
	if _, err := rig.manager.Create(context.Background(), rig.tab.ID, 3_600_000, false); err != nil {
		t.Fatal(err)
	}
	feed := rig.nextFeed(t)
	<-rig.dials
	status.set(syncservice.Status{Configured: true, Username: "ann"})
	_ = feed.CloseNow()
	waitUntil(t, "the owner channel to stop", func() bool { return rig.manager.ownerChannel(rig.tab.ID) == nil })
	select {
	case tabID := <-rig.dials:
		t.Fatalf("owner channel redialed for %q while signed out", tabID)
	default:
	}
}

// fakeOwnerRouter records the take-backs and kicks the terminal IPC forwards.
type fakeOwnerRouter struct {
	mu        sync.Mutex
	takeBacks []string
	kicks     []string
}

func (f *fakeOwnerRouter) OwnerTakeBack(tabID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takeBacks = append(f.takeBacks, tabID)
	return true
}

func (f *fakeOwnerRouter) OwnerKick(tabID, viewerID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kicks = append(f.kicks, tabID+"/"+viewerID)
	return true
}

// TestTerminalOwnerCommandsRouteToOwnerChannel pins the owner IPC: take-back acts locally and on the server-held tab,
// a kick of a viewer unknown locally (a mirrored server viewer) goes to the owner channel without failing, and without
// an owner channel the local error stays.
func TestTerminalOwnerCommandsRouteToOwnerChannel(t *testing.T) {
	connector := session.ConnectorFunc(func(_ context.Context, _ session.Asset, _ uint64) (base.Transport, error) {
		return local.NewWithConfig(local.Config{Shell: "/bin/sh"}), nil
	})
	// The desktop's manager grants identity-less callers open access.
	sessions := session.NewManager(session.Config{Connector: connector, OpenAccess: true})
	t.Cleanup(func() { _ = sessions.Close() })
	tab := openRelayTestTab(t, sessions)
	ctx := context.Background()
	dispatch := func(service *terminalCommandService, command string, args any) ipc.Response {
		dispatcher := ipc.NewDispatcher()
		if err := service.registerSession(dispatcher); err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		return dispatcher.Dispatch(ctx, ipc.Request{Command: command, Args: payload}, ipc.Environment{})
	}

	plain := newTerminalCommandService(nil, sessions, nil, nil, nil, nil, nil, nil, true)
	if response := dispatch(plain, session.CommandTerminalViewerKick, map[string]string{"tabId": tab.ID, "viewerId": "v-1"}); response.OK {
		t.Fatal("kick of an unknown viewer without an owner channel must fail")
	}

	router := &fakeOwnerRouter{}
	routed := newTerminalCommandService(nil, sessions, nil, nil, nil, nil, nil, nil, true)
	routed.previewOwners = router
	if response := dispatch(routed, session.CommandTerminalViewerKick, map[string]string{"tabId": tab.ID, "viewerId": "v-1"}); !response.OK {
		t.Fatalf("kick of a mirrored viewer = %+v", response.Error)
	}
	if response := dispatch(routed, session.CommandTerminalGuestTakeBack, map[string]string{"tabId": tab.ID}); !response.OK {
		t.Fatalf("take-back = %+v", response.Error)
	}
	if response := dispatch(routed, session.CommandTerminalGuestTakeBack, map[string]string{"tabId": "missing"}); response.OK {
		t.Fatal("take-back of a missing tab must fail")
	}
	router.mu.Lock()
	defer router.mu.Unlock()
	if !slices.Equal(router.kicks, []string{tab.ID + "/v-1"}) || !slices.Equal(router.takeBacks, []string{tab.ID}) {
		t.Fatalf("routed kicks = %v, take-backs = %v", router.kicks, router.takeBacks)
	}
}

// TestDeviceTargetOfAsset pins how a device session's asset names its device: the "device/<id>" pseudo asset, or the
// deviceId option of a stored device asset in any encoding; other kinds and assets without a device are not targets.
func TestDeviceTargetOfAsset(t *testing.T) {
	cases := []struct {
		name   string
		asset  session.Asset
		device string
	}{
		{"pseudo asset", session.Asset{ID: "device/dev-1", Name: "web-01", Kind: session.KindDevice}, "dev-1"},
		{"map options", session.Asset{ID: "a-1", Kind: session.KindDevice, Options: map[string]any{"deviceId": "dev-2"}}, "dev-2"},
		{"struct options", session.Asset{ID: "a-2", Kind: session.KindDevice, Options: productionAssetOptions{DeviceID: "dev-3"}}, "dev-3"},
		{"raw options", session.Asset{ID: "a-3", Kind: session.KindDevice, Options: json.RawMessage(`{"deviceId":"dev-4"}`)}, "dev-4"},
		{"no device", session.Asset{ID: "a-4", Kind: session.KindDevice}, ""},
		{"ssh", session.Asset{ID: "device/dev-5", Kind: session.KindSSH}, ""},
	}
	for _, tc := range cases {
		target, ok := deviceTargetOfAsset(tc.asset)
		if ok != (tc.device != "") || target.deviceID != tc.device {
			t.Errorf("%s: target = %+v, %v; want %q", tc.name, target, ok, tc.device)
		}
	}
	if target, _ := deviceTargetOfAsset(session.Asset{ID: "device/dev-1", Name: "web-01", Kind: session.KindDevice}); target.name != "web-01" {
		t.Errorf("device name = %q", target.name)
	}
}
