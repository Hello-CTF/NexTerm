package session

import (
	"context"
	"slices"
)

// Server-held durable tabs and their mirror on the desktop.
//
// A preview link of a durable device terminal points at a tab this backend holds itself (HoldDurableTab), so the link
// keeps working when the sharer's desktop is closed. The hold counts as a watcher: a held tab is not released when its
// last client leaves, when its session fails, or when another route wants the durable ID.
//
// The sharer's desktop attaches to the same durable session through its own manager, so this backend never sees the
// sharer's typing. The desktop reports it (NoteRemoteOwnerInput), which takes control back from guests exactly as the
// owner's local input would. In the other direction the desktop mirrors the server tab's viewers and guest control
// onto its local tab (SetMirroredPreview), so the pane's viewer badge works the same in both modes.

// mirroredPreview is the preview state of a server-held tab, shown on the desktop tab of the same durable session.
type mirroredPreview struct {
	viewers      []PreviewViewer
	guestControl string
	blockedUntil int64
}

// HoldDurableTab pins the durable tab id for a holder with no client attached. The returned release drops the hold;
// with closeIdle it also drops this backend's record of the tab (never its host process) once nobody holds or watches
// it, for a holder that recovered the tab itself. release is safe to call more than once.
func (m *Manager) HoldDurableTab(id string) (func(closeIdle bool), error) {
	tab, err := m.Tab(id)
	if err != nil {
		return nil, err
	}
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		return nil, ErrTabClosed
	}
	if tab.durable == nil {
		tab.mu.Unlock()
		return nil, ErrUnsupported
	}
	tab.holds++
	tab.mu.Unlock()
	released := false
	return func(closeIdle bool) {
		tab.mu.Lock()
		if released {
			tab.mu.Unlock()
			return
		}
		released = true
		tab.holds--
		idle := tab.holds == 0 && len(tab.subscribers) == 0 && !tab.closed && !tab.destroying
		tab.mu.Unlock()
		if closeIdle && idle {
			_ = m.closeTab(tab, false)
		}
	}, nil
}

// DurableHeld reports whether a holder pins the tab (tests and diagnostics).
func (m *Manager) DurableHeld(id string) bool {
	tab, err := m.Tab(id)
	if err != nil {
		return false
	}
	tab.mu.Lock()
	defer tab.mu.Unlock()
	return tab.holds > 0
}

// keptLocked reports a client or a holder keeping the tab. The caller holds t.mu.
func (t *Tab) keptLocked() bool {
	return len(t.subscribers) > 0 || t.holds > 0
}

// SetOwnerInputHook registers fn to run, outside every lock, after the owner's own input (not an automatic terminal
// reply, not a guest) reached a tab.
func (m *Manager) SetOwnerInputHook(fn func(tabID string)) {
	m.hookMu.Lock()
	m.ownerInputHook = fn
	m.hookMu.Unlock()
}

func (m *Manager) notifyOwnerInput(tabID string) {
	m.hookMu.RLock()
	hook := m.ownerInputHook
	m.hookMu.RUnlock()
	if hook != nil {
		hook(tabID)
	}
}

// NoteRemoteOwnerInput records input the owner typed on another device into this tab's terminal: the controlling guest
// loses control and guests wait guestOwnerHold, as after the owner's local input.
func (m *Manager) NoteRemoteOwnerInput(tabID string) error {
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		return ErrTabClosed
	}
	tab.ownerInputAt = m.now()
	changed := tab.revokeGuestLocked()
	var event ControlEvent
	if changed {
		event = tab.controlEventLocked()
	}
	tab.mu.Unlock()
	if changed {
		m.emit(context.Background(), TopicTerminalControl, event)
	}
	return nil
}

// MirroredPreview is the preview state of the server tab a desktop tab mirrors (SetMirroredPreview).
type MirroredPreview struct {
	Viewers           []PreviewViewer `json:"viewers,omitempty"`
	GuestControl      string          `json:"guestControl,omitempty"`
	GuestBlockedUntil int64           `json:"guestBlockedUntil,omitempty"`
}

// SetMirroredPreview shows the viewers and guest control of the server-held tab that serves this tab's preview link;
// nil clears it. A change is announced as a control event.
func (m *Manager) SetMirroredPreview(tabID string, state *MirroredPreview) error {
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	tab.mu.Lock()
	var next *mirroredPreview
	if state != nil && (len(state.Viewers) > 0 || state.GuestControl != "" || state.GuestBlockedUntil > m.now().UnixMilli()) {
		next = &mirroredPreview{viewers: slices.Clone(state.Viewers), guestControl: state.GuestControl, blockedUntil: state.GuestBlockedUntil}
	}
	if mirrorEqual(tab.mirror, next) || tab.closed {
		tab.mu.Unlock()
		return nil
	}
	tab.mirror = next
	event := tab.controlEventLocked()
	tab.mu.Unlock()
	m.emit(context.Background(), TopicTerminalControl, event)
	return nil
}

func mirrorEqual(a, b *mirroredPreview) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.guestControl == b.guestControl && a.blockedUntil == b.blockedUntil && slices.Equal(a.viewers, b.viewers)
}

// PreviewState reports the preview viewers and guest control of a tab, for the sharer's desktop to mirror.
func (m *Manager) PreviewState(tabID string) (MirroredPreview, error) {
	tab, err := m.Tab(tabID)
	if err != nil {
		return MirroredPreview{}, err
	}
	tab.mu.Lock()
	defer tab.mu.Unlock()
	if tab.closed || tab.destroying {
		return MirroredPreview{}, ErrTabClosed
	}
	return MirroredPreview{
		Viewers: tab.previewViewersLocked(), GuestControl: tab.guestControlLocked(), GuestBlockedUntil: tab.guestBlockedUntilLocked(),
	}, nil
}
