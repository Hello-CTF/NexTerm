package session

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// holdTestRig is a manager whose SSH sessions reach one fake durable helper holding the terminal tabID, which the
// first session recovered detached, as a server holding a device terminal does.
type holdTestRig struct {
	manager   *Manager
	provider  *listingDurableProvider
	connected *Session
	tabID     string
}

func newHoldTestRig(t *testing.T, emitter Emitter) *holdTestRig {
	t.Helper()
	provider := &listingDurableProvider{fakeDurableProvider: newFakeDurableProvider()}
	tabID := ids.New()
	if _, err := provider.Create(t.Context(), base.DurableCreateOptions{ID: tabID, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(Config{
		Connector: newFakeConnector(), Terminals: newFakeTerminalFactory(),
		DurableResolver: &countingResolver{provider: provider}, OpenAccess: true, Emitter: emitter,
	})
	t.Cleanup(func() { _ = manager.Close() })
	connected := connectForRelease(t, manager, "held-"+tabID)
	if _, err := manager.RecoverRemoteDurable(t.Context(), tabID, OpenTabOptions{
		SessionID: connected.ID, Detached: true, Cols: 80, Rows: 24,
	}); err != nil {
		t.Fatal(err)
	}
	return &holdTestRig{manager: manager, provider: provider, connected: connected, tabID: tabID}
}

func (r *holdTestRig) hold(t *testing.T) func(bool) {
	t.Helper()
	release, err := r.manager.HoldDurableTab(r.tabID)
	if err != nil {
		t.Fatal(err)
	}
	return release
}

func (r *holdTestRig) tab(t *testing.T) *Tab {
	t.Helper()
	tab, err := r.manager.Tab(r.tabID)
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

func (r *holdTestRig) requireTab(t *testing.T, want bool) {
	t.Helper()
	_, err := r.manager.Tab(r.tabID)
	if exists := err == nil; exists != want {
		t.Fatalf("tab exists = %v (lookup error %v), want %v", exists, err, want)
	}
}

func (r *holdTestRig) requireNotKilled(t *testing.T) {
	t.Helper()
	r.provider.mu.Lock()
	killed := r.provider.records[r.tabID].killed
	r.provider.mu.Unlock()
	if killed != 0 {
		t.Fatalf("host process killed %d times, want it kept running", killed)
	}
}

func setSessionStatus(session *Session, status Status) {
	session.mu.Lock()
	session.status = status
	session.mu.Unlock()
}

func TestHoldDurableTabKeepsTheSessionThroughARequestedDisconnect(t *testing.T) {
	// Control: the same detached terminal without a hold lets a requested disconnect release the session.
	control := newHoldTestRig(t, nil)
	assertReleased(t, control.manager, control.connected, false, true)

	rig := newHoldTestRig(t, nil)
	release := rig.hold(t)
	assertReleased(t, rig.manager, rig.connected, false, false)
	rig.requireTab(t, true)

	release(false)
	rig.requireTab(t, true)
	assertReleased(t, rig.manager, rig.connected, false, true)
	rig.requireNotKilled(t)
}

func TestHoldDurableTabSurvivesItsLastViewerLeaving(t *testing.T) {
	rig := newHoldTestRig(t, nil)
	release := rig.hold(t)
	if _, err := rig.manager.AttachSpectator(t.Context(), rig.tabID, SpectateOptions{ClientID: "preview-v", ChannelID: "viewer", ViewerID: "v"}); err != nil {
		t.Fatal(err)
	}
	if err := rig.manager.DetachChannel("viewer"); err != nil {
		t.Fatal(err)
	}
	rig.requireTab(t, true)
	if !rig.manager.DurableHeld(rig.tabID) {
		t.Fatal("hold lost when the last viewer left")
	}
	// The record still serves the next viewer.
	if _, err := rig.manager.AttachSpectator(t.Context(), rig.tabID, SpectateOptions{ClientID: "preview-w", ChannelID: "viewer-2", ViewerID: "w"}); err != nil {
		t.Fatal(err)
	}
	release(false)
}

func TestHoldDurableTabIsNotReleasedWhenItsSessionFails(t *testing.T) {
	// Control: an unheld detached record of a failed session is released and not retried for.
	control := newHoldTestRig(t, nil)
	setSessionStatus(control.connected, StatusFailed)
	if sessionWatchesDurable(control.connected) {
		t.Fatal("control: an unwatched failed session keeps retrying")
	}
	if err := control.manager.releaseUnreachableDurable(control.tab(t)); err != nil {
		t.Fatal(err)
	}
	control.requireTab(t, false)

	rig := newHoldTestRig(t, nil)
	release := rig.hold(t)
	setSessionStatus(rig.connected, StatusFailed)
	if !sessionWatchesDurable(rig.connected) {
		t.Fatal("a failed session with a held terminal stops retrying")
	}
	if err := rig.manager.releaseUnreachableDurable(rig.tab(t)); err != nil {
		t.Fatal(err)
	}
	rig.requireTab(t, true)
	rig.manager.reclaimStaleLocalTab(WithOpenAccess(t.Context()), rig.tabID)
	rig.requireTab(t, true)
	release(false)
	rig.requireNotKilled(t)
}

func TestHoldDurableTabRefusesAnotherSessionsRecovery(t *testing.T) {
	recoverElsewhere := func(rig *holdTestRig) error {
		other := connectForRelease(t, rig.manager, "other-route-"+rig.tabID)
		_, err := rig.manager.RecoverRemoteDurable(t.Context(), rig.tabID, OpenTabOptions{
			SessionID: other.ID, Detached: true, Cols: 80, Rows: 24,
		})
		return err
	}
	// Control: an unheld detached record moves to the session that recovers it.
	control := newHoldTestRig(t, nil)
	if err := recoverElsewhere(control); err != nil {
		t.Fatalf("control: recovery from another session = %v", err)
	}

	rig := newHoldTestRig(t, nil)
	release := rig.hold(t)
	if err := recoverElsewhere(rig); !errors.Is(err, ErrTabOpenElsewhere) {
		t.Fatalf("recovery of a held terminal from another session = %v, want ErrTabOpenElsewhere", err)
	}
	if info := rig.tab(t).Info(); info.SessionID != rig.connected.ID {
		t.Fatalf("held tab moved to session %s", info.SessionID)
	}
	release(false)
	rig.requireNotKilled(t)
}

func TestHoldDurableTabReleaseClosesTheRecordOnlyWhenIdle(t *testing.T) {
	rig := newHoldTestRig(t, nil)
	first := rig.hold(t)
	second := rig.hold(t)

	first(true)
	first(true) // a repeated release must not drop the other holder's pin
	if !rig.manager.DurableHeld(rig.tabID) {
		t.Fatal("a repeated release dropped another holder's pin")
	}
	rig.requireTab(t, true)

	if _, err := rig.manager.AttachSpectator(t.Context(), rig.tabID, SpectateOptions{ClientID: "preview-v", ChannelID: "viewer", ViewerID: "v"}); err != nil {
		t.Fatal(err)
	}
	second(true)
	if rig.manager.DurableHeld(rig.tabID) {
		t.Fatal("tab still held after every release")
	}
	rig.requireTab(t, true) // a viewer still watches

	third := rig.hold(t)
	if err := rig.manager.DetachChannel("viewer"); err != nil {
		t.Fatal(err)
	}
	third(false)
	rig.requireTab(t, true) // release without closeIdle only unpins

	last := rig.hold(t)
	last(true)
	rig.requireTab(t, false)
	rig.requireNotKilled(t)
	last(true)
}

func TestHoldDurableTabRefusesMissingAndRegularTabs(t *testing.T) {
	manager, _ := newGuestControlManager(t, nil)
	if _, err := manager.HoldDurableTab("missing"); !errors.Is(err, ErrTabNotFound) {
		t.Fatalf("hold of a missing tab = %v, want ErrTabNotFound", err)
	}
	connected, err := manager.Connect(t.Context(), Asset{ID: "regular", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openTestTab(t, manager, connected, "owner", "owner-1")
	if _, err := manager.HoldDurableTab(tab.ID); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("hold of a regular tab = %v, want ErrUnsupported", err)
	}
	if manager.DurableHeld(tab.ID) {
		t.Fatal("regular tab reported held")
	}
}

type ownerInputRecorder struct {
	mu   sync.Mutex
	tabs []string
}

func (r *ownerInputRecorder) record(tabID string) {
	r.mu.Lock()
	r.tabs = append(r.tabs, tabID)
	r.mu.Unlock()
}

func (r *ownerInputRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	tabs := r.tabs
	r.tabs = nil
	return tabs
}

func TestOwnerInputHookFiresForOwnerInputOnly(t *testing.T) {
	manager, connector := newGuestControlManager(t, nil)
	recorder := &ownerInputRecorder{}
	manager.SetOwnerInputHook(recorder.record)
	connected, err := manager.Connect(t.Context(), Asset{ID: "owner-hook", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openTestTab(t, manager, connected, "owner", "owner-1")
	channel := connector.transport(0).channel(0)
	attachGuestView(t, manager, tab.ID, "preview-guest")

	// The hook runs before Write reports the input written, so the checks need no wait.
	if err := manager.Write(t.Context(), tab.ID, "owner", []byte("\x1b[12;40R")); err != nil {
		t.Fatal(err)
	}
	if got := recorder.take(); len(got) != 0 {
		t.Fatalf("terminal reply reported as owner input: %v", got)
	}
	if err := manager.WriteGuest(t.Context(), tab.ID, "preview-guest", []byte("guest\n"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := recorder.take(); len(got) != 0 {
		t.Fatalf("guest input reported as owner input: %v", got)
	}
	if err := manager.Write(t.Context(), tab.ID, "owner", []byte("ls\n")); err != nil {
		t.Fatal(err)
	}
	if got := recorder.take(); !slices.Equal(got, []string{tab.ID}) {
		t.Fatalf("owner input hook calls = %v, want [%s]", got, tab.ID)
	}
	if got := string(channel.written()); got != "\x1b[12;40Rguest\nls\n" {
		t.Fatalf("pty input = %q", got)
	}

	manager.SetOwnerInputHook(nil)
	if err := manager.Write(t.Context(), tab.ID, "owner", []byte("pwd\n")); err != nil {
		t.Fatal(err)
	}
	if got := recorder.take(); len(got) != 0 {
		t.Fatalf("cleared hook still called: %v", got)
	}
}

func TestNoteRemoteOwnerInputTakesControlFromGuests(t *testing.T) {
	events := make(chan ControlEvent, 64)
	manager, connector := newGuestControlManager(t, events)
	connected, err := manager.Connect(t.Context(), Asset{ID: "remote-owner", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)
	channel := connector.transport(0).channel(0)
	attachGuestView(t, manager, tab.ID, "preview-guest")
	if err := manager.WriteGuest(t.Context(), tab.ID, "preview-guest", []byte("a\n"), time.Minute); err != nil {
		t.Fatal(err)
	}
	drainControlEvents(events)

	if err := manager.NoteRemoteOwnerInput(tab.ID); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "" {
		t.Fatalf("guest control after remote owner input = %q, want none", info.GuestControl)
	}
	select {
	case event := <-events:
		if event.GuestControl != "" || event.TabID != tab.ID {
			t.Fatalf("control event = %+v, want the guest revoked", event)
		}
	default:
		t.Fatal("revoking the guest emitted no control event")
	}
	if err := manager.WriteGuest(t.Context(), tab.ID, "preview-guest", []byte("b\n"), time.Minute); !errors.Is(err, ErrGuestControlOwner) {
		t.Fatalf("guest write right after remote owner input = %v, want ErrGuestControlOwner", err)
	}
	if got := string(channel.written()); got != "a\n" {
		t.Fatalf("pty input = %q, want only the guest's first write", got)
	}

	// Without a controlling guest the owner input announces nothing.
	if err := manager.NoteRemoteOwnerInput(tab.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		t.Fatalf("owner input without a guest emitted %+v", event)
	default:
	}
	if err := manager.NoteRemoteOwnerInput("missing"); !errors.Is(err, ErrTabNotFound) {
		t.Fatalf("remote owner input for a missing tab = %v, want ErrTabNotFound", err)
	}
}

func awaitMirrorEvent(t *testing.T, events chan ControlEvent) ControlEvent {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("no control event")
		return ControlEvent{}
	}
}

func TestSetMirroredPreviewShowsTheServerTabsViewersAndControl(t *testing.T) {
	events := make(chan ControlEvent, 64)
	manager, _ := newGuestControlManager(t, events)
	connected, err := manager.Connect(t.Context(), Asset{ID: "mirror", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)
	attachGuestView(t, manager, tab.ID, "local-guest")
	drainControlEvents(events)

	blocked := time.Now().Add(time.Hour).UnixMilli()
	remote := PreviewViewer{ID: "server-viewer", Name: "Bob", Ordinal: 1, Controlling: true}
	state := &MirroredPreview{Viewers: []PreviewViewer{remote}, GuestControl: "preview-link-server-viewer", GuestBlockedUntil: blocked}
	if err := manager.SetMirroredPreview(tab.ID, state); err != nil {
		t.Fatal(err)
	}
	event := awaitMirrorEvent(t, events)
	if event.GuestControl != "preview-link-server-viewer" || event.GuestBlockedUntil != blocked {
		t.Fatalf("control event = %+v, want the mirrored guest and block", event)
	}
	if len(event.PreviewViewers) != 2 || event.PreviewViewers[0].ID != "local-guest" || event.PreviewViewers[1] != remote {
		t.Fatalf("event viewers = %+v, want the local viewer then the mirrored one", event.PreviewViewers)
	}
	if info := tab.Info(); info.GuestControl != "preview-link-server-viewer" {
		t.Fatalf("tab info guest control = %q, want the mirrored guest", info.GuestControl)
	}

	// The same state again is no change; the caller's slice is copied.
	state.Viewers[0].Name = "changed"
	if err := manager.SetMirroredPreview(tab.ID, &MirroredPreview{Viewers: []PreviewViewer{remote}, GuestControl: "preview-link-server-viewer", GuestBlockedUntil: blocked}); err != nil {
		t.Fatal(err)
	}
	select {
	case unexpected := <-events:
		t.Fatalf("unchanged mirror emitted %+v", unexpected)
	default:
	}

	// A past block with nobody watching is no state at all, and clears the mirror.
	if err := manager.SetMirroredPreview(tab.ID, &MirroredPreview{GuestBlockedUntil: time.Now().Add(-time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	event = awaitMirrorEvent(t, events)
	if event.GuestControl != "" || event.GuestBlockedUntil != 0 || len(event.PreviewViewers) != 1 {
		t.Fatalf("cleared control event = %+v, want only the local viewer", event)
	}
	if err := manager.SetMirroredPreview(tab.ID, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case unexpected := <-events:
		t.Fatalf("clearing an empty mirror emitted %+v", unexpected)
	default:
	}
	if err := manager.SetMirroredPreview("missing", nil); !errors.Is(err, ErrTabNotFound) {
		t.Fatalf("mirror on a missing tab = %v, want ErrTabNotFound", err)
	}
}

func TestMirroredGuestControlYieldsToTheTabsOwnGuest(t *testing.T) {
	manager, _ := newGuestControlManager(t, nil)
	connected, err := manager.Connect(t.Context(), Asset{ID: "mirror-own", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)
	attachGuestView(t, manager, tab.ID, "local-guest")
	if err := manager.SetMirroredPreview(tab.ID, &MirroredPreview{GuestControl: "server-guest", GuestBlockedUntil: 1}); err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteGuest(t.Context(), tab.ID, "local-guest", []byte("x"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if info := tab.Info(); info.GuestControl != "local-guest" {
		t.Fatalf("guest control = %q, want the tab's own guest over the mirrored one", info.GuestControl)
	}
}

func TestPreviewStateReportsViewersAndGuestControl(t *testing.T) {
	manager, _ := newGuestControlManager(t, nil)
	connected, err := manager.Connect(t.Context(), Asset{ID: "preview-state", Kind: KindSSH})
	if err != nil {
		t.Fatal(err)
	}
	tab := openGuestArbitrationTab(t, manager, connected)
	state, err := manager.PreviewState(tab.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Viewers) != 0 || state.GuestControl != "" || state.GuestBlockedUntil != 0 {
		t.Fatalf("idle preview state = %+v, want empty", state)
	}

	if _, err := manager.AttachSpectator(t.Context(), tab.ID, SpectateOptions{ClientID: "preview-a", ChannelID: "spec-a", ViewerID: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteGuest(t.Context(), tab.ID, "preview-a", []byte("x"), time.Minute); err != nil {
		t.Fatal(err)
	}
	state, err = manager.PreviewState(tab.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Viewers) != 1 || state.Viewers[0].ID != "a" || !state.Viewers[0].Controlling || state.GuestControl != "preview-a" {
		t.Fatalf("preview state = %+v, want viewer a in control", state)
	}

	before := time.Now()
	if err := manager.TakeBackGuest(tab.ID); err != nil {
		t.Fatal(err)
	}
	state, err = manager.PreviewState(tab.ID)
	if err != nil {
		t.Fatal(err)
	}
	if state.GuestControl != "" || state.GuestBlockedUntil < before.Add(guestTakeBackCooldown).UnixMilli() {
		t.Fatalf("preview state after take-back = %+v, want no guest and the cooldown", state)
	}
	if _, err := manager.PreviewState("missing"); !errors.Is(err, ErrTabNotFound) {
		t.Fatalf("preview state of a missing tab = %v, want ErrTabNotFound", err)
	}
}
