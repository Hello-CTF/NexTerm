package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	core "github.com/Hello-CTF/NexTerm/internal/app"
	fleetserver "github.com/Hello-CTF/NexTerm/internal/fleet/server"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/realip"
	"github.com/Hello-CTF/NexTerm/internal/sharing"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/version"
)

const GatewayAuthHeader = syncservice.GatewayAuthHeader

// SettingStore is the minimal read/write subset of the setting table, injected by the wiring layer as *store.Store.
type SettingStore interface {
	SettingGet(ctx context.Context, key string) (string, bool, error)
	SettingSet(ctx context.Context, key, value string) error
	SettingSetManyDelete(ctx context.Context, values map[string]string, deleteKeys ...string) error
	SettingListPrefix(ctx context.Context, prefix string) (map[string]string, error)
}

// AuditFunc writes audit records; bridged by the wiring layer to store.AuditInsert.
type AuditFunc func(ctx context.Context, source, kind string, payload map[string]any) error

// AssetOwnerFunc looks up the owner user ID by asset ID (not restricted by the caller's owner scope),
// letting /ws/events filter sensitive events by ownership; bridged by the wiring layer to store.AssetOwnerID.
type AssetOwnerFunc func(ctx context.Context, assetID string) (string, error)

// DBHealthSource is the non-secret database metadata source exposed by /healthz.
type DBHealthSource interface {
	Backend() store.Backend
	DB() *sql.DB
}

type AccountConnectionCloser interface {
	CloseAccountSession(sessionID string) error
}

// AccountCleanupFunc receives only trusted owner, cleanup event, and revoked session IDs.
// A snapshot read failure is returned explicitly so the deferred (natural-expiry)
// path records the failure instead of treating it as a successful cleanup.
type AccountCleanupFunc func(ctx context.Context, ownerID, cleanupID string, sessionIDs ...string) error

// AccountCleanupPrepareFunc reserves an owner snapshot before revocation; commit and rollback are mutually exclusive.
// A snapshot read failure is returned explicitly so the caller aborts without
// committing an empty event and can retry with the same event id.
type AccountCleanupPrepareFunc func(ctx context.Context, ownerID, cleanupID string) (commit func(sessionIDs ...string), rollback func(), err error)

// AccountPurgeFunc stops the live server-side state an account owns (terminal sessions and tabs, port
// forwards) before an administrator deletes the account, so nothing keeps running or writing for it.
// Failures are returned so they stay visible; the deletion continues because the account is already
// disabled and every row it owns is removed afterwards.
type AccountPurgeFunc func(ctx context.Context, ownerID string) error

// AccountStopFunc ends everything that runs for an account outside its requests, deletes nothing and returns what it
// could not stop.
type AccountStopFunc func(ctx context.Context, ownerID string) error

