package production

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/coder/websocket"
)

// Device preview links. A durable device terminal (a tab of a device session whose ID is the durable session ID on
// the device) is not relayed: the account's server attaches to the same durable session itself and the link points
// at the tab it holds, so the link keeps working after this desktop closes. preview_share_create tries that first
// and falls back to the relay whenever the server cannot. An older server rejects the unknown device fields (bad_param
// naming an unknown field) or ignores them; that is remembered per server address for previewDeviceUnsupportedTTL, so a
// server upgraded meanwhile is asked again. Any other failure falls back for this create only.
//
// The token is only in the create response, so the desktop keeps the links it created in memory for reuse. Links
// outlive the desktop: the account's link list is polled while a local durable device tab exists, and every local
// tab with a live device link gets an owner channel to the server. Over it the desktop reports the owner's typing
// (the server never sees it) and forwards take-back and kicks, and the server reports its viewers, which are mirrored
// onto the local tab so the pane's viewer badge shows them. The channels belong to the account signed in when they
// started: signing out or switching accounts stops them and clears their mirrors.

const (
	previewDeviceModeRelay  = "relay"
	previewDeviceModeDevice = "device"

	// previewDeviceSyncInterval is how often the link list is polled while a local durable device tab exists.
	previewDeviceSyncInterval = 15 * time.Second
	previewDeviceSyncTimeout  = 10 * time.Second
	// previewOwnerInputInterval throttles the owner input notices of one tab.
	previewOwnerInputInterval = 300 * time.Millisecond
	previewOwnerRedialMin     = time.Second
	previewOwnerRedialMax     = 30 * time.Second
	previewOwnerWriteTimeout  = 5 * time.Second
	// previewOwnerQueue bounds the take-back and kick frames waiting for the owner channel.
	previewOwnerQueue = 32
	// A queued take-back or kick is sent only while it is this fresh: one that waited out a redial would otherwise
	// revoke a grant (or kick) the owner never saw. Viewer IDs are never reused, so a late kick may wait longer.
	previewOwnerTakeBackMaxAge = 5 * time.Second
	previewOwnerKickMaxAge     = 30 * time.Second
	// previewDeviceUnsupportedTTL is how long a server address is remembered as lacking device links.
	previewDeviceUnsupportedTTL = 10 * time.Minute
)

// previewDeviceRemote is the server surface of device links; *syncservice.RemoteProxy implements it.
type previewDeviceRemote interface {
	CreateDevicePreviewLink(ctx context.Context, sessionID string, ttlMS int64, write bool, deviceID, deviceName string) (*syncservice.RemotePreviewLinkCreate, error)
	RevokePreviewLink(ctx context.Context, id string) (syncservice.RemoteOK, error)
	PreviewDeviceOwnerDial(ctx context.Context, sessionID string) (*websocket.Conn, error)
}

// previewOwnerDial dials the owner channel of a server-held durable tab.
type previewOwnerDial func(ctx context.Context, tabID string) (previewRelayFeed, error)

// previewDeviceTarget identifies the device of a durable device tab.
type previewDeviceTarget struct {
	deviceID string
	name     string
}

// previewDeviceLink is a device link this desktop created; base is the server it lives on.
type previewDeviceLink struct {
	tabID     string
	linkID    string
	token     string
	url       string
	base      string
	ttlMS     int64
	write     bool
	expiresAt int64
}

func (l *previewDeviceLink) result() *previewShareCreateResult {
	return &previewShareCreateResult{
		Token: l.token, URL: l.url, SessionID: l.tabID, Write: l.write, CanWrite: true, Mode: previewDeviceModeDevice,
	}
}

// localDeviceTarget reports whether a local tab is a durable device terminal and which device it runs on.
func (m *previewRelayManager) localDeviceTarget(tabID string) (previewDeviceTarget, bool) {
	if m.sessions == nil {
		return previewDeviceTarget{}, false
	}
	tab, err := m.sessions.Tab(tabID)
	if err != nil || !tab.Info().Durable {
		return previewDeviceTarget{}, false
	}
	owner, err := m.sessions.Session(tab.SessionID)
	if err != nil {
		return previewDeviceTarget{}, false
	}
	return deviceTargetOfAsset(owner.Asset())
}

