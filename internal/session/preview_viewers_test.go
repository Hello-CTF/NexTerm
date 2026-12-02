package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

type viewerTestFrame struct {
	Type    string          `json:"type"`
	Cols    uint32          `json:"cols"`
	Rows    uint32          `json:"rows"`
	State   string          `json:"state"`
	Holder  *PreviewViewer  `json:"holder"`
	Fit     bool            `json:"fit"`
	Until   int64           `json:"until"`
	Viewers []PreviewViewer `json:"viewers"`
}

func openViewerTestTab(t *testing.T) (*Manager, *sessionTestClock, *Tab) {
	t.Helper()
	clock := newSessionTestClock()
	events := make(chan ControlEvent, 64)
	done := make(chan struct{})
	drained := make(chan struct{})
	// Registered first, so it runs after the manager closes.
	t.Cleanup(func() {
		close(done)
		<-drained
	})
	go func() {
		defer close(drained)
		for {
			select {
			case <-events:
			case <-done:
				return
			}
		}
	}()
	manager, _, _, session := openGridTestSessionAt(t, events, clock.Now)
	tab := openTestTab(t, manager, session, "owner-client", "owner-1")
	return manager, clock, tab
}

func attachTestViewer(t *testing.T, manager *Manager, tab *Tab, viewerID string) *hub.Receiver {
	t.Helper()
	channel := "spec-" + viewerID
	if _, err := manager.AttachSpectator(context.Background(), tab.ID, SpectateOptions{
		ClientID: "preview-share-" + viewerID, ChannelID: channel, ViewerID: viewerID,
	}); err != nil {
		t.Fatal(err)
	}
	receiver, err := manager.Hub().Bind(channel)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = receiver.Close() })
	return receiver
}

// awaitViewerFrame reads the viewer channel until a JSON frame of the type matches, skipping output and other frames.
func awaitViewerFrame(t *testing.T, receiver *hub.Receiver, frameType string, match func(viewerTestFrame) bool) viewerTestFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		frame, err := receiver.Next(ctx)
		if err != nil {
			t.Fatalf("awaiting %s frame: %v", frameType, err)
		}
		_ = receiver.Ack(frame.Sequence)
		if frame.Kind != hub.FrameJSON {
			continue
		}
		var decoded viewerTestFrame
		if err := json.Unmarshal(frame.Data, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Type == frameType && (match == nil || match(decoded)) {
			return decoded
		}
	}
}

