package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// relaySinkRecorder collects the frames the manager hands a relayed viewer's sink.
type relaySinkRecorder struct {
	mu      sync.Mutex
	frames  []viewerTestFrame
	changed chan struct{}
}

func newRelaySinkRecorder() *relaySinkRecorder {
	return &relaySinkRecorder{changed: make(chan struct{}, 1)}
}

func (r *relaySinkRecorder) sink(payload []byte) {
	var frame viewerTestFrame
	if err := json.Unmarshal(payload, &frame); err != nil {
		panic(fmt.Sprintf("relay sink frame %q: %v", payload, err))
	}
	r.mu.Lock()
	r.frames = append(r.frames, frame)
	r.mu.Unlock()
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

// await waits for a frame of the type matching the condition. It consumes that frame and the earlier ones of its type;
// frames of other types stay, since control and resize frames of one change may arrive in either order.
func (r *relaySinkRecorder) await(t *testing.T, frameType string, match func(viewerTestFrame) bool) viewerTestFrame {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		r.mu.Lock()
		for index, frame := range r.frames {
			if frame.Type == frameType && (match == nil || match(frame)) {
				kept := make([]viewerTestFrame, 0, len(r.frames))
				for earlier, other := range r.frames {
					if earlier > index || other.Type != frameType {
						kept = append(kept, other)
					}
				}
				r.frames = kept
				r.mu.Unlock()
				return frame
			}
		}
		r.mu.Unlock()
		select {
		case <-r.changed:
		case <-deadline:
			t.Fatalf("relay sink never got a matching %s frame", frameType)
		}
	}
}

func attachTestRelayViewer(t *testing.T, manager *Manager, tab *Tab, viewerID string, ordinal int, kicked func()) *relaySinkRecorder {
	t.Helper()
	recorder := newRelaySinkRecorder()
	if err := manager.AttachRelayViewer(context.Background(), tab.ID, RelayViewerOptions{
		ClientID: "preview-link-" + viewerID, ViewerID: viewerID, Name: "guest " + viewerID, Ordinal: ordinal,
		Sink: recorder.sink, Kicked: kicked,
	}); err != nil {
		t.Fatal(err)
	}
	return recorder
}

// TestRelayViewerArbitration pins relayed viewers on the desktop tab: they are listed with the server's identity, take
// control through WriteGuest like spectator viewers, lose it to owner input, and see every change through their sink
// from their own perspective.
func TestRelayViewerArbitration(t *testing.T) {
	manager, clock, tab := openViewerTestTab(t)
	ctx := context.Background()
	viewerA := attachTestRelayViewer(t, manager, tab, "ra", 3, nil)
	viewerB := attachTestRelayViewer(t, manager, tab, "rb", 4, nil)

	viewerA.await(t, "control", func(f viewerTestFrame) bool { return f.State == "owner" })
	presence := viewerA.await(t, "presence", func(f viewerTestFrame) bool { return len(f.Viewers) == 2 })
	if presence.Viewers[0].ID != "ra" || presence.Viewers[0].Ordinal != 3 || presence.Viewers[0].Name != "guest ra" || presence.Viewers[1].Ordinal != 4 {
		t.Fatalf("presence = %+v", presence.Viewers)
	}
	if err := manager.AttachRelayViewer(ctx, tab.ID, RelayViewerOptions{ClientID: "preview-link-ra", ViewerID: "ra", Sink: func([]byte) {}}); !errors.Is(err, ErrRelayViewerExists) {
		t.Fatalf("duplicate relay viewer = %v, want ErrRelayViewerExists", err)
	}

	if err := manager.WriteGuest(ctx, tab.ID, "preview-link-ra", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	viewerA.await(t, "control", func(f viewerTestFrame) bool { return f.State == "guest" })
	busy := viewerB.await(t, "control", func(f viewerTestFrame) bool { return f.State == "busy" })
	if busy.Holder == nil || busy.Holder.ID != "ra" {
		t.Fatalf("busy holder = %+v", busy.Holder)
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-link-rb", []byte("y"), time.Hour); !errors.Is(err, ErrGuestControlBusy) {
		t.Fatalf("second guest = %v, want ErrGuestControlBusy", err)
	}
	if viewer, ok := manager.PreviewViewer(tab.ID, "preview-link-ra"); !ok || !viewer.Controlling {
		t.Fatalf("PreviewViewer = %+v %v", viewer, ok)
	}

	// Another viewer channel leaving must not take control from a relayed guest, which has no channel of its own.
	attachTestViewer(t, manager, tab, "spectator")
	if err := manager.DetachChannel("spec-spectator"); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "preview-link-ra" {
		t.Fatalf("guest control after an unrelated detach = %q", info.GuestControl)
	}

	clock.Advance(time.Second)
	if err := manager.Write(ctx, tab.ID, "owner-client", []byte("z")); err != nil {
		t.Fatal(err)
	}
	viewerA.await(t, "control", func(f viewerTestFrame) bool { return f.State == "owner" })
	if err := manager.WriteGuest(ctx, tab.ID, "preview-link-ra", []byte("x"), time.Hour); !errors.Is(err, ErrGuestControlOwner) {
		t.Fatalf("guest right after owner input = %v, want ErrGuestControlOwner", err)
	}
}

// TestRelayViewerFitTakeBackAndKick pins the owner's controls over relayed viewers: the controlling guest sizes the PTY,
// take-back reverts the size and starts the cooldown, a resize reaches the sink, and a kick removes the viewer, ends its
// control and calls back the relay.
func TestRelayViewerFitTakeBackAndKick(t *testing.T) {
	manager, clock, tab := openViewerTestTab(t)
	ctx := context.Background()
	kicked := make(chan struct{}, 1)
	viewer := attachTestRelayViewer(t, manager, tab, "ra", 1, func() { kicked <- struct{}{} })

	if err := manager.FitGuest(ctx, tab.ID, "preview-link-ra", 50, 20); !errors.Is(err, ErrGuestNotInControl) {
		t.Fatalf("FitGuest without control = %v", err)
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-link-ra", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := manager.FitGuest(ctx, tab.ID, "preview-link-ra", 50, 20); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.SizeOwner != "preview-link-ra" || info.Cols != 50 || info.Rows != 20 {
		t.Fatalf("after FitGuest: owner %q %dx%d", info.SizeOwner, info.Cols, info.Rows)
	}
	viewer.await(t, "resize", func(f viewerTestFrame) bool { return f.Cols == 50 && f.Rows == 20 })
	viewer.await(t, "control", func(f viewerTestFrame) bool { return f.State == "guest" && f.Fit })

	if err := manager.TakeBackGuest(tab.ID); err != nil {
		t.Fatal(err)
	}
	revoked := viewer.await(t, "control", func(f viewerTestFrame) bool { return f.State == "revoked" })
	if want := clock.Now().Add(guestTakeBackCooldown).UnixMilli(); revoked.Until != want {
		t.Fatalf("revoked until = %d, want %d", revoked.Until, want)
	}
	if info := tab.Info(); info.GuestControl != "" || info.SizeOwner != "owner-client" {
		t.Fatalf("after take-back: guest %q owner %q", info.GuestControl, info.SizeOwner)
	}
	clock.Advance(guestTakeBackCooldown)
	if err := manager.WriteGuest(ctx, tab.ID, "preview-link-ra", []byte("x"), time.Hour); err != nil {
		t.Fatalf("after cooldown: %v", err)
	}

	if err := manager.KickViewer(tab.ID, "ra"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-kicked:
	case <-time.After(5 * time.Second):
		t.Fatal("kick callback not called")
	}
	info := tab.Info()
	if info.GuestControl != "" {
		t.Fatalf("guest control after kick = %q", info.GuestControl)
	}
	if _, ok := manager.PreviewViewer(tab.ID, "preview-link-ra"); ok {
		t.Fatal("kicked relay viewer still listed")
	}
	if err := manager.KickViewer(tab.ID, "ra"); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("second kick = %v, want ErrInvalidOptions", err)
	}
}

