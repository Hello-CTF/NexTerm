package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	mathrand "math/rand/v2"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

const defaultSlowConsumerGrace = 30 * time.Second

type channelOwnerRegistration struct {
	ownerID    string
	generation uint64
}

type managerHooks struct {
	channelCloseAfterCheck    func()
	channelCloseBeforeCapture func(string)
	channelCloseAfterCapture  func(string)
	channelRecoverBeforeFeed  func()
	ephemeralReapAfterCurrent func()
}

type Manager struct {
	mu                     sync.Mutex
	sessions               map[string]*Session
	byAsset                map[assetOwnerKey]string
	tabs                   map[string]*Tab
	channelTabs            map[string]string
	channelIncarnations    map[string]uint64
	channelOwners          map[string]channelOwnerRegistration
	channelOwnerGeneration uint64
	nextAttachmentId       uint64
	nextTabIncarnation     uint64
	sessionOwners          map[string]string
	tabOwners              map[string]string
	controlOwners          map[*recordingControlQueue]string
	throttleVersions       map[string]uint64
	throttleChannels       map[string]map[string]bool
	slowKicks              map[string]*time.Timer
	attention              attentionRegistry
	closed                 bool
	started                bool
	openAccess             bool

	connector            Connector
	terminals            TerminalFactory
	durable              base.DurableProvider
	localDurable         LocalDurableSource
	localTerminalMode    func(context.Context) (string, error)
	resolver             DurableResolver
	terminalModeResolver func(context.Context, string) (string, error)
	historyLimit         func(context.Context) uint64
	bus                  *hub.Hub
	ownsBus              bool
	emitter              Emitter
	transcripts          TranscriptSink
	commands             CommandSink
	commandQueue         *asyncCommandSink
	logger               *slog.Logger
	now                  func() time.Time
	hooks                managerHooks

	hookMu         sync.RWMutex
	userInputHook  func(string)
	ownerInputHook func(string)
	// inUseProbes report sessions that something other than a terminal tab still relies on, such as a running port
	// forward. Neither the idle sweep nor a release disconnects such a session.
	inUseProbes []func(sessionID string) bool

	idleTimeout time.Duration
	// durableKillTimeout bounds ending a durable process on close, so a host that stopped answering
	// cannot hold the tab's lifecycle lock forever.
	durableKillTimeout time.Duration
	sweepInterval      time.Duration
	reconnectMax       int
	reconnectBackoff   []time.Duration
	// failedRetryMax caps the delay between background retries of a Failed
	// session that still holds durable terminals.
	failedRetryMax time.Duration
	// jitter returns a uniform sample in [0, 1) for reconnect backoff.
	jitter            func() float64
	livenessPolicy    LivenessPolicy
	livenessClock     livenessClock
	livenessStale     atomic.Uint64
	backgroundMu      sync.Mutex
	backgroundSince   time.Time
	resumedAt         time.Time
	defaultReplay     int
	slowConsumerGrace time.Duration
	// helperUpdateRecheckEvery paces runHelperUpdateRecheck; tests shorten it.
	helperUpdateRecheckEvery time.Duration
	// helperCleanupWait bounds the wait for a canceled helper deployment before its connection closes.
	helperCleanupWait time.Duration

	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	closeMu       sync.Mutex
	closeComplete bool
	closeErr      error
	closeDone     chan struct{}
}

func NewManager(config Config) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	manager := &Manager{
		sessions:             make(map[string]*Session),
		byAsset:              make(map[assetOwnerKey]string),
		tabs:                 make(map[string]*Tab),
		channelTabs:          make(map[string]string),
		channelIncarnations:  make(map[string]uint64),
		channelOwners:        make(map[string]channelOwnerRegistration),
		sessionOwners:        make(map[string]string),
		tabOwners:            make(map[string]string),
		controlOwners:        make(map[*recordingControlQueue]string),
		throttleVersions:     make(map[string]uint64),
		throttleChannels:     make(map[string]map[string]bool),
		slowKicks:            make(map[string]*time.Timer),
		connector:            config.Connector,
		terminals:            config.Terminals,
		durable:              config.Durable,
		localDurable:         config.LocalDurable,
		localTerminalMode:    config.LocalTerminalMode,
		resolver:             config.DurableResolver,
		terminalModeResolver: config.TerminalModeResolver,
		historyLimit:         config.DurableHistoryLimit,
		emitter:              config.Emitter,
		transcripts:          config.Transcripts,
		commands:             config.Commands,
		now:                  config.Now,
		hooks: managerHooks{
			channelCloseAfterCheck:    func() {},
			channelCloseBeforeCapture: func(string) {},
			channelCloseAfterCapture:  func(string) {},
			channelRecoverBeforeFeed:  func() {},
			ephemeralReapAfterCurrent: func() {},
		},
		idleTimeout:              config.IdleTimeout,
		sweepInterval:            config.SweepInterval,
		reconnectMax:             config.ReconnectMax,
		reconnectBackoff:         append([]time.Duration(nil), config.ReconnectBackoff...),
		jitter:                   mathrand.Float64,
		livenessPolicy:           config.Liveness.withDefaults(),
		livenessClock:            systemLivenessClock{},
		defaultReplay:            config.DefaultReplay,
		helperUpdateRecheckEvery: helperUpdateRecheckInterval,
		helperCleanupWait:        defaultHelperCleanupWait,
		openAccess:               config.OpenAccess,
		ctx:                      ctx,
		cancel:                   cancel,
		closeDone:                make(chan struct{}),
	}
	if manager.now == nil {
		manager.now = time.Now
	}
	if manager.terminals == nil {
		manager.terminals = terminalFactory{}
	}
	if manager.idleTimeout == 0 {
		manager.idleTimeout = 30 * time.Minute
	}
	if manager.durableKillTimeout <= 0 {
		manager.durableKillTimeout = defaultDurableKillTimeout
	}
	if manager.sweepInterval <= 0 {
		manager.sweepInterval = time.Minute
	}
	if manager.reconnectMax <= 0 {
		manager.reconnectMax = 10
	}
	if len(manager.reconnectBackoff) == 0 {
		manager.reconnectBackoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second}
	}
	if manager.failedRetryMax <= 0 {
		manager.failedRetryMax = 5 * time.Minute
	}
	if manager.defaultReplay <= 0 {
		manager.defaultReplay = 4 << 20
	}
	manager.slowConsumerGrace = config.SlowConsumerGrace
	if manager.slowConsumerGrace <= 0 {
		manager.slowConsumerGrace = defaultSlowConsumerGrace
	}
	if config.Hub == nil {
		manager.bus = hub.New(hub.Options{
			OnChannelClose: manager.onChannelClose,
			OnBackpressure: manager.onBackpressure,
			OnDrain:        manager.onDrain,
		})
		manager.ownsBus = true
	} else {
		manager.bus = config.Hub
	}
	manager.logger = config.Logger
	if manager.logger == nil {
		manager.logger = slog.Default()
	}
	if config.Commands != nil {
		manager.commandQueue = newAsyncCommandSink(config.Commands, manager.logger, commandLogQueueSize, manager.now)
		manager.commands = manager.commandQueue
	}
	return manager
}

