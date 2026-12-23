package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/sharing"
	"github.com/Hello-CTF/NexTerm/internal/wscompress"
	"github.com/coder/websocket"
)

const (
	// previewViewerReadLimit is the read limit for the preview viewer WS: upstream only carries read_write
	// link input frames (human keystroke volume); it only catches abnormally large messages.
	previewViewerReadLimit = 1 << 20
	// defaultPreviewRevalidateInterval is the authorization recheck interval for preview connections:
	// revocation/expiry takes effect at the latest within this interval, regardless of output.
	defaultPreviewRevalidateInterval = 10 * time.Second
	// previewGuestLease is the preview guest control lease duration: every admitted write renews it,
	// ReleaseGuest explicitly releases it at WS end, and the ready frame tells the viewer via lease_ms.
	previewGuestLease = 3 * time.Second
	// previewViewerFrameLimit bounds a viewer's JSON text frame (name/fit_me/fit_host); larger frames are dropped.
	previewViewerFrameLimit = 4 << 10
	// previewNameInterval throttles display-name changes: each one reaches the owner and every viewer. A change inside
	// the interval is kept and applied when it ends, the latest one winning.
	previewNameInterval = time.Second
	// previewAuditFlushTimeout bounds writing a departing viewer's held-back input audit.
	previewAuditFlushTimeout = 5 * time.Second
)

// PreviewSpectator is the preview's minimal dependency on the session Manager: subscribing to tab output, ownership lookup,
// disconnect cleanup, guest write arbitration and sizing for read_write links (WriteGuest/ReleaseGuest/FitGuest/
// FitGuestHost), and the viewer's identity (SetViewerName/PreviewViewer/ViewerKicked).
type PreviewSpectator interface {
	AttachSpectator(context.Context, string, session.SpectateOptions) (session.TabInfo, error)
	TabOwner(string) (string, error)
	DetachChannel(string) error
	WriteGuest(context.Context, string, string, []byte, time.Duration) error
	ReleaseGuest(string, string) error
	FitGuest(context.Context, string, string, uint32, uint32) error
	FitGuestHost(string, string) error
	SetViewerName(string, string, string) (string, error)
	PreviewViewer(string, string) (session.PreviewViewer, bool)
	ViewerKicked(string, string) bool
	ResyncViewer(string, string, string)
}

type previewLinkView struct {
	ID             string `json:"id"`
	OwnerID        string `json:"owner_id"`
	SessionID      string `json:"session_id"`
	DeviceID       string `json:"device_id,omitempty"`
	Permission     string `json:"permission"`
	CreatedAt      int64  `json:"created_at"`
	ExpiresAt      int64  `json:"expires_at"`
	RevokedAt      int64  `json:"revoked_at,omitempty"`
	LastAccessedAt int64  `json:"last_accessed_at,omitempty"`
}

func newPreviewLinkView(link *sharing.PreviewLink) previewLinkView {
	return previewLinkView{
		ID: link.ID, OwnerID: link.OwnerID, SessionID: link.SessionID, DeviceID: link.DeviceID,
		Permission: string(link.Permission),
		CreatedAt:  link.CreatedAt, ExpiresAt: link.ExpiresAt,
		RevokedAt: link.RevokedAt, LastAccessedAt: link.LastAccessedAt,
	}
}

type previewLinkCreateRequest struct {
	SessionID string `json:"session_id"`
	TTLMS     int64  `json:"ttl_ms"`
	Write     bool   `json:"write"`
	// DeviceID asks the server to hold durable terminal SessionID of this device itself (preview_device.go);
	// DeviceName is the device's display name for the session the server opens.
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
}