// TestViewerFramesFollowResizeAndControl pins the viewer channel: after the snapshot a viewer learns the control
// state and presence, every PTY resize reaches it as a resize frame, and a guest taking control is announced to every
// viewer from its own perspective (guest for the holder, busy for the others).
func TestViewerFramesFollowResizeAndControl(t *testing.T) {
	manager, _, tab := openViewerTestTab(t)
	ctx := context.Background()
	viewerA := attachTestViewer(t, manager, tab, "va")
	viewerB := attachTestViewer(t, manager, tab, "vb")

	awaitViewerFrame(t, viewerA, "control", func(f viewerTestFrame) bool { return f.State == "owner" })
	presence := awaitViewerFrame(t, viewerA, "presence", func(f viewerTestFrame) bool { return len(f.Viewers) == 2 })
	if presence.Viewers[0].ID != "va" || presence.Viewers[0].Ordinal != 1 || presence.Viewers[1].ID != "vb" || presence.Viewers[1].Ordinal != 2 {
		t.Fatalf("presence = %+v", presence.Viewers)
	}

	if err := manager.Resize(ctx, tab.ID, "owner-client", 100, 30); err != nil {
		t.Fatal(err)
	}
	awaitViewerFrame(t, viewerA, "resize", func(f viewerTestFrame) bool { return f.Cols == 100 && f.Rows == 30 })
	awaitViewerFrame(t, viewerB, "resize", func(f viewerTestFrame) bool { return f.Cols == 100 && f.Rows == 30 })

	if err := manager.WriteGuest(ctx, tab.ID, "preview-share-va", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	awaitViewerFrame(t, viewerA, "control", func(f viewerTestFrame) bool { return f.State == "guest" && !f.Fit })
	busy := awaitViewerFrame(t, viewerB, "control", func(f viewerTestFrame) bool { return f.State == "busy" })
	if busy.Holder == nil || busy.Holder.ID != "va" {
		t.Fatalf("busy holder = %+v, want va", busy.Holder)
	}
}

// TestFitGuestOnlyForControllerAndRevertsOnOwnerInput pins guest sizing: a viewer without control cannot size the PTY,
// the controlling guest can, and owner input gives the size back to the owner's client.
func TestFitGuestOnlyForControllerAndRevertsOnOwnerInput(t *testing.T) {
	manager, clock, tab := openViewerTestTab(t)
	ctx := context.Background()
	viewerA := attachTestViewer(t, manager, tab, "va")
	attachTestViewer(t, manager, tab, "vb")

	if err := manager.FitGuest(ctx, tab.ID, "preview-share-va", 50, 20); !errors.Is(err, ErrGuestNotInControl) {
		t.Fatalf("FitGuest without control = %v, want ErrGuestNotInControl", err)
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share-va", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := manager.FitGuest(ctx, tab.ID, "preview-share-vb", 40, 10); !errors.Is(err, ErrGuestNotInControl) {
		t.Fatalf("FitGuest from a guest without control = %v, want ErrGuestNotInControl", err)
	}
	if err := manager.FitGuest(ctx, tab.ID, "preview-share-va", 50, 20); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.SizeOwner != "preview-share-va" || info.Cols != 50 || info.Rows != 20 {
		t.Fatalf("after FitGuest: size owner %q %dx%d", info.SizeOwner, info.Cols, info.Rows)
	}
	awaitViewerFrame(t, viewerA, "control", func(f viewerTestFrame) bool { return f.State == "guest" && f.Fit })
	// The owner's view resizing while the guest owns the size does not reach the PTY.
	if err := manager.Resize(ctx, tab.ID, "owner-client", 90, 30); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.Cols != 50 {
		t.Fatalf("owner view resized a guest-sized PTY: %dx%d", info.Cols, info.Rows)
	}

	clock.Advance(time.Second)
	if err := manager.Write(ctx, tab.ID, "owner-client", []byte("y")); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "" || info.SizeOwner != "owner-client" {
		t.Fatalf("after owner input: guest %q size owner %q", info.GuestControl, info.SizeOwner)
	}
	awaitViewerFrame(t, viewerA, "control", func(f viewerTestFrame) bool { return f.State == "owner" })
	if err := manager.Resize(ctx, tab.ID, "owner-client", 90, 30); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.Cols != 90 || info.Rows != 30 {
		t.Fatalf("owner size after take-back = %dx%d", info.Cols, info.Rows)
	}
	if err := manager.FitGuest(ctx, tab.ID, "preview-share-va", 50, 20); !errors.Is(err, ErrGuestNotInControl) {
		t.Fatalf("FitGuest after losing control = %v, want ErrGuestNotInControl", err)
	}
}

// TestTakeBackGuestRevertsSizeAndBlocks pins the owner's explicit take-back: the guest loses control and the size,
// guests are refused for the cooldown, and free input resumes after it.
func TestTakeBackGuestRevertsSizeAndBlocks(t *testing.T) {
	manager, clock, tab := openViewerTestTab(t)
	ctx := context.Background()
	viewerA := attachTestViewer(t, manager, tab, "va")

	if err := manager.WriteGuest(ctx, tab.ID, "preview-share-va", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := manager.FitGuest(ctx, tab.ID, "preview-share-va", 50, 20); err != nil {
		t.Fatal(err)
	}
	if err := manager.TakeBackGuest(tab.ID); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "" || info.SizeOwner != "owner-client" {
		t.Fatalf("after take-back: guest %q size owner %q", info.GuestControl, info.SizeOwner)
	}
	revoked := awaitViewerFrame(t, viewerA, "control", func(f viewerTestFrame) bool { return f.State == "revoked" })
	if want := clock.Now().Add(guestTakeBackCooldown).UnixMilli(); revoked.Until != want {
		t.Fatalf("revoked until = %d, want %d", revoked.Until, want)
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share-va", []byte("x"), time.Hour); !errors.Is(err, ErrGuestControlRevoked) {
		t.Fatalf("WriteGuest during the cooldown = %v, want ErrGuestControlRevoked", err)
	}
	clock.Advance(guestTakeBackCooldown)
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share-va", []byte("x"), time.Hour); err != nil {
		t.Fatalf("WriteGuest after the cooldown = %v", err)
	}
}

// TestFitGuestHostGivesSizeBack pins the guest's own "restore the sharer's size": the size returns to the owner and
// the guest keeps control.
func TestFitGuestHostGivesSizeBack(t *testing.T) {
	manager, _, tab := openViewerTestTab(t)
	ctx := context.Background()
	attachTestViewer(t, manager, tab, "va")
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share-va", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := manager.FitGuest(ctx, tab.ID, "preview-share-va", 50, 20); err != nil {
		t.Fatal(err)
	}
	if err := manager.FitGuestHost(tab.ID, "preview-share-va"); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "preview-share-va" || info.SizeOwner != "owner-client" {
		t.Fatalf("after FitGuestHost: guest %q size owner %q", info.GuestControl, info.SizeOwner)
	}
}