// deviceTargetOfAsset derives the device of a device session's asset: the pseudo asset "device/<id>" a device connect
// uses, or the deviceId option of a stored device asset (a map, a struct or raw JSON).
func deviceTargetOfAsset(asset session.Asset) (previewDeviceTarget, bool) {
	if asset.Kind != session.KindDevice {
		return previewDeviceTarget{}, false
	}
	deviceID := ""
	if rest, ok := strings.CutPrefix(asset.ID, "device/"); ok {
		deviceID = rest
	} else if asset.Options != nil {
		encoded, err := json.Marshal(asset.Options)
		var options struct {
			DeviceID string `json:"deviceId"`
		}
		if err == nil && json.Unmarshal(encoded, &options) == nil {
			deviceID = options.DeviceID
		}
	}
	if deviceID == "" {
		return previewDeviceTarget{}, false
	}
	return previewDeviceTarget{deviceID: deviceID, name: asset.Name}, true
}

// createDevice tries a device link for a durable device tab. handled is false when the caller should relay instead;
// a failed attempt never fails the create.
func (m *previewRelayManager) createDevice(ctx context.Context, tabID string, target previewDeviceTarget, ttlMS int64, write bool) (*previewShareCreateResult, bool) {
	if m.device == nil {
		return nil, false
	}
	m.deviceCreateMu.Lock()
	defer m.deviceCreateMu.Unlock()
	base, err := m.remote.ServerBaseURL(ctx)
	if err != nil {
		return nil, false
	}
	unsupported := m.deviceUnsupportedAt(base)
	m.mu.Lock()
	existing := m.devices[tabID]
	m.mu.Unlock()
	if unsupported {
		return nil, false
	}
	if existing != nil {
		ended := existing.base != base || m.deviceLinkEnded(ctx, existing)
		if !ended && existing.ttlMS == ttlMS && existing.write == write {
			return existing.result(), true
		}
		m.forgetDeviceLink(existing)
		if !ended {
			m.revokeDeviceLink(ctx, existing.linkID)
		}
	}

	link, err := m.device.CreateDevicePreviewLink(ctx, tabID, ttlMS, write, target.deviceID, target.name)
	if err != nil {
		var appErr *ipc.Error
		code := ipc.Code("")
		if errors.As(err, &appErr) {
			code = appErr.Code
		}
		switch {
		case code == ipc.CodeBadParam && rejectsDeviceFields(appErr):
			m.markDeviceUnsupported(base)
			m.logger.Info("preview device link: server rejected device fields, relaying", "tab", tabID, "error", err)
		case code == ipc.CodeBadParam:
			m.logger.Info("preview device link: server rejected the request, relaying", "tab", tabID, "error", err)
		case code == ipc.CodeNotFound:
			m.logger.Info("preview device link: server could not hold the terminal, relaying", "tab", tabID, "error", err)
		default:
			m.logger.Warn("preview device link: create failed, relaying", "tab", tabID, "error", err)
		}
		return nil, false
	}
	if link == nil || link.DeviceID != target.deviceID || link.Token == "" {
		// The server ignored the device fields: whatever it created is not a device link.
		m.markDeviceUnsupported(base)
		if link != nil && link.ID != "" {
			m.revokeDeviceLink(ctx, link.ID)
		}
		m.logger.Info("preview device link: server did not hold the device terminal, relaying", "tab", tabID)
		return nil, false
	}
	record := &previewDeviceLink{
		tabID: tabID, linkID: link.ID, token: link.Token, url: base + "/share/preview/" + link.Token, base: base,
		ttlMS: ttlMS, write: write, expiresAt: link.ExpiresAt,
	}
	m.mu.Lock()
	m.devices[tabID] = record
	relay := m.relays[tabID]
	m.mu.Unlock()
	if relay != nil {
		if err := m.retire(ctx, relay); err != nil {
			m.logger.Debug("preview device link: retire relay failed", "tab", tabID, "error", err)
		}
	}
	m.pokeDeviceSync()
	return record.result(), true
}

