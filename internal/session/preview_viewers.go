package session

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Preview-link viewers. A viewer is a spectator channel attached with a
// viewer ID (SpectateOptions.ViewerID); the desktop relay's spectator has
// none and gets no viewer frames. Besides the snapshot and live output, a
// viewer's channel carries JSON frames announcing:
//
//   - resize {cols, rows}: the PTY size changed. It is sent under the feed
//     gate after the output fed at the old size, so the viewer renders each
//     byte at the size it was written for;
//   - control {state, holder, fit, until}: who holds input control, as seen
//     by this viewer: "guest" (this viewer; fit reports that the PTY
//     follows its window), "busy" (another guest, holder), "revoked" (the
//     owner took control back; guests may type again at until, Unix ms) or
//     "owner" (no guest holds control);
//   - presence {viewers}: the viewers of the tab.
//
// Each frame is sent only when it differs from the one last announced to
// that viewer. Control and presence follow every control event of a tab
// with viewers (scheduleViewerSync); size changes announce under the feed
// gate where they commit.

const (
	previewResizeType   = "resize"
	previewControlType  = "control"
	previewPresenceType = "presence"
	// PreviewViewerNameMax is the longest display name a viewer may set, in runes.
	PreviewViewerNameMax = 32
)

// previewViewerState is a viewer's identity and the frames last announced
// to it; it lives on the viewer's subscriber and is guarded by tab.mu.
type previewViewerState struct {
	id       string
	name     string
	ordinal  int
	cols     uint32
	rows     uint32
	control  string
	presence string
}

type previewResizeFrame struct {
	Type string `json:"type"`
	Cols uint32 `json:"cols"`
	Rows uint32 `json:"rows"`
}

type previewControlFrame struct {
	Type   string         `json:"type"`
	State  string         `json:"state"`
	Holder *PreviewViewer `json:"holder,omitempty"`
	Fit    bool           `json:"fit,omitempty"`
	Until  int64          `json:"until,omitempty"`
}

type previewPresenceFrame struct {
	Type    string          `json:"type"`
	Viewers []PreviewViewer `json:"viewers"`
}

// SanitizeViewerName turns an untrusted display name into a safe one: it drops control, format and other
// non-printable characters, collapses whitespace and keeps at most PreviewViewerNameMax runes. "" means the
// default name.
func SanitizeViewerName(name string) string {
	var builder strings.Builder
	count := 0
	space := false
	for _, r := range name {
		if count >= PreviewViewerNameMax {
			break
		}
		if unicode.IsSpace(r) {
			space = builder.Len() > 0
			continue
		}
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			continue
		}
		if space {
			builder.WriteByte(' ')
			count++
			space = false
			if count >= PreviewViewerNameMax {
				break
			}
		}
		builder.WriteRune(r)
		count++
	}
	return builder.String()
}

func (v *previewViewerState) public(controlling bool) PreviewViewer {
	return PreviewViewer{ID: v.id, Name: v.name, Ordinal: v.ordinal, Controlling: controlling}
}

// previewViewersLocked lists the tab's viewers in attach order, one entry per client. The caller holds t.mu.
func (t *Tab) previewViewersLocked() []PreviewViewer {
	type entry struct {
		order  uint64
		viewer PreviewViewer
	}
	var entries []entry
	seen := make(map[string]bool)
	for _, subscriber := range t.subscribers {
		if subscriber.viewer == nil || seen[subscriber.client] {
			continue
		}
		seen[subscriber.client] = true
		entries = append(entries, entry{order: subscriber.attachmentId, viewer: subscriber.viewer.public(subscriber.client == t.guestControl)})
	}
	for client, viewer := range t.relayViewers {
		entries = append(entries, entry{order: viewer.order, viewer: viewer.state.public(client == t.guestControl)})
	}
	var mirrored []PreviewViewer
	if t.mirror != nil {
		mirrored = t.mirror.viewers
	}
	if len(entries) == 0 && len(mirrored) == 0 {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].order < entries[j].order })
	viewers := make([]PreviewViewer, 0, len(entries)+len(mirrored))
	for _, entry := range entries {
		viewers = append(viewers, entry.viewer)
	}
	return append(viewers, mirrored...)
}

// viewerLocked returns the viewer state of client, nil when client has no viewer channel. The caller holds t.mu.
func (t *Tab) viewerLocked(client string) *previewViewerState {
	if client == "" {
		return nil
	}
	for _, subscriber := range t.subscribers {
		if subscriber.client == client && subscriber.viewer != nil {
			return subscriber.viewer
		}
	}
	if viewer := t.relayViewers[client]; viewer != nil {
		return viewer.state
	}
	return nil
}

