package production

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/coder/websocket"
)

// Relayed preview control (stage C1). The relay dials the feed with input declared, and the server forwards its
// viewers to it: joins, leaves, names, admitted input and sizing requests (frames in internal/server/remote_relay.go). This desktop is the only arbitration authority: each remote
// viewer is registered on the local tab as a relayed viewer (session.AttachRelayViewer) under the guest client
// "preview-<linkID>-<viewerID>", so the local WriteGuest, FitGuest, take-back, kick and ControlEvent viewer list work
// exactly as for a server-hosted tab, and the control and presence frames the local manager produces for a viewer
// are sent back for the server to route to it. Before any local write or sizing the relay checks on its own that
// the link is writable as created, that the frame names this relay's link, that the link has not reached its local
// deadline nor been reported revoked or expired, that the relay still runs, and that the input fits the frame cap.
// Input bytes are never logged. A dropped feed releases every relayed viewer, so no remote guest keeps control while
// nobody can reach it; the server replays its viewers when the feed is back.
//
// Frames to the server are never lost silently. Kicks go through a priority lane that a redial keeps, the relay
// remembers every viewer it kicked, resends those kicks after each redial and refuses a replayed join for them (the
// server may not have seen a kick written just before the feed dropped). Any other frame that does not fit the outbox
// forces a redial: the dropped viewers' recorded control and presence go with them, so the replay resyncs them. Input
// that reaches no local arbitration (a viewer the relay does not know, or one already removed from the tab) is
// answered with an offline reply.

const (
	// previewRelayGuestLease matches the lease the server's ready frame advertises (lease_ms).
	previewRelayGuestLease = 3 * time.Second
	// previewRelayInputMax caps one viewer input frame; the server caps it the same way.
	previewRelayInputMax = 64 << 10
	// previewRelayFrameMax bounds a server text frame before it is decoded: base64 input plus its envelope.
	previewRelayFrameMax = previewRelayInputMax*4/3 + 4<<10
	// previewRelayFeedReadLimit lets the largest admitted frame through the WS read limit (default 32 KiB).
	previewRelayFeedReadLimit = 256 << 10
	// previewRelayOutboxBytes bounds the text frames queued for the feed; a frame past it forces a redial (kicks are
	// queued apart and never dropped).
	previewRelayOutboxBytes = 1 << 20
	// previewRelayControlTimeout bounds one local write or viewer registration made for a remote viewer.
	previewRelayControlTimeout = 5 * time.Second
)

// relayOutbox queues the text frames the pump writes to the feed (it stays the feed's only writer). push and poke wake
// a pump waiting for output through the cancel it armed; poke also asks it to recheck the tab size now. priority holds
// kick frames: they go out first, are never refused and survive clear.
type relayOutbox struct {
	mu       sync.Mutex
	priority [][]byte
	frames   [][]byte
	bytes    int
	poll     bool
	wake     context.CancelFunc
}

// push queues a frame; it reports false, queuing nothing, when the frame does not fit the bound.
func (o *relayOutbox) push(payload []byte) bool {
	o.mu.Lock()
	if o.bytes+len(payload) > previewRelayOutboxBytes {
		o.mu.Unlock()
		return false
	}
	o.frames = append(o.frames, payload)
	o.bytes += len(payload)
	wake := o.wake
	o.mu.Unlock()
	if wake != nil {
		wake()
	}
	return true
}

// pushPriority queues a frame in the priority lane.
func (o *relayOutbox) pushPriority(payload []byte) {
	o.mu.Lock()
	o.priority = append(o.priority, payload)
	wake := o.wake
	o.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (o *relayOutbox) poke() {
	o.mu.Lock()
	o.poll = true
	wake := o.wake
	o.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (o *relayOutbox) pop() []byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.priority) > 0 {
		payload := o.priority[0]
		o.priority[0] = nil
		o.priority = o.priority[1:]
		if len(o.priority) == 0 {
			o.priority = nil
		}
		return payload
	}
	if len(o.frames) == 0 {
		return nil
	}
	payload := o.frames[0]
	o.frames[0] = nil
	o.frames = o.frames[1:]
	if len(o.frames) == 0 {
		o.frames = nil
	}
	o.bytes -= len(payload)
	return payload
}

