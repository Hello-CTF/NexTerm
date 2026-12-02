package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/coder/websocket"
)

// Relayed preview control. A desktop that relays a local tab through a remote session shell can take its viewers'
// input when it dials the feed with ?input=1 and this server advertised support ("input": true in the shell create
// response). The desktop is the only arbitration authority: this server grants nothing itself. It forwards each
// viewer's admitted input (after RevalidatePreviewInput, so the audit stays here), sizing requests, joins, leaves and
// names to the feed, and routes the control and presence frames the desktop sends back to the viewer they name.
// A shell marked this way (session.Manager.SetRelayControl) stops sending its viewers its own control and presence
// frames; it keeps announcing sizes.
//
// Server -> desktop text frames: hello{input}, viewer_join{viewer_id,name,ordinal}, viewer_leave{viewer_id},
// viewer_name{viewer_id,name}, input{link_id,viewer_id,data(base64)}, fit_me{viewer_id,cols,rows},
// fit_host{viewer_id}, revoked{link_id}, expired{link_id}. Desktop -> server, besides end/resize:
// control{viewer_id,state,holder,fit,until,reply,lease_until,reason}, presence{viewer_id,viewers}, kick{viewer_id}.
// A control reply with state offline tells the viewer its input reached no desktop arbitration.
// A desktop that did not declare input gets no frames (an old desktop never reads the feed), and an old server
// never advertises input, so the desktop never sends it the new frames.

const (
	// relayInputMax caps one viewer input frame forwarded to the desktop, which enforces the same cap.
	relayInputMax = 64 << 10
	// relayFeedOutboxBytes bounds the frames queued for one feed. A feed that falls this far behind never blocks
	// viewers: viewer input and sizing past it are refused (input with an offline reply), and a roster or link frame
	// that does not fit closes the feed, whose redial replays the roster.
	relayFeedOutboxBytes  = 4 << 20
	relayFeedWriteTimeout = 10 * time.Second
)

// RemoteRelayRegistry is the optional surface for relayed control; *session.Manager implements it. It is asserted
// separately from RemoteSessionRegistry so registries without it keep their read-only shells.
type RemoteRelayRegistry interface {
	SetRelayControl(string) error
	RelayControl(string) bool
	KickViewer(string, string) error
}

type remoteRelays struct {
	mu     sync.Mutex
	shells map[string]*relayShell
}

type relayShell struct {
	feed    *relayFeed
	viewers map[string]*relayViewer
}

type relayViewer struct {
	id      string
	linkID  string
	name    string
	ordinal int
	queue   *previewSendQueue
}

// relayFeed is the outbox of one input-capable feed connection, drained by its writer goroutine. broken records a
// roster or link frame that did not fit: the writer then closes the connection instead of writing a roster with a gap.
type relayFeed struct {
	mu     sync.Mutex
	frames [][]byte
	bytes  int
	broken bool
	wake   chan struct{}
}

func newRelayFeed() *relayFeed {
	return &relayFeed{wake: make(chan struct{}, 1)}
}

// push queues a frame. A droppable frame (viewer input or sizing) that does not fit is refused; any other frame that
// does not fit breaks the feed, so it is never lost silently: the closed feed's redial replays the roster. It reports
// whether the frame was queued.
func (f *relayFeed) push(frame any, droppable bool) bool {
	payload, err := json.Marshal(frame)
	if err != nil {
		return false
	}
	f.mu.Lock()
	if f.broken {
		f.mu.Unlock()
		return false
	}
	if f.bytes+len(payload) > relayFeedOutboxBytes {
		if !droppable {
			f.broken = true
			f.frames, f.bytes = nil, 0
			f.mu.Unlock()
			f.signal()
		} else {
			f.mu.Unlock()
		}
		return false
	}
	f.frames = append(f.frames, payload)
	f.bytes += len(payload)
	f.mu.Unlock()
	f.signal()
	return true
}

func (f *relayFeed) signal() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *relayFeed) take() ([][]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	frames := f.frames
	f.frames = nil
	f.bytes = 0
	return frames, f.broken
}

// run writes queued frames to the feed until ctx ends; a failed write or a broken outbox closes the connection, which
// ends its read loop.
func (f *relayFeed) run(ctx context.Context, conn *websocket.Conn) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-f.wake:
		}
		frames, broken := f.take()
		if broken {
			_ = conn.CloseNow()
			return
		}
		for _, payload := range frames {
			writeCtx, cancel := context.WithTimeout(ctx, relayFeedWriteTimeout)
			err := conn.Write(writeCtx, websocket.MessageText, payload)
			cancel()
			if err != nil {
				_ = conn.CloseNow()
				return
			}
		}
	}
}

type relayHelloFrame struct {
	Type  string `json:"type"`
	Input bool   `json:"input"`
}