type Config struct {
	Options    Options
	Dispatcher *ipc.Dispatcher
	// PeerDispatcher is the sync peer command surface (the three asset bundle commands), mounted to /sync/rpc and counted in health only in sync-only deployments.
	PeerDispatcher *ipc.Dispatcher
	Environment    ipc.Environment
	Accounts       *account.Accounts
	SyncObjects    http.Handler
	GatewayAuthKey string
	Events         *EventBroker
	Channels       ChannelBinder
	ChannelStats   ChannelStatsFunc
	Blobs          *BlobStore
	Settings       SettingStore
	AuditFunc      AuditFunc
	AssetOwnerFunc AssetOwnerFunc
	Static         http.Handler
	Vault          Vault
	VaultStatus    func(context.Context) (any, error)
	Retention      *RetentionConfig
	Fleet          *fleetserver.Service
	// Previews together with Spectator enables remote previews (public preview links): management endpoints
	// are mounted under the account routes, and the public data plane is GET /share/preview/{token}. If Spectator also
	// implements RemoteSessionRegistry (the *session.Manager injected in production does), the
	// /share/remote-sessions remote session shell management surface is additionally mounted.
	Previews  *sharing.Service
	Spectator PreviewSpectator
	// DeviceTerminals lets device preview links be served from a durable device terminal the server holds itself
	// (preview_device.go); nil keeps every desktop link on the relay.
	DeviceTerminals    DeviceTerminalHolder
	DB                 DBHealthSource
	AccountConnections AccountConnectionCloser
	// RemoteDesktop mounts GET /ws/remotedesktop when set.
	RemoteDesktop         RemoteDesktopServer
	AccountCleanup        AccountCleanupFunc
	AccountCleanupPrepare AccountCleanupPrepareFunc
	// AccountPurge stops an account's live server-side state when an administrator deletes it; nil skips it.
	AccountPurge AccountPurgeFunc
	// AccountStop ends what runs for an account in the background; StopAccount calls it.
	AccountStop AccountStopFunc
	// WorkspaceShared are the files of the data directory that hold entries of many accounts, by their name. What an
	// encrypted account left in them is deleted through these.
	WorkspaceShared map[string]syncservice.E2EEWorkspaceShared
	// MCP is served at /mcp when the server has accounts and is not sync-only; nil serves no MCP endpoint.
	MCP MCPService
	// ForwardTargetsChanged is called after the administrator changes the remote forward target settings; nil
	// skips it.
	ForwardTargetsChanged func()
	// EgressTargetsChanged is called after the administrator changes the outbound connection settings, the shared
	// list of refused addresses included, so new connections read them at once; nil skips it.
	EgressTargetsChanged func()
	Version              string
	MaxRPCBytes          int64
	Logger               *slog.Logger
	WebSocket            WebSocketConfig
}

type Server struct {
	options               Options
	realIP                realip.Resolver
	dispatcher            *ipc.Dispatcher
	peerDispatcher        *ipc.Dispatcher
	environment           ipc.Environment
	accounts              *account.Accounts
	forwardTargetsChanged func()
	egressTargetsChanged  func()
	accountThrottle       accountThrottles
	mfaTickets            *mfaTicketStore
	mfaLock               *mfaLockout
	gatewayAuthKey        string
	authRequired          bool
	events                *EventBroker
	channels              ChannelBinder
	channelStats          ChannelStatsFunc
	version               string
	vaultStatus           func(context.Context) (any, error)
	retention             *RetentionConfig
	handler               http.Handler
	logger                *slog.Logger
	sockets               socketTracker
	ownerCalls            ownerCalls
	closeOnce             sync.Once
	closeErr              error
	webSocket             WebSocketConfig
	preferences           *account.Preferences
	audit                 AuditFunc
	// loginFailureAudit bounds the login failure records written to audit.
	loginFailureAudit *loginFailureAuditor
	assetOwner        AssetOwnerFunc
	fleet             *fleetserver.Service
	previews          *sharing.Service
	spectator         PreviewSpectator
	// remoteSessions is obtained by asserting Spectator (the same instance); when non-nil, remote session shell endpoints are mounted.
	remoteSessions RemoteSessionRegistry
	// remoteRelay is set when the remote session registry can also relay viewer control to an input-capable
	// feeder (remote_relay.go); relays holds those shells' feeds and viewers.
	remoteRelay RemoteRelayRegistry
	relays      remoteRelays
	// remoteFeedReleaseHook, nil outside tests, runs when a feed handler is about to release the shell's feed slot,
	// after the feeder has already seen its connection close.
	remoteFeedReleaseHook atomic.Pointer[func(tabID string)]
	// deviceTerminals and deviceHolds serve device preview links; stopSweep ends the hold sweep.
	deviceTerminals DeviceTerminalHolder
	deviceHolds     deviceHolds
	stopSweep       context.CancelFunc
	// stopBlobSweep ends the staged blob expiry sweeper and waits for it.
	stopBlobSweep  func()
	previewResolve *account.LoginThrottle
	// previewRevalidateInterval is the authorization recheck interval for preview connections; tests may lower it.
	previewRevalidateInterval time.Duration
	// previewNameInterval throttles a preview viewer's display-name changes; tests may lower it.
	previewNameInterval time.Duration
	// accountSocketRevalidateNanos is how often (nanoseconds, 0 for the default) account WebSockets recheck their login session; tests may lower it.
	accountSocketRevalidateNanos atomic.Int64
	// sessionRecheck merges the periodic rechecks of the sockets of one login session; sessionCheckFn replaces the
	// account lookup (nil uses Accounts.CheckSession) and is set by tests before sockets open.
	sessionRecheck        sessionRechecker
	sessionCheckFn        func(context.Context, string) (*account.Identity, error)
	db                    DBHealthSource
	accountConnections    AccountConnectionCloser
	remoteDesktop         RemoteDesktopServer
	accountCleanup        AccountCleanupFunc
	accountCleanupPrepare AccountCleanupPrepareFunc
	accountPurge          AccountPurgeFunc
	accountStop           AccountStopFunc
	// stopWait is defaultStopWait outside tests.
	stopWait time.Duration
	// mcp is the mounted MCP endpoint; nil without one.
	mcp MCPService
	// blobStore is the staging store mounted under /files/blob, purged per owner when an account is deleted.
	blobStore                 *BlobStore
	workspaceShared           map[string]syncservice.E2EEWorkspaceShared
	accountRevocationMu       *sync.Mutex
	revokeUserSessions        func(context.Context, string, string, ...func() error) ([]string, error)
	accountExecutionAdmission func(context.Context, string, *account.Identity, func() error) error

	metrics *serverMetrics

	readGate func()

	// stopTranscriptSweep ends the transcript share ciphertext sweeper.
	stopTranscriptSweep func()
}