// TestRelayViewerDetachReleasesControl pins the relay's cleanup: detaching a relayed viewer ends its control so another
// guest can take over at once.
func TestRelayViewerDetachReleasesControl(t *testing.T) {
	manager, _, tab := openViewerTestTab(t)
	ctx := context.Background()
	attachTestRelayViewer(t, manager, tab, "ra", 1, nil)
	attachTestRelayViewer(t, manager, tab, "rb", 2, nil)
	if err := manager.WriteGuest(ctx, tab.ID, "preview-link-ra", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	manager.DetachRelayViewer(tab.ID, "preview-link-ra")
	manager.DetachRelayViewer(tab.ID, "preview-link-ra")
	if info := tab.Info(); info.GuestControl != "" {
		t.Fatalf("guest control after detach = %q", info.GuestControl)
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-link-rb", []byte("y"), time.Hour); err != nil {
		t.Fatalf("other guest after detach: %v", err)
	}
}

// TestRelayControlShellSendsOnlyResize pins the server side: a shell whose feeder arbitrates control gives its viewers
// resize frames but none of its own control or presence frames, which would contradict the feeder's.
func TestRelayControlShellSendsOnlyResize(t *testing.T) {
	manager, _ := newGuestControlManager(t, make(chan ControlEvent, 256))
	ctx := context.Background()
	shell, err := manager.RegisterRemoteSession(ctx, RemoteSessionOptions{OwnerID: "user-1", Title: "relay", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if manager.RelayControl(shell.ID) {
		t.Fatal("new shell reports relay control")
	}
	if err := manager.SetRelayControl(shell.ID); err != nil {
		t.Fatal(err)
	}
	if !manager.RelayControl(shell.ID) {
		t.Fatal("RelayControl = false after SetRelayControl")
	}
	tab, err := manager.Tab(shell.ID)
	if err != nil {
		t.Fatal(err)
	}
	receiver := attachTestViewer(t, manager, tab, "sv")
	if err := manager.ResizeRemote(ctx, shell.ID, 100, 30); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SetViewerName(shell.ID, "preview-share-sv", "renamed"); err != nil {
		t.Fatal(err)
	}
	if err := manager.ResizeRemote(ctx, shell.ID, 90, 25); err != nil {
		t.Fatal(err)
	}
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		frame, err := receiver.Next(readCtx)
		if err != nil {
			t.Fatalf("awaiting the second resize: %v", err)
		}
		_ = receiver.Ack(frame.Sequence)
		var decoded viewerTestFrame
		if json.Unmarshal(frame.Data, &decoded) != nil {
			continue
		}
		switch decoded.Type {
		case "control", "presence":
			t.Fatalf("relayed shell sent its own %s frame: %s", decoded.Type, frame.Data)
		case "resize":
			if decoded.Cols == 90 && decoded.Rows == 25 {
				return
			}
		}
	}
}