// viewerControlFrameLocked is the control frame as client sees it. The caller holds t.mu.
func (t *Tab) viewerControlFrameLocked(client string, nowMilli int64) previewControlFrame {
	frame := previewControlFrame{Type: previewControlType}
	if holder := t.viewerLocked(t.guestControl); holder != nil {
		public := holder.public(true)
		frame.Holder = &public
	}
	blockedUntil := unixMilliOrZero(t.guestBlockedUntil)
	switch {
	case t.guestControl != "" && t.guestControl == client:
		frame.State = "guest"
		frame.Fit = t.sizeOwner == client
	case blockedUntil > nowMilli:
		frame.State = "revoked"
		frame.Until = blockedUntil
	case t.guestControl != "":
		frame.State = "busy"
	default:
		frame.State = "owner"
	}
	return frame
}

// scheduleViewerSync announces the control and presence state to a tab's viewers from a goroutine: control events are
// emitted where the feed gate may be held. Syncs requested while one is pending share it, including while it waits
// for the feed gate: the pending flag clears only once the gate is held, before the state is read under tab.mu, so a
// change after the clear schedules a new sync and a change before it is in the state this one reads.
func (m *Manager) scheduleViewerSync(tabID string) {
	tab, err := m.Tab(tabID)
	if err != nil {
		return
	}
	if tab.viewerSyncPending.Swap(true) {
		return
	}
	if !m.startGoroutine(func() { m.syncViewers(context.Background(), tab) }) {
		tab.viewerSyncPending.Store(false)
	}
}

// syncViewers announces changed viewer frames; it takes the feed gate and clears the pending flag, also when the
// gate cannot be taken (tab closed), so a later sync is never suppressed.
func (m *Manager) syncViewers(ctx context.Context, tab *Tab) {
	err := tab.lockFeed(ctx)
	tab.viewerSyncPending.Store(false)
	if err != nil {
		return
	}
	defer tab.unlockFeed()
	m.syncViewersFeedLocked(tab)
}

// syncViewersFeedLocked records and announces every viewer frame that changed. Output a viewer's coalescer still holds
// is flushed first, so a resize follows the output written at the old size. The caller holds the feed gate.
func (m *Manager) syncViewersFeedLocked(tab *Tab) {
	type pending struct {
		channelID string
		co        *outCoalescer
		paused    bool
		frames    [][]byte
	}
	tab.mu.Lock()
	var sends []pending
	var presence []byte
	nowMilli := m.now().UnixMilli()
	if len(tab.relayViewers) > 0 {
		presence, _ = json.Marshal(previewPresenceFrame{Type: previewPresenceType, Viewers: tab.previewViewersLocked()})
	}
	relaySends := tab.relayViewerFramesLocked(nowMilli, presence)
	for channelID, subscriber := range tab.subscribers {
		viewer := subscriber.viewer
		if viewer == nil {
			continue
		}
		if presence == nil {
			presence, _ = json.Marshal(previewPresenceFrame{Type: previewPresenceType, Viewers: tab.previewViewersLocked()})
		}
		var frames [][]byte
		if viewer.cols != tab.cols || viewer.rows != tab.rows {
			viewer.cols, viewer.rows = tab.cols, tab.rows
			frame, _ := json.Marshal(previewResizeFrame{Type: previewResizeType, Cols: tab.cols, Rows: tab.rows})
			frames = append(frames, frame)
		}
		// A relayed shell's feeder sends its viewers their control and presence frames.
		if !tab.relayControl {
			if control, _ := json.Marshal(tab.viewerControlFrameLocked(subscriber.client, nowMilli)); string(control) != viewer.control {
				viewer.control = string(control)
				frames = append(frames, control)
			}
			if string(presence) != viewer.presence {
				viewer.presence = string(presence)
				frames = append(frames, presence)
			}
		}
		if len(frames) > 0 {
			sends = append(sends, pending{channelID: channelID, co: subscriber.co, paused: subscriber.paused, frames: frames})
		}
	}
	fanout := tab.fanout
	tab.mu.Unlock()
	for _, send := range relaySends {
		for _, frame := range send.frames {
			send.sink(frame)
		}
	}
	if fanout == nil {
		return
	}
	for _, send := range sends {
		if !send.paused {
			if batch := send.co.take(); len(batch) > 0 {
				fanout.SendTo(send.channelID, batch)
				m.noteChannelFlushed(tab, send.channelID, int64(len(batch)))
			}
		}
		for _, frame := range send.frames {
			fanout.SendJSONTo(send.channelID, frame)
		}
	}
}