func (m *Manager) Hub() *hub.Hub {
	return m.bus
}

func (m *Manager) Bind(channelID string) (*hub.Receiver, error) {
	return m.bus.Bind(channelID)
}

func (m *Manager) onChannelClose(channelID string, incarnation uint64, closeChannel func()) {
	m.hooks.channelCloseAfterCapture(channelID)
	m.mu.Lock()
	tabID := m.channelTabs[channelID]
	if tabID == "" {
		m.mu.Unlock()
		return
	}
	if m.channelIncarnations[channelID] != incarnation {
		m.mu.Unlock()
		closeChannel()
		return
	}
	tab := m.tabs[tabID]
	if tab != nil {
		tab.mu.Lock()
		reap := tab.ephemeral && !tab.retainable
		tab.mu.Unlock()
		if !reap {
			m.mu.Unlock()
			return
		}
	}
	_, cleanup := m.detachChannelLocked(channelID, incarnation, closeChannel)
	m.mu.Unlock()
	m.hooks.channelCloseAfterCheck()
	cleanup()
}

func (m *Manager) CheckChannelOwner(channelID, ownerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	registration, err := m.channelOwnerLocked(channelID)
	if errors.Is(err, ErrTabNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if registration.ownerID != ownerID {
		return ErrForbidden
	}
	return nil
}

func (m *Manager) RegisterChannelOwner(channelID, ownerID string) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	registration, err := m.channelOwnerLocked(channelID)
	if err == nil && registration.ownerID != ownerID {
		return 0, ErrForbidden
	}
	if err != nil && !errors.Is(err, ErrTabNotFound) {
		return 0, err
	}
	m.channelOwnerGeneration++
	generation := m.channelOwnerGeneration
	m.channelOwners[channelID] = channelOwnerRegistration{ownerID: ownerID, generation: generation}
	return generation, nil
}

func (m *Manager) UnregisterChannelOwner(channelID string, generation uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if registration, ok := m.channelOwners[channelID]; ok && registration.generation == generation {
		delete(m.channelOwners, channelID)
	}
}

func (m *Manager) ChannelOwner(channelID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	registration, err := m.channelOwnerLocked(channelID)
	return registration.ownerID, err
}

func (m *Manager) ChannelOwnerGeneration(channelID string) (string, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	registration, err := m.channelOwnerLocked(channelID)
	return registration.ownerID, registration.generation, err
}

func (m *Manager) channelOwnerLocked(channelID string) (channelOwnerRegistration, error) {
	if tab := m.tabs[m.channelTabs[channelID]]; tab != nil && tab.session != nil {
		tab.session.mu.Lock()
		ownerID := tab.session.userID
		tab.session.mu.Unlock()
		return channelOwnerRegistration{ownerID: ownerID}, nil
	}
	if registration, ok := m.channelOwners[channelID]; ok {
		return registration, nil
	}
	return channelOwnerRegistration{}, ErrTabNotFound
}

func (m *Manager) Start(context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrSessionClosed
	}
	if m.started || m.idleTimeout < 0 {
		m.mu.Unlock()
		return nil
	}
	m.started = true
	m.wg.Add(1)
	m.mu.Unlock()
	go m.idleLoop()
	return nil
}

func (m *Manager) Shutdown(context.Context) error {
	return m.Close()
}

func (m *Manager) requestOpenAccess(ctx context.Context) bool {
	if m.openAccess {
		return true
	}
	// A non-open server never honors the context flag for identity-less
	// callers: the flag is an in-process vouch, not an authorization, and
	// open access must be backed by an authenticated identity.
	return openAccessFromContext(ctx) && userIDFromContext(ctx) != ""
}

func (m *Manager) ConnectFor(ctx context.Context, asset Asset) (*Session, error) {
	if userIDFromContext(ctx) == "" && !m.requestOpenAccess(ctx) {
		return nil, ErrForbidden
	}
	return m.Connect(ctx, asset)
}

