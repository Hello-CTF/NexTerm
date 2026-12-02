package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func controlEventRecorder(events chan<- ControlEvent) Emitter {
	return EmitterFunc(func(_ context.Context, event Event) error {
		if event.Topic == TopicTerminalControl {
			events <- event.Payload.(ControlEvent)
		}
		return nil
	})
}

func newGuestControlManager(t *testing.T, events chan ControlEvent) (*Manager, *fakeConnector) {
	t.Helper()
	connector := newFakeConnector()
	config := Config{Connector: connector, Terminals: newFakeTerminalFactory()}
	if events != nil {
		config.Emitter = controlEventRecorder(events)
	}
	manager := NewManager(config)
	t.Cleanup(func() { _ = manager.Close() })
	return manager, connector
}

func openGuestArbitrationTab(t *testing.T, manager *Manager, session *Session) *Tab {
	t.Helper()
	tab := openTestTab(t, manager, session, "owner-client", "owner-1")
	if err := manager.DetachChannel("owner-1"); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "" || info.SizeOwner != "" {
		t.Fatalf("precondition: guest control = %q size owner = %q, want empty", info.GuestControl, info.SizeOwner)
	}
	return tab
}

// attachGuestView gives client the lightest preview view, a relayed viewer, since WriteGuest refuses a guest that
// watches nothing. A relayed viewer adds no subscriber, so the owner's size and answering are unaffected.
func attachGuestView(t *testing.T, manager *Manager, tabID string, clients ...string) {
	t.Helper()
	for _, client := range clients {
		if err := manager.AttachRelayViewer(context.Background(), tabID, RelayViewerOptions{ClientID: client, ViewerID: client, Sink: func([]byte) {}}); err != nil {
			t.Fatal(err)
		}
	}
}

func guestLeaseState(tab *Tab) (string, time.Time) {
	tab.mu.Lock()
	defer tab.mu.Unlock()
	if tab.guestControl == "" {
		return "", tab.guestLeaseUntil
	}
	return tab.guestControl, tab.guestLeaseUntil
}

func forceExpireGuestLease(t *testing.T, tab *Tab) {
	t.Helper()
	tab.mu.Lock()
	defer tab.mu.Unlock()
	if tab.guestControl == "" {
		t.Fatal("precondition: no guest lease to expire")
	}
	tab.guestLeaseUntil = time.Now().Add(-time.Second)
}

func drainControlEvents(events chan ControlEvent) {
	for {
		select {
		case <-events:
		default:
			return
		}
	}
}

// TestWriteGuestTakesControlAndWrites pins the basic path: with no owner attached, a guest write takes
// input control (emits a control event), bytes land in the PTY
// channel, and a second write from the same guest renews the lease (expiry advances, no repeated event); after
// lease expiry the same guest can still renew and resume.
func TestWriteGuestTakesControlAndWrites(t *testing.T) {
	events := make(chan ControlEvent, 64)
	manager, connector := newGuestControlManager(t, events)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "guest-basic", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)
	channel := connector.transport(0).channel(0)
	attachGuestView(t, manager, tab.ID, "preview-share1")

	drainControlEvents(events)
	before := time.Now()
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share1", []byte("ls\n"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := string(channel.written()); got != "ls\n" {
		t.Fatalf("pty input = %q, want %q", got, "ls\n")
	}
	if info := tab.Info(); info.GuestControl != "preview-share1" {
		t.Fatalf("guest control = %q, want preview-share1", info.GuestControl)
	}
	lease, until := guestLeaseState(tab)
	if lease != "preview-share1" || !until.After(before) {
		t.Fatalf("lease = %q until %v, want preview-share1 after %v", lease, until, before)
	}
	event := <-events
	if event.GuestControl != "preview-share1" {
		t.Fatalf("control event guest control = %q, want preview-share1", event.GuestControl)
	}

	// The same guest renews: the expiry advances and no control event is emitted again.
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share1", []byte("pwd\n"), 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := string(channel.written()); got != "ls\npwd\n" {
		t.Fatalf("pty input = %q, want %q", got, "ls\npwd\n")
	}
	_, until2 := guestLeaseState(tab)
	if !until2.After(until) {
		t.Fatalf("renewal did not advance lease: %v -> %v", until, until2)
	}
	select {
	case unexpected := <-events:
		t.Fatalf("renewal emitted unexpected control event: %+v", unexpected)
	default:
	}

	// After lease expiry the same guest can still write and resume.
	forceExpireGuestLease(t, tab)
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share1", []byte("again\n"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "preview-share1" {
		t.Fatalf("guest control after expired renew = %q", info.GuestControl)
	}
}