// servePreviewLinkCreate handles POST /share/previews: create a preview link for a server-hosted terminal tab,
// read-only by default, granting read-write only when write is explicitly true. Only the session owner may create;
// the create response is the only entry carrying the one-time token.
func (s *Server) servePreviewLinkCreate(w http.ResponseWriter, r *http.Request) {
	var request previewLinkCreateRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	identity := accountIdentityFrom(r.Context())
	if request.DeviceID != "" {
		s.createDevicePreviewLink(w, r, identity, request)
		return
	}
	owner, err := s.spectator.TabOwner(request.SessionID)
	switch {
	case errors.Is(err, session.ErrTabNotFound):
		writeAccountError(w, http.StatusNotFound, ipc.NewError(ipc.CodeNotFound, msg.T("The terminal tab does not exist or has been closed")))
		return
	case err != nil:
		writeAccountFailure(w, err)
		return
	}
	if owner != identity.UserID {
		writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, msg.T("The terminal does not belong to this user")))
		return
	}
	// A remote session shell (desktop-relayed) has an input path only when its feeder declared it (remote_relay.go):
	// for any other shell WriteGuest returns ErrUnsupported, so a read_write link would advertise control and silently
	// drop every keystroke.
	if request.Write && s.isRemoteSessionTab(request.SessionID) && !s.isRelayShell(request.SessionID) {
		writeAccountError(w, http.StatusBadRequest, ipc.NewError(ipc.CodeBadParam, msg.T("Remote sessions do not support writable previews yet")))
		return
	}
	link, token, err := s.previews.CreatePreviewLink(r.Context(), identity, request.SessionID, request.Write, time.Duration(request.TTLMS)*time.Millisecond)
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, struct {
		previewLinkView
		Token string `json:"token"`
	}{previewLinkView: newPreviewLinkView(link), Token: token})
}

// isRemoteSessionTab reports whether the tab belongs to a remote session shell; an ended shell (ErrTabClosed) still counts.
func (s *Server) isRemoteSessionTab(tabID string) bool {
	if s.remoteSessions == nil {
		return false
	}
	_, err := s.remoteSessions.RemoteSessionInfo(tabID)
	return err == nil || errors.Is(err, session.ErrTabClosed)
}

func (s *Server) servePreviewLinkList(w http.ResponseWriter, r *http.Request) {
	links, err := s.previews.ListPreviewLinks(r.Context(), accountIdentityFrom(r.Context()))
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	views := make([]previewLinkView, 0, len(links))
	for _, link := range links {
		views = append(views, newPreviewLinkView(link))
	}
	writeAccountJSON(w, http.StatusOK, map[string][]previewLinkView{"links": views})
}