func (m *Manager) Connect(ctx context.Context, asset Asset) (*Session, error) {
	if asset.ID == "" {
		return nil, errors.New("asset id is empty")
	}
	if asset.Kind == KindRDP || asset.Kind == KindVNC {
		return nil, fmt.Errorf("%w: %w", ErrUnsupported, ipc.NewError(ipc.CodeUnsupported, msg.T("RDP/VNC assets do not support terminal connections; open them with remote desktop")))
	}
	if asset.Kind != KindLocal && asset.Kind != KindSSH && asset.Kind != KindDocker && asset.Kind != KindWinRM && asset.Kind != KindDevice && asset.Kind != KindTelnet {
		return nil, fmt.Errorf("%w: asset kind %s", ErrUnsupported, asset.Kind)
	}
	if m.connector == nil {
		return nil, fmt.Errorf("%w: connector", ErrUnsupported)
	}

	requester := userIDFromContext(ctx)
	assetKey := assetOwnerKey{assetID: asset.ID, ownerScope: requester}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrSessionClosed
	}
	if existing := m.sessions[m.byAsset[assetKey]]; existing != nil {
		existing.mu.Lock()
		allowed := sessionRequestAllowed(existing, requester, true)
		status := existing.status
		transport := existing.transport
		done := existing.connectDone
		existing.mu.Unlock()
		m.mu.Unlock()
		// Reusing an existing session skips connector authorization, so every asset kind requires the same account owner.
		if !allowed {
			return nil, ErrForbidden
		}
		if status != StatusConnecting {
			if status == StatusConnected && transport != nil && transport.IsAlive() {
				if err := ipc.CheckAccountSession(ctx); err != nil {
					return nil, err
				}
				if !m.keepSession(existing) {
					// A release ended the session after its state was read.
					return m.Connect(ctx, asset)
				}
				return existing, nil
			}
			if status != StatusConnected && status != StatusReconnecting {
				return nil, ErrDisconnected
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := ipc.CheckAccountSession(ctx); err != nil {
				return nil, err
			}
			if err := m.Disconnect(existing.ID); err != nil {
				return nil, err
			}
			return m.Connect(ctx, asset)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
		}
		existing.mu.Lock()
		status = existing.status
		connectErr := existing.connectErr
		ownerExpired := existing.connectOwnerExpired
		existing.mu.Unlock()
		if status == StatusConnected || status == StatusReconnecting {
			return m.Connect(ctx, asset)
		}
		if connectErr != nil {
			if ownerExpired {
				if err := ipc.CheckAccountSession(ctx); err != nil {
					return nil, err
				}
				return m.Connect(ctx, asset)
			}
			return nil, connectErr
		}
		return nil, ErrDisconnected
	}

	generation := uint64(1)
	sessionCtx, cancel := context.WithCancel(ownerCtx(m.ctx, requester))
	session := &Session{
		ID:          ids.New(),
		CreatedAt:   m.now(),
		asset:       asset,
		userID:      requester,
		status:      StatusConnecting,
		generation:  generation,
		ctx:         sessionCtx,
		cancel:      cancel,
		tabs:        make(map[string]*Tab),
		idleSince:   m.now(),
		connectDone: make(chan struct{}),
	}
	m.sessions[session.ID] = session
	m.byAsset[assetKey] = session.ID
	session.mu.Lock()
	connectingEvent := session.statusEventLocked(StatusConnecting, nil)
	session.mu.Unlock()
	m.mu.Unlock()
	m.emit(ctx, TopicSessionStatus, connectingEvent)

	connectCtx, connectCancel := context.WithCancel(sessionCtx)
	stopCallerCancel := context.AfterFunc(ctx, connectCancel)
	transport, connectErr := m.connector.Connect(connectCtx, asset, generation)
	stopCallerCancel()
	connectCancel()
	var handle *transportHandle
	if transport != nil {
		handle = newTransportHandle(transport)
	} else if connectErr == nil {
		connectErr = errors.New("connector returned a nil transport")
	}
	var accountErr error
	if connectErr == nil {
		accountErr = ipc.CheckAccountSession(ctx)
	}

	m.mu.Lock()
	session.mu.Lock()
	if accountErr != nil && connectErr == nil {
		session.connectOwnerExpired = true
		connectErr = accountErr
	}
	current := !m.closed && !session.closed && m.sessions[session.ID] == session && session.generation == generation && session.status == StatusConnecting
	if !current {
		if session.connectErr != nil {
			connectErr = session.connectErr
		} else {
			connectErr = ErrSessionClosed
		}
		session.finishConnectLocked(connectErr)
		session.mu.Unlock()
		m.mu.Unlock()
		if handle != nil {
			_ = handle.Close()
		}
		return nil, connectErr
	}
	if connectErr != nil {
		session.status = StatusFailed
		session.closed = true
		session.finishConnectLocked(connectErr)
		delete(m.sessions, session.ID)
		if m.byAsset[assetKey] == session.ID {
			delete(m.byAsset, assetKey)
		}
		failedEvent := session.statusEventLocked(StatusFailed, connectErr)
		session.mu.Unlock()
		m.mu.Unlock()
		cancel()
		if handle != nil {
			_ = handle.Close()
		}
		m.emit(context.Background(), TopicSessionStatus, failedEvent)
		return nil, connectErr
	}
	session.transport = handle
	session.status = StatusConnected
	session.idleSince = m.now()
	session.finishConnectLocked(nil)
	liveness := m.armLivenessLocked(session)
	connectedEvent := session.statusEventLocked(StatusConnected, nil)
	session.mu.Unlock()
	m.mu.Unlock()
	m.startLiveness(session, liveness)
	m.emit(ctx, TopicSessionStatus, connectedEvent)
	m.transcriptStarted(ctx, session)
	return session, nil
}

func (s *Session) finishConnectLocked(err error) {
	if s.connectFinished {
		return
	}
	s.connectFinished = true
	s.connectErr = err
	close(s.connectDone)
}

func (s *Session) finishReconnectLocked(err error) {
	if !s.reconnecting {
		return
	}
	s.reconnecting = false
	s.reconnectWake = nil
	s.reconnectRetry = nil
	s.reconnectAttemptCancel = nil
	s.reconnectRetryPending = false
	s.reconnectCompletion.err = err
	close(s.reconnectCompletion.done)
}

func (m *Manager) Session(id string) (*Session, error) {
	return m.session(id, "", true)
}

func (m *Manager) SessionFor(ctx context.Context, id string) (*Session, error) {
	requester := userIDFromContext(ctx)
	if requester == "" && !m.requestOpenAccess(ctx) {
		return nil, ErrForbidden
	}
	return m.session(id, requester, m.requestOpenAccess(ctx))
}

func (m *Manager) TerminalModeFor(ctx context.Context, sessionID string) (string, error) {
	session, err := m.SessionFor(ctx, sessionID)
	if err != nil {
		return "", err
	}
	return m.terminalModeFor(ctx, session)
}