// TestWriteGuestOwnerAttached pins free input: an attached owner client that has not typed does not keep a guest
// out, so the guest's write takes control and reaches the PTY; the size stays with the owner. It replaces
// TestWriteGuestOwnerActive, which pinned the superseded rule that any attached owner client refused guests (the
// sharer always has the tab open, so control never worked).
func TestWriteGuestOwnerAttached(t *testing.T) {
	manager, connector := newGuestControlManager(t, nil)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "guest-owner", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openTestTab(t, manager, connected, "owner-client", "owner-1")
	channel := connector.transport(0).channel(0)
	attachGuestView(t, manager, tab.ID, "preview-share1")

	if err := manager.WriteGuest(ctx, tab.ID, "preview-share1", []byte("ls\n"), time.Minute); err != nil {
		t.Fatalf("WriteGuest with an idle owner attached = %v", err)
	}
	if got := string(channel.written()); got != "ls\n" {
		t.Fatalf("pty input = %q, want %q", got, "ls\n")
	}
	if info := tab.Info(); info.GuestControl != "preview-share1" || info.SizeOwner != "owner-client" {
		t.Fatalf("guest control = %q size owner = %q, want preview-share1 and owner-client", info.GuestControl, info.SizeOwner)
	}
}

// TestWriteGuestGuestBusyUntilLeaseExpiry pins guest-to-guest arbitration: while the controlling guest's lease
// runs, another guest gets ErrGuestControlBusy and its bytes never reach the PTY; once the lease lapses the other
// guest takes control over. The superseded version expected ErrGuestControlOwner here and kept guests out for as
// long as the holder stayed connected.
func TestWriteGuestGuestBusyUntilLeaseExpiry(t *testing.T) {
	manager, connector := newGuestControlManager(t, nil)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "guest-busy", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)
	channel := connector.transport(0).channel(0)

	if _, err := manager.AttachSpectator(ctx, tab.ID, SpectateOptions{ClientID: "preview-a", ChannelID: "spec-a"}); err != nil {
		t.Fatal(err)
	}
	attachGuestView(t, manager, tab.ID, "preview-b")
	if err := manager.WriteGuest(ctx, tab.ID, "preview-a", []byte("a\n"), time.Hour); err != nil {
		t.Fatal(err)
	}
	err = manager.WriteGuest(ctx, tab.ID, "preview-b", []byte("b\n"), time.Hour)
	if !errors.Is(err, ErrGuestControlBusy) {
		t.Fatalf("write while another guest controls = %v, want ErrGuestControlBusy", err)
	}
	if got := string(channel.written()); got != "a\n" {
		t.Fatalf("rejected write reached pty: %q", got)
	}

	forceExpireGuestLease(t, tab)
	if err := manager.WriteGuest(ctx, tab.ID, "preview-b", []byte("b\n"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "preview-b" {
		t.Fatalf("guest control = %q, want preview-b", info.GuestControl)
	}
	if got := string(channel.written()); got != "a\nb\n" {
		t.Fatalf("pty input = %q, want %q", got, "a\nb\n")
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-a", []byte("a\n"), time.Hour); !errors.Is(err, ErrGuestControlBusy) {
		t.Fatalf("previous holder after takeover = %v, want ErrGuestControlBusy", err)
	}
}

// TestWriteGuestOwnerInputPreempts pins the owner taking input back: owner input ends a controlling guest's control
// and lease at once, the guest is refused with ErrGuestControlOwner while the owner typed within guestOwnerHold, and
// may type again once the owner has been idle for the hold. An automatic reply from the owner's emulator is not
// owner input and does not preempt.
func TestWriteGuestOwnerInputPreempts(t *testing.T) {
	clock := newSessionTestClock()
	connector := newFakeConnector()
	manager := NewManager(Config{Connector: connector, Terminals: newFakeTerminalFactory(), Now: clock.Now})
	t.Cleanup(func() { _ = manager.Close() })
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "guest-preempt", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openTestTab(t, manager, connected, "owner-client", "owner-1")
	channel := connector.transport(0).channel(0)
	attachGuestView(t, manager, tab.ID, "preview-share1")

	if err := manager.WriteGuest(ctx, tab.ID, "preview-share1", []byte("ls\n"), time.Hour); err != nil {
		t.Fatal(err)
	}
	// A cursor position report the owner's terminal answered for the guest's program.
	if err := manager.Write(ctx, tab.ID, "owner-client", []byte("\x1b[5;1R")); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "preview-share1" {
		t.Fatalf("an automatic reply took control from the guest: %q", info.GuestControl)
	}
	if err := manager.Write(ctx, tab.ID, "owner-client", []byte("id\n")); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "" || info.SizeOwner != "owner-client" {
		t.Fatalf("guest control = %q size owner = %q, want none and owner-client", info.GuestControl, info.SizeOwner)
	}
	if lease, _ := guestLeaseState(tab); lease != "" {
		t.Fatalf("owner input left guest lease %q", lease)
	}
	err = manager.WriteGuest(ctx, tab.ID, "preview-share1", []byte("denied\n"), time.Hour)
	if !errors.Is(err, ErrGuestControlOwner) {
		t.Fatalf("WriteGuest right after owner input = %v, want ErrGuestControlOwner", err)
	}
	clock.Advance(guestOwnerHold)
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share1", []byte("pwd\n"), time.Hour); err != nil {
		t.Fatalf("WriteGuest after the owner hold = %v", err)
	}
	if got := string(channel.written()); got != "ls\n\x1b[5;1Rid\npwd\n" {
		t.Fatalf("pty input = %q", got)
	}
}