type relayViewerJoinFrame struct {
	Type     string `json:"type"`
	ViewerID string `json:"viewer_id"`
	Name     string `json:"name,omitempty"`
	Ordinal  int    `json:"ordinal"`
}

type relayViewerFrame struct {
	Type     string `json:"type"`
	ViewerID string `json:"viewer_id"`
	Name     string `json:"name,omitempty"`
	Cols     uint32 `json:"cols,omitempty"`
	Rows     uint32 `json:"rows,omitempty"`
}

type relayInputFrame struct {
	Type     string `json:"type"`
	LinkID   string `json:"link_id"`
	ViewerID string `json:"viewer_id"`
	Data     string `json:"data"`
}

type relayLinkFrame struct {
	Type   string `json:"type"`
	LinkID string `json:"link_id"`
}

// relayControlFrame is a control frame as the viewer receives it: the session's push shape (state, holder, fit,
// until) or stage B's write reply (reply, lease_until, reason), both produced by the desktop.
type relayControlFrame struct {
	Type       string                 `json:"type"`
	State      string                 `json:"state"`
	Reply      bool                   `json:"reply,omitempty"`
	LeaseUntil int64                  `json:"lease_until,omitempty"`
	Reason     string                 `json:"reason,omitempty"`
	Holder     *session.PreviewViewer `json:"holder,omitempty"`
	Fit        bool                   `json:"fit,omitempty"`
	Until      int64                  `json:"until,omitempty"`
}

type relayPresenceFrame struct {
	Type    string                  `json:"type"`
	Viewers []session.PreviewViewer `json:"viewers"`
}

// relayFeedFrame is a desktop -> server relay frame (control/presence/kick) addressed to one viewer.
type relayFeedFrame struct {
	relayControlFrame
	ViewerID string                  `json:"viewer_id"`
	Viewers  []session.PreviewViewer `json:"viewers"`
}

var relayOwnerControl = relayControlFrame{Type: "control", State: "owner"}

// shellLocked returns the shell's relay state, creating it when create is set. The caller holds r.mu.
func (r *remoteRelays) shellLocked(shellID string, create bool) *relayShell {
	shell := r.shells[shellID]
	if shell == nil && create {
		if r.shells == nil {
			r.shells = make(map[string]*relayShell)
		}
		shell = &relayShell{viewers: make(map[string]*relayViewer)}
		r.shells[shellID] = shell
	}
	return shell
}

// forgetLocked drops a shell's state once it has neither a feed nor viewers. The caller holds r.mu.
func (r *remoteRelays) forgetLocked(shellID string, shell *relayShell) {
	if shell.feed == nil && len(shell.viewers) == 0 {
		delete(r.shells, shellID)
	}
}

// attachFeed makes feed the shell's input feed and queues hello plus a join for every current viewer, so a desktop
// that reconnects learns the whole roster again.
func (r *remoteRelays) attachFeed(shellID string, feed *relayFeed) {
	r.mu.Lock()
	defer r.mu.Unlock()
	shell := r.shellLocked(shellID, true)
	shell.feed = feed
	feed.push(relayHelloFrame{Type: "hello", Input: true}, false)
	for _, viewer := range shell.viewers {
		feed.push(relayViewerJoinFrame{Type: "viewer_join", ViewerID: viewer.id, Name: viewer.name, Ordinal: viewer.ordinal}, false)
	}
}

// detachFeed removes feed and tells the viewers that nobody holds control any more: the desktop that arbitrated it is gone.
func (r *remoteRelays) detachFeed(shellID string, feed *relayFeed) {
	r.mu.Lock()
	shell := r.shellLocked(shellID, false)
	if shell == nil || shell.feed != feed {
		r.mu.Unlock()
		return
	}
	shell.feed = nil
	queues := make([]*previewSendQueue, 0, len(shell.viewers))
	for _, viewer := range shell.viewers {
		queues = append(queues, viewer.queue)
	}
	r.forgetLocked(shellID, shell)
	r.mu.Unlock()
	for _, queue := range queues {
		queue.pushJSON(relayOwnerControl)
	}
}

func (r *remoteRelays) joinViewer(shellID string, viewer *relayViewer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	shell := r.shellLocked(shellID, true)
	shell.viewers[viewer.id] = viewer
	if shell.feed != nil {
		shell.feed.push(relayViewerJoinFrame{Type: "viewer_join", ViewerID: viewer.id, Name: viewer.name, Ordinal: viewer.ordinal}, false)
	}
}

func (r *remoteRelays) leaveViewer(shellID, viewerID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	shell := r.shellLocked(shellID, false)
	if shell == nil || shell.viewers[viewerID] == nil {
		return
	}
	delete(shell.viewers, viewerID)
	if shell.feed != nil {
		shell.feed.push(relayViewerFrame{Type: "viewer_leave", ViewerID: viewerID}, false)
	}
	r.forgetLocked(shellID, shell)
}