func (m *Manager) terminalModeFor(ctx context.Context, session *Session) (string, error) {
	asset := session.Asset()
	if asset.Kind == KindLocal {
		// The local asset and this device's local terminal setting decide;
		// the account default is about installing helpers on remote hosts.
		if asset.TerminalMode == TerminalModeRegular {
			return TerminalModeRegular, nil
		}
		if m.localTerminalMode != nil {
			mode, err := m.localTerminalMode(ctx)
			if err != nil {
				return "", err
			}
			if mode == TerminalModeRegular {
				return TerminalModeRegular, nil
			}
		}
		return TerminalModeAuto, nil
	}
	if asset.Kind != KindSSH {
		return TerminalModeAuto, nil
	}
	mode := asset.TerminalMode
	if m.terminalModeResolver != nil {
		latest, err := m.terminalModeResolver(ctx, asset.ID)
		if err != nil {
			return "", err
		}
		if latest != "" {
			mode = latest
		}
	}
	if mode == TerminalModeRegular {
		return TerminalModeRegular, nil
	}
	return TerminalModeAuto, nil
}

func (m *Manager) session(id, requester string, openAccess bool) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session := m.sessions[id]
	if session == nil {
		return nil, ErrSessionNotFound
	}
	if requester != "" || !openAccess {
		session.mu.Lock()
		allowed := sessionRequestAllowed(session, requester, openAccess)
		session.mu.Unlock()
		if !allowed {
			return nil, ErrForbidden
		}
	}
	return session, nil
}

func (m *Manager) Tab(id string) (*Tab, error) {
	return m.tab(id, "", true)
}

func (m *Manager) TabFor(ctx context.Context, id string) (*Tab, error) {
	requester := userIDFromContext(ctx)
	if requester == "" && !m.requestOpenAccess(ctx) {
		return nil, ErrForbidden
	}
	return m.tab(id, requester, m.requestOpenAccess(ctx))
}

func (m *Manager) tab(id, requester string, openAccess bool) (*Tab, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tab := m.tabs[id]
	if tab == nil {
		return nil, ErrTabNotFound
	}
	if requester != "" || !openAccess {
		session := tab.session
		if session == nil {
			return nil, ErrForbidden
		}
		session.mu.Lock()
		allowed := sessionRequestAllowed(session, requester, openAccess)
		session.mu.Unlock()
		if !allowed {
			return nil, ErrForbidden
		}
	}
	return tab, nil
}

func (m *Manager) ListSessions() []SessionInfo {
	infos, _ := m.listSessions("", true)
	return infos
}

func (m *Manager) ListSessionsFor(ctx context.Context) ([]SessionInfo, error) {
	return m.listSessions(userIDFromContext(ctx), m.requestOpenAccess(ctx))
}

func (m *Manager) listSessions(requester string, openAccess bool) ([]SessionInfo, error) {
	if requester == "" && !openAccess {
		return nil, ErrForbidden
	}
	m.mu.Lock()
	sessions := make([]*Session, 0, len(m.sessions))
	for _, session := range m.sessions {
		if requester != "" {
			session.mu.Lock()
			allowed := sessionRequestAllowed(session, requester, openAccess)
			session.mu.Unlock()
			if !allowed {
				continue
			}
		}
		sessions = append(sessions, session)
	}
	m.mu.Unlock()
	infos := make([]SessionInfo, 0, len(sessions))
	for _, session := range sessions {
		infos = append(infos, session.Info())
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].ID < infos[j].ID })
	return infos, nil
}

func (m *Manager) ListTabs() []TabInfo {
	infos, _ := m.listTabs("", true)
	return infos
}

func (m *Manager) ListTabsFor(ctx context.Context) ([]TabInfo, error) {
	return m.listTabs(userIDFromContext(ctx), m.requestOpenAccess(ctx))
}

func (m *Manager) listTabs(requester string, openAccess bool) ([]TabInfo, error) {
	if requester == "" && !openAccess {
		return nil, ErrForbidden
	}
	m.mu.Lock()
	tabs := make([]*Tab, 0, len(m.tabs))
	for _, tab := range m.tabs {
		if requester != "" {
			session := tab.session
			if session == nil {
				continue
			}
			session.mu.Lock()
			allowed := sessionRequestAllowed(session, requester, openAccess)
			session.mu.Unlock()
			if !allowed {
				continue
			}
		}
		tabs = append(tabs, tab)
	}
	m.mu.Unlock()
	infos := make([]TabInfo, 0, len(tabs))
	for _, tab := range tabs {
		infos = append(infos, tab.listInfo())
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].ID < infos[j].ID })
	return infos, nil
}

func (m *Manager) DisconnectFor(ctx context.Context, id string) error {
	if _, err := m.SessionFor(ctx, id); err != nil {
		return err
	}
	return m.Disconnect(id)
}

func (m *Manager) StartReconnectFor(ctx context.Context, id string) error {
	if _, err := m.SessionFor(ctx, id); err != nil {
		return err
	}
	return m.StartReconnect(id)
}

func (m *Manager) ReconnectFor(ctx context.Context, id string) error {
	if _, err := m.SessionFor(ctx, id); err != nil {
		return err
	}
	return m.Reconnect(ctx, id)
}

func (m *Manager) TransportFor(ctx context.Context, id string) (base.Transport, error) {
	if _, err := m.SessionFor(ctx, id); err != nil {
		return nil, err
	}
	return m.Transport(ctx, id)
}

func (m *Manager) CurrentDialerFor(ctx context.Context, id string) (base.Dialer, error) {
	if _, err := m.SessionFor(ctx, id); err != nil {
		return nil, err
	}
	return m.CurrentDialer(ctx, id)
}

// Disconnect ends a session's connection. A session whose connection is
// already gone and that holds no terminal is removed instead: nothing is left
// to reconnect for, and a client that still wants the host connects again.
func (m *Manager) Disconnect(id string) error {
	if removed, err := m.removeDeadSession(id); removed {
		return err
	}
	return m.disconnect(id, nil)
}

