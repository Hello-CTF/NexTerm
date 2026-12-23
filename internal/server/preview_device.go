package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/sharing"
	"github.com/Hello-CTF/NexTerm/internal/wscompress"
	"github.com/coder/websocket"
)

// Device preview links. A preview link of a durable device terminal is served from a tab this server holds itself
// (DeviceTerminalHolder): the server connects the account's device session, as a browser would, and pins the durable
// terminal, so viewers keep watching and typing when the sharer's desktop is closed. The link row stores the device,
// so a viewer arriving after a server restart re-attaches. A hold lasts while some live link names the terminal: a
// revoke releases it at once, and a sweep releases holds whose links all expired.
//
// The sharer's desktop types through its own attachment, which this server never sees. It reports its owner's input,
// take-back and kicks over the owner channel (GET /share/previews/device-owner), and receives the viewers and guest
// control to show on its pane:
//
//	desktop -> server: {"type":"owner_input"}, {"type":"take_back"}, {"type":"kick","viewer_id"}
//	server -> desktop: {"type":"state","viewers","guest_control","guest_blocked_until","held"}
//
// Without a connected owner channel the owner counts as away, and guests of a writable link type freely.

// DeviceTerminalHolder holds a durable device terminal on this server (production.DeviceTerminalHolder).
type DeviceTerminalHolder interface {
	HoldDeviceTerminal(ctx context.Context, userID, deviceID, name, durableID string) (func(), error)
	// DeviceTerminalLive reports that the held terminal's session can still serve it.
	DeviceTerminalLive(tabID string) bool
}

// DevicePreviewState is the optional surface the owner channel needs from the session manager.
type DevicePreviewState interface {
	PreviewState(string) (session.MirroredPreview, error)
	NoteRemoteOwnerInput(string) error
	TakeBackGuest(string) error
	KickViewer(string, string) error
}

const (
	deviceHoldSweepInterval  = 30 * time.Second
	deviceOwnerStateInterval = 500 * time.Millisecond
	deviceHoldTimeout        = 30 * time.Second
)

type deviceHold struct {
	ownerID  string
	deviceID string
	release  func()
}

// deviceHolds tracks the durable terminals this server holds for device links, keyed by durable ID. acquiring
// serializes the attach, link insert and release of one terminal; an entry lives while someone uses it. closed is set
// on shutdown, after which no hold is stored.
type deviceHolds struct {
	mu        sync.Mutex
	holds     map[string]*deviceHold
	acquiring map[string]*tabLock
	closed    bool
}

type tabLock struct {
	sync.Mutex
	users int
}

// lock takes the per-terminal lock of tabID and returns its unlock.
func (h *deviceHolds) lock(tabID string) func() {
	h.mu.Lock()
	if h.acquiring == nil {
		h.acquiring = make(map[string]*tabLock)
	}
	entry := h.acquiring[tabID]
	if entry == nil {
		entry = &tabLock{}
		h.acquiring[tabID] = entry
	}
	entry.users++
	h.mu.Unlock()
	entry.Lock()
	return func() {
		entry.Unlock()
		h.mu.Lock()
		entry.users--
		if entry.users == 0 {
			delete(h.acquiring, tabID)
		}
		h.mu.Unlock()
	}
}

func (h *deviceHolds) get(tabID string) *deviceHold {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.holds[tabID]
}

// held reports a hold of tabID for ownerID's device.
func (h *deviceHolds) held(tabID, ownerID string) bool {
	hold := h.get(tabID)
	return hold != nil && hold.ownerID == ownerID
}

// ensureDeviceHold makes this server hold durable terminal tabID of ownerID's device deviceID.
func (s *Server) ensureDeviceHold(ctx context.Context, ownerID, deviceID, name, tabID string) error {
	if s.deviceTerminals == nil {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("The server does not support hosting device terminals"))
	}
	unlock := s.deviceHolds.lock(tabID)
	defer unlock()
	return s.ensureDeviceHoldLocked(ctx, ownerID, deviceID, name, tabID)
}

// ensureDeviceHoldLocked is ensureDeviceHold with the terminal's lock held.
func (s *Server) ensureDeviceHoldLocked(ctx context.Context, ownerID, deviceID, name, tabID string) error {
	stale := s.deviceHolds.get(tabID)
	if stale != nil {
		if stale.ownerID != ownerID || stale.deviceID != deviceID {
			return ipc.NewError(ipc.CodeForbidden, msg.T("The terminal does not belong to this user"))
		}
		if _, err := s.spectator.TabOwner(tabID); err == nil && s.deviceTerminals.DeviceTerminalLive(tabID) {
			return nil
		}
		// The held tab is gone, or its session stopped (disconnected by the account or failed for good): attach
		// again. The old hold stays until the new one is in place, so a failed attempt keeps the terminal pinned and
		// its session retrying.
	}
	ctx, cancel := context.WithTimeout(ctx, deviceHoldTimeout)
	defer cancel()
	release, err := s.deviceTerminals.HoldDeviceTerminal(ctx, ownerID, deviceID, name, tabID)
	if err != nil {
		return err
	}
	if owner, err := s.spectator.TabOwner(tabID); err != nil || owner != ownerID {
		release()
		return ipc.NewError(ipc.CodeForbidden, msg.T("The terminal does not belong to this user"))
	}
	s.deviceHolds.mu.Lock()
	if s.deviceHolds.closed {
		s.deviceHolds.mu.Unlock()
		release()
		return ipc.NewError(ipc.CodeDisconnected, msg.T("The server is shutting down"))
	}
	if s.deviceHolds.holds == nil {
		s.deviceHolds.holds = make(map[string]*deviceHold)
	}
	s.deviceHolds.holds[tabID] = &deviceHold{ownerID: ownerID, deviceID: deviceID, release: release}
	s.deviceHolds.mu.Unlock()
	if stale != nil {
		stale.release()
	}
	return nil
}