// rejectsDeviceFields reports whether a bad_param answer is an older server's strict JSON decoder refusing the device
// fields ("unknown field \"device_id\""), as opposed to a rejected value such as an out-of-range TTL.
func rejectsDeviceFields(err *ipc.Error) bool {
	return err != nil && strings.Contains(err.Message, "unknown field")
}

func (m *previewRelayManager) markDeviceUnsupported(base string) {
	until := m.now().Add(previewDeviceUnsupportedTTL)
	m.mu.Lock()
	m.deviceUnsupported[base] = until
	m.mu.Unlock()
}

// deviceUnsupportedAt reports whether server base is currently remembered as lacking device links.
func (m *previewRelayManager) deviceUnsupportedAt(base string) bool {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	until, ok := m.deviceUnsupported[base]
	if ok && !now.Before(until) {
		delete(m.deviceUnsupported, base)
		return false
	}
	return ok
}

// deviceUnsupportedFor reports whether the account's current server is known to lack device links.
func (m *previewRelayManager) deviceUnsupportedFor(ctx context.Context) bool {
	if m.device == nil || m.remote == nil {
		return true
	}
	base, err := m.remote.ServerBaseURL(ctx)
	if err != nil {
		return true
	}
	return m.deviceUnsupportedAt(base)
}

// hasDeviceLink reports whether a tab currently has a device link: one created here, or one the link list showed,
// which has an owner channel.
func (m *previewRelayManager) hasDeviceLink(tabID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.devices[tabID] != nil || m.owners[tabID] != nil
}

func (m *previewRelayManager) forgetDeviceLink(link *previewDeviceLink) {
	m.mu.Lock()
	if m.devices[link.tabID] == link {
		delete(m.devices, link.tabID)
	}
	m.mu.Unlock()
}

func (m *previewRelayManager) revokeDeviceLink(ctx context.Context, linkID string) {
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), previewRelayStopTimeout)
	defer cancel()
	if _, err := m.device.RevokePreviewLink(revokeCtx, linkID); err != nil {
		m.logger.Debug("preview device link: revoke failed", "link", linkID, "error", err)
	}
}

// deviceLinkEnded reports whether a device link is expired, revoked or gone from the list; a failed list keeps it.
func (m *previewRelayManager) deviceLinkEnded(ctx context.Context, link *previewDeviceLink) bool {
	if m.linkExpired(link.expiresAt) {
		return true
	}
	checkCtx, cancel := context.WithTimeout(ctx, previewRelayLinkCheckTimeout)
	defer cancel()
	links, err := m.remote.ListPreviewLinks(checkCtx)
	if err != nil || links == nil {
		return false
	}
	for _, listed := range links.Links {
		if listed.ID == link.linkID {
			return listed.RevokedAt != 0 || m.linkExpired(listed.ExpiresAt)
		}
	}
	return true
}

// pokeDeviceSync asks the device loop to reconcile now.
func (m *previewRelayManager) pokeDeviceSync() {
	select {
	case m.deviceKick <- struct{}{}:
	default:
	}
}

// deviceLoop reconciles device links and owner channels on start, every deviceSyncInterval and when poked.
func (m *previewRelayManager) deviceLoop(ctx context.Context) {
	defer m.wg.Done()
	ticker := time.NewTicker(m.deviceSyncInterval)
	defer ticker.Stop()
	for {
		m.reconcileDevices(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.deviceKick:
		}
	}
}