// removeDeadSession reaps a Failed or Disconnected session once the records
// of durable terminals nobody watches are released, if no terminal remains.
func (m *Manager) removeDeadSession(id string) (bool, error) {
	m.mu.Lock()
	session := m.sessions[id]
	m.mu.Unlock()
	if session == nil {
		return false, nil
	}
	dead := func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return reconnectable(session.asset.Kind) && !session.closed && !session.reconnecting &&
			(session.status == StatusFailed || session.status == StatusDisconnected)
	}
	if !dead() {
		return false, nil
	}
	m.releaseUnwatchedDurables(session)
	session.mu.Lock()
	empty := len(session.tabs) == 0
	session.mu.Unlock()
	if !empty || !dead() {
		return false, nil
	}
	return true, m.reap(id)
}

func (m *Manager) disconnect(id string, expectedIdle *time.Time) error {
	m.mu.Lock()
	session := m.sessions[id]
	if session == nil {
		m.mu.Unlock()
		return nil
	}
	if !reconnectable(session.asset.Kind) {
		m.mu.Unlock()
		if expectedIdle == nil {
			return m.reap(id)
		}
		return m.reap(id, *expectedIdle)
	}
	m.mu.Unlock()
	var guard func(*Session) bool
	if expectedIdle != nil {
		guard = func(session *Session) bool {
			return session.status == StatusConnected && len(session.tabs) == 0 && session.idleSince.Equal(*expectedIdle)
		}
	}
	_, err := m.disconnectIf(id, guard)
	return err
}

// disconnectIf disconnects a reconnectable session when guard, checked under the session lock, still holds; a nil
// guard always holds. It reports whether this call disconnected the session.
func (m *Manager) disconnectIf(id string, guard func(*Session) bool) (bool, error) {
	m.mu.Lock()
	session := m.sessions[id]
	if session == nil || !reconnectable(session.asset.Kind) {
		m.mu.Unlock()
		return false, nil
	}
	session.mu.Lock()
	if guard != nil && !guard(session) {
		session.mu.Unlock()
		m.mu.Unlock()
		return false, nil
	}
	if session.closed || session.status == StatusDisconnected {
		session.mu.Unlock()
		m.mu.Unlock()
		return false, nil
	}
	session.status = StatusDisconnected
	session.closed = false
	session.generation++
	cancel := session.cancel
	transport := session.transport
	session.transport = nil
	session.finishConnectLocked(ErrDisconnected)
	session.finishReconnectLocked(ErrDisconnected)
	channels := session.detachChannelsLocked()
	if m.byAsset[session.assetOwnerKey()] == session.ID {
		delete(m.byAsset, session.assetOwnerKey())
	}
	disconnectedEvent := session.statusEventLocked(StatusDisconnected, nil)
	session.mu.Unlock()
	m.mu.Unlock()

	cancel()
	closeErr := closeChannels(channels)
	if transport != nil {
		// A failed close is surfaced instead of swallowed: the session still
		// completes the disconnect transition, but the caller (IPC, sweeps,
		// account cleanup) sees the real close result.
		closeErr = errors.Join(closeErr, m.closeTransport(transport))
	}
	m.emit(context.Background(), TopicSessionStatus, disconnectedEvent)
	m.transcriptEnded(session)
	m.releaseUnwatchedDurables(session)
	return true, closeErr
}

// AddSessionInUseProbe registers a check for sessions that something other than a terminal tab still uses.
func (m *Manager) AddSessionInUseProbe(probe func(sessionID string) bool) {
	if probe == nil {
		return
	}
	m.hookMu.Lock()
	m.inUseProbes = append(m.inUseProbes, probe)
	m.hookMu.Unlock()
}

// sessionInUse asks the registered probes; the caller holds no manager or session lock, since a probe may call back
// into the manager.
func (m *Manager) sessionInUse(id string) bool {
	m.hookMu.RLock()
	probes := append([]func(string) bool(nil), m.inUseProbes...)
	m.hookMu.RUnlock()
	for _, probe := range probes {
		if probe(id) {
			return true
		}
	}
	return false
}

// ReleaseIdleFor disconnects and removes a connected session its caller no longer uses, such as one whose last
// workspace was just closed. The session stays when a port forward or another probe still uses it. With keepDurable it
// also stays while it has any terminal tab, including terminals moved to the background, or while its host holds
// persistent terminals, which the connection keeps monitored. Without keepDurable it only stays while some client is
// attached to one of its terminals; background persistent terminals keep running on the host and are listed again by
// the next connection. A keepDurable release that finds the terminal component being installed or updated lets that
// finish and releases the session afterwards, unless the session is used again; without keepDurable the user asked to
// disconnect, so the deployment is canceled. It reports whether the session was released.
func (m *Manager) ReleaseIdleFor(ctx context.Context, id string, keepDurable bool) (bool, error) {
	if _, err := m.SessionFor(ctx, id); err != nil {
		return false, err
	}
	m.mu.Lock()
	session := m.sessions[id]
	m.mu.Unlock()
	if session == nil {
		return false, nil
	}
	return m.releaseIdle(ctx, session, keepDurable, nil)
}

// releaseIdle is ReleaseIdleFor after its authorization. request is nil for a new release and names the waiting one
// when releaseAfterHelperRun continues it. A keepDurable release asks the host before it disconnects, so it stays
// registered until then and gives up when the session was used again in between.
func (m *Manager) releaseIdle(ctx context.Context, session *Session, keepDurable bool, request *releaseRequest) (bool, error) {
	id := session.ID
	session.mu.Lock()
	if request == nil {
		request = new(releaseRequest)
		session.pendingRelease = request
	} else if session.pendingRelease != request {
		session.mu.Unlock()
		return false, nil
	}
	kind, status, tabs, idleSince := session.asset.Kind, session.status, len(session.tabs), session.idleSince
	transport := session.transport
	session.mu.Unlock()
	if !reconnectable(kind) || status != StatusConnected || m.sessionInUse(id) {
		return false, nil
	}
	var guard func(*Session) bool
	if keepDurable {
		if tabs != 0 || idleSince.IsZero() {
			return false, nil
		}
		if running := transport.helperRun(); running != nil {
			m.releaseAfterHelperRun(session, running, request)
			return false, nil
		}
		if m.holdsDurable(ctx, session) {
			return false, nil
		}
		guard = func(session *Session) bool {
			return session.pendingRelease == request && session.status == StatusConnected && len(session.tabs) == 0 && session.durableOpening == 0 &&
				session.idleSince.Equal(idleSince) && transport.helperRun() == nil
		}
	} else {
		guard = func(session *Session) bool {
			if session.status != StatusConnected {
				return false
			}
			for _, tab := range session.tabs {
				tab.mu.Lock()
				watched := tab.keptLocked()
				tab.mu.Unlock()
				if watched {
					return false
				}
			}
			return true
		}
	}
	released, err := m.disconnectIf(id, guard)
	if !released {
		return false, err
	}
	if _, removeErr := m.removeDeadSession(id); removeErr != nil {
		err = errors.Join(err, removeErr)
	}
	return true, err
}

