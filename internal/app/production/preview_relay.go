package production

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/coder/websocket"
)

// Desktop preview relay (phase 3 b): relay a local terminal tab's output through a server-side remote session shell into
// an anonymously openable preview link, read-only unless control was requested and the server relays it back
// (preview_relay_control.go). preview_share_create creates the shell + feed + link + relay goroutine: AttachSpectator
// subscribes to the local tab (the subscription's first frame is the local screen snapshot, skipped - the shell
// produces its own snapshot for its viewers, and the relay only pushes incremental binary output frames), and output is
// written to the feed WS verbatim; on tab exit/close/account switch it sends the end control frame and DELETEs the
// shell. A disconnected feed redials with backoff to resume feeding (the shell is kept server-side), and exhausting the
// redial budget finishes the relay. Only one active relay is allowed per tab at a time; repeated creates return the
// existing link held in memory (the token is not persisted and is only available while the relay lives) while that
// link is still live and was issued with the same TTL and write permission. A revoked, expired or vanished link retires
// its relay, both when a create finds it and from the relay's own checks, because the feed WS knows nothing about link
// state: expiry is judged on the manager clock and revocation through the preview link list.

const (
	// previewRelayPollInterval is the idle heartbeat: the spectator channel carries no control events,
	// so tab exit/resize/account switch are all detected in the heartbeat (same pattern as pumpSharePreview). While
	// relayed viewers watch, a local resize also wakes the pump at once (relayOutbox.poke).
	previewRelayPollInterval = time.Second
	// previewRelayRedialBudget is the total redial budget after a feed disconnect: within budget the hub subscription
	// queue (512 frames/16MiB) absorbs output without losing frames; on exhaustion the relay finishes, avoiding long-term backpressure on the local terminal.
	previewRelayRedialBudget = 45 * time.Second
	previewRelayRedialMin    = time.Second
	previewRelayRedialMax    = 15 * time.Second
	previewRelayWriteTimeout = 10 * time.Second
	previewRelayEndTimeout   = 3 * time.Second
	previewRelayStopTimeout  = 10 * time.Second
	// previewRelayLinkCheckInterval throttles the running relay's link list probe; it matches the server's preview
	// revalidate interval, the delay with which revocation reaches viewers anyway.
	previewRelayLinkCheckInterval = 10 * time.Second
	previewRelayLinkCheckTimeout  = 5 * time.Second
)

// previewRelayEndFrame is the control frame for the feeder actively finishing: the server closes the shell's write
// direction per process-exit semantics (snapshot preserved); the following DELETE is what terminates the shell with its preview streams.
var previewRelayEndFrame = []byte(`{"type":"end"}`)

// previewRelayRemote is the relay's minimal dependency on the remote proxy surface; *syncservice.RemoteProxy implements it.
type previewRelayRemote interface {
	RemoteSessionCreate(ctx context.Context, title, assetID string, cols, rows uint32) (*syncservice.RemoteSession, error)
	CreatePreviewLink(ctx context.Context, sessionID string, ttlMS int64, write bool) (*syncservice.RemotePreviewLinkCreate, error)
	ListPreviewLinks(ctx context.Context) (*syncservice.RemotePreviewLinks, error)
	RemoteSessionDelete(ctx context.Context, id string) (syncservice.RemoteOK, error)
	RemoteSessionFeedDial(ctx context.Context, sessionID string, input bool) (*websocket.Conn, error)
	ServerBaseURL(ctx context.Context) (string, error)
}

// previewRelaySyncStatus is the relay's probe surface for account state; *syncservice.Service implements it.
type previewRelaySyncStatus interface {
	Status(ctx context.Context) (syncservice.Status, error)
}

// previewRelayFeed is the minimal surface of a remote feed connection; *websocket.Conn implements it directly, and tests
// inject scripted fake connections with write failures to drive the redial path.
type previewRelayFeed interface {
	Read(ctx context.Context) (websocket.MessageType, []byte, error)
	Write(ctx context.Context, messageType websocket.MessageType, data []byte) error
	Close(code websocket.StatusCode, reason string) error
	CloseNow() error
}