type accountThrottles struct {
	// login is keyed by username and client address; loginIP and loginUser
	// bound attempts per address across usernames and per username across
	// addresses.
	login     *account.LoginThrottle
	loginIP   *account.LoginThrottle
	loginUser *account.LoginThrottle
	// recovery and recoveryIP bound the password resets with a recovery or account key in the same way.
	recovery   *account.LoginThrottle
	recoveryIP *account.LoginThrottle
	init       *account.LoginThrottle
	register   *account.LoginThrottle
	mfa        *account.LoginThrottle
	// confirm bounds the passwords a signed-in account confirms, for example to change its encryption.
	confirm *account.LoginThrottle
	// approvalSession and approvalAccount bound the device approval requests one session and one account can open.
	approvalSession, approvalAccount *account.LoginThrottle
	// mcpBearer bounds MCP requests per client address whose bearer secret opens no token.
	mcpBearer *account.LoginThrottle
	// mcpBad remembers secrets that opened no token, so a throttled address repeating one costs no database lookup.
	mcpBad mcpBadSecrets
}

// HealthSummary is the payload every caller may read.
type HealthSummary = core.HealthSummary

type Health struct {
	OK               bool             `json:"ok"`
	Service          string           `json:"service"`
	Version          string           `json:"version"`
	SyncOnly         bool             `json:"syncOnly"`
	Commands         int              `json:"commands"`
	EventSubscribers int              `json:"eventSubscribers"`
	LiveChannels     int              `json:"liveChannels"`
	PendingChannels  int              `json:"pendingChannels"`
	WebRoot          *string          `json:"webRoot"`
	Vault            any              `json:"vault"`
	Retention        *RetentionHealth `json:"retention"`
	DB               *DBHealth        `json:"db,omitempty"`
}

// DBHealth is the non-secret database metadata exposed by /healthz: backend name, ping latency, and connection pool counts.
type DBHealth struct {
	Backend string       `json:"backend"`
	PingOK  bool         `json:"pingOk"`
	PingMS  int64        `json:"pingMs"`
	Pool    *DBPoolStats `json:"pool,omitempty"`
}

type DBPoolStats struct {
	OpenConnections int   `json:"openConnections"`
	InUse           int   `json:"inUse"`
	Idle            int   `json:"idle"`
	WaitCount       int64 `json:"waitCount"`
}