// releaseRequest is one release that has not disconnected yet; its address tells requests apart, so it must not have size zero.
type releaseRequest struct{ _ byte }

// releaseAfterHelperRun releases session once running is closed, with every condition of a keepDurable release checked
// again then. A session that was used meanwhile is kept.
func (m *Manager) releaseAfterHelperRun(session *Session, running <-chan struct{}, request *releaseRequest) {
	m.startGoroutine(func() {
		select {
		case <-running:
		case <-m.ctx.Done():
			return
		}
		if _, err := m.releaseIdle(m.ctx, session, true, request); err != nil {
			m.logger.Warn("release after a helper deployment failed", "session", session.ID, "error", err)
		}
	})
}

// keepSession drops a release that has not disconnected yet, because the session is used again. It reports whether the
// session is still connected.
func (m *Manager) keepSession(session *Session) bool {
	session.mu.Lock()
	defer session.mu.Unlock()
	session.pendingRelease = nil
	return !session.closed && session.status == StatusConnected
}

// defaultHelperCleanupWait is how long a connection that is no longer wanted stays open for a canceled helper
// deployment to remove its install lock and partial files from the host.
const defaultHelperCleanupWait = 3 * time.Second

// closeTransport closes a connection whose session context the caller has already canceled. While a helper deployment
// still cleans up over a live connection, the close waits for it in the background and its error is only logged.
func (m *Manager) closeTransport(transport *transportHandle) error {
	running := transport.helperRun()
	if running == nil || !transport.IsAlive() {
		return transport.Close()
	}
	closeAfterCleanup := func() error {
		timer := time.NewTimer(m.helperCleanupWait)
		defer timer.Stop()
		select {
		case <-running:
		case <-timer.C:
			m.logger.Warn("helper deployment did not stop in time; its lock and partial files may stay on the host")
		}
		return transport.Close()
	}
	if m.startGoroutine(func() {
		if err := closeAfterCleanup(); err != nil {
			m.logger.Warn("close connection after canceled helper deployment failed", "error", err)
		}
	}) {
		return nil
	}
	return closeAfterCleanup()
}

// awaitHelperCleanup gives the canceled helper deployments of all sessions together helperCleanupWait to clean up.
func (m *Manager) awaitHelperCleanup() {
	m.mu.Lock()
	var running []<-chan struct{}
	for _, session := range m.sessions {
		session.mu.Lock()
		if transport := session.transport; transport != nil && transport.IsAlive() {
			if run := transport.helperRun(); run != nil {
				running = append(running, run)
			}
		}
		session.mu.Unlock()
	}
	m.mu.Unlock()
	timer := time.NewTimer(m.helperCleanupWait)
	defer timer.Stop()
	for _, run := range running {
		select {
		case <-run:
		case <-timer.C:
			return
		}
	}
}

func (s *Session) detachChannelsLocked() []*channelHandle {
	channels := make([]*channelHandle, 0, len(s.tabs))
	for _, tab := range s.tabs {
		tab.mu.Lock()
		tab.setGenerationLocked(s.generation)
		if tab.cancelPump != nil {
			tab.cancelPump()
		}
		if tab.channel != nil {
			tab.channel.abandon()
			channels = append(channels, tab.channel)
			tab.channel = nil
		}
		if tab.grid != nil {
			_ = tab.grid.Reattach(nil)
		}
		tab.mu.Unlock()
	}
	return channels
}