// previewRelayFeedDial dials a shell's feed; input declares relayed control (only when the server advertised it).
type previewRelayFeedDial func(ctx context.Context, shellID string, input bool) (previewRelayFeed, error)

type previewRelay struct {
	tabID     string
	channelID string
	shellID   string
	linkID    string
	token     string
	url       string
	// expiresAt is the link's expiry in epoch ms as the server reported it (0 = unknown); ttlMS is the requested TTL.
	expiresAt int64
	ttlMS     int64
	// input reports that the server relays viewer control and the feed declared it; allowWrite that the link was
	// created writable (control requested and input). deadline is when the relay stops admitting input on its own:
	// the earlier of the server's expiry and the local create time plus the TTL, on the manager clock.
	input      bool
	allowWrite bool
	deadline   time.Time
	username   string
	base       string
	cols       uint32
	rows       uint32
	ctx        context.Context
	cancel     context.CancelFunc
	receiver   *hub.Receiver
	// feed is the currently active feed connection held by the run goroutine (updated after redials); only run reads and
	// writes it, and finish is called by run's defer in the same goroutine, so no locking is needed. The pump is the
	// feed's only writer: other goroutines queue text frames in outbox. feedSince is when the feed was dialed, reader
	// its read loop.
	feed      previewRelayFeed
	feedSince time.Time
	reader    *relayReader
	outbox    relayOutbox
	// gen numbers feed connections; lostGen is the last one whose read loop failed. linkGone records a server
	// revoked/expired frame for this relay's link.
	gen      atomic.Uint64
	lostGen  atomic.Uint64
	linkGone atomic.Bool
	// viewers maps the relayed viewers registered on the local tab: server viewer ID -> guest client. kicked holds the
	// viewer IDs the owner kicked until the server reports them gone (preview_relay_control.go).
	viewersMu sync.Mutex
	viewers   map[string]string
	kicked    map[string]struct{}
	once      sync.Once
	// done closes once run has finished cleanup (shell deleted), so a create replacing this relay can wait for it.
	done chan struct{}
}

func (r *previewRelay) result() *previewShareCreateResult {
	return &previewShareCreateResult{Token: r.token, URL: r.url, SessionID: r.shellID, Write: r.allowWrite, CanWrite: r.input, Mode: previewDeviceModeRelay}
}

type previewRelayManager struct {
	sessions   *session.Manager
	remote     previewRelayRemote
	syncStatus previewRelaySyncStatus
	dialFeed   previewRelayFeedDial
	logger     *slog.Logger

	pollInterval      time.Duration
	redialBudget      time.Duration
	linkCheckInterval time.Duration
	now               func() time.Time

	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	relays map[string]*previewRelay
	// serverInput remembers, per server base URL, whether its last shell create advertised relayed control.
	serverInput map[string]bool
	closed      bool
	wg          sync.WaitGroup

	// Device links (preview_device_link.go): device is nil when the remote surface lacks them; deviceTabTarget and
	// dialOwner are replaceable in tests. devices holds the device links created here per tab (dropped once the account's list lacks them),
	// deviceUnsupported the server addresses known to lack device links until when, owners the owner channel per tab.
	device             previewDeviceRemote
	deviceTabTarget    func(tabID string) (previewDeviceTarget, bool)
	dialOwner          previewOwnerDial
	ownerInputInterval time.Duration
	deviceSyncInterval time.Duration
	deviceCreateMu     sync.Mutex
	deviceKick         chan struct{}
	devices            map[string]*previewDeviceLink
	deviceUnsupported  map[string]time.Time
	owners             map[string]*previewOwnerChannel
	hookSet            bool
}