// TestViewerDisconnectKeepsOtherGuest pins per-viewer identity: one viewer leaving neither releases nor disturbs the
// control another viewer holds.
func TestViewerDisconnectKeepsOtherGuest(t *testing.T) {
	manager, _, tab := openViewerTestTab(t)
	ctx := context.Background()
	attachTestViewer(t, manager, tab, "va")
	attachTestViewer(t, manager, tab, "vb")
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share-va", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := manager.DetachChannel("spec-vb"); err != nil {
		t.Fatal(err)
	}
	if err := manager.ReleaseGuest(tab.ID, "preview-share-vb"); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "preview-share-va" {
		t.Fatalf("guest control after another viewer left = %q", info.GuestControl)
	}
}

// TestKickViewer pins the owner's kick: the viewer's channel ends, its control ends, the preview server learns once
// that it was kicked, and other viewers stay.
func TestKickViewer(t *testing.T) {
	manager, _, tab := openViewerTestTab(t)
	ctx := context.Background()
	viewerA := attachTestViewer(t, manager, tab, "va")
	viewerB := attachTestViewer(t, manager, tab, "vb")
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share-va", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := manager.KickViewer(tab.ID, "va"); err != nil {
		t.Fatal(err)
	}
	if err := manager.KickViewer(tab.ID, "missing"); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("kick of an unknown viewer = %v, want ErrInvalidOptions", err)
	}
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		frame, err := viewerA.Next(readCtx)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("kicked viewer's channel did not end")
			}
			break
		}
		_ = viewerA.Ack(frame.Sequence)
	}
	if info := tab.Info(); info.GuestControl != "" {
		t.Fatalf("guest control after kick = %q", info.GuestControl)
	}
	if !manager.ViewerKicked(tab.ID, "preview-share-va") {
		t.Fatal("ViewerKicked = false for the kicked viewer")
	}
	if manager.ViewerKicked(tab.ID, "preview-share-va") || manager.ViewerKicked(tab.ID, "preview-share-vb") {
		t.Fatal("ViewerKicked reported a viewer twice or one that was not kicked")
	}
	presence := awaitViewerFrame(t, viewerB, "presence", func(f viewerTestFrame) bool { return len(f.Viewers) == 1 })
	if presence.Viewers[0].ID != "vb" {
		t.Fatalf("presence after kick = %+v", presence.Viewers)
	}
}

// TestViewerNamesReachOwner pins the owner's view of the viewers: the control event lists them with the controlling
// guest, and a display name is sanitized and length-limited.
func TestViewerNamesReachOwner(t *testing.T) {
	events := make(chan ControlEvent, 256)
	manager, _ := newGuestControlManager(t, events)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "viewer-names", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openTestTab(t, manager, connected, "owner-client", "owner-1")
	attachTestViewer(t, manager, tab, "va")
	name, err := manager.SetViewerName(tab.ID, "preview-share-va", "  Al\x1b[31mice‮ \t Bob  ")
	if err != nil {
		t.Fatal(err)
	}
	if name != "Al[31mice Bob" {
		t.Fatalf("sanitized name = %q", name)
	}
	long, err := manager.SetViewerName(tab.ID, "preview-share-va", fmt.Sprintf("%040d", 0))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(long)) != PreviewViewerNameMax {
		t.Fatalf("long name kept %d runes, want %d", len([]rune(long)), PreviewViewerNameMax)
	}
	if _, err := manager.SetViewerName(tab.ID, "preview-share-va", "Alice"); err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share-va", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case event := <-events:
			if len(event.PreviewViewers) == 1 && event.PreviewViewers[0].Name == "Alice" && event.PreviewViewers[0].Controlling {
				if event.PreviewViewers[0].ID != "va" || event.GuestControl != "preview-share-va" {
					t.Fatalf("control event = %+v", event)
				}
				if _, err := manager.SetViewerName(tab.ID, "preview-share-missing", "x"); !errors.Is(err, ErrInvalidOptions) {
					t.Fatalf("rename of an unknown viewer = %v", err)
				}
				return
			}
		case <-deadline:
			t.Fatal("no control event listing the controlling viewer")
		}
	}
}