func closeChannels(channels []*channelHandle) error {
	var errs []error
	for _, channel := range channels {
		if err := channel.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) reap(id string, expectedIdle ...time.Time) error {
	m.mu.Lock()
	session := m.sessions[id]
	if session == nil {
		m.mu.Unlock()
		return nil
	}
	session.mu.Lock()
	retry := session.reapRetry
	if len(expectedIdle) > 0 && !retry && (session.status != StatusConnected || len(session.tabs) != 0 || !session.idleSince.Equal(expectedIdle[0])) {
		session.mu.Unlock()
		m.mu.Unlock()
		return nil
	}
	if session.closed && session.status == StatusDisconnected && !retry {
		session.mu.Unlock()
		m.mu.Unlock()
		return nil
	}
	cancel := session.cancel
	if !retry {
		session.closed = true
		session.status = StatusDisconnected
		session.generation++
		session.finishConnectLocked(ErrSessionClosed)
		session.finishReconnectLocked(ErrSessionClosed)
	}
	transport := session.transport
	tabs := make([]*Tab, 0, len(session.tabs))
	for _, tab := range session.tabs {
		tabs = append(tabs, tab)
	}
	session.mu.Unlock()
	m.mu.Unlock()

	if !retry {
		cancel()
	}
	if transport != nil {
		if err := transport.Close(); err != nil {
			session.mu.Lock()
			session.reapRetry = true
			session.mu.Unlock()
			return err
		}
	}
	remaining := len(tabs)
	completed := false
	var disconnectedEvent StatusEvent
	finish := func(tab *Tab) {
		m.mu.Lock()
		session.mu.Lock()
		if tab != nil {
			if m.tabs[tab.ID] == tab {
				delete(m.tabs, tab.ID)
				m.forgetAttention(tab)
				delete(m.throttleVersions, tab.ID)
				delete(m.throttleChannels, tab.ID)
			}
			delete(session.tabs, tab.ID)
			remaining--
		}
		if remaining == 0 && !completed && m.sessions[id] == session {
			session.transport = nil
			session.reapRetry = false
			delete(m.sessions, id)
			if m.byAsset[session.assetOwnerKey()] == session.ID {
				delete(m.byAsset, session.assetOwnerKey())
			}
			disconnectedEvent = session.statusEventLocked(StatusDisconnected, nil)
			completed = true
		}
		session.mu.Unlock()
		m.mu.Unlock()
	}
	for _, tab := range tabs {
		if err := m.closeTabResources(tab, true, func() { finish(tab) }); err != nil {
			session.mu.Lock()
			session.reapRetry = true
			session.mu.Unlock()
			return err
		}
	}
	if len(tabs) == 0 {
		finish(nil)
	}
	if !completed {
		return ErrStaleGeneration
	}
	m.emit(context.Background(), TopicSessionStatus, disconnectedEvent)
	m.transcriptEnded(session)
	return nil
}

func (m *Manager) SweepIdle(ctx context.Context) error {
	if m.idleTimeout < 0 {
		return nil
	}
	type candidate struct {
		id      string
		idle    time.Time
		session *Session
	}
	type remoteCandidate struct {
		id       string
		activity time.Time
	}
	now := m.now()
	m.mu.Lock()
	candidates := make([]candidate, 0)
	remoteCandidates := make([]remoteCandidate, 0)
	for _, session := range m.sessions {
		session.mu.Lock()
		if session.asset.Kind == KindRemote {
			// Remote shells have no "no tabs" idle form: idle means no feed connection, no subscribed watchers,
			// and a timeout since the last feed/management activity; if any condition fails, the shell is not reaped.
			if !session.closed && session.remoteFeeds == 0 && !session.remoteWatchingLocked() && !session.remoteActivity.IsZero() && now.Sub(session.remoteActivity) >= m.idleTimeout {
				remoteCandidates = append(remoteCandidates, remoteCandidate{id: session.ID, activity: session.remoteActivity})
			}
			session.mu.Unlock()
			continue
		}
		// A local session holds no network connection to give up, and it is not reconnectable: sweeping it would
		// remove it and show an open "This device" workspace as disconnected.
		if session.asset.Kind != KindLocal && session.status == StatusConnected && len(session.tabs) == 0 && !session.idleSince.IsZero() && now.Sub(session.idleSince) >= m.idleTimeout &&
			(session.transport == nil || session.transport.helperRun() == nil) {
			candidates = append(candidates, candidate{id: session.ID, idle: session.idleSince, session: session})
		}
		session.mu.Unlock()
	}
	m.mu.Unlock()
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.sessionInUse(candidate.id) || m.holdsDurable(ctx, candidate.session) {
			continue
		}
		if err := m.disconnect(candidate.id, &candidate.idle); err != nil && !errors.Is(err, ErrSessionNotFound) {
			return err
		}
	}
	for _, candidate := range remoteCandidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := m.reapRemote(candidate.id, candidate.activity); err != nil {
			return err
		}
	}
	return nil
}

// durableIdleCheckTimeout bounds the host query that decides whether an idle
// session still carries persistent terminals.
const durableIdleCheckTimeout = 5 * time.Second

// defaultDurableKillTimeout is how long a close waits for the host to end a durable process before it reports the
// helper as unreachable; the client then detaches the tab and the process stays in the background sessions.
const defaultDurableKillTimeout = 15 * time.Second

// holdsDurable reports whether the idle sweep must keep session connected
// because persistent terminals still live on its host. A persistent terminal
// outlives its tabs, so a session with no tab open is not unused; dropping the
// connection would only force a reconnect. A failed query keeps the session
// too: dead connections are the liveness heartbeat's job, not the sweep's.
// Sessions that never resolved a durable provider on this connection hold none.
func (m *Manager) holdsDurable(ctx context.Context, session *Session) bool {
	session.mu.Lock()
	generation, transport := session.generation, session.transport
	session.mu.Unlock()
	session.durableMu.Lock()
	provider := session.durableProvider
	current := provider != nil && session.durableGen == generation && session.durableTransport == transport
	session.durableMu.Unlock()
	if !current {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, durableIdleCheckTimeout)
	defer cancel()
	descriptors, err := provider.ListDurableDescriptors(ctx)
	return err != nil || len(descriptors) > 0
}

func (m *Manager) idleLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(m.sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			// Close failures on the disconnect path stay visible instead of
			// vanishing into the sweep: the session is already disconnected,
			// but a failed channel/transport close is logged for inspection.
			if err := m.SweepIdle(m.ctx); err != nil {
				m.logger.Warn("idle sweep disconnect failed", "error", err)
			}
		}
	}
}

func (m *Manager) Close() error {
	m.closeMu.Lock()
	defer m.closeMu.Unlock()
	if m.closeComplete {
		return m.closeErr
	}
	defer func() {
		if m.commandQueue != nil {
			m.commandQueue.Close()
		}
	}()
	m.mu.Lock()
	m.closed = true
	for channelID, timer := range m.slowKicks {
		timer.Stop()
		delete(m.slowKicks, channelID)
	}
	sessions := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		sessions = append(sessions, id)
	}
	m.mu.Unlock()
	m.cancel()
	m.awaitHelperCleanup()
	errs := make([]error, 0)
	for _, id := range sessions {
		if err := m.reap(id); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		m.closeErr = errors.Join(errs...)
		return m.closeErr
	}
	m.wg.Wait()
	if m.ownsBus {
		_ = m.bus.Close()
	}
	m.closeErr = nil
	m.closeComplete = true
	close(m.closeDone)
	return nil
}

func (m *Manager) startGoroutine(run func()) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		run()
	}()
	return true
}