func newPreviewRelayManager(sessions *session.Manager, remote previewRelayRemote, syncStatus previewRelaySyncStatus, logger *slog.Logger) *previewRelayManager {
	if logger == nil {
		logger = slog.Default()
	}
	manager := &previewRelayManager{
		sessions: sessions, remote: remote, syncStatus: syncStatus, logger: logger,
		pollInterval: previewRelayPollInterval, redialBudget: previewRelayRedialBudget,
		linkCheckInterval: previewRelayLinkCheckInterval, now: time.Now,
		relays: make(map[string]*previewRelay), serverInput: make(map[string]bool),
		ownerInputInterval: previewOwnerInputInterval, deviceSyncInterval: previewDeviceSyncInterval,
		deviceKick: make(chan struct{}, 1), devices: make(map[string]*previewDeviceLink),
		deviceUnsupported: make(map[string]time.Time), owners: make(map[string]*previewOwnerChannel),
	}
	manager.deviceTabTarget = manager.localDeviceTarget
	if device, ok := remote.(previewDeviceRemote); ok {
		manager.device = device
		manager.dialOwner = func(ctx context.Context, tabID string) (previewRelayFeed, error) {
			conn, err := device.PreviewDeviceOwnerDial(ctx, tabID)
			if err != nil {
				return nil, err
			}
			conn.SetReadLimit(previewRelayFeedReadLimit)
			return conn, nil
		}
	}
	if remote != nil {
		manager.dialFeed = func(ctx context.Context, shellID string, input bool) (previewRelayFeed, error) {
			conn, err := remote.RemoteSessionFeedDial(ctx, shellID, input)
			if err != nil {
				return nil, err
			}
			conn.SetReadLimit(previewRelayFeedReadLimit)
			return conn, nil
		}
	}
	return manager
}

func (m *previewRelayManager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.ctx, m.cancel = context.WithCancel(ctx)
	if m.sessions != nil && m.remote != nil && m.device != nil {
		m.wg.Add(1)
		go m.deviceLoop(m.ctx)
	}
	return nil
}