// reconcileDevices keeps one owner channel per local durable device tab with a live device link on the account's
// server, and forgets created links that are no longer live. A failed list call keeps the current state.
func (m *previewRelayManager) reconcileDevices(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	local := make(map[string]bool)
	for _, info := range m.sessions.ListTabs() {
		if _, ok := m.deviceTabTarget(info.ID); ok {
			local[info.ID] = true
		}
	}
	if len(local) == 0 {
		m.syncOwners(nil, "", "")
		return
	}
	base, err := m.remote.ServerBaseURL(ctx)
	if err != nil {
		m.syncOwners(nil, "", "")
		return
	}
	account := ""
	if m.syncStatus != nil {
		status, err := m.syncStatus.Status(ctx)
		if err != nil {
			// Account state unknown for now: keep the current state.
			return
		}
		if !status.Configured || !status.LoggedIn {
			// Signed out (or no account session right now): stop the channels, which clears their mirrors, instead
			// of letting them redial into a background login. They come back with the next poll after sign-in.
			m.syncOwners(nil, "", "")
			if !status.Configured {
				m.forgetDeviceLinks()
			}
			return
		}
		account = status.Username
	}

	// Only records that existed before the list call are judged by it: a link created meanwhile may be missing from
	// a list read just before it, and the create pokes another reconcile anyway.
	m.mu.Lock()
	known := make(map[*previewDeviceLink]bool, len(m.devices))
	for _, link := range m.devices {
		known[link] = true
	}
	m.mu.Unlock()
	listCtx, cancel := context.WithTimeout(ctx, previewDeviceSyncTimeout)
	links, err := m.remote.ListPreviewLinks(listCtx)
	cancel()
	if err != nil || links == nil {
		return
	}
	live := make(map[string]bool)
	liveLinks := make(map[string]bool)
	for _, link := range links.Links {
		if link.DeviceID == "" || link.RevokedAt != 0 || m.linkExpired(link.ExpiresAt) {
			continue
		}
		liveLinks[link.ID] = true
		if local[link.SessionID] {
			live[link.SessionID] = true
		}
	}
	m.mu.Lock()
	for tabID, link := range m.devices {
		if known[link] && (link.base != base || !liveLinks[link.linkID]) {
			delete(m.devices, tabID)
		}
	}
	m.mu.Unlock()
	m.syncOwners(live, base, account)
}

func (m *previewRelayManager) forgetDeviceLinks() {
	m.mu.Lock()
	clear(m.devices)
	m.mu.Unlock()
}

// syncOwners starts and stops owner channels to match live (tab IDs) on server base for account.
func (m *previewRelayManager) syncOwners(live map[string]bool, base, account string) {
	m.mu.Lock()
	if m.closed || m.ctx == nil {
		m.mu.Unlock()
		return
	}
	var stopped []*previewOwnerChannel
	for tabID, channel := range m.owners {
		if !live[tabID] || channel.base != base || channel.account != account {
			delete(m.owners, tabID)
			channel.cancel()
			stopped = append(stopped, channel)
		}
	}
	var starting []string
	for tabID := range live {
		if m.owners[tabID] == nil {
			starting = append(starting, tabID)
		}
	}
	m.mu.Unlock()
	// A replaced channel finishes (and clears its mirror) before its successor may set one.
	for _, channel := range stopped {
		if live[channel.tabID] {
			<-channel.done
		}
	}
	if len(starting) == 0 {
		return
	}
	m.ensureOwnerHook()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	for _, tabID := range starting {
		if m.owners[tabID] != nil {
			continue
		}
		ctx, cancel := context.WithCancel(m.ctx)
		channel := &previewOwnerChannel{
			tabID: tabID, base: base, account: account, ctx: ctx, cancel: cancel, done: make(chan struct{}),
			wake: make(chan struct{}, 1), out: make(chan previewOwnerQueued, previewOwnerQueue),
		}
		m.owners[tabID] = channel
		m.wg.Add(1)
		go channel.run(m)
	}
}

// ensureOwnerHook registers the owner input hook once, when the first owner channel starts, so a backend that never
// mirrors a server-held tab leaves the manager's single hook alone.
func (m *previewRelayManager) ensureOwnerHook() {
	m.mu.Lock()
	if m.hookSet || m.closed {
		m.mu.Unlock()
		return
	}
	m.hookSet = true
	m.mu.Unlock()
	m.sessions.SetOwnerInputHook(m.noteOwnerInput)
}

// noteOwnerInput runs on the owner's typing path: it only marks the tab's channel and wakes its writer.
func (m *previewRelayManager) noteOwnerInput(tabID string) {
	m.mu.Lock()
	channel := m.owners[tabID]
	m.mu.Unlock()
	if channel != nil {
		channel.inputPending.Store(true)
		channel.signal()
	}
}

func (m *previewRelayManager) ownerChannel(tabID string) *previewOwnerChannel {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.owners[tabID]
}