func New(config Config) (*Server, error) {
	trustedProxyCIDRs := make([]netip.Prefix, 0, len(config.Options.TrustedProxyCIDRs))
	for _, raw := range config.Options.TrustedProxyCIDRs {
		prefix, err := netip.ParsePrefix(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy CIDR %q: %w", raw, err)
		}
		trustedProxyCIDRs = append(trustedProxyCIDRs, prefix.Masked())
	}
	if config.Dispatcher == nil {
		return nil, fmt.Errorf("RPC dispatcher is required")
	}
	if config.AccountCleanup != nil && config.AccountCleanupPrepare == nil {
		return nil, fmt.Errorf("account cleanup preparation is required when account cleanup is configured")
	}
	if config.SyncObjects == nil && config.Accounts == nil {
		return nil, fmt.Errorf("sync object handler or account service is required")
	}
	authMode := config.Options.Auth
	if authMode == "" {
		authMode = AuthLoopback
	}
	switch authMode {
	case AuthOn, AuthLoopback, AuthPlatform, AuthOff:
	default:
		return nil, fmt.Errorf("invalid auth mode %q", authMode)
	}
	// In platform mode the only admission credential is the gateway-injected request header; without a configured key every request would be rejected,
	// so failing at startup beats a silent lockout.
	if authMode == AuthPlatform && config.GatewayAuthKey == "" {
		return nil, fmt.Errorf("auth mode %q requires a gateway key (NEXTERM_GATEWAY_AUTH); without it no request can be admitted", AuthPlatform)
	}
	config.Options.Auth = authMode
	authRequired := false
	switch authMode {
	case AuthPlatform:
		// Platform mode does not distinguish syncOnly: the gate is on the gateway, not on the listen address.
		authRequired = true
	default:
		if !config.Options.SyncOnly {
			switch authMode {
			case AuthOn:
				authRequired = true
			case AuthLoopback:
				authRequired = !core.LoopbackListen(config.Options.Listen)
			}
		}
	}
	if authRequired && config.Accounts == nil {
		if authMode == AuthOn {
			return nil, fmt.Errorf("account service is required when auth mode is %q", AuthOn)
		}
		return nil, fmt.Errorf("account service is required when listening on a non-loopback address")
	}
	if err := core.ValidateListenAddress(config.Options.Listen); config.Options.Listen != "" && err != nil {
		return nil, err
	}
	if !config.Options.SyncOnly && config.Channels == nil {
		return nil, fmt.Errorf("channel binder is required in full server mode")
	}
	if config.Retention != nil && config.Retention.Enabled && config.Retention.Status == nil {
		return nil, fmt.Errorf("enabled retention requires a status provider")
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	if config.Events == nil {
		config.Events = NewEventBroker()
	}
	if config.Events.OnSlowSubscriber == nil {
		config.Events.OnSlowSubscriber = func() {
			config.Logger.Warn("event subscriber dropped: client could not keep up")
		}
	}
	if config.Version == "" {
		config.Version = version.Version
	}
	if config.MaxRPCBytes == 0 {
		config.MaxRPCBytes = ipc.DefaultMaxRPCBytes
	}
	if config.VaultStatus == nil && config.Vault != nil {
		config.VaultStatus = func(context.Context) (any, error) {
			return config.Vault.Status(), nil
		}
	}
	// Only same-origin requests are admitted unless origins are listed: a
	// credentialed cross-origin default would let any local page drive the API.
	config.Options.AllowedOrigins = append([]string(nil), config.Options.AllowedOrigins...)

	s := &Server{
		options: config.Options, realIP: realip.NewResolver(trustedProxyCIDRs, config.Options.TrustForwardedFor), dispatcher: config.Dispatcher, peerDispatcher: config.PeerDispatcher, environment: config.Environment,
		accounts:              config.Accounts,
		forwardTargetsChanged: config.ForwardTargetsChanged,
		egressTargetsChanged:  config.EgressTargetsChanged,
		accountThrottle: accountThrottles{
			login:           account.NewLoginThrottleWithPolicy(account.LoginThrottlePolicy),
			loginIP:         account.NewLoginThrottleWithPolicy(account.LoginIPThrottlePolicy),
			loginUser:       account.NewLoginThrottleWithPolicy(account.LoginUserThrottlePolicy),
			recovery:        account.NewLoginThrottleWithPolicy(account.ConfirmThrottlePolicy),
			recoveryIP:      account.NewLoginThrottleWithPolicy(account.LoginIPThrottlePolicy),
			init:            account.NewLoginThrottle(),
			register:        account.NewLoginThrottle(),
			mfa:             account.NewLoginThrottle(),
			confirm:         account.NewLoginThrottleWithPolicy(account.ConfirmThrottlePolicy),
			mcpBearer:       account.NewLoginThrottleWithPolicy(account.LoginIPThrottlePolicy),
			approvalSession: account.NewLoginThrottleWithPolicy(approvalSessionPolicy),
			approvalAccount: account.NewLoginThrottleWithPolicy(approvalAccountPolicy),
		},
		mfaTickets:        newMFATicketStore(),
		mfaLock:           newMFALockout(),
		loginFailureAudit: newLoginFailureAuditor(),
		gatewayAuthKey:    config.GatewayAuthKey, authRequired: authRequired,
		events: config.Events, channels: config.Channels,
		channelStats: config.ChannelStats, version: config.Version, vaultStatus: config.VaultStatus,
		retention: config.Retention, logger: config.Logger, webSocket: config.WebSocket.withDefaults(),
		audit: config.AuditFunc, fleet: config.Fleet, assetOwner: config.AssetOwnerFunc,
		previews: config.Previews, spectator: config.Spectator, deviceTerminals: config.DeviceTerminals,
		previewResolve:            account.NewLoginThrottle(),
		previewRevalidateInterval: defaultPreviewRevalidateInterval,
		previewNameInterval:       previewNameInterval,
		db:                        config.DB,
		accountConnections:        config.AccountConnections,
		remoteDesktop:             config.RemoteDesktop,
		accountCleanup:            config.AccountCleanup,
		accountCleanupPrepare:     config.AccountCleanupPrepare,
		accountPurge:              config.AccountPurge,
		accountStop:               config.AccountStop,
		stopWait:                  defaultStopWait,
		metrics:                   newServerMetrics(),
	}
	if config.Accounts != nil {
		s.revokeUserSessions = config.Accounts.RevokeUserSessionsWithIDs
		// The revocation boundary is shared with the account layer so fleet-side
		// revocations bump the same epoch inside the same critical section.
		s.accountRevocationMu = config.Accounts.RevocationMu()
	} else {
		s.accountRevocationMu = &sync.Mutex{}
	}
	s.accountExecutionAdmission = s.admitAccountExecution
	if s.environment.Events == nil {
		s.environment.Events = s.events
	}
	if remote, ok := config.Spectator.(RemoteSessionRegistry); ok {
		s.remoteSessions = remote
		if relay, ok := config.Spectator.(RemoteRelayRegistry); ok {
			s.remoteRelay = relay
		}
	}
	if config.Settings != nil {
		s.preferences = account.NewPreferences(config.Settings)
	}
	if s.deviceTerminals != nil && s.previews != nil && s.spectator != nil {
		sweepCtx, stop := context.WithCancel(context.Background())
		swept := make(chan struct{})
		s.stopSweep = func() {
			stop()
			<-swept
		}
		go func() {
			defer close(swept)
			s.sweepDeviceHolds(sweepCtx)
		}()
	}

	if s.transcriptSharesEnabled() {
		s.stopTranscriptSweep = s.startTranscriptSweep()
	}

	s.handler = s.metrics.countRequests(s.transportGuard(captureRoute(s.encryptedGate(s.routes(config)))))
	// routes resolved the staging store; expire its abandoned uploads.
	if s.blobStore != nil && !s.options.SyncOnly {
		sweepCtx, stop := context.WithCancel(context.Background())
		swept := make(chan struct{})
		blobs := s.blobStore
		s.stopBlobSweep = func() {
			stop()
			<-swept
		}
		go func() {
			defer close(swept)
			blobs.RunSweeper(sweepCtx)
		}()
	}
	if s.options.AccessLog {
		s.handler = withAccessLog(s.logger, s.realIP.ClientIP, s.handler)
	}
	return s, nil
}

func (s *Server) routes(config Config) *routeMux {
	mux := newRouteMux()
	mux.HandleFunc("GET /healthz", s.serveHealth)
	mux.HandleFunc("GET /livez", s.serveLive)
	s.mountAccountRoutes(mux)
	if config.SyncObjects != nil && s.accounts != nil {
		inject := func(next http.Handler) http.Handler {
			return compressResponses(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				identity := accountIdentityFrom(r.Context())
				if identity == nil {
					writeAccountError(w, http.StatusUnauthorized, ipc.NewError(ipc.CodeForbidden, sessionReloginMessage))
					return
				}
				ctx := syncservice.WithUserID(r.Context(), identity.UserID)
				ctx = syncservice.WithE2EESession(ctx, syncservice.E2EESession{ID: identity.SessionID, Committed: func(change syncservice.E2EEMembership) {
					s.membershipChanged(r, identity, change)
				}, Switch: s.switchAuthority(r, identity)})
				next.ServeHTTP(w, r.WithContext(ctx))
			}))
		}
		mux.Handle("POST /sync/v2/push", s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(inject(config.SyncObjects)))))
		mux.Handle("POST /sync/v2/delete", s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(inject(config.SyncObjects)))))
		mux.Handle("POST /sync/v2/pull", s.accountGuard(s.requireAccountSession(inject(config.SyncObjects))))
		mux.Handle("POST /sync/v2/ids", s.accountGuard(s.requireAccountSession(inject(config.SyncObjects))))
		mux.Handle("POST /sync/v2/wait", s.accountGuard(s.requireAccountSession(inject(config.SyncObjects))))
		mux.Handle("POST /sync/e2ee/commit", s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(inject(config.SyncObjects)))))
		mux.Handle("POST /sync/e2ee/session", s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(s.requireNativeSession(inject(config.SyncObjects))))))
		s.mountSwitchRoutes(mux, inject(config.SyncObjects))
		mux.Handle("POST /sync/e2ee/state", s.accountGuard(s.requireAccountSession(inject(config.SyncObjects))))
		mux.Handle("POST /sync/e2ee/ids", s.accountGuard(s.requireAccountSession(inject(config.SyncObjects))))
		mux.Handle("POST /sync/e2ee/pull", s.accountGuard(s.requireAccountSession(inject(config.SyncObjects))))
		mux.Handle("POST /sync/e2ee/wait", s.accountGuard(s.requireAccountSession(inject(config.SyncObjects))))
	}
	if s.options.SyncOnly {
		// Peer sync RPC surface: only the digest/export/import three commands, under the same session and CSRF checks as the account RPC;
		// Host and Origin boundaries are uniformly enforced by transportGuard. The full build does not mount this surface (/rpc already has the three commands).
		if config.PeerDispatcher != nil && s.accounts != nil {
			peerRPC := ipc.NewRPCHandler(config.PeerDispatcher, s.environment)
			peerRPC.MaxBytes = config.MaxRPCBytes
			mux.Handle("POST /sync/rpc", s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(peerRPC))))
		}
		return mux
	}

	staticHandler := config.Static
	if staticHandler == nil && s.options.WebRoot != "" {
		staticHandler = newStaticHandler(s.options.WebRoot, s.options.Auth != AuthPlatform)
	}

	if s.fleet != nil {
		s.fleet.Mount(mux)
	}
	s.mountMCP(mux, config.MCP)
	if !s.options.SyncOnly && s.previews != nil && s.spectator != nil {
		// Remote preview's public data plane: a plain GET shares the same static entry as the app shell,
		// only the WS upgrade goes through token checks; read-only/writable is decided by the link permission.
		mux.HandleFunc("GET /share/preview/{token}", s.serveSharePreview(staticHandler))
	}
	s.mountTranscriptReplayRoutes(mux, staticHandler)

	rpcHandler := ipc.NewRPCHandler(s.dispatcher, s.environment)
	rpcHandler.MaxBytes = config.MaxRPCBytes
	mux.Handle("POST /rpc", compressResponses(s.requireAuth(rpcHandler)))
	mux.HandleFunc("GET /ws/events", s.serveEvents)
	mux.HandleFunc("GET /ws/channel/{id}", s.serveChannel)
	if s.remoteDesktop != nil {
		mux.HandleFunc("GET /ws/remotedesktop", s.serveRemoteDesktop)
	}

	blobs := config.Blobs
	if blobs == nil && s.options.DataDir != "" {
		blobs = NewBlobStore(s.options.DataDir, s.logger)
	}
	s.blobStore = blobs
	s.workspaceShared = config.WorkspaceShared
	if blobs != nil {
		// When any identity-less admission path exists (auth=off/loopback listen/gateway), the ownership concept does not hold,
		// and staged blobs allow ownerless entries; owner equality is kept only when every admitted request carries an account session identity.
		blobs.openAccess = !(s.authRequired && s.accounts != nil && s.gatewayAuthKey == "")
		mux.Handle("POST /files/blob", s.requireAuth(http.HandlerFunc(blobs.Stage)))
		// Not compressed: a gzip stream has no Content-Length, which would break download progress and Range.
		mux.Handle("GET /files/blob", s.requireAuth(http.HandlerFunc(blobs.Download)))
		mux.Handle("DELETE /files/blob", s.requireAuth(http.HandlerFunc(blobs.Delete)))
		mux.Handle("POST /files/blob/reserve", s.requireAuth(http.HandlerFunc(blobs.Reserve)))
	}
	if staticHandler != nil {
		mux.Handle("/", staticHandler)
	}
	return mux
}