// Create builds a preview for a local tab: register the remote shell -> dial the feed (declaring input when the server
// advertised relayed control) -> create the preview link -> subscribe to local output and start the relay. The link is
// writable only when write is requested and the server relays control; otherwise it is read-only and the result says
// so (canWrite false). The feed is dialed first because the server lifts its refusal of writable links on remote
// shells only for shells whose feeder declared input. Any step failing recycles in order (the shell is always deleted,
// and the preview link expires naturally via TTL). If the tab already has an active relay, its link is returned while
// it is live and was issued for the same TTL and effective write permission; otherwise the old relay is stopped (its
// shell deleted) and a fresh one is built. A different TTL or permission replaces the link rather than reusing it: the
// result carries no expiry, so reuse would hand back a link that lives longer (or shorter) or grants other rights than
// requested; the cost is that viewers of the old link are disconnected.
func (m *previewRelayManager) Create(ctx context.Context, tabID string, ttlMS int64, write bool) (*previewShareCreateResult, error) {
	if m.sessions == nil || m.remote == nil || m.dialFeed == nil {
		return nil, ipc.NewError(ipc.CodeUnsupported, "只读预览仅在桌面端可用")
	}
	tab, err := m.sessions.Tab(tabID)
	if err != nil {
		return nil, ipc.NewError(ipc.CodeNotFound, "终端标签页不存在或已关闭")
	}
	info := tab.Info()
	if info.Exited {
		return nil, ipc.NewError(ipc.CodeBadParam, "终端已退出，无法创建只读预览")
	}

	m.mu.Lock()
	existing := m.relays[tabID]
	m.mu.Unlock()
	if target, ok := m.deviceTabTarget(tabID); ok {
		// A durable device terminal is linked through the server's own attachment when the server can; a live relay
		// with the same TTL and permission (left by an earlier fallback) is still reused.
		if existing != nil && existing.ttlMS == ttlMS && existing.allowWrite == (write && existing.input) && !m.linkEnded(ctx, existing) {
			return existing.result(), nil
		}
		if result, handled := m.createDevice(ctx, tabID, target, ttlMS, write); handled {
			return result, nil
		}
		m.mu.Lock()
		existing = m.relays[tabID]
		m.mu.Unlock()
	}
	if existing != nil {
		if existing.ttlMS == ttlMS && existing.allowWrite == (write && existing.input) && !m.linkEnded(ctx, existing) {
			return existing.result(), nil
		}
		if err := m.retire(ctx, existing); err != nil {
			return nil, err
		}
	}

	m.mu.Lock()
	if m.closed || m.ctx == nil {
		m.mu.Unlock()
		return nil, ipc.NewError(ipc.CodeDisconnected, "预览中继服务未就绪")
	}
	m.mu.Unlock()

	// Title/asset metadata comes from the tab's session info (the remote shell is display metadata only and does not participate in asset dedup).
	title, assetID := "", ""
	if owner, err := m.sessions.Session(tab.SessionID); err == nil {
		asset := owner.Asset()
		title, assetID = asset.Name, asset.ID
	}

	shell, err := m.remote.RemoteSessionCreate(ctx, title, assetID, info.Cols, info.Rows)
	if err != nil {
		return nil, err
	}
	cleanupShell := true
	defer func() {
		if cleanupShell {
			deleteCtx, cancel := context.WithTimeout(context.Background(), previewRelayStopTimeout)
			defer cancel()
			if _, err := m.remote.RemoteSessionDelete(deleteCtx, shell.SessionID); err != nil {
				m.logger.Warn("preview relay: cleanup remote session failed", "shell", shell.SessionID, "error", err)
			}
		}
	}()

	base, err := m.remote.ServerBaseURL(ctx)
	if err != nil {
		return nil, err
	}
	input := shell.Input
	m.mu.Lock()
	m.serverInput[base] = input
	m.mu.Unlock()
	feed, err := m.dialFeed(ctx, shell.SessionID, input)
	if err != nil {
		return nil, err
	}
	closeFeed := true
	defer func() {
		if closeFeed {
			_ = feed.CloseNow()
		}
	}()
	allowWrite := write && input
	createdAt := m.now()
	link, err := m.remote.CreatePreviewLink(ctx, shell.SessionID, ttlMS, allowWrite)
	if err != nil {
		return nil, err
	}
	deadline := createdAt.Add(time.Duration(ttlMS) * time.Millisecond)
	if link.ExpiresAt > 0 && time.UnixMilli(link.ExpiresAt).Before(deadline) {
		deadline = time.UnixMilli(link.ExpiresAt)
	}

	username := ""
	if m.syncStatus != nil {
		if status, err := m.syncStatus.Status(ctx); err == nil {
			username = status.Username
		}
	}

	relayCtx, cancel := context.WithCancel(m.ctx)
	relay := &previewRelay{
		tabID: tabID, channelID: ids.New(), shellID: shell.SessionID,
		linkID: link.ID, expiresAt: link.ExpiresAt, ttlMS: ttlMS,
		input: input, allowWrite: allowWrite, deadline: deadline, viewers: make(map[string]string),
		token: link.Token, url: base + "/share/preview/" + link.Token,
		username: username, base: base,
		cols: info.Cols, rows: info.Rows,
		ctx: relayCtx, cancel: cancel, done: make(chan struct{}),
	}
	// Subscribe to local output: the first snapshot frame is not forwarded (the shell produces its own snapshot for its viewers); only incremental binary frames are pushed.
	if _, err := m.sessions.AttachSpectator(relayCtx, tabID, session.SpectateOptions{
		ChannelID: relay.channelID, ClientID: "preview-relay",
	}); err != nil {
		cancel()
		return nil, err
	}
	receiver, err := m.sessions.Bind(relay.channelID)
	if err != nil {
		cancel()
		_ = m.sessions.DetachChannel(relay.channelID)
		return nil, err
	}
	relay.receiver = receiver

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		_ = receiver.Close()
		_ = m.sessions.DetachChannel(relay.channelID)
		return nil, ipc.NewError(ipc.CodeDisconnected, "预览中继服务未就绪")
	}
	if existing := m.relays[tabID]; existing != nil {
		// Concurrent create race: the later arrival yields, and its self-built shell is recycled by defer.
		result := existing.result()
		m.mu.Unlock()
		cancel()
		_ = receiver.Close()
		_ = m.sessions.DetachChannel(relay.channelID)
		return result, nil
	}
	m.relays[tabID] = relay
	m.wg.Add(1)
	m.mu.Unlock()
	cleanupShell = false
	closeFeed = false
	go relay.run(m, feed)
	return relay.result(), nil
}