// OwnerTakeBack forwards the owner's take-back to the server-held tab; false when the tab has no owner channel.
func (m *previewRelayManager) OwnerTakeBack(tabID string) bool {
	channel := m.ownerChannel(tabID)
	return channel != nil && channel.queueJSON(previewOwnerFrame{Type: "take_back"}, m.now())
}

// OwnerKick forwards a kick of a server viewer; false when the tab has no owner channel.
func (m *previewRelayManager) OwnerKick(tabID, viewerID string) bool {
	if viewerID == "" {
		return false
	}
	channel := m.ownerChannel(tabID)
	return channel != nil && channel.queueJSON(previewOwnerFrame{Type: "kick", ViewerID: viewerID}, m.now())
}

func (m *previewRelayManager) clearMirror(tabID string) {
	if err := m.sessions.SetMirroredPreview(tabID, nil); err != nil && !errors.Is(err, session.ErrTabNotFound) {
		m.logger.Debug("preview device link: clear mirror failed", "tab", tabID, "error", err)
	}
}

// previewOwnerFrame is a desktop -> server owner channel frame.
type previewOwnerFrame struct {
	Type     string `json:"type"`
	ViewerID string `json:"viewer_id,omitempty"`
}

// previewOwnerQueued is a take-back or kick frame waiting for the owner channel, with when it was queued.
type previewOwnerQueued struct {
	payload  []byte
	queuedAt time.Time
	maxAge   time.Duration
}

// stale reports whether the frame waited too long to still mean what the owner did.
func (q previewOwnerQueued) stale(now time.Time) bool {
	return now.Sub(q.queuedAt) > q.maxAge
}

// previewOwnerState is the server -> desktop state frame.
type previewOwnerState struct {
	Type              string                  `json:"type"`
	Viewers           []session.PreviewViewer `json:"viewers"`
	GuestControl      string                  `json:"guest_control"`
	GuestBlockedUntil int64                   `json:"guest_blocked_until"`
	Held              bool                    `json:"held"`
}

// previewOwnerChannel is the owner channel client of one local tab. Its run goroutine is the connection's only
// writer; a separate read loop applies the state frames.
type previewOwnerChannel struct {
	tabID   string
	base    string
	account string
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	// wake signals owner input; out queues take-back and kick frames across redials, each dropped once stale. unsent is
	// a frame whose write failed, sent first on the next connection unless stale by then.
	wake         chan struct{}
	out          chan previewOwnerQueued
	unsent       *previewOwnerQueued
	inputPending atomic.Bool
	lastInput    time.Time
	sentInput    bool
	// stateSeen reports that the current connection delivered a state frame; only then is the redial backoff reset,
	// so a server that accepts and at once closes the channel (not the owner) is not redialed every second.
	stateSeen atomic.Bool
}

func (c *previewOwnerChannel) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *previewOwnerChannel) queueJSON(frame previewOwnerFrame, now time.Time) bool {
	payload, err := json.Marshal(frame)
	if err != nil {
		return false
	}
	maxAge := previewOwnerKickMaxAge
	if frame.Type == "take_back" {
		maxAge = previewOwnerTakeBackMaxAge
	}
	select {
	case c.out <- previewOwnerQueued{payload: payload, queuedAt: now, maxAge: maxAge}:
		return true
	default:
		return false
	}
}

func (c *previewOwnerChannel) run(m *previewRelayManager) {
	defer m.wg.Done()
	defer close(c.done)
	defer m.clearMirror(c.tabID)
	defer c.cancel()
	backoff := previewOwnerRedialMin
	for c.ctx.Err() == nil {
		if _, err := m.sessions.Tab(c.tabID); err != nil {
			m.mu.Lock()
			if m.owners[c.tabID] == c {
				delete(m.owners, c.tabID)
			}
			m.mu.Unlock()
			return
		}
		if !m.ownerAccountReady(c) {
			// Signed out or switched accounts: do not dial (that would try a background login); the reconcile this
			// asks for stops the channel.
			m.pokeDeviceSync()
			select {
			case <-c.ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, previewOwnerRedialMax)
			continue
		}
		conn, err := m.dialOwner(c.ctx, c.tabID)
		if err == nil {
			c.stateSeen.Store(false)
			c.serve(m, conn)
			m.clearMirror(c.tabID)
			if c.stateSeen.Load() {
				backoff = previewOwnerRedialMin
			}
			if c.ctx.Err() != nil {
				return
			}
		} else {
			m.logger.Debug("preview device link: owner channel dial failed", "tab", c.tabID, "error", err)
		}
		select {
		case <-c.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, previewOwnerRedialMax)
	}
}

