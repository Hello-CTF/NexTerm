package session

import (
	"context"
	"encoding/json"
	"errors"
)

// Relayed preview viewers. A desktop tab shared through a server shell
// (the desktop preview relay) has its viewers on the server, but control is
// arbitrated here, on the tab they type into. The relay registers each of
// them as a relayed viewer: it has a viewer identity like a preview
// spectator (listed in the tab's viewers, eligible for WriteGuest, FitGuest,
// take-back and kick) but no output channel. Instead of channel frames the
// manager hands it the control and presence frames through its sink, with
// the same per-viewer dedup as spectator viewers; resize frames reach the
// sink too, so the relay can push the new size at once.
//
// On the server, RelayControl marks the shell those viewers watch: its own
// viewers then get only resize frames, so the control and presence frames the
// feeder routes back are the only ones they see.

// ErrRelayViewerExists rejects registering a relayed viewer under a client that already has one.
var ErrRelayViewerExists = errors.New("relay viewer already attached")

// RelayViewerOptions describes a relayed viewer. ClientID is its guest client ("preview-<linkID>-<viewerID>"),
// ViewerID and Ordinal the identity the server gave it. Sink receives its frames; it runs under the tab's feed gate
// and must only enqueue. Kicked runs, outside any lock, when the owner kicks the viewer, after it is removed.
type RelayViewerOptions struct {
	ClientID string
	ViewerID string
	Name     string
	Ordinal  int
	Sink     func(frame []byte)
	Kicked   func()
}

type relayViewer struct {
	state  *previewViewerState
	order  uint64
	sink   func([]byte)
	kicked func()
}

// AttachRelayViewer registers a relayed viewer on a local tab and announces it like a newly attached preview viewer.
func (m *Manager) AttachRelayViewer(ctx context.Context, tabID string, options RelayViewerOptions) error {
	client := clientID(options.ClientID)
	if client == "" || options.ViewerID == "" || options.Sink == nil {
		return ErrInvalidOptions
	}
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	if err := tab.lockFeed(ctx); err != nil {
		return err
	}
	defer tab.unlockFeed()
	m.mu.Lock()
	tab.mu.Lock()
	if tab.closed || tab.destroying {
		tab.mu.Unlock()
		m.mu.Unlock()
		return ErrTabClosed
	}
	if tab.relayViewers[client] != nil {
		tab.mu.Unlock()
		m.mu.Unlock()
		return ErrRelayViewerExists
	}
	m.nextAttachmentId++
	if tab.relayViewers == nil {
		tab.relayViewers = make(map[string]*relayViewer)
	}
	ordinal := options.Ordinal
	if ordinal <= 0 {
		tab.viewerSeq++
		ordinal = tab.viewerSeq
	}
	tab.relayViewers[client] = &relayViewer{
		state: &previewViewerState{
			id: options.ViewerID, name: SanitizeViewerName(options.Name), ordinal: ordinal,
			// The server shell announces sizes to its viewers; the relay only learns of changes.
			cols: tab.cols, rows: tab.rows,
		},
		order: m.nextAttachmentId, sink: options.Sink, kicked: options.Kicked,
	}
	event := tab.controlEventLocked()
	tab.mu.Unlock()
	m.mu.Unlock()
	m.emit(ctx, TopicTerminalControl, event)
	m.syncViewersFeedLocked(tab)
	return nil
}

// DetachRelayViewer removes a relayed viewer, ending its control; it is a no-op for an unknown viewer or tab.
func (m *Manager) DetachRelayViewer(tabID, client string) {
	tab, err := m.Tab(tabID)
	if err != nil {
		return
	}
	tab.mu.Lock()
	if !tab.removeRelayViewerLocked(clientID(client)) {
		tab.mu.Unlock()
		return
	}
	event := tab.controlEventLocked()
	tab.mu.Unlock()
	m.emit(context.Background(), TopicTerminalControl, event)
}

// removeRelayViewerLocked drops a relayed viewer and releases the control it held. The caller holds t.mu.
func (t *Tab) removeRelayViewerLocked(client string) bool {
	if t.relayViewers[client] == nil {
		return false
	}
	delete(t.relayViewers, client)
	if t.guestControl == client {
		t.revokeGuestLocked()
	}
	return true
}

// kickRelayViewerLocked removes the relayed viewer with viewerID and returns its kick callback. The caller holds t.mu.
func (t *Tab) kickRelayViewerLocked(viewerID string) (func(), bool) {
	for client, viewer := range t.relayViewers {
		if viewer.state.id != viewerID {
			continue
		}
		t.removeRelayViewerLocked(client)
		kicked := viewer.kicked
		if kicked == nil {
			kicked = func() {}
		}
		return kicked, true
	}
	return nil, false
}

// SetRelayControl marks a remote shell whose feeder arbitrates its viewers' control (see above). Its viewers stop
// receiving this manager's control and presence frames.
func (m *Manager) SetRelayControl(tabID string) error {
	tab, err := m.remoteTab(tabID)
	if err != nil {
		return err
	}
	tab.mu.Lock()
	tab.relayControl = true
	tab.mu.Unlock()
	return nil
}

// RelayControl reports whether SetRelayControl marked the remote shell; an ended shell keeps its mark.
func (m *Manager) RelayControl(tabID string) bool {
	tab, err := m.Tab(tabID)
	if err != nil {
		return false
	}
	tab.mu.Lock()
	defer tab.mu.Unlock()
	return tab.relayControl
}

// relayViewerSend is a sink call collected under t.mu and made after unlocking.
type relayViewerSend struct {
	sink   func([]byte)
	frames [][]byte
}

// relayViewerFramesLocked records the frames that changed for each relayed viewer. The caller holds t.mu.
func (t *Tab) relayViewerFramesLocked(nowMilli int64, presence []byte) []relayViewerSend {
	var sends []relayViewerSend
	for client, viewer := range t.relayViewers {
		state := viewer.state
		var frames [][]byte
		if state.cols != t.cols || state.rows != t.rows {
			state.cols, state.rows = t.cols, t.rows
			frame, _ := json.Marshal(previewResizeFrame{Type: previewResizeType, Cols: t.cols, Rows: t.rows})
			frames = append(frames, frame)
		}
		if control, _ := json.Marshal(t.viewerControlFrameLocked(client, nowMilli)); string(control) != state.control {
			state.control = string(control)
			frames = append(frames, control)
		}
		if string(presence) != state.presence {
			state.presence = string(presence)
			frames = append(frames, presence)
		}
		if len(frames) > 0 {
			sends = append(sends, relayViewerSend{sink: viewer.sink, frames: frames})
		}
	}
	return sends
}