func (s *Server) servePreviewLinkRevoke(w http.ResponseWriter, r *http.Request) {
	if err := s.previews.RevokePreviewLink(r.Context(), accountIdentityFrom(r.Context()), r.PathValue("id")); err != nil {
		writeAccountFailure(w, err)
		return
	}
	// A desktop relaying the link's shell stops taking input for it now rather than at its next link check.
	s.relays.notifyLink("revoked", r.PathValue("id"))
	// A held device terminal is released once no live link names it.
	if s.deviceTerminals != nil {
		for _, link := range s.revokedDeviceLinks(r) {
			s.releaseUnlinkedHold(context.WithoutCancel(r.Context()), link)
		}
	}
	writeAccountJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// previewReadyFrame is the first frame of a viewer connection: the viewer's server-assigned ID and the PTY size it renders.
type previewReadyFrame struct {
	Type       string `json:"type"`
	SessionID  string `json:"session_id"`
	ViewerID   string `json:"viewer_id"`
	Permission string `json:"permission"`
	ExpiresAt  int64  `json:"expires_at"`
	LeaseMS    int64  `json:"lease_ms"`
	Cols       uint32 `json:"cols"`
	Rows       uint32 `json:"rows"`
}

type previewErrorFrame struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// previewControlFrame is the server's reply to one guest write, marked reply: guest carries the lease expiry (epoch
// ms); owner/busy/revoked report why the input was refused; offline that a relayed input reached no desktop (reason
// too_large: it exceeded the relay's frame cap). The session also pushes control frames, without reply, on
// every change of control (internal/session/preview_viewers.go), which carry the holder.
type previewControlFrame struct {
	Type       string `json:"type"`
	State      string `json:"state"`
	Reply      bool   `json:"reply"`
	LeaseUntil int64  `json:"lease_until,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// serveSharePreview handles GET /share/preview/{token}: plain browser navigation is served the existing SPA
// directly by the static entry (no token check, always no-store); only the WS upgrade is the data plane -
// an anonymous viewer exchanges the public token for a one-time authorization (ResolvePreview is audited), then
// AttachSpectator subscribes to the tab as a viewer with its own server-generated viewer ID (client
// "preview-<shareID>-<viewerID>"): the ready frame carries the viewer ID and PTY size, the first channel frame is the
// current screen snapshot, then live output interleaved with the session's resize/control/presence frames. Text frames
// from the viewer are requests (previewViewerHandler); binary frames are input and only read_write links accept them,
// each re-checked against the current row via RevalidatePreviewInput (revocation/expiry/permission shrink take effect
// immediately) before entering WriteGuest arbitration, with the result fed back as a reply control frame;
// authorization rejections deliver non-terminal error frames per semantics (degraded read_only / revoked / expired).
// Connection end releases this viewer's control and drops its subscription, leaving other viewers untouched; a viewer
// the owner kicked ends with a kicked frame. Output-side authorization is rechecked on an interval (regardless of
// output), and revocation/expiry terminates.
func (s *Server) serveSharePreview(page http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isPreviewWSUpgrade(r) {
			servePreviewPage(page, w, r)
			return
		}
		key := "preview-resolve|" + clientIP(r)
		if !s.previewResolve.Allow(key) {
			writeAccountJSON(w, http.StatusTooManyRequests, ipc.Failure(ipc.NewError(ipc.CodeForbidden, msg.T("Too many attempts; try again later"))))
			return
		}
		grant, err := s.previews.ResolvePreview(r.Context(), r.PathValue("token"))
		if err == nil {
			s.previewResolve.RecordSuccess(key)
		} else if errors.Is(err, sharing.ErrTokenNotFound) {
			// Only token-not-found counts toward throttle backoff (random token floods); rejections of real tokens
			// such as revoked/expired do not punish the holder.
			s.previewResolve.RecordFailure(key)
		}
		if err != nil {
			writeAccountFailure(w, err)
			return
		}
		conn, err := websocket.Accept(w, r, wscompress.Accept(wscompress.Public, nil))
		if err != nil {
			return
		}
		conn.SetReadLimit(previewViewerReadLimit)
		ctx, release, err := s.sockets.trackViewer(r.Context(), conn, grant.OwnerID)
		if err != nil {
			_ = conn.CloseNow()
			return
		}
		defer release()
		channelID := ids.New()
		// Every connection is its own viewer: its own guest identity, lease and release.
		viewerID := ids.New()
		client := "preview-" + grant.ShareID + "-" + viewerID
		grant.ViewerID = viewerID
		// Viewer IDs are never reused: the input audits this viewer's aggregation window holds back are written when it
		// goes, on a context that outlives the request.
		auditGrant := *grant
		defer func() {
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), previewAuditFlushTimeout)
			defer cancel()
			_ = s.previews.FlushPreviewInputAudit(flushCtx, &auditGrant)
		}()
		if err := s.ensureDeviceLinkTab(ctx, grant); err != nil {
			s.failSharePreview(conn, err)
			return
		}
		info, err := s.spectator.AttachSpectator(ctx, grant.SessionID, session.SpectateOptions{
			ChannelID: channelID,
			ClientID:  client,
			ViewerID:  viewerID,
		})
		if err != nil {
			s.failSharePreview(conn, err)
			return
		}
		// A closed receiver leaves the subscription of a retainable tab in place (for reconnects), so the viewer's
		// subscription is dropped explicitly: it would otherwise stay listed among the tab's viewers.
		defer func() { _ = s.spectator.DetachChannel(channelID) }()
		receiver, err := s.channels.BindChannel(channelID)
		if err != nil {
			s.failSharePreview(conn, err)
			return
		}
		defer receiver.Close()
		queue := &previewSendQueue{}
		// The handler runs on the read goroutine and keeps its own copy of the grant: the pump revalidates the original.
		handlerGrant := *grant
		viewer := &previewViewerHandler{
			s: s, grant: &handlerGrant, guest: client, queue: queue, writable: grant.Permission.AllowsWrite(),
			names: previewNameThrottle{interval: s.previewNameInterval, sessionID: grant.SessionID, viewerID: viewerID},
		}
		defer viewer.names.stop()
		if s.isRelayShell(grant.SessionID) {
			// The desktop feeding the shell arbitrates control: it learns of the viewer and answers its input.
			viewer.relay = true
			identity, _ := s.spectator.PreviewViewer(grant.SessionID, client)
			s.relays.joinViewer(grant.SessionID, &relayViewer{
				id: viewerID, linkID: grant.ShareID, name: identity.Name, ordinal: identity.Ordinal, queue: queue,
			})
			defer s.relays.leaveViewer(grant.SessionID, viewerID)
		}
		if viewer.writable {
			defer func() { _ = s.spectator.ReleaseGuest(grant.SessionID, client) }()
		}
		if err := writePreviewJSON(ctx, conn, previewReadyFrame{
			Type: "ready", SessionID: grant.SessionID, ViewerID: viewerID,
			Permission: string(grant.Permission), ExpiresAt: grant.ExpiresAt,
			LeaseMS: int64(previewGuestLease / time.Millisecond),
			Cols:    info.Cols, Rows: info.Rows,
		}); err != nil {
			return
		}
		s.pumpSharePreview(ctx, conn, receiver, grant, client, queue, viewer.handle)
	}
}

// pumpSharePreview pumps subscription frames to the viewer until either side ends or authorization lapses. Rechecks fire both
// before each frame write and on the idle timeout, so revocation/expiry does not depend on traffic. Before terminating, an
// identifiable error frame is delivered (as a normal frame through pumpSocket's serialized write path, not competing with keepalive pings).
// control/read_only frames in the queue take the same write path, interleaving with output frames in arrival order;
// onRead is passed through to pumpSocket's read loop (nil for read-only links).
func (s *Server) pumpSharePreview(ctx context.Context, conn *websocket.Conn, receiver ChannelReceiver, grant *sharing.PreviewGrant, client string, queue *previewSendQueue, onRead func(context.Context, websocket.MessageType, []byte)) {
	interval := s.previewRevalidateInterval
	if interval <= 0 {
		interval = defaultPreviewRevalidateInterval
	}
	lastCheck := time.Now()
	var terminalErr error
	s.pumpSocketWithRead(ctx, conn, func(ctx context.Context) (websocket.MessageType, []byte, func(), error) {
		if terminalErr != nil {
			return 0, nil, nil, terminalErr
		}
		for {
			if payload := queue.pop(); payload != nil {
				return websocket.MessageText, payload, nil, nil
			}
			if time.Since(lastCheck) >= interval {
				refreshed, err := s.previews.RevalidatePreview(ctx, grant)
				if err != nil {
					terminalErr = err
					code, message := previewTermination(err)
					payload, marshalErr := json.Marshal(previewErrorFrame{Type: "error", Code: code, Message: message})
					if marshalErr != nil {
						return 0, nil, nil, terminalErr
					}
					return websocket.MessageText, payload, nil, nil
				}
				grant = refreshed
				lastCheck = time.Now()
			}
			frameCtx, cancel := context.WithTimeout(ctx, interval)
			queue.arm(cancel)
			frame, err := receiver.Next(frameCtx)
			queue.disarm()
			cancel()
			if errors.Is(err, context.DeadlineExceeded) {
				continue
			}
			if errors.Is(err, context.Canceled) && ctx.Err() == nil {
				// Woken by a queued frame to write; back to the loop top to take a frame.
				continue
			}
			if err != nil {
				code, message := previewTermination(err)
				if s.spectator.ViewerKicked(grant.SessionID, client) {
					code, message = "kicked", msg.T("You were removed from the preview by the sharer")
				}
				terminalErr = err
				payload, marshalErr := json.Marshal(previewErrorFrame{Type: "error", Code: code, Message: message})
				if marshalErr != nil {
					return 0, nil, nil, terminalErr
				}
				return websocket.MessageText, payload, nil, nil
			}
			ack := func() { _ = receiver.Ack(frame.Sequence) }
			switch frame.Kind {
			case FrameBinary:
				return websocket.MessageBinary, frame.Data, ack, nil
			case FrameJSON:
				return websocket.MessageText, frame.Data, ack, nil
			default:
				return 0, nil, nil, errors.New("unknown channel frame kind")
			}
		}
	}, onRead)
}

// previewSendQueue is the queue by which the viewer upstream handler (read goroutine) delivers text frames to the pump write loop:
// both control and read_only frames go through pumpSocket's serialized write path via it. push wakes a receiver.Next that is
// idle-waiting (the registered cancel), so control feedback does not sleep through the whole recheck interval.
type previewSendQueue struct {
	mu     sync.Mutex
	frames [][]byte
	wake   context.CancelFunc
}

func (q *previewSendQueue) pushJSON(frame any) {
	payload, err := json.Marshal(frame)
	if err != nil {
		return
	}
	q.mu.Lock()
	q.frames = append(q.frames, payload)
	wake := q.wake
	q.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (q *previewSendQueue) pop() []byte {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.frames) == 0 {
		return nil
	}
	payload := q.frames[0]
	q.frames = q.frames[1:]
	return payload
}

func (q *previewSendQueue) arm(cancel context.CancelFunc) {
	q.mu.Lock()
	q.wake = cancel
	pending := len(q.frames) > 0
	q.mu.Unlock()
	if pending {
		cancel()
	}
}

func (q *previewSendQueue) disarm() {
	q.mu.Lock()
	q.wake = nil
	q.mu.Unlock()
}

// previewViewerHandler handles a viewer's upstream frames. Binary frames are input and only read_write links accept
// them: each re-checks authorization against the current row via RevalidatePreviewInput (audited with the viewer's
// identity) and on admission enters WriteGuest arbitration, with the result fed back as a control frame; authorization
// rejections deliver non-terminal error frames per semantics (see rejectInput), and connection termination for
// revoked/expired connections is handled by the output-side periodic recheck. Text frames are JSON requests:
// name{name} on any link (throttled), and fit_me{cols, rows}/fit_host on read_write links, which the session honours
// only for the guest holding control. Other frames are dropped. handle only runs inside pumpSocket's read goroutine,
// so the handler needs no locking.
type previewViewerHandler struct {
	s        *Server
	grant    *sharing.PreviewGrant
	guest    string
	queue    *previewSendQueue
	writable bool
	// relay routes input and sizing to the desktop feeding a relayed shell instead of arbitrating them here.
	relay bool
	names previewNameThrottle
}

// previewNameThrottle applies a viewer's display-name changes at most once per interval. A change inside the interval
// is kept, the latest one winning, and applied by a timer when the interval ends; stop drops a pending change when the
// connection ends. It runs on the read goroutine and the timer's, so it holds its own lock and only plain strings.
type previewNameThrottle struct {
	interval  time.Duration
	sessionID string
	viewerID  string
	mu        sync.Mutex
	last      time.Time
	pending   *string
	timer     *time.Timer
	stopped   bool
}

// request asks for name; apply makes the change (it runs outside the lock).
func (n *previewNameThrottle) request(name string, apply func(string)) {
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		return
	}
	now := time.Now()
	if wait := n.interval - now.Sub(n.last); wait > 0 || n.timer != nil {
		n.pending = &name
		if n.timer == nil {
			n.timer = time.AfterFunc(wait, func() { n.flush(apply) })
		}
		n.mu.Unlock()
		return
	}
	n.last = now
	n.mu.Unlock()
	apply(name)
}

func (n *previewNameThrottle) flush(apply func(string)) {
	n.mu.Lock()
	n.timer = nil
	pending := n.pending
	n.pending = nil
	if n.stopped || pending == nil {
		n.mu.Unlock()
		return
	}
	n.last = time.Now()
	n.mu.Unlock()
	apply(*pending)
}

func (n *previewNameThrottle) stop() {
	n.mu.Lock()
	n.stopped = true
	n.pending = nil
	if n.timer != nil {
		n.timer.Stop()
		n.timer = nil
	}
	n.mu.Unlock()
}

type previewViewerRequest struct {
	Type string `json:"type"`
	Name string `json:"name"`
	Cols uint32 `json:"cols"`
	Rows uint32 `json:"rows"`
}

func (h *previewViewerHandler) handle(ctx context.Context, messageType websocket.MessageType, data []byte) {
	switch messageType {
	case websocket.MessageBinary:
		if h.writable {
			h.input(ctx, data)
		}
	case websocket.MessageText:
		h.request(ctx, data)
	}
}

func (h *previewViewerHandler) input(ctx context.Context, data []byte) {
	viewer, ok := h.s.spectator.PreviewViewer(h.grant.SessionID, h.guest)
	if !ok {
		// The viewer's subscription is gone (kicked or ending): its remaining input must not retake control.
		return
	}
	h.grant.ViewerName = previewViewerDisplayName(viewer)
	grant, err := h.s.previews.RevalidatePreviewInput(ctx, h.grant)
	if err != nil {
		h.rejectInput(err)
		return
	}
	h.grant = grant
	if h.relay {
		h.relayInput(data)
		return
	}
	reply := previewControlFrame{Type: "control", Reply: true}
	switch err := h.s.spectator.WriteGuest(ctx, grant.SessionID, h.guest, data, previewGuestLease); {
	case err == nil:
		reply.State, reply.LeaseUntil = "guest", time.Now().Add(previewGuestLease).UnixMilli()
	case errors.Is(err, session.ErrGuestControlOwner):
		reply.State = "owner"
	case errors.Is(err, session.ErrGuestControlBusy):
		reply.State = "busy"
	case errors.Is(err, session.ErrGuestControlRevoked):
		reply.State = "revoked"
	}
	if reply.State != "" {
		h.queue.pushJSON(reply)
		h.s.spectator.ResyncViewer(grant.SessionID, h.guest, reply.State)
	}
	// Other write failures need no reply: the output channel ends with the frame that explains them. ErrGuestNoView
	// means the viewer's subscription is gone, by a kick (a kicked frame follows) or the tab ending (an ended frame);
	// tab closed or disconnected end or recover the stream the same way.
}

func (h *previewViewerHandler) request(ctx context.Context, data []byte) {
	if len(data) > previewViewerFrameLimit {
		return
	}
	var request previewViewerRequest
	if err := json.Unmarshal(data, &request); err != nil {
		return
	}
	switch request.Type {
	case "name":
		h.names.request(request.Name, h.applyName)
	case "fit_me":
		if !h.writable || !h.stillWritable(ctx) {
			return
		}
		if h.relay {
			h.s.relays.send(h.grant.SessionID, relayViewerFrame{Type: "fit_me", ViewerID: h.grant.ViewerID, Cols: request.Cols, Rows: request.Rows}, true)
			return
		}
		// Refused unless this viewer holds control; the session's control frame reports whether the PTY follows it.
		_ = h.s.spectator.FitGuest(ctx, h.grant.SessionID, h.guest, request.Cols, request.Rows)
	case "fit_host":
		if !h.writable {
			return
		}
		if h.relay {
			h.s.relays.send(h.grant.SessionID, relayViewerFrame{Type: "fit_host", ViewerID: h.grant.ViewerID}, true)
			return
		}
		_ = h.s.spectator.FitGuestHost(h.grant.SessionID, h.guest)
	}
}

// applyName sets the viewer's display name; it may run on the name throttle's timer, so it reads only fields that
// never change after the handler is built.
func (h *previewViewerHandler) applyName(requested string) {
	name, err := h.s.spectator.SetViewerName(h.names.sessionID, h.guest, requested)
	if err == nil && h.relay {
		h.s.relays.rename(h.names.sessionID, h.names.viewerID, name)
	}
}

// stillWritable re-reads the link: a link revoked, expired or shrunk to read-only no longer sizes the PTY.
func (h *previewViewerHandler) stillWritable(ctx context.Context) bool {
	grant, err := h.s.previews.RevalidatePreview(ctx, h.grant)
	if err != nil {
		return false
	}
	h.grant = grant
	return grant.Permission.AllowsWrite()
}

// previewViewerDisplayName is the name a viewer goes by in audits: the name it set, or "#N" by its join order.
func previewViewerDisplayName(viewer session.PreviewViewer) string {
	if viewer.Name != "" {
		return viewer.Name
	}
	return "#" + strconv.Itoa(viewer.Ordinal)
}

// rejectInput maps input-side authorization rejections to non-terminal error frames (connection stays open): revoked/expired share
// the termination frame's code and text as the output side, read-only degradation yields read_only; invalid links and DB/internal
// errors stay silent, leaking no internal details and never misreporting read_only. CodeForbidden outside the sentinels means
// read-only degradation - the only non-sentinel forbidden error from RevalidatePreviewInput.
func (h *previewViewerHandler) rejectInput(err error) {
	var frame previewErrorFrame
	switch {
	case errors.Is(err, sharing.ErrPreviewRevoked):
		frame = previewErrorFrame{Type: "error", Code: "revoked", Message: msg.T("The share link has been revoked")}
		h.notifyRelayLink("revoked")
	case errors.Is(err, sharing.ErrPreviewExpired):
		frame = previewErrorFrame{Type: "error", Code: "expired", Message: msg.T("The share link has expired")}
		h.notifyRelayLink("expired")
	case errors.Is(err, sharing.ErrPreviewOwnerEncrypted):
		frame = previewErrorFrame{Type: "error", Code: "account_encrypted", Message: sharing.ErrPreviewOwnerEncrypted.Message}
		h.notifyRelayLink("revoked")
	case errors.Is(err, sharing.ErrPreviewInvalid):
		return
	case ipc.NormalizeError(err).Code == ipc.CodeForbidden:
		frame = previewErrorFrame{Type: "error", Code: "read_only", Message: msg.T("The preview is read-only")}
	default:
		return
	}
	h.queue.pushJSON(frame)
}

// notifyRelayLink tells the desktop feeding a relayed shell that this viewer's link ended, so it stops taking input
// for it before its own checks notice.
func (h *previewViewerHandler) notifyRelayLink(kind string) {
	if h.relay {
		h.s.relays.send(h.grant.SessionID, relayLinkFrame{Type: kind, LinkID: h.grant.ShareID}, false)
	}
}

func (s *Server) failSharePreview(conn *websocket.Conn, err error) {
	code, message := previewTermination(err)
	_ = writePreviewJSON(context.Background(), conn, previewErrorFrame{Type: "error", Code: code, Message: message})
	_ = conn.Close(websocket.StatusPolicyViolation, "preview failed")
}

func writePreviewJSON(ctx context.Context, conn *websocket.Conn, frame any) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageText, payload)
}

// previewTermination maps pump errors to termination codes safely deliverable to the viewer; transport disconnects
// and internal errors carry no details (avoiding leaking internal state).
func previewTermination(err error) (string, string) {
	switch {
	case errors.Is(err, sharing.ErrPreviewExpired):
		return "expired", msg.T("The share link has expired")
	case errors.Is(err, sharing.ErrPreviewRevoked):
		return "revoked", msg.T("The share link has been revoked")
	case errors.Is(err, sharing.ErrPreviewOwnerEncrypted):
		return "account_encrypted", sharing.ErrPreviewOwnerEncrypted.Message
	case errors.Is(err, sharing.ErrPreviewInvalid), errors.Is(err, sharing.ErrTokenNotFound):
		return "not_found", msg.T("The share link is invalid")
	case errors.Is(err, session.ErrTabNotFound), errors.Is(err, session.ErrTabClosed):
		return "not_found", msg.T("The session does not exist or has been closed")
	case errors.Is(err, session.ErrDisconnected), errors.Is(err, context.DeadlineExceeded):
		return "offline", msg.T("The device is unreachable right now. Try again later")
	case errors.Is(err, hub.ErrClosed), errors.Is(err, hub.ErrDetached):
		return "ended", msg.T("The share has ended")
	}
	return "internal", msg.T("The share is temporarily unavailable")
}

// servePreviewPage serves the existing SPA with the static entry (same index.html as "/", no redirect
// and no separate shell); token URLs are always no-store, and the path is pinned to "/" before file lookup.
func servePreviewPage(page http.Handler, w http.ResponseWriter, r *http.Request) {
	if page == nil {
		http.NotFound(w, r)
		return
	}
	cloned := r.Clone(r.Context())
	cloned.URL.Path = "/"
	cloned.URL.RawPath = ""
	cloned.RequestURI = "/"
	if cloned.URL.RawQuery != "" {
		cloned.RequestURI += "?" + cloned.URL.RawQuery
	}
	page.ServeHTTP(previewNoStoreWriter{w}, cloned)
}

// previewNoStoreWriter forces Cache-Control: no-store before writing, overriding the static entry's default no-cache
// for text/html - token URLs allow no caching at all.
type previewNoStoreWriter struct{ http.ResponseWriter }

func (w previewNoStoreWriter) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(status)
}

func (w previewNoStoreWriter) Write(payload []byte) (int, error) {
	w.Header().Set("Cache-Control", "no-store")
	return w.ResponseWriter.Write(payload)
}

// isPreviewWSUpgrade decides whether a request is a WebSocket upgrade; the conditions match
// websocket.Accept's handshake checks (Connection/Upgrade header tokens, case-insensitive).
func isPreviewWSUpgrade(r *http.Request) bool {
	return previewHeaderHasToken(r.Header, "Connection", "upgrade") && previewHeaderHasToken(r.Header, "Upgrade", "websocket")
}

func previewHeaderHasToken(header http.Header, key, token string) bool {
	for _, value := range header.Values(key) {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}