// ownerAccountReady reports whether the account the channel belongs to is still signed in; an unreadable state counts
// as ready.
func (m *previewRelayManager) ownerAccountReady(c *previewOwnerChannel) bool {
	if m.syncStatus == nil {
		return true
	}
	status, err := m.syncStatus.Status(c.ctx)
	if err != nil {
		return true
	}
	return status.Configured && status.LoggedIn && status.Username == c.account
}

// serve runs one connection until it fails or the channel stops; a stopping channel closes it normally.
func (c *previewOwnerChannel) serve(m *previewRelayManager, conn previewRelayFeed) {
	readCtx, cancelRead := context.WithCancel(context.Background())
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			kind, data, err := conn.Read(readCtx)
			if err != nil {
				return
			}
			if kind == websocket.MessageText {
				m.applyOwnerState(c, data)
			}
		}
	}()
	defer func() {
		cancelRead()
		<-readerDone
	}()
	write := func(payload []byte) bool {
		writeCtx, cancel := context.WithTimeout(c.ctx, previewOwnerWriteTimeout)
		defer cancel()
		return conn.Write(writeCtx, websocket.MessageText, payload) == nil
	}
	if c.unsent != nil {
		queued := *c.unsent
		c.unsent = nil
		if !queued.stale(m.now()) && !write(queued.payload) {
			c.unsent = &queued
			_ = conn.CloseNow()
			return
		}
	}
	var throttle *time.Timer
	var throttleC <-chan time.Time
	defer func() {
		if throttle != nil {
			throttle.Stop()
		}
	}()
	flushInput := func() bool {
		throttleC = nil
		if !c.inputPending.Load() {
			return true
		}
		now := m.now()
		if wait := m.ownerInputInterval - now.Sub(c.lastInput); c.sentInput && wait > 0 {
			if throttle == nil {
				throttle = time.NewTimer(wait)
			} else {
				throttle.Reset(wait)
			}
			throttleC = throttle.C
			return true
		}
		c.inputPending.Store(false)
		if !write([]byte(`{"type":"owner_input"}`)) {
			c.inputPending.Store(true)
			return false
		}
		c.lastInput, c.sentInput = now, true
		return true
	}
	for {
		select {
		case <-c.ctx.Done():
			_ = conn.Close(websocket.StatusNormalClosure, "desktop closed")
			return
		case <-readerDone:
			_ = conn.CloseNow()
			return
		case queued := <-c.out:
			if queued.stale(m.now()) {
				continue
			}
			if !write(queued.payload) {
				c.unsent = &queued
				_ = conn.CloseNow()
				return
			}
		case <-c.wake:
			if throttleC == nil && !flushInput() {
				_ = conn.CloseNow()
				return
			}
		case <-throttleC:
			if !flushInput() {
				_ = conn.CloseNow()
				return
			}
		}
	}
}

// applyOwnerState mirrors a state frame onto the local tab; held false clears it and asks for a reconcile, since the
// server holds no tab for it (the link was revoked, or the server restarted and no viewer came back yet).
func (m *previewRelayManager) applyOwnerState(c *previewOwnerChannel, data []byte) {
	var state previewOwnerState
	if len(data) > previewRelayFrameMax || json.Unmarshal(data, &state) != nil || state.Type != "state" || c.ctx.Err() != nil {
		return
	}
	c.stateSeen.Store(true)
	if !state.Held {
		m.clearMirror(c.tabID)
		m.pokeDeviceSync()
		return
	}
	err := m.sessions.SetMirroredPreview(c.tabID, &session.MirroredPreview{
		Viewers: state.Viewers, GuestControl: state.GuestControl, GuestBlockedUntil: state.GuestBlockedUntil,
	})
	if err != nil && !errors.Is(err, session.ErrTabNotFound) {
		m.logger.Debug("preview device link: mirror failed", "tab", c.tabID, "error", err)
	}
}