// TestGuestControlConcurrentViewers shakes guest writes, sizing, take-back, kick and owner input from several viewers
// at once; run with -race.
func TestGuestControlConcurrentViewers(t *testing.T) {
	manager, _, tab := openViewerTestTab(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for index := range 4 {
		viewerID := fmt.Sprintf("v%d", index)
		client := "preview-share-" + viewerID
		attachTestViewer(t, manager, tab, viewerID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := range 20 {
				_ = manager.WriteGuest(ctx, tab.ID, client, []byte("x"), time.Millisecond)
				_ = manager.FitGuest(ctx, tab.ID, client, uint32(40+round), 20)
				_, _ = manager.SetViewerName(tab.ID, client, fmt.Sprintf("n%d", round))
				_ = manager.FitGuestHost(tab.ID, client)
				_ = manager.ReleaseGuest(tab.ID, client)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 20 {
			_ = manager.Write(ctx, tab.ID, "owner-client", []byte("y"))
			_ = manager.TakeBackGuest(tab.ID)
			_ = manager.Resize(ctx, tab.ID, "owner-client", 80, 24)
		}
		_ = manager.KickViewer(tab.ID, "v0")
	}()
	wg.Wait()
	tab.mu.Lock()
	defer tab.mu.Unlock()
	if tab.guestControl != "" && tab.viewerLocked(tab.guestControl) == nil {
		t.Fatalf("guest control %q held by a client without a viewer channel", tab.guestControl)
	}
	if tab.sizeOwner != "" && tab.sizeOwner != tab.guestControl && !tab.clientAttachedLocked(tab.sizeOwner) {
		t.Fatalf("size owner %q is neither the guest nor an attached owner client", tab.sizeOwner)
	}
}

// TestGuestOwnerControlsCheckTabOwnership pins the owner checks of take-back and kick: another account is refused and
// leaves the guest's control and the viewer in place; the owner succeeds.
func TestGuestOwnerControlsCheckTabOwnership(t *testing.T) {
	manager, _ := newGuestControlManager(t, nil)
	alice := ipc.WithUserID(context.Background(), "alice")
	bob := ipc.WithUserID(context.Background(), "bob")
	connected, err := manager.Connect(alice, Asset{ID: "owner-checks", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	info, err := manager.OpenTab(alice, OpenTabOptions{SessionID: connected.ID, ClientID: "owner-client", ChannelID: "owner-1", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	tab, err := manager.Tab(info.ID)
	if err != nil {
		t.Fatal(err)
	}
	attachTestViewer(t, manager, tab, "va")
	if err := manager.WriteGuest(context.Background(), tab.ID, "preview-share-va", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}

	if err := manager.TakeBackGuestFor(bob, tab.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("take-back by another account = %v, want ErrForbidden", err)
	}
	if err := manager.KickViewerFor(bob, tab.ID, "va"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("kick by another account = %v, want ErrForbidden", err)
	}
	if err := manager.TakeBackGuestFor(context.Background(), tab.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("take-back without an account = %v, want ErrForbidden", err)
	}
	if got := tab.Info().GuestControl; got != "preview-share-va" {
		t.Fatalf("guest control after refused requests = %q", got)
	}
	if _, ok := manager.PreviewViewer(tab.ID, "preview-share-va"); !ok {
		t.Fatal("refused kick removed the viewer")
	}

	if err := manager.TakeBackGuestFor(alice, tab.ID); err != nil {
		t.Fatal(err)
	}
	if got := tab.Info().GuestControl; got != "" {
		t.Fatalf("guest control after the owner's take-back = %q", got)
	}
	if err := manager.KickViewerFor(alice, tab.ID, "va"); err != nil {
		t.Fatal(err)
	}
	if _, ok := manager.PreviewViewer(tab.ID, "preview-share-va"); ok {
		t.Fatal("viewer still attached after the owner's kick")
	}
}

// TestResyncViewerAfterStaleReply pins the reply/announcement interplay: a takeover the owner undoes before the viewer
// sync runs leaves nothing changed for the sync, so a viewer told "guest" by its write reply would keep that state.
// ResyncViewer, given the state a reply told, makes the next sync announce the current state again when they differ,
// and leaves a matching reply alone.
func TestResyncViewerAfterStaleReply(t *testing.T) {
	manager, _, tab := openViewerTestTab(t)
	viewer := attachTestViewer(t, manager, tab, "va")
	awaitViewerFrame(t, viewer, "control", func(f viewerTestFrame) bool { return f.State == "owner" })

	manager.ResyncViewer(tab.ID, "preview-share-va", "owner")
	tab.mu.Lock()
	announced := tab.viewerLocked("preview-share-va").control
	tab.mu.Unlock()
	if announced == "" {
		t.Fatal("a reply matching the announced state forgot it")
	}
	manager.ResyncViewer(tab.ID, "preview-share-va", "guest")
	awaitViewerFrame(t, viewer, "control", func(f viewerTestFrame) bool { return f.State == "owner" })
}