func (o *relayOutbox) takePoll() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	poll := o.poll
	o.poll = false
	return poll
}

// clear drops queued frames addressed to viewers of a feed that is gone; queued kicks stay for the next feed.
func (o *relayOutbox) clear() {
	o.mu.Lock()
	o.frames = nil
	o.bytes = 0
	o.mu.Unlock()
}

func (o *relayOutbox) arm(cancel context.CancelFunc) {
	o.mu.Lock()
	o.wake = cancel
	pending := len(o.priority) > 0 || len(o.frames) > 0 || o.poll
	o.mu.Unlock()
	if pending {
		cancel()
	}
}

func (o *relayOutbox) disarm() {
	o.mu.Lock()
	o.wake = nil
	o.mu.Unlock()
}

// relayReader is the read loop of one feed connection.
type relayReader struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (r *relayReader) stop() {
	if r == nil {
		return
	}
	r.cancel()
	<-r.done
}

// relayServerFrame is a server -> desktop relay frame.
type relayServerFrame struct {
	Type     string `json:"type"`
	ViewerID string `json:"viewer_id"`
	LinkID   string `json:"link_id"`
	Name     string `json:"name"`
	Ordinal  int    `json:"ordinal"`
	Data     string `json:"data"`
	Cols     uint32 `json:"cols"`
	Rows     uint32 `json:"rows"`
}

type relayControlReply struct {
	Type       string `json:"type"`
	ViewerID   string `json:"viewer_id"`
	State      string `json:"state"`
	Reply      bool   `json:"reply"`
	LeaseUntil int64  `json:"lease_until,omitempty"`
}

// queue sends a frame on feed generation gen, dropping it once that feed is gone (its viewers went with it); a frame
// that does not fit forces a redial of that feed (see above).
func (r *previewRelay) queue(gen uint64, payload []byte) {
	if r.gen.Load() != gen || r.outbox.push(payload) {
		return
	}
	r.lostGen.Store(gen)
	r.outbox.poke()
}

func (r *previewRelay) queueJSON(gen uint64, frame any) {
	if payload, err := json.Marshal(frame); err == nil {
		r.queue(gen, payload)
	}
}

// kick records a viewer the owner kicked and queues its kick frame in the priority lane.
func (r *previewRelay) kick(viewerID string) {
	r.viewersMu.Lock()
	delete(r.viewers, viewerID)
	if r.kicked == nil {
		r.kicked = make(map[string]struct{})
	}
	r.kicked[viewerID] = struct{}{}
	r.viewersMu.Unlock()
	r.pushKick(viewerID)
}

func (r *previewRelay) pushKick(viewerID string) {
	if payload, err := json.Marshal(relayKickFrame{Type: "kick", ViewerID: viewerID}); err == nil {
		r.outbox.pushPriority(payload)
	}
}

// resendKicks queues a kick for every viewer the relay kicked, after a redial: the server replays its viewers and may
// never have seen a kick written to the dropped feed.
func (r *previewRelay) resendKicks() {
	r.viewersMu.Lock()
	kicked := make([]string, 0, len(r.kicked))
	for viewerID := range r.kicked {
		kicked = append(kicked, viewerID)
	}
	r.viewersMu.Unlock()
	for _, viewerID := range kicked {
		r.pushKick(viewerID)
	}
}

func (r *previewRelay) wasKicked(viewerID string) bool {
	r.viewersMu.Lock()
	defer r.viewersMu.Unlock()
	_, kicked := r.kicked[viewerID]
	return kicked
}

type relayKickFrame struct {
	Type     string `json:"type"`
	ViewerID string `json:"viewer_id"`
}