// SetViewerName sets the display name of a preview viewer (client is its spectator client ID) and returns the name
// kept after sanitizing; "" restores the default name.
func (m *Manager) SetViewerName(tabID, client, name string) (string, error) {
	tab, err := m.Tab(tabID)
	if err != nil {
		return "", err
	}
	name = SanitizeViewerName(name)
	tab.mu.Lock()
	viewer := tab.viewerLocked(clientID(client))
	if viewer == nil {
		tab.mu.Unlock()
		return "", ErrInvalidOptions
	}
	changed := viewer.name != name
	viewer.name = name
	var event ControlEvent
	if changed {
		event = tab.controlEventLocked()
	}
	tab.mu.Unlock()
	if changed {
		m.emit(context.Background(), TopicTerminalControl, event)
	}
	return name, nil
}

// ResyncViewer follows a write reply: when the reply told the viewer a control state other than the one last
// announced to it, the announced frame is forgotten and a sync scheduled, so the viewer gets the current state after
// the reply. Without it a short-lived change (a takeover the owner undid before the sync ran) leaves the viewer on the
// reply's state, since the sync finds nothing changed. Callers queue the reply first.
func (m *Manager) ResyncViewer(tabID, client, replied string) {
	tab, err := m.Tab(tabID)
	if err != nil {
		return
	}
	tab.mu.Lock()
	viewer := tab.viewerLocked(clientID(client))
	stale := false
	if viewer != nil {
		var announced struct {
			State string `json:"state"`
		}
		_ = json.Unmarshal([]byte(viewer.control), &announced)
		if stale = announced.State != replied; stale {
			viewer.control = ""
		}
	}
	tab.mu.Unlock()
	if stale {
		m.scheduleViewerSync(tabID)
	}
}

// PreviewViewer returns the identity of a preview viewer by its spectator client ID.
func (m *Manager) PreviewViewer(tabID, client string) (PreviewViewer, bool) {
	tab, err := m.Tab(tabID)
	if err != nil {
		return PreviewViewer{}, false
	}
	id := clientID(client)
	tab.mu.Lock()
	defer tab.mu.Unlock()
	viewer := tab.viewerLocked(id)
	if viewer == nil {
		return PreviewViewer{}, false
	}
	return viewer.public(tab.guestControl == id), true
}

// KickViewer disconnects a preview viewer, identified by its viewer ID, and ends its control. The viewer can open the
// link again; revoking the link keeps everyone out.
func (m *Manager) KickViewer(tabID, viewerID string) error {
	tab, err := m.Tab(tabID)
	if err != nil {
		return err
	}
	tab.mu.Lock()
	if kicked, ok := tab.kickRelayViewerLocked(viewerID); ok {
		event := tab.controlEventLocked()
		tab.mu.Unlock()
		m.emit(context.Background(), TopicTerminalControl, event)
		kicked()
		return nil
	}
	client := ""
	for _, subscriber := range tab.subscribers {
		if subscriber.viewer != nil && subscriber.viewer.id == viewerID {
			client = subscriber.client
			break
		}
	}
	if client == "" {
		tab.mu.Unlock()
		return ErrInvalidOptions
	}
	if tab.kicked == nil {
		tab.kicked = make(map[string]struct{})
	}
	tab.kicked[client] = struct{}{}
	tab.mu.Unlock()
	return m.DetachClient(tabID, client)
}

// KickViewerFor is KickViewer for a tab the requester may access.
func (m *Manager) KickViewerFor(ctx context.Context, tabID, viewerID string) error {
	if _, err := m.TabFor(ctx, tabID); err != nil {
		return err
	}
	return m.KickViewer(tabID, viewerID)
}

// ViewerKicked reports, once, that the owner kicked the viewer with this spectator client ID, so the preview server
// can tell the viewer why its stream ended.
func (m *Manager) ViewerKicked(tabID, client string) bool {
	tab, err := m.Tab(tabID)
	if err != nil {
		return false
	}
	id := clientID(client)
	tab.mu.Lock()
	defer tab.mu.Unlock()
	_, kicked := tab.kicked[id]
	delete(tab.kicked, id)
	return kicked
}