func (s *Server) dropDeviceHold(tabID string, hold *deviceHold) {
	s.deviceHolds.mu.Lock()
	current := s.deviceHolds.holds[tabID] == hold
	if current {
		delete(s.deviceHolds.holds, tabID)
	}
	s.deviceHolds.mu.Unlock()
	if current {
		hold.release()
	}
}

// ofOwner returns the terminals held for the account.
func (h *deviceHolds) ofOwner(ownerID string) map[string]*deviceHold {
	h.mu.Lock()
	defer h.mu.Unlock()
	owned := map[string]*deviceHold{}
	for tabID, hold := range h.holds {
		if hold.ownerID == ownerID {
			owned[tabID] = hold
		}
	}
	return owned
}

// releaseUnlinkedHold releases the hold of tabID when no live link of its owner names it any more.
func (s *Server) releaseUnlinkedHold(ctx context.Context, tabID string) {
	unlock := s.deviceHolds.lock(tabID)
	defer unlock()
	hold := s.deviceHolds.get(tabID)
	if hold == nil {
		return
	}
	links, err := s.previews.ListPreviewLinks(ctx, &account.Identity{UserID: hold.ownerID})
	if err != nil {
		s.logger.Warn("device preview: list links for hold", "error", err)
		return
	}
	now := time.Now().UnixMilli()
	for _, link := range links {
		if link.SessionID == tabID && link.DeviceID == hold.deviceID && link.RevokedAt == 0 && link.ExpiresAt > now {
			return
		}
	}
	s.dropDeviceHold(tabID, hold)
}

// sweepDeviceHolds releases holds whose links all ended, until ctx ends.
func (s *Server) sweepDeviceHolds(ctx context.Context) {
	ticker := time.NewTicker(deviceHoldSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.deviceHolds.mu.Lock()
		tabs := make([]string, 0, len(s.deviceHolds.holds))
		for tabID := range s.deviceHolds.holds {
			tabs = append(tabs, tabID)
		}
		s.deviceHolds.mu.Unlock()
		for _, tabID := range tabs {
			s.releaseUnlinkedHold(ctx, tabID)
		}
	}
}

// closeDeviceHolds stops storing holds and drops every hold on shutdown (the device processes keep running).
func (s *Server) closeDeviceHolds() {
	s.deviceHolds.mu.Lock()
	s.deviceHolds.closed = true
	s.deviceHolds.mu.Unlock()
	s.releaseAllDeviceHolds()
}

// releaseAllDeviceHolds drops every hold, as a server restart does.
func (s *Server) releaseAllDeviceHolds() {
	s.deviceHolds.mu.Lock()
	holds := s.deviceHolds.holds
	s.deviceHolds.holds = nil
	s.deviceHolds.mu.Unlock()
	for _, hold := range holds {
		hold.release()
	}
}

// createDevicePreviewLink serves POST /share/previews with device_id.
func (s *Server) createDevicePreviewLink(w http.ResponseWriter, r *http.Request, identity *account.Identity, request previewLinkCreateRequest) {
	if s.deviceTerminals == nil {
		writeAccountError(w, http.StatusBadRequest, ipc.NewError(ipc.CodeBadParam, msg.T("The server does not support hosting device terminals")))
		return
	}
	if request.SessionID == "" {
		writeAccountError(w, http.StatusBadRequest, ipc.NewError(ipc.CodeBadParam, msg.T("The session ID cannot be empty")))
		return
	}
	ttl := time.Duration(request.TTLMS) * time.Millisecond
	// A request the link insert would refuse must not dial the device first.
	if err := sharing.CheckLinkTTL(ttl); err != nil {
		writeAccountFailure(w, err)
		return
	}
	// The terminal's lock covers the attach and the link insert, so a sweep or a revoke in between cannot find the
	// terminal unlinked and drop the hold the new link needs.
	unlock := s.deviceHolds.lock(request.SessionID)
	if err := s.ensureDeviceHoldLocked(r.Context(), identity.UserID, request.DeviceID, request.DeviceName, request.SessionID); err != nil {
		unlock()
		writeDeviceHoldFailure(w, err)
		return
	}
	link, token, err := s.previews.CreateDevicePreviewLink(r.Context(), identity, request.DeviceID, request.SessionID, request.Write, ttl)
	unlock()
	if err != nil {
		s.releaseUnlinkedHold(context.WithoutCancel(r.Context()), request.SessionID)
		writeAccountFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, struct {
		previewLinkView
		Token string `json:"token"`
	}{previewLinkView: newPreviewLinkView(link), Token: token})
}

func writeDeviceHoldFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, session.ErrTabNotFound):
		writeAccountError(w, http.StatusNotFound, ipc.NewError(ipc.CodeNotFound, msg.T("The persistent terminal was not found on the device")))
	case errors.Is(err, session.ErrTabOpenElsewhere), errors.Is(err, session.ErrForbidden):
		writeAccountError(w, http.StatusForbidden, ipc.NewError(ipc.CodeForbidden, msg.T("Cannot host this device terminal")))
	case errors.Is(err, session.ErrDisconnected), errors.Is(err, context.DeadlineExceeded):
		writeAccountError(w, http.StatusServiceUnavailable, ipc.NewError(ipc.CodeDisconnected, msg.T("The device is unreachable right now")))
	default:
		writeAccountFailure(w, err)
	}
}

type deviceOwnerFrame struct {
	Type     string `json:"type"`
	ViewerID string `json:"viewer_id"`
}

type deviceOwnerState struct {
	Type              string                  `json:"type"`
	Viewers           []session.PreviewViewer `json:"viewers"`
	GuestControl      string                  `json:"guest_control"`
	GuestBlockedUntil int64                   `json:"guest_blocked_until"`
	Held              bool                    `json:"held"`
}

// serveDeviceOwner handles GET /share/previews/device-owner?session_id=<durable ID> (WS): the owner channel of a
// held device terminal. Only the account owning the held terminal may act on it; a terminal this server does not
// hold reports held false and ignores actions.
func (s *Server) serveDeviceOwner(w http.ResponseWriter, r *http.Request) {
	identity := accountIdentityFrom(r.Context())
	tabID := r.URL.Query().Get("session_id")
	state, ok := s.spectator.(DevicePreviewState)
	if tabID == "" || !ok || s.deviceTerminals == nil {
		writeAccountError(w, http.StatusBadRequest, ipc.NewError(ipc.CodeBadParam, msg.T("The server does not support hosting device terminals")))
		return
	}
	if !isPreviewWSUpgrade(r) {
		writeAccountError(w, http.StatusBadRequest, ipc.NewError(ipc.CodeBadParam, msg.T("This endpoint requires a WebSocket upgrade")))
		return
	}
	conn, err := wscompress.Upgrade(w, r, wscompress.Opaque, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(4 << 10)
	ctx, revoked, release, err := s.sockets.trackAccount(r.Context(), socketKindRemoteSession, conn, identity)
	if err != nil {
		_ = conn.CloseNow()
		return
	}
	defer release()
	defer s.superviseAccountSocket(ctx, conn, r, identity, revoked)()
	owned := func() bool {
		if !s.deviceHolds.held(tabID, identity.UserID) {
			return false
		}
		owner, err := s.spectator.TabOwner(tabID)
		return err == nil && owner == identity.UserID
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer cancel()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var frame deviceOwnerFrame
			if json.Unmarshal(data, &frame) != nil || !owned() {
				continue
			}
			switch frame.Type {
			case "owner_input":
				_ = state.NoteRemoteOwnerInput(tabID)
			case "take_back":
				_ = state.TakeBackGuest(tabID)
			case "kick":
				if frame.ViewerID != "" {
					_ = state.KickViewer(tabID, frame.ViewerID)
				}
			}
		}
	}()
	var last *deviceOwnerState
	ticker := time.NewTicker(deviceOwnerStateInterval)
	defer ticker.Stop()
	for {
		next := deviceOwnerState{Type: "state", Viewers: []session.PreviewViewer{}}
		if owned() {
			if preview, err := state.PreviewState(tabID); err == nil {
				next.Held = true
				if preview.Viewers != nil {
					next.Viewers = preview.Viewers
				}
				next.GuestControl, next.GuestBlockedUntil = preview.GuestControl, preview.GuestBlockedUntil
			}
		}
		if last == nil || !reflect.DeepEqual(*last, next) {
			if err := writePreviewJSON(ctx, conn, next); err != nil {
				return
			}
			last = &next
		}
		select {
		case <-ctx.Done():
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return
		case <-ticker.C:
		}
	}
}

// ensureDeviceLinkTab re-attaches the held terminal of a device link before a viewer subscribes.
func (s *Server) ensureDeviceLinkTab(ctx context.Context, grant *sharing.PreviewGrant) error {
	if grant.DeviceID == "" {
		return nil
	}
	return s.ensureDeviceHold(ctx, grant.OwnerID, grant.DeviceID, "", grant.SessionID)
}

// revokedDeviceLinks returns the durable terminal of the device link the revoke request named, if it is one.
func (s *Server) revokedDeviceLinks(r *http.Request) []string {
	links, err := s.previews.ListPreviewLinks(r.Context(), accountIdentityFrom(r.Context()))
	if err != nil {
		return nil
	}
	for _, link := range links {
		if link.ID == r.PathValue("id") && link.DeviceID != "" {
			return []string{link.SessionID}
		}
	}
	return nil
}
