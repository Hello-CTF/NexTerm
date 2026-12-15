package production

import (
	"context"
	"errors"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

// DeviceTerminalHolder lets the server hold a durable device terminal for a preview link, with no browser attached:
// it connects the account's device session (the same pseudo asset a browser opens, so connect authorizes the device
// owner and audits terminal_open) and pins the durable tab, recovering it detached when this server has no record yet.
// The link then serves viewers from the server's own attachment, independent of the sharer's desktop.
type DeviceTerminalHolder struct {
	sessions *session.Manager
}

func NewDeviceTerminalHolder(sessions *session.Manager) *DeviceTerminalHolder {
	return &DeviceTerminalHolder{sessions: sessions}
}

// HoldDeviceTerminal pins durable terminal durableID of userID's device deviceID and returns its release. A tab this
// call recovered is dropped from the server (its process keeps running on the device) when the last holder and
// watcher are gone; a tab a browser already had open is only unpinned.
func (h *DeviceTerminalHolder) HoldDeviceTerminal(ctx context.Context, userID, deviceID, name, durableID string) (func(), error) {
	if userID == "" || deviceID == "" || durableID == "" {
		return nil, ipc.BadParam(msg.New("Device terminal parameters are incomplete"))
	}
	// A viewer leaving does not abort an attach other viewers wait for, but the attach still ends by the caller's
	// deadline: a device that stops answering must not stall every later attach of the terminal, which the server
	// serializes. Neither the session nor the recovered tab keeps this context.
	work := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		work, cancel = context.WithDeadline(work, deadline)
		defer cancel()
	}
	ctx = ipc.WithUserID(work, userID)
	name = strings.TrimSpace(name)
	if name == "" {
		name = deviceID
	}
	asset := session.Asset{
		ID: "device/" + deviceID, Name: name, Kind: session.KindDevice,
		Options: map[string]any{"deviceId": deviceID, "userId": userID},
	}
	// A record whose session failed is revived in place, so viewers already watching it keep their subscription.
	if tab, err := h.sessions.TabFor(ctx, durableID); err == nil && !h.sessionLive(tab.SessionID) {
		if owner, err := h.sessions.Session(tab.SessionID); err == nil && owner.Info().Status == session.StatusFailed {
			_ = h.sessions.ReconnectFor(ctx, tab.SessionID)
		}
	}
	connected, err := h.sessions.ConnectFor(ctx, asset)
	if err != nil {
		return nil, err
	}
	// Recovery and the hold are two steps: a tab released in between (its last browser client left) is recovered again.
	for attempt := 0; attempt < 2; attempt++ {
		created := false
		tab, err := h.sessions.TabFor(ctx, durableID)
		switch {
		case err == nil:
			if tab.SessionID != connected.ID {
				// A record left on a session that stopped (the account disconnected it, or it failed for good) can no
				// longer serve the terminal; once nobody watches it, it gives way to the live session.
				if attempt > 0 || h.sessionLive(tab.SessionID) || tab.Info().Subscribers > 0 {
					return nil, session.ErrTabOpenElsewhere
				}
				if err := h.sessions.ReleaseDurableTabFor(ctx, durableID); err != nil && !errors.Is(err, session.ErrTabNotFound) {
					return nil, err
				}
				continue
			}
		case errors.Is(err, session.ErrTabNotFound):
			if _, err := h.sessions.RecoverRemoteDurableInSessions(ctx, durableID, session.OpenTabOptions{
				SessionID: connected.ID, Detached: true, Cols: 80, Rows: 24,
			}, []string{connected.ID}); err == nil {
				created = true
			} else if !errors.Is(err, session.ErrTabExists) {
				return nil, err
			}
		default:
			return nil, err
		}
		release, err := h.sessions.HoldDurableTab(durableID)
		if errors.Is(err, session.ErrTabNotFound) || errors.Is(err, session.ErrTabClosed) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return func() { release(created) }, nil
	}
	return nil, session.ErrTabNotFound
}

// DeviceTerminalLive reports that this server's record of durable terminal tabID still sits on a session that is
// connected or reconnecting, so a hold on it can serve viewers.
func (h *DeviceTerminalHolder) DeviceTerminalLive(tabID string) bool {
	tab, err := h.sessions.Tab(tabID)
	if err != nil {
		return false
	}
	return h.sessionLive(tab.SessionID)
}

func (h *DeviceTerminalHolder) sessionLive(sessionID string) bool {
	owner, err := h.sessions.Session(sessionID)
	if err != nil {
		return false
	}
	status := owner.Info().Status
	return status == session.StatusConnected || status == session.StatusReconnecting || status == session.StatusConnecting
}