// retire stops a relay whose link is dead or must be replaced and waits for its cleanup (end frame + shell delete).
// Removing it from the map first keeps the later race check in Create from handing back the dying relay.
func (m *previewRelayManager) retire(ctx context.Context, r *previewRelay) error {
	m.mu.Lock()
	if m.relays[r.tabID] == r {
		delete(m.relays, r.tabID)
	}
	m.mu.Unlock()
	r.cancel()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// linkExpired judges expiry on the manager clock; an unknown expiry (0) never counts as expired.
func (m *previewRelayManager) linkExpired(expiresAt int64) bool {
	return expiresAt > 0 && m.now().UnixMilli() >= expiresAt
}

// linkEnded reports whether the relay's link is expired, revoked, or gone from the owner's link list (the server never
// purges link rows, so a missing row means the link is invalid). A failed list call is transient and keeps the relay,
// the same stance accountIntact takes; a relay without a link id skips the list probe.
func (m *previewRelayManager) linkEnded(ctx context.Context, r *previewRelay) bool {
	if m.linkExpired(r.expiresAt) {
		return true
	}
	if r.linkID == "" {
		return false
	}
	checkCtx, cancel := context.WithTimeout(ctx, previewRelayLinkCheckTimeout)
	defer cancel()
	links, err := m.remote.ListPreviewLinks(checkCtx)
	if err != nil {
		m.logger.Debug("preview relay: list preview links failed", "tab", r.tabID, "error", err)
		return false
	}
	if links == nil {
		return false
	}
	for _, link := range links.Links {
		if link.ID == r.linkID {
			return link.RevokedAt != 0 || m.linkExpired(link.ExpiresAt)
		}
	}
	return true
}

// Active returns the session id the tab's links carry (the desktop menu filters "in-progress previews" by it) and the mode
// links are served in. A live relay wins: its remote shell id, and whether its server relays control. Otherwise a
// durable device tab on a server not known to lack device links reports the tab id (device links carry the durable ID)
// with control available, and mode "device" only while it has a device link (created here, or listed with an owner
// channel): before that a create may still fall back to the relay, so nothing claims the link outlives this desktop.
// Otherwise the id is empty, and control is available unless the account's server answered its
// last shell create without it; a server not asked yet counts as capable, and a create against an older one returns a
// read-only link with canWrite false.
func (m *previewRelayManager) Active(ctx context.Context, tabID string) previewShareActiveResult {
	m.mu.Lock()
	relay := m.relays[tabID]
	m.mu.Unlock()
	if relay != nil {
		return previewShareActiveResult{SessionID: relay.shellID, CanWrite: relay.input, Mode: previewDeviceModeRelay}
	}
	if _, ok := m.deviceTabTarget(tabID); ok && !m.deviceUnsupportedFor(ctx) {
		// Device links carry the durable ID, which is the tab ID. The menu asks after every create and revoke, so the
		// owner channels follow at once.
		m.pokeDeviceSync()
		mode := previewDeviceModeRelay
		if m.hasDeviceLink(tabID) {
			mode = previewDeviceModeDevice
		}
		return previewShareActiveResult{SessionID: tabID, CanWrite: true, Mode: mode}
	}
	canWrite := true
	if m.remote != nil {
		if base, err := m.remote.ServerBaseURL(ctx); err == nil {
			m.mu.Lock()
			if input, known := m.serverInput[base]; known {
				canWrite = input
			}
			m.mu.Unlock()
		}
	}
	return previewShareActiveResult{CanWrite: canWrite, Mode: previewDeviceModeRelay}
}

func (m *previewRelayManager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	cancel := m.cancel
	hookSet := m.hookSet
	m.owners = make(map[string]*previewOwnerChannel)
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if hookSet {
		m.sessions.SetOwnerInputHook(nil)
	}
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run is the relay goroutine proper: it pumps output until the tab ends/closes, the account switches, the service stops, or
// the feed is unrecoverable; exit always goes through finish for cleanup (end frame + shell delete + unsubscribe).
func (r *previewRelay) run(m *previewRelayManager, feed previewRelayFeed) {
	defer m.wg.Done()
	defer close(r.done)
	defer r.cancel()
	r.feed = feed
	r.attachFeed(m, feed)
	defer func() { m.finish(r, r.feed) }()
	r.pump(m, feed)
}

func (r *previewRelay) pump(m *previewRelayManager, feed previewRelayFeed) {
	cols, rows := r.cols, r.rows
	var pending *hub.Frame
	lastLinkCheck := m.now()
	for {
		if r.ctx.Err() != nil {
			return
		}
		if pending == nil {
			// Nobody can watch through a revoked or expired link, so the relay retires itself: expiry is checked on every
			// pass (steady output may never leave the frame loop idle), the list probe at most once per linkCheckInterval.
			if m.linkExpired(r.expiresAt) || r.linkGone.Load() {
				return
			}
			if now := m.now(); now.Sub(lastLinkCheck) >= m.linkCheckInterval {
				lastLinkCheck = now
				if m.linkEnded(r.ctx, r) {
					return
				}
			}
			// Text frames queued for the feed (control and presence for relayed viewers, kicks) go out first; a feed
			// whose read loop failed is redialed even when no output would notice it.
			lost := r.lostGen.Load() == r.gen.Load()
			// lost is checked before each pop, so no frame is taken off the queue only to be discarded.
			for payload := r.popUnlessLost(lost); payload != nil; payload = r.popUnlessLost(lost) {
				writeCtx, cancel := context.WithTimeout(r.ctx, previewRelayWriteTimeout)
				lost = feed.Write(writeCtx, websocket.MessageText, payload) != nil
				cancel()
			}
			if lost {
				if feed = r.reconnect(m, feed, cols, rows); feed == nil {
					return
				}
				continue
			}
			if r.outbox.takePoll() {
				if !m.pollRelay(r, feed, &cols, &rows) {
					return
				}
				continue
			}
			frameCtx, cancel := context.WithTimeout(r.ctx, m.pollInterval)
			r.outbox.arm(cancel)
			frame, err := r.receiver.Next(frameCtx)
			r.outbox.disarm()
			cancel()
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					if !m.pollRelay(r, feed, &cols, &rows) {
						return
					}
					continue
				}
				if errors.Is(err, context.Canceled) && r.ctx.Err() == nil {
					// Woken by a queued frame or a resize; back to the loop top.
					continue
				}
				// Channel closed = tab closed/manager stopped/unsubscribed; finish up.
				return
			}
			if frame.Kind != hub.FrameBinary {
				// Snapshot and other JSON frames are not forwarded: the shell's viewers take snapshots from the shell's terminal model.
				_ = r.receiver.Ack(frame.Sequence)
				continue
			}
			pending = &frame
		}
		writeCtx, cancel := context.WithTimeout(r.ctx, previewRelayWriteTimeout)
		err := feed.Write(writeCtx, websocket.MessageBinary, pending.Data)
		cancel()
		if err == nil {
			_ = r.receiver.Ack(pending.Sequence)
			pending = nil
			continue
		}
		if feed = r.reconnect(m, feed, cols, rows); feed == nil {
			return
		}
	}
}