// startReader starts the read loop of feed for feed generation gen. Its context is separate from the relay's: a
// canceled read context closes the connection, which must stay open for the end frame when the relay stops.
func (r *previewRelay) startReader(m *previewRelayManager, feed previewRelayFeed, gen uint64) *relayReader {
	ctx, cancel := context.WithCancel(context.Background())
	reader := &relayReader{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(reader.done)
		for {
			kind, data, err := feed.Read(ctx)
			if err != nil {
				r.lostGen.Store(gen)
				r.outbox.poke()
				return
			}
			if kind != websocket.MessageText {
				continue
			}
			m.handleRelayFrame(ctx, r, gen, data)
		}
	}()
	return reader
}

// handleRelayFrame applies one server frame on the reader goroutine of feed generation gen.
func (m *previewRelayManager) handleRelayFrame(ctx context.Context, r *previewRelay, gen uint64, data []byte) {
	if len(data) > previewRelayFrameMax || r.gen.Load() != gen {
		return
	}
	var frame relayServerFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		return
	}
	switch frame.Type {
	case "viewer_join":
		m.joinRelayViewer(ctx, r, gen, frame)
	case "viewer_leave":
		// The server saw the viewer go: a kick it was owed is settled.
		r.viewersMu.Lock()
		delete(r.kicked, frame.ViewerID)
		r.viewersMu.Unlock()
		if client := r.forgetViewer(frame.ViewerID); client != "" {
			m.sessions.DetachRelayViewer(r.tabID, client)
		}
	case "viewer_name":
		if client := r.viewerClient(frame.ViewerID); client != "" {
			_, _ = m.sessions.SetViewerName(r.tabID, client, frame.Name)
		}
	case "input":
		m.relayInput(ctx, r, gen, frame)
	case "fit_me":
		if client, ok := m.admitRelayControl(r, r.linkID, frame.ViewerID); ok {
			writeCtx, cancel := context.WithTimeout(ctx, previewRelayControlTimeout)
			_ = m.sessions.FitGuest(writeCtx, r.tabID, client, frame.Cols, frame.Rows)
			cancel()
		}
	case "fit_host":
		if client := r.viewerClient(frame.ViewerID); client != "" {
			_ = m.sessions.FitGuestHost(r.tabID, client)
		}
	case "revoked", "expired":
		if frame.LinkID == r.linkID {
			r.linkGone.Store(true)
			r.outbox.poke()
		}
	}
}

// admitRelayControl is the relay's own check before a remote viewer writes to or sizes the local tab; it returns the
// viewer's guest client.
func (m *previewRelayManager) admitRelayControl(r *previewRelay, linkID, viewerID string) (string, bool) {
	if !m.linkAdmits(r, linkID) {
		return "", false
	}
	client := r.viewerClient(viewerID)
	return client, client != ""
}

// linkAdmits reports that linkID is this relay's writable link, still live and relayed.
func (m *previewRelayManager) linkAdmits(r *previewRelay, linkID string) bool {
	if !r.allowWrite || linkID == "" || linkID != r.linkID || r.linkGone.Load() || r.ctx.Err() != nil {
		return false
	}
	return m.now().Before(r.deadline)
}

func (m *previewRelayManager) relayInput(ctx context.Context, r *previewRelay, gen uint64, frame relayServerFrame) {
	if base64.StdEncoding.DecodedLen(len(frame.Data)) > previewRelayInputMax+2 {
		return
	}
	offline := relayControlReply{Type: "control", ViewerID: frame.ViewerID, State: "offline", Reply: true}
	client, ok := m.admitRelayControl(r, frame.LinkID, frame.ViewerID)
	if !ok {
		// Admitted by the server for a live link, yet unknown here (its registration failed or timed out): the viewer
		// learns its input went nowhere. A kicked viewer is being disconnected and gets nothing.
		if frame.ViewerID != "" && m.linkAdmits(r, frame.LinkID) && !r.wasKicked(frame.ViewerID) {
			r.queueJSON(gen, offline)
		}
		return
	}
	data, err := base64.StdEncoding.DecodeString(frame.Data)
	if err != nil || len(data) == 0 || len(data) > previewRelayInputMax {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, previewRelayControlTimeout)
	err = m.sessions.WriteGuest(writeCtx, r.tabID, client, data, previewRelayGuestLease)
	cancel()
	reply := relayControlReply{Type: "control", ViewerID: frame.ViewerID, Reply: true}
	switch {
	case err == nil:
		reply.State, reply.LeaseUntil = "guest", time.Now().Add(previewRelayGuestLease).UnixMilli()
	case errors.Is(err, session.ErrGuestControlOwner):
		reply.State = "owner"
	case errors.Is(err, session.ErrGuestControlBusy):
		reply.State = "busy"
	case errors.Is(err, session.ErrGuestControlRevoked):
		reply.State = "revoked"
	case errors.Is(err, session.ErrGuestNoView):
		// Removed from the tab (kicked) before the relay forgot it: the input took no control.
		reply = offline
	default:
		// Tab closed or disconnected: the relay ends or recovers on its own, as on the server.
		return
	}
	r.queueJSON(gen, reply)
	if reply.State != "offline" {
		m.sessions.ResyncViewer(r.tabID, client, reply.State)
	}
}