// TestReleaseGuest pins the release semantics: control is handed back (control event) and
// the lease is cleared; repeated calls and calls from unrelated guests are idempotent no-ops; other guests take over immediately after release.
func TestReleaseGuest(t *testing.T) {
	events := make(chan ControlEvent, 64)
	manager, _ := newGuestControlManager(t, events)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "guest-release", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)
	attachGuestView(t, manager, tab.ID, "preview-a", "preview-b")

	if err := manager.WriteGuest(ctx, tab.ID, "preview-a", []byte("a\n"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := manager.ReleaseGuest(tab.ID, "preview-b"); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "preview-a" {
		t.Fatalf("unrelated ReleaseGuest changed guest control to %q", info.GuestControl)
	}

	drainControlEvents(events)
	if err := manager.ReleaseGuest(tab.ID, "preview-a"); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "" {
		t.Fatalf("guest control after release = %q, want empty", info.GuestControl)
	}
	if lease, _ := guestLeaseState(tab); lease != "" {
		t.Fatalf("release left lease %q", lease)
	}
	if event := <-events; event.GuestControl != "" {
		t.Fatalf("release event guest control = %q, want empty", event.GuestControl)
	}

	if err := manager.ReleaseGuest(tab.ID, "preview-a"); err != nil {
		t.Fatalf("idempotent ReleaseGuest = %v", err)
	}
	select {
	case unexpected := <-events:
		t.Fatalf("idempotent ReleaseGuest emitted unexpected event: %+v", unexpected)
	default:
	}

	if err := manager.WriteGuest(ctx, tab.ID, "preview-b", []byte("b\n"), time.Hour); err != nil {
		t.Fatalf("guest take-over after release: %v", err)
	}
	if info := tab.Info(); info.GuestControl != "preview-b" {
		t.Fatalf("guest control = %q, want preview-b", info.GuestControl)
	}
}

// TestWriteGuestDisconnectCleanup pins the disconnect interaction: when the controlling guest's subscription drops,
// its control and lease end, so another guest takes control at once. Each preview connection has its own guest ID,
// so the superseded reconnect grace (the lease outliving the subscription) only kept other guests out.
func TestWriteGuestDisconnectCleanup(t *testing.T) {
	manager, _ := newGuestControlManager(t, nil)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "guest-disconnect", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)

	if _, err := manager.AttachSpectator(ctx, tab.ID, SpectateOptions{ClientID: "preview-share1", ChannelID: "spec-1"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share1", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := manager.DetachChannel("spec-1"); err != nil {
		t.Fatal(err)
	}
	if lease, _ := guestLeaseState(tab); lease != "" {
		t.Fatalf("guest control after disconnect = %q, want empty", lease)
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-share1", []byte("x"), time.Hour); !errors.Is(err, ErrGuestNoView) {
		t.Fatalf("write from the guest that left = %v, want ErrGuestNoView", err)
	}
	attachGuestView(t, manager, tab.ID, "preview-other")
	if err := manager.WriteGuest(ctx, tab.ID, "preview-other", []byte("y"), time.Hour); err != nil {
		t.Fatalf("other guest after the holder left = %v", err)
	}
	if info := tab.Info(); info.GuestControl != "preview-other" {
		t.Fatalf("guest control = %q, want preview-other", info.GuestControl)
	}
}

// TestWriteGuestRefusesGuestWithoutView pins that only a watching guest types: a client that never attached a view,
// and a viewer the owner kicked (spectator or relayed) whose input is still in flight, are refused with
// ErrGuestNoView, take no control and write nothing.
func TestWriteGuestRefusesGuestWithoutView(t *testing.T) {
	manager, connector := newGuestControlManager(t, nil)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "guest-noview", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)
	channel := connector.transport(0).channel(0)

	if err := manager.WriteGuest(ctx, tab.ID, "preview-stranger", []byte("x"), time.Hour); !errors.Is(err, ErrGuestNoView) {
		t.Fatalf("write without a view = %v, want ErrGuestNoView", err)
	}
	if _, err := manager.AttachSpectator(ctx, tab.ID, SpectateOptions{ClientID: "preview-share-sv", ChannelID: "spec-sv", ViewerID: "sv"}); err != nil {
		t.Fatal(err)
	}
	attachGuestView(t, manager, tab.ID, "preview-link-rv")
	for _, kick := range []struct{ viewerID, client string }{{"sv", "preview-share-sv"}, {"preview-link-rv", "preview-link-rv"}} {
		if err := manager.KickViewer(tab.ID, kick.viewerID); err != nil {
			t.Fatal(err)
		}
		if err := manager.WriteGuest(ctx, tab.ID, kick.client, []byte("x"), time.Hour); !errors.Is(err, ErrGuestNoView) {
			t.Fatalf("write from kicked viewer %s = %v, want ErrGuestNoView", kick.viewerID, err)
		}
	}
	if info := tab.Info(); info.GuestControl != "" {
		t.Fatalf("guest control = %q, want none", info.GuestControl)
	}
	if got := channel.written(); len(got) != 0 {
		t.Fatalf("refused writes reached the pty: %q", got)
	}
}

