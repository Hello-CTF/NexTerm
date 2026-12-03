package session

import (
	"context"
	"errors"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/terminalgrid"
)

// Preview guest control. A guest of a writable preview link types through
// WriteGuest while the owner's clients stay attached:
//
//   - owner input takes control back at once (noteInputLocked), and a guest
//     may type again once the owner has not typed for guestOwnerHold.
//     Automatic replies of the owner's emulator are not owner input;
//   - only a guest that watches the tab (a preview spectator or a relayed viewer) may write: a kicked or departed
//     viewer is refused with ErrGuestNoView, decided under tab.mu with the takeover;
//   - one guest holds control at a time. Its lease is renewed by each of its
//     writes; another guest gets ErrGuestControlBusy until the lease lapses,
//     the holder disconnects or releases, and then takes control over;
//   - the owner can take control back explicitly (TakeBackGuest): guests are
//     refused with ErrGuestControlRevoked for guestTakeBackCooldown, after
//     which free input resumes; the owner can also kick a viewer
//     (KickViewer), which disconnects it;
//   - the guest holding control may make the PTY follow its own window
//     (FitGuest) and give the size back (FitGuestHost). Whenever it loses
//     control, by owner input, take-back, kick, release, disconnect or
//     another guest's takeover, the size returns to the owner's most
//     recently active client. Viewers without control never size the PTY.
//
// The API takes the guest's client ID and assumes no transport: a guest
// watches through a spectator channel or as a relayed viewer
// (relay_viewers.go). KindRemote shells and other non-PTY tabs return
// ErrUnsupported.

var (
	// ErrGuestControlOwner rejects a guest write: the owner typed within guestOwnerHold.
	ErrGuestControlOwner = errors.New("guest control: owner active")
	// ErrGuestControlBusy rejects a guest write: another guest holds control with a valid lease.
	ErrGuestControlBusy = errors.New("guest control: another guest lease active")
	// ErrGuestControlRevoked rejects a guest write: the owner took control back and the cooldown runs.
	ErrGuestControlRevoked = errors.New("guest control: taken back by owner")
	// ErrGuestNotInControl rejects a size request from a guest that does not hold control.
	ErrGuestNotInControl = errors.New("guest control: guest does not hold control")
	// ErrGuestNoView rejects a guest write from a client that no longer watches the tab (kicked, gone, or never
	// attached): input still in flight from a viewer the owner removed must not take control.
	ErrGuestNoView = errors.New("guest control: guest has no preview view")
)

const (
	// guestOwnerHold is how long guests wait after the owner's latest input.
	guestOwnerHold = sizeHandoffHold
	// guestTakeBackCooldown is how long guests are refused after the owner took control back.
	guestTakeBackCooldown = 30 * time.Second
)

// WriteGuest writes to the terminal as a preview guest under the rules above. The decision and the takeover complete
// atomically inside tab.mu (lock order matches Write: write gate -> mu -> session.mu after unlocking); on success the
// guest holds control with a leaseTTL lease. Guest input is not owner input: it neither answers queries nor sizes the
// PTY.
func (m *Manager) WriteGuest(ctx context.Context, tabID, guest string, data []byte, leaseTTL time.Duration) error {
	m.notifyUserInput(tabID)
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	release, err := tab.acquireWrite(ctx)
	if err != nil {
		return err
	}
	defer release()
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		return ErrTabClosed
	}
	if !ptyBacked(tab.session.asset.Kind) {
		tab.mu.Unlock()
		return ErrUnsupported
	}
	guestID := clientID(guest)
	if !tab.guestViewLocked(guestID) {
		tab.mu.Unlock()
		return ErrGuestNoView
	}
	now := m.now()
	if now.Before(tab.guestBlockedUntil) {
		tab.mu.Unlock()
		return ErrGuestControlRevoked
	}
	if tab.guestControl != "" && tab.guestControl != guestID && now.Before(tab.guestLeaseUntil) {
		tab.mu.Unlock()
		return ErrGuestControlBusy
	}
	if !tab.ownerInputAt.IsZero() && now.Sub(tab.ownerInputAt) < guestOwnerHold {
		tab.mu.Unlock()
		return ErrGuestControlOwner
	}
	takeOver := tab.guestControl != guestID
	var event ControlEvent
	if takeOver {
		tab.revokeGuestLocked()
		tab.guestControl = guestID
	}
	tab.guestLeaseUntil = now.Add(leaseTTL)
	channel := tab.channel
	generation := tab.generation
	exited := tab.exited
	if takeOver {
		event = tab.controlEventLocked()
	}
	tab.mu.Unlock()
	if takeOver {
		m.emit(context.Background(), TopicTerminalControl, event)
	}
	tab.session.mu.Lock()
	connected := tab.session.status == StatusConnected && tab.session.generation == generation
	tab.session.mu.Unlock()
	if !connected {
		return ErrDisconnected
	}
	if exited || channel == nil {
		return ErrTabClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writeChannelContext(ctx, channel, data); err != nil {
		return err
	}
	m.noteInput(tab, data)
	return nil
}