// rename records a viewer's new name for later roster replays and forwards it.
func (r *remoteRelays) rename(shellID, viewerID, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	shell := r.shellLocked(shellID, false)
	if shell == nil || shell.viewers[viewerID] == nil {
		return
	}
	shell.viewers[viewerID].name = name
	if shell.feed != nil {
		shell.feed.push(relayViewerFrame{Type: "viewer_name", ViewerID: viewerID, Name: name}, false)
	}
}

// send queues a frame to the shell's feed (droppable as relayFeed.push); it reports false when no input feed is
// attached or the frame was not queued.
func (r *remoteRelays) send(shellID string, frame any, droppable bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	shell := r.shellLocked(shellID, false)
	if shell == nil || shell.feed == nil {
		return false
	}
	return shell.feed.push(frame, droppable)
}

// notifyLink tells the feeds whose viewers watch through linkID that the link ended (revoked or expired).
func (r *remoteRelays) notifyLink(kind, linkID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, shell := range r.shells {
		if shell.feed == nil {
			continue
		}
		for _, viewer := range shell.viewers {
			if viewer.linkID == linkID {
				shell.feed.push(relayLinkFrame{Type: kind, LinkID: linkID}, false)
				break
			}
		}
	}
}

// route delivers a desktop control or presence frame to the viewer it names; frames for unknown viewers are dropped.
func (r *remoteRelays) route(shellID string, frame relayFeedFrame) {
	var payload any
	switch frame.Type {
	case "control":
		switch frame.State {
		case "guest", "busy", "revoked", "owner":
		case "offline":
			// Only as a reply: the desktop could not take this viewer's input.
			if !frame.Reply {
				return
			}
		default:
			return
		}
		control := frame.relayControlFrame
		if control.Reason != "" && control.Reason != relayReasonTooLarge {
			control.Reason = ""
		}
		if control.Holder != nil {
			holder := sanitizeRelayViewer(*control.Holder)
			control.Holder = &holder
		}
		payload = control
	case "presence":
		viewers := make([]session.PreviewViewer, 0, len(frame.Viewers))
		for _, viewer := range frame.Viewers {
			viewers = append(viewers, sanitizeRelayViewer(viewer))
		}
		payload = relayPresenceFrame{Type: "presence", Viewers: viewers}
	default:
		return
	}
	r.mu.Lock()
	var queue *previewSendQueue
	if shell := r.shellLocked(shellID, false); shell != nil {
		if viewer := shell.viewers[frame.ViewerID]; viewer != nil {
			queue = viewer.queue
		}
	}
	r.mu.Unlock()
	if queue != nil {
		queue.pushJSON(payload)
	}
}

func sanitizeRelayViewer(viewer session.PreviewViewer) session.PreviewViewer {
	viewer.Name = session.SanitizeViewerName(viewer.Name)
	return viewer
}

// relayShell reports whether the tab is a remote shell whose feeder arbitrates its viewers' control.
func (s *Server) isRelayShell(tabID string) bool {
	return s.remoteRelay != nil && s.remoteRelay.RelayControl(tabID)
}

// handleRelayFeedFrame handles a desktop relay frame on an input feed; it reports false for an unknown frame type.
func (s *Server) handleRelayFeedFrame(tabID string, frameType string, data []byte) bool {
	var frame relayFeedFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		return false
	}
	switch frameType {
	case "control", "presence":
		s.relays.route(tabID, frame)
	case "kick":
		// KickViewer finds only viewers of this shell; the viewer's pump then ends it with a kicked frame.
		if frame.ViewerID != "" {
			_ = s.remoteRelay.KickViewer(tabID, frame.ViewerID)
		}
	default:
		return false
	}
	return true
}

// relayReasonTooLarge is the offline reply's reason for input over the relay's frame cap.
const relayReasonTooLarge = "too_large"

// relayInput forwards a viewer's admitted input to the desktop. Input that goes nowhere is answered with an offline
// reply, so the viewer sees it was not delivered: oversized input (the desktop refuses it too), no input feed attached,
// or a feed too far behind to queue it.
func (h *previewViewerHandler) relayInput(data []byte) {
	if len(data) > relayInputMax {
		h.queue.pushJSON(previewControlFrame{Type: "control", State: "offline", Reply: true, Reason: relayReasonTooLarge})
		return
	}
	if !h.s.relays.send(h.grant.SessionID, relayInputFrame{
		Type: "input", LinkID: h.grant.ShareID, ViewerID: h.grant.ViewerID,
		Data: base64.StdEncoding.EncodeToString(data),
	}, true) {
		h.queue.pushJSON(previewControlFrame{Type: "control", State: "offline", Reply: true})
	}
}