func writeRPCError(w http.ResponseWriter, status int, err *ipc.Error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ipc.Failure(err))
}

// serveLive answers liveness without touching the database or the vault, so a
// supervisor can tell a hung process from a dependency outage.
func (s *Server) serveLive(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(HealthSummary{OK: true, Service: "nexterm-server", Version: s.version})
}

// serveHealth is the readiness probe: 503 when the database ping fails or a
// required vault is locked. Only loopback callers and superadmin sessions see
// the detailed payload; everyone else gets HealthSummary.
func (s *Server) serveHealth(w http.ResponseWriter, r *http.Request) {
	ready := true
	var vaultStatus any
	if s.vaultStatus != nil {
		status, err := s.vaultStatus(r.Context())
		if err != nil {
			s.logger.Warn("vault status unavailable", "error", err)
		} else {
			vaultStatus = status
		}
	}
	if s.options.RequireVault && !core.VaultUnlocked(vaultStatus) {
		ready = false
	}
	var dbHealth *DBHealth
	if s.db != nil {
		pingCtx, pingCancel := context.WithTimeout(r.Context(), 2*time.Second)
		pingStart := time.Now()
		pingErr := s.db.DB().PingContext(pingCtx)
		pingCancel()
		stats := s.db.DB().Stats()
		dbHealth = &DBHealth{
			Backend: string(s.db.Backend()),
			PingOK:  pingErr == nil,
			PingMS:  time.Since(pingStart).Milliseconds(),
			Pool: &DBPoolStats{
				OpenConnections: stats.OpenConnections,
				InUse:           stats.InUse,
				Idle:            stats.Idle,
				WaitCount:       stats.WaitCount,
			},
		}
		if pingErr != nil {
			ready = false
			s.logger.Warn("database ping failed", "error", pingErr)
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	status := http.StatusOK
	if !ready {
		status = http.StatusServiceUnavailable
	}
	if !s.healthDetailAllowed(r) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(HealthSummary{OK: ready, Service: "nexterm-server", Version: s.version})
		return
	}
	var retention *RetentionHealth
	if s.retention != nil {
		status, err := s.retention.health(r.Context())
		retention = status
		if err != nil {
			s.logger.Warn("retention status unavailable", "error", err)
		}
	}
	var webRoot *string
	if !s.options.SyncOnly && s.options.WebRoot != "" {
		webRoot = &s.options.WebRoot
	}
	channelStats := ChannelStats{}
	if s.channelStats != nil {
		channelStats = s.channelStats()
	}
	commands := s.dispatcher.Len()
	if s.options.SyncOnly {
		// sync-only mounts only the peer command surface, and health truthfully reports its real command count (0 when not mounted).
		commands = 0
		if s.peerDispatcher != nil && s.accounts != nil {
			commands = s.peerDispatcher.Len()
		}
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Health{
		OK: ready, Service: "nexterm-server", Version: s.version, SyncOnly: s.options.SyncOnly,
		Commands: commands, EventSubscribers: s.events.SubscriberCount(),
		LiveChannels: channelStats.LiveChannels, PendingChannels: channelStats.PendingChannels,
		WebRoot: webRoot, Vault: vaultStatus, Retention: retention, DB: dbHealth,
	})
}

// healthDetailAllowed admits a loopback caller (directly, or through trusted
// proxies whose forwarded chain resolves to loopback) or a superadmin session.
// A forwarding header from an untrusted loopback peer means a local reverse
// proxy relayed a remote caller, so it does not count as loopback.
func (s *Server) healthDetailAllowed(r *http.Request) bool {
	if s.loopbackCaller(r) {
		return true
	}
	if s.accounts == nil {
		return false
	}
	token, ok := sessionCookie(r)
	if !ok {
		return false
	}
	// CheckSession is read-only: polling /healthz must neither keep a session alive nor write to the database.
	identity, err := s.accounts.CheckSession(r.Context(), token)
	return err == nil && identity.Role == account.RoleSuperadmin
}

func (s *Server) loopbackCaller(r *http.Request) bool {
	resolved, err := netip.ParseAddr(clientIP(r))
	if err != nil || !resolved.Unmap().IsLoopback() {
		return false
	}
	forwarded := r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Real-IP") != ""
	if !forwarded {
		return true
	}
	// Only X-Forwarded-For is resolved through trusted proxies, so the loopback result must come from it.
	peer, err := netip.ParseAddr(realip.RemoteHost(r))
	return err == nil && s.options.TrustForwardedFor && s.realIP.Trusted(peer) && r.Header.Get("X-Forwarded-For") != ""
}

func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) Events() *EventBroker { return s.events }

func (s *Server) Close() error {
	return s.CloseContext(context.Background())
}

func (s *Server) CloseContext(ctx context.Context) error {
	s.closeOnce.Do(func() {
		if s.stopSweep != nil {
			s.stopSweep()
		}
		if s.stopBlobSweep != nil {
			s.stopBlobSweep()
		}
		if s.stopTranscriptSweep != nil {
			s.stopTranscriptSweep()
		}
		s.closeDeviceHolds()
		var fleetErr error
		if s.fleet != nil {
			fleetErr = s.fleet.Close()
		}
		// Sockets close first so event streams end with the going-away frame instead of a dropped connection.
		socketsErr := s.sockets.closeAndWait(ctx)
		s.closeErr = errors.Join(s.events.Close(), socketsErr, fleetErr)
	})
	return s.closeErr
}

func confirmedAccountSessionInvalid(err error) bool {
	var appErr *ipc.Error
	return errors.As(err, &appErr) && appErr.Code == ipc.CodeForbidden
}