// reconnect replaces a failed feed: it closes it, stops its read loop, releases every relayed viewer (nobody can reach
// them; the server replays its viewers on the new feed), redials and resends the kicks the server may have missed. It returns nil when the redial budget runs out.
// A feed that dies right after it was dialed waits out previewRelayRedialMin first, so a server that accepts and at once
// closes the feed is not redialed in a tight loop.
func (r *previewRelay) reconnect(m *previewRelayManager, feed previewRelayFeed, cols, rows uint32) previewRelayFeed {
	_ = feed.CloseNow()
	r.reader.stop()
	r.reader = nil
	m.dropViewers(r)
	r.outbox.clear()
	if wait := previewRelayRedialMin - time.Since(r.feedSince); wait > 0 {
		select {
		case <-r.ctx.Done():
			r.feed = nil
			return nil
		case <-time.After(wait):
		}
	}
	feed = r.redial(m, cols, rows)
	r.feed = feed
	if feed != nil {
		r.attachFeed(m, feed)
		r.resendKicks()
	}
	return feed
}

func (r *previewRelay) popUnlessLost(lost bool) []byte {
	if lost {
		return nil
	}
	return r.outbox.pop()
}

// attachFeed starts the read loop of a newly dialed feed.
func (r *previewRelay) attachFeed(m *previewRelayManager, feed previewRelayFeed) {
	r.feedSince = time.Now()
	r.reader = r.startReader(m, feed, r.gen.Add(1))
}