// TestTakeBackGuestUnsupportedTab pins that a take-back on a tab guests cannot type into is refused and announces
// nothing: a WinRM tab and a remote shell whose feeder does not arbitrate control return ErrUnsupported, while a
// relay-controlled shell accepts it.
func TestTakeBackGuestUnsupportedTab(t *testing.T) {
	events := make(chan ControlEvent, 64)
	manager, _ := newGuestControlManager(t, events)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "takeback-winrm", Kind: KindWinRM})
	if err != nil {
		t.Fatal(err)
	}
	winrm := openTestTab(t, manager, connected, "owner-client", "owner-1")
	remote, err := manager.RegisterRemoteSession(ctx, RemoteSessionOptions{OwnerID: "user-1", Title: "relay", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	drainControlEvents(events)
	for _, tabID := range []string{winrm.ID, remote.ID} {
		if err := manager.TakeBackGuest(tabID); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("take-back on %s = %v, want ErrUnsupported", tabID, err)
		}
	}
	select {
	case event := <-events:
		t.Fatalf("refused take-back announced %+v", event)
	case <-time.After(50 * time.Millisecond):
	}
	if err := manager.SetRelayControl(remote.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.TakeBackGuest(remote.ID); err != nil {
		t.Fatalf("take-back on a relay-controlled shell = %v", err)
	}
}

// TestWriteGuestUnsupportedKinds pins the capability boundary: KindRemote shells and non-ptyBacked
// (WinRM) tabs always return ErrUnsupported, whoever is attached.
func TestWriteGuestUnsupportedKinds(t *testing.T) {
	manager, _ := newGuestControlManager(t, nil)
	ctx := context.Background()

	remote, err := manager.RegisterRemoteSession(ctx, RemoteSessionOptions{OwnerID: "user-1", Title: "relay", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteGuest(ctx, remote.ID, "preview-a", []byte("x"), time.Minute); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("remote WriteGuest = %v, want ErrUnsupported", err)
	}
	if err := manager.ReleaseGuest(remote.ID, "preview-a"); err != nil {
		t.Fatalf("remote ReleaseGuest = %v, want nil no-op", err)
	}

	connected, err := manager.Connect(ctx, Asset{ID: "guest-winrm", Kind: KindWinRM})
	if err != nil {
		t.Fatal(err)
	}
	tab := openTestTab(t, manager, connected, "owner-client", "owner-1")
	if err := manager.WriteGuest(ctx, tab.ID, "preview-a", []byte("x"), time.Minute); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("winrm WriteGuest = %v, want ErrUnsupported", err)
	}
}

// TestWriteGuestClosedTab pins the closed boundary: after a tab closes, both write and release are rejected.
func TestWriteGuestClosedTab(t *testing.T) {
	manager, _ := newGuestControlManager(t, nil)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "guest-closed", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)
	if err := manager.CloseTab(tab.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteGuest(ctx, tab.ID, "preview-a", []byte("x"), time.Minute); !errors.Is(err, ErrTabNotFound) {
		t.Fatalf("WriteGuest on closed tab = %v, want ErrTabNotFound", err)
	}
	if err := manager.ReleaseGuest(tab.ID, "preview-a"); !errors.Is(err, ErrTabNotFound) {
		t.Fatalf("ReleaseGuest on closed tab = %v, want ErrTabNotFound", err)
	}
}

// TestWriteGuestConcurrentArbitration shakes guest write/release against owner
// input and attach/detach concurrently, exposing concurrent access issues in the lease fields with -race.
func TestWriteGuestConcurrentArbitration(t *testing.T) {
	manager, _ := newGuestControlManager(t, nil)
	ctx := context.Background()
	connected, err := manager.Connect(ctx, Asset{ID: "guest-race", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)

	var wg sync.WaitGroup
	for index := 0; index < 4; index++ {
		guest := fmt.Sprintf("preview-%d", index)
		attachGuestView(t, manager, tab.ID, guest)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := 0; round < 25; round++ {
				_ = manager.WriteGuest(ctx, tab.ID, guest, []byte("x"), 5*time.Millisecond)
				_ = manager.ReleaseGuest(tab.ID, guest)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for round := 0; round < 25; round++ {
			_ = manager.Write(ctx, tab.ID, "owner-client", []byte("y"))
			_, _ = manager.AttachTab(ctx, tab.ID, AttachOptions{ClientID: "owner-client", ChannelID: "owner-race"})
			_ = manager.Write(ctx, tab.ID, "owner-client", []byte("y"))
			_ = manager.DetachChannel("owner-race")
		}
	}()
	wg.Wait()
}