// ReleaseGuest releases the guest's control and lease and emits a control event; it is idempotent - calling it when
// the guest no longer holds control is a no-op. Other guests can take over immediately.
func (m *Manager) ReleaseGuest(tabID, guest string) error {
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	guestID := clientID(guest)
	tab.mu.Lock()
	released := tab.guestControl == guestID
	if released {
		tab.revokeGuestLocked()
	}
	var event ControlEvent
	if released {
		event = tab.controlEventLocked()
	}
	tab.mu.Unlock()
	if released {
		m.emit(context.Background(), TopicTerminalControl, event)
	}
	return nil
}

// TakeBackGuest is the owner's explicit take-back: the controlling guest, if any, loses control (and the PTY size
// returns to the owner), and every guest is refused for guestTakeBackCooldown. A tab guests cannot type into (not
// PTY-backed and not a relay-controlled shell) returns ErrUnsupported and announces nothing.
func (m *Manager) TakeBackGuest(tabID string) error {
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		return ErrTabClosed
	}
	if !ptyBacked(tab.session.asset.Kind) && !tab.relayControl {
		tab.mu.Unlock()
		return ErrUnsupported
	}
	tab.revokeGuestLocked()
	tab.guestBlockedUntil = m.now().Add(guestTakeBackCooldown)
	event := tab.controlEventLocked()
	tab.mu.Unlock()
	m.emit(context.Background(), TopicTerminalControl, event)
	return nil
}

// TakeBackGuestFor is TakeBackGuest for a tab the requester may access.
func (m *Manager) TakeBackGuestFor(ctx context.Context, tabID string) error {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return err
	}
	return m.TakeBackGuest(tabID)
}

// FitGuest makes the PTY follow the size of the guest holding control. A guest without control, or without an attached
// preview view, cannot size the PTY. The size returns to the owner when the guest loses control or calls FitGuestHost.
func (m *Manager) FitGuest(ctx context.Context, tabID, guest string, cols, rows uint32) error {
	if !validSize(cols, rows) {
		return ErrInvalidSize
	}
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	guestID := clientID(guest)
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		return ErrTabClosed
	}
	if !ptyBacked(tab.session.asset.Kind) {
		tab.mu.Unlock()
		return ErrUnsupported
	}
	if tab.guestControl != guestID || !tab.guestViewLocked(guestID) {
		tab.mu.Unlock()
		return ErrGuestNotInControl
	}
	changed := tab.sizeOwner != guestID
	var event ControlEvent
	if changed {
		tab.takeSizeLocked(guestID, m.now())
		event = tab.controlEventLocked()
	}
	tab.mu.Unlock()
	if changed {
		m.emit(context.Background(), TopicTerminalControl, event)
	}
	return m.Resize(ctx, tabID, guestID, cols, rows)
}

// FitGuestHost gives the PTY size back to the owner when the guest owns it; otherwise it is a no-op.
func (m *Manager) FitGuestHost(tabID, guest string) error {
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	guestID := clientID(guest)
	tab.mu.Lock()
	changed := tab.sizeOwner == guestID
	var event ControlEvent
	if changed {
		tab.restoreOwnerSizeLocked()
		event = tab.controlEventLocked()
	}
	tab.mu.Unlock()
	if changed {
		m.emit(context.Background(), TopicTerminalControl, event)
	}
	return nil
}

// revokeGuestLocked ends the current guest's control and lease; when that guest owned the PTY size, the size returns
// to the owner. It reports whether a guest held control. The caller holds t.mu.
func (t *Tab) revokeGuestLocked() bool {
	holder := t.guestControl
	t.guestControl = ""
	t.guestLeaseUntil = time.Time{}
	if holder != "" && t.sizeOwner == holder {
		t.restoreOwnerSizeLocked()
	}
	return holder != ""
}

// restoreOwnerSizeLocked hands the PTY size to the most recently active interactive client; with none attached the
// grid keeps the committed size until the next owner. The new owner's view sends its size once it sees itself as the
// size owner. The caller holds t.mu.
func (t *Tab) restoreOwnerSizeLocked() {
	var next subscriber
	found := false
	for _, subscriber := range t.subscribers {
		if subscriber.spectator {
			continue
		}
		if !found || t.moreActiveLocked(subscriber, next) {
			next, found = subscriber, true
		}
	}
	if found {
		t.takeSizeLocked(next.client, time.Time{})
		return
	}
	t.sizeOwner = ""
	if t.grid != nil && !t.hidden {
		_ = t.grid.SetMode(terminalgrid.ModeObserver)
	}
}

// spectatorAttachedLocked reports a spectator subscriber of client. The caller holds t.mu.
func (t *Tab) spectatorAttachedLocked(client string) bool {
	for _, subscriber := range t.subscribers {
		if subscriber.client == client && subscriber.spectator {
			return true
		}
	}
	return false
}

// guestViewLocked reports that client watches the tab as a preview viewer, through a spectator channel or relayed
// from a desktop tab. The caller holds t.mu.
func (t *Tab) guestViewLocked(client string) bool {
	return t.relayViewers[client] != nil || t.spectatorAttachedLocked(client)
}

func (t *Tab) guestBlockedUntilLocked() int64 {
	blocked := unixMilliOrZero(t.guestBlockedUntil)
	if t.mirror != nil {
		blocked = max(blocked, t.mirror.blockedUntil)
	}
	return blocked
}

// guestControlLocked is the guest holding control: this tab's own, or the mirrored server tab's. The caller holds t.mu.
func (t *Tab) guestControlLocked() string {
	if t.guestControl == "" && t.mirror != nil {
		return t.mirror.guestControl
	}
	return t.guestControl
}