// redial redials the feed with backoff within budget (the shell is kept server-side and feeding can resume); after a successful
// redial it resends the current size (resize control frames during the disconnect may have been lost), and returns nil on budget
// exhaustion or service stop.
func (r *previewRelay) redial(m *previewRelayManager, cols, rows uint32) previewRelayFeed {
	backoff := previewRelayRedialMin
	deadline := time.Now().Add(m.redialBudget)
	for {
		feed, err := m.dialFeed(r.ctx, r.shellID, r.input)
		if err == nil {
			m.writeResize(r, feed, cols, rows)
			return feed
		}
		if r.ctx.Err() != nil || time.Now().Add(backoff).After(deadline) {
			return nil
		}
		select {
		case <-r.ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > previewRelayRedialMax {
			backoff = previewRelayRedialMax
		}
	}
}

// pollRelay is the idle heartbeat: tab gone/exited or account switch -> false (finish up); resize -> resend the
// control frame (best effort; write failures are covered by the output path's redial).
func (m *previewRelayManager) pollRelay(r *previewRelay, feed previewRelayFeed, cols, rows *uint32) bool {
	tab, err := m.sessions.Tab(r.tabID)
	if err != nil {
		return false
	}
	info := tab.Info()
	if info.Exited {
		return false
	}
	if info.Cols != *cols || info.Rows != *rows {
		*cols, *rows = info.Cols, info.Rows
		m.writeResize(r, feed, info.Cols, info.Rows)
	}
	return m.accountIntact(r)
}

// accountIntact detects account switch/disconnect: a cleared link, or a changed username or server address, means the relay
// loses its ownership and stops; transient state read failures (vault locked, etc.) do not touch the relay, 401 re-login is
// covered by remoteCall, so LoggedIn flapping is not judged here.
func (m *previewRelayManager) accountIntact(r *previewRelay) bool {
	if m.syncStatus != nil {
		status, err := m.syncStatus.Status(r.ctx)
		if err == nil && (!status.Configured || (r.username != "" && status.Username != r.username)) {
			return false
		}
	}
	base, err := m.remote.ServerBaseURL(r.ctx)
	if err == nil && base != r.base {
		return false
	}
	return true
}

func (m *previewRelayManager) writeResize(r *previewRelay, feed previewRelayFeed, cols, rows uint32) {
	payload, err := json.Marshal(map[string]any{"type": "resize", "cols": cols, "rows": rows})
	if err != nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(r.ctx, previewRelayWriteTimeout)
	defer cancel()
	_ = feed.Write(writeCtx, websocket.MessageText, payload)
}

// finish is the unified (idempotent) cleanup: remove from map -> unsubscribe local output -> end frame -> close feed -> DELETE the shell.
// Removing from the map precedes network cleanup, guaranteeing new creates during cleanup get a brand-new relay; end/delete use
// independent timeout contexts (the relay ctx is already canceled), failures are only logged, and the server-side idle reaping is the backstop.
func (m *previewRelayManager) finish(r *previewRelay, feed previewRelayFeed) {
	r.once.Do(func() {
		m.mu.Lock()
		if m.relays[r.tabID] == r {
			delete(m.relays, r.tabID)
		}
		m.mu.Unlock()
		if r.receiver != nil {
			_ = r.receiver.Close()
		}
		if err := m.sessions.DetachChannel(r.channelID); err != nil {
			m.logger.Debug("preview relay: detach channel failed", "tab", r.tabID, "error", err)
		}
		if feed != nil {
			endCtx, cancel := context.WithTimeout(context.Background(), previewRelayEndTimeout)
			_ = feed.Write(endCtx, websocket.MessageText, previewRelayEndFrame)
			cancel()
			_ = feed.Close(websocket.StatusNormalClosure, "preview relay stopped")
		}
		// No remote viewer keeps control of the local tab once the relay is gone.
		r.reader.stop()
		r.reader = nil
		m.dropViewers(r)
		deleteCtx, cancel := context.WithTimeout(context.Background(), previewRelayStopTimeout)
		defer cancel()
		if _, err := m.remote.RemoteSessionDelete(deleteCtx, r.shellID); err != nil {
			m.logger.Warn("preview relay: delete remote session failed", "shell", r.shellID, "error", err)
		}
	})
}

var _ Component = (*previewRelayManager)(nil)

// previewShareCreateRequest asks for a preview of a local tab; write asks for a link whose viewers may take control.
type previewShareCreateRequest struct {
	TabID string `json:"tabId"`
	TTLMS int64  `json:"ttlMs"`
	Write bool   `json:"write,omitempty"`
}

// previewShareCreateResult's token is delivered only with the create response on the spot, for building/displaying the public
// URL, and is never persisted; sessionId is what the desktop menu filters "in-progress previews" by: the remote shell id
// of a relay, or the tab (durable session) id of a device link. write reports whether the link grants control; canWrite
// whether the server relays control at all (false for older servers, where a requested write yields a read-only link).
// mode is "device" for a link to the server's own attachment of a durable device terminal, which outlives this
// desktop, and "relay" otherwise.
type previewShareCreateResult struct {
	Token     string `json:"token"`
	URL       string `json:"url"`
	SessionID string `json:"sessionId"`
	Write     bool   `json:"write"`
	CanWrite  bool   `json:"canWrite"`
	Mode      string `json:"mode"`
}

type previewShareActiveRequest struct {
	TabID string `json:"tabId"`
}

// previewShareActiveResult's mode says how the tab's links are served ("device" or "relay", as in
// previewShareCreateResult); "device" only once the tab has a device link.
type previewShareActiveResult struct {
	SessionID string `json:"sessionId,omitempty"`
	CanWrite  bool   `json:"canWrite"`
	Mode      string `json:"mode"`
}

func registerPreviewRelayCommands(dispatcher *ipc.Dispatcher, relay *previewRelayManager) error {
	registrations := []func() error{
		func() error {
			return ipc.RegisterNested(dispatcher, "preview_share_create", func(ctx context.Context, _ *ipc.Call, input previewShareCreateRequest) (*previewShareCreateResult, error) {
				if input.TabID == "" || input.TTLMS <= 0 {
					return nil, ipc.NewError(ipc.CodeBadParam, "tabId/ttlMs 不能为空")
				}
				return relay.Create(ctx, input.TabID, input.TTLMS, input.Write)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "preview_share_active", func(ctx context.Context, _ *ipc.Call, input previewShareActiveRequest) (previewShareActiveResult, error) {
				if input.TabID == "" {
					return previewShareActiveResult{}, ipc.NewError(ipc.CodeBadParam, "tabId 不能为空")
				}
				return relay.Active(ctx, input.TabID), nil
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}