func (m *previewRelayManager) joinRelayViewer(ctx context.Context, r *previewRelay, gen uint64, frame relayServerFrame) {
	if frame.ViewerID == "" || r.viewerClient(frame.ViewerID) != "" {
		return
	}
	if r.wasKicked(frame.ViewerID) {
		// A replay of a viewer the owner kicked: the server missed the kick, so it is sent again.
		r.pushKick(frame.ViewerID)
		return
	}
	client := "preview-" + r.linkID + "-" + frame.ViewerID
	viewerID := frame.ViewerID
	attachCtx, cancel := context.WithTimeout(ctx, previewRelayControlTimeout)
	defer cancel()
	r.viewersMu.Lock()
	r.viewers[viewerID] = client
	r.viewersMu.Unlock()
	err := m.sessions.AttachRelayViewer(attachCtx, r.tabID, session.RelayViewerOptions{
		ClientID: client, ViewerID: viewerID, Name: frame.Name, Ordinal: frame.Ordinal,
		Sink: func(payload []byte) { r.forwardViewerFrame(gen, viewerID, payload) },
		// Recorded whatever feed is current: a kick racing a redial is resent by the next feed.
		Kicked: func() { r.kick(viewerID) },
	})
	if err != nil {
		r.forgetViewer(viewerID)
	}
}

var relayResizePrefix = []byte(`{"type":"resize"`)

// forwardViewerFrame queues a frame the local manager announced to a relayed viewer, addressed to it; a resize only
// makes the pump push the new size now. It runs under the tab's feed gate, so it only enqueues.
func (r *previewRelay) forwardViewerFrame(gen uint64, viewerID string, payload []byte) {
	if r.gen.Load() != gen || len(payload) < 2 || payload[0] != '{' {
		return
	}
	if bytes.HasPrefix(payload, relayResizePrefix) {
		r.outbox.poke()
		return
	}
	id, err := json.Marshal(viewerID)
	if err != nil {
		return
	}
	framed := make([]byte, 0, len(payload)+len(id)+16)
	framed = append(framed, `{"viewer_id":`...)
	framed = append(framed, id...)
	framed = append(framed, ',')
	framed = append(framed, payload[1:]...)
	r.queue(gen, framed)
}

func (r *previewRelay) viewerClient(viewerID string) string {
	if viewerID == "" {
		return ""
	}
	r.viewersMu.Lock()
	defer r.viewersMu.Unlock()
	return r.viewers[viewerID]
}

func (r *previewRelay) forgetViewer(viewerID string) string {
	r.viewersMu.Lock()
	defer r.viewersMu.Unlock()
	client := r.viewers[viewerID]
	delete(r.viewers, viewerID)
	return client
}

// dropViewers removes every relayed viewer from the local tab, releasing the control any of them held.
func (m *previewRelayManager) dropViewers(r *previewRelay) {
	r.viewersMu.Lock()
	viewers := r.viewers
	r.viewers = make(map[string]string)
	r.viewersMu.Unlock()
	for _, client := range viewers {
		m.sessions.DetachRelayViewer(r.tabID, client)
	}
}