func (m *Manager) onBackpressure(channelID string, queuedBytes int) {
	m.mu.Lock()
	tabID := m.channelTabs[channelID]
	if tabID == "" {
		m.mu.Unlock()
		return
	}
	set := m.throttleChannels[tabID]
	if set == nil {
		set = make(map[string]bool)
		m.throttleChannels[tabID] = set
	}
	set[channelID] = true
	m.throttleVersions[tabID]++
	version := m.throttleVersions[tabID]
	incarnation := m.channelIncarnations[channelID]
	if m.slowKicks[channelID] == nil {
		m.slowKicks[channelID] = time.AfterFunc(m.slowConsumerGrace, func() { m.kickSlowConsumer(channelID, incarnation) })
	}
	m.mu.Unlock()
	m.emit(context.Background(), TopicTerminalThrottled, ThrottleEvent{TabID: tabID, ChannelID: channelID, InflightBytes: queuedBytes, Version: version})
}

// kickSlowConsumer kicks a channel that still is not consuming after the backpressure grace expires: the recheck and the removal complete
// under the same m.mu (no recheck-drain race window); after producer.Close the client recovers via the existing reconnect +
// DiscardPending + replay path, and other subscribers' queues are unaffected. Channels that drained or detached during the grace
// are stopped by the recheck (no slowKicks entry or the backpressure mark already cleared).
func (m *Manager) kickSlowConsumer(channelID string, incarnation uint64) {
	currentIncarnation, closeChannel := m.captureChannelCloser(channelID)
	if currentIncarnation != incarnation {
		return
	}
	m.mu.Lock()
	if m.slowKicks[channelID] == nil {
		m.mu.Unlock()
		return
	}
	delete(m.slowKicks, channelID)
	tabID := m.channelTabs[channelID]
	if tabID == "" || !m.throttleChannels[tabID][channelID] {
		m.mu.Unlock()
		return
	}
	detached, cleanup := m.detachChannelLocked(channelID, incarnation, closeChannel)
	var resync ThrottleEvent
	if detached != "" {
		resync = m.resyncEventLocked(detached, channelID)
	}
	m.mu.Unlock()
	m.logger.Warn("slow terminal consumer kicked after backpressure grace", "channel", channelID, "tab", tabID, "grace", m.slowConsumerGrace)
	if detached != "" {
		m.emit(context.Background(), TopicTerminalThrottled, resync)
	}
	cleanup()
}

// resyncEventLocked builds the notice for a channel disconnected because it
// could not keep up. Its version is newer than the tab-level recovery the
// detach may emit, so clients keep the notice. Callers hold m.mu.
func (m *Manager) resyncEventLocked(tabID, channelID string) ThrottleEvent {
	m.throttleVersions[tabID]++
	return ThrottleEvent{TabID: tabID, ChannelID: channelID, Resync: true, Version: m.throttleVersions[tabID]}
}

func (m *Manager) onDrain(channelID string, queuedBytes int) {
	m.mu.Lock()
	tabID := m.channelTabs[channelID]
	if tabID == "" {
		m.mu.Unlock()
		return
	}
	recovered, version := m.clearThrottleChannelLocked(tabID, channelID)
	m.mu.Unlock()
	if recovered {
		m.emit(context.Background(), TopicTerminalThrottled, ThrottleEvent{TabID: tabID, ChannelID: channelID, InflightBytes: queuedBytes, Recovered: true, Version: version})
	}
}

func (m *Manager) clearThrottleChannelLocked(tabID, channelID string) (bool, uint64) {
	set := m.throttleChannels[tabID]
	if !set[channelID] {
		return false, 0
	}
	delete(set, channelID)
	if timer := m.slowKicks[channelID]; timer != nil {
		timer.Stop()
		delete(m.slowKicks, channelID)
	}
	if len(set) > 0 {
		return false, 0
	}
	m.throttleVersions[tabID]++
	return true, m.throttleVersions[tabID]
}

func (m *Manager) emit(ctx context.Context, topic string, payload any) {
	force := ctx != nil && ctx.Value(recordingControlMarker{}) == true
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	if topic == TopicTerminalControl {
		if event, ok := payload.(ControlEvent); ok {
			if len(event.PreviewViewers) > 0 {
				m.scheduleViewerSync(event.TabID)
			}
			m.queueRecordingControl(ctx, event, force)
			return
		}
	}
	if topic == TopicTerminalExit {
		if event, ok := payload.(ExitEvent); ok {
			m.attentionExited(event)
		}
	}
	if topic == TopicSessionStatus {
		if event, ok := payload.(StatusEvent); ok {
			m.logger.Debug("session status", "session", event.SessionID, "status", string(event.Status), "err_code", string(event.ErrorCode),
				"attempt", event.Attempt, "liveness", string(event.Liveness), "version", event.Version, "error", event.Error)
		}
	}
	ownerID, resourceID, closed := m.eventOwner(topic, payload)
	if ownerID != "" {
		ctx = ipc.WithEventOwner(ctx, ownerID)
	}
	if m.emitter == nil {
		return
	}
	_ = m.emitter.EmitSessionEvent(ctx, Event{Topic: topic, Payload: payload})
	if !closed || resourceID == "" {
		return
	}
	m.mu.Lock()
	switch topic {
	case TopicSessionStatus:
		delete(m.sessionOwners, resourceID)
	case TopicTerminalControl:
		delete(m.tabOwners, resourceID)
	}
	m.mu.Unlock()
}

func (m *Manager) eventOwner(topic string, payload any) (ownerID, resourceID string, closed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if topic == TopicSessionStatus {
		event, ok := payload.(StatusEvent)
		if !ok {
			return "", "", false
		}
		if session := m.sessions[event.SessionID]; session != nil {
			session.mu.Lock()
			ownerID = session.userID
			session.mu.Unlock()
			m.sessionOwners[event.SessionID] = ownerID
			return ownerID, event.SessionID, false
		}
		return m.sessionOwners[event.SessionID], event.SessionID, true
	}

	var tabID string
	switch event := payload.(type) {
	case ControlEvent:
		tabID = event.TabID
	case ExitEvent:
		tabID = event.TabID
	case ThrottleEvent:
		tabID = event.TabID
	default:
		return "", "", false
	}
	if tab := m.tabs[tabID]; tab != nil && tab.session != nil {
		tab.session.mu.Lock()
		ownerID = tab.session.userID
		tab.session.mu.Unlock()
		m.tabOwners[tabID] = ownerID
		return ownerID, tabID, false
	}
	return m.tabOwners[tabID], tabID, true
}
