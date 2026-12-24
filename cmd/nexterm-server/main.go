//go:debug tracebacklabels=0
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	// Browser viewers report IANA zones (transcript text timestamps); server hosts such as minimal containers may ship no
	// zone database.
	_ "time/tzdata"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	core "github.com/Hello-CTF/NexTerm/internal/app"
	production "github.com/Hello-CTF/NexTerm/internal/app/production"
	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/deviceproto"
	"github.com/Hello-CTF/NexTerm/internal/diagcapture"
	fleetagent "github.com/Hello-CTF/NexTerm/internal/fleet/agent"
	"github.com/Hello-CTF/NexTerm/internal/fleet/agent/purpose"
	fleetserver "github.com/Hello-CTF/NexTerm/internal/fleet/server"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver/mcphttp"
	"github.com/Hello-CTF/NexTerm/internal/metrics"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/p2p/agentside"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/pprof"
	"github.com/Hello-CTF/NexTerm/internal/remotedesktop"
	"github.com/Hello-CTF/NexTerm/internal/server"
	"github.com/Hello-CTF/NexTerm/internal/sharing"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/version"
)

// captureStopTimeout bounds the last files of a diagnostic recording; the checkpoint of the last minute stays otherwise.
const captureStopTimeout = 5 * time.Second

func init() {
	fleetagent.PurposeHandlerWirer = func(r *fleetagent.Runtime) {
		dial := purpose.BridgeDialerFunc(r.DialPurposeBridge)
		hub := purpose.NewListenHub()
		files := purpose.NewFileServer(dial)
		r.RegisterPurposeHandler(deviceproto.PurposeFile, files.Serve)
		r.RegisterPurposeHandler(deviceproto.PurposeFileMux, files.ServeMux)
		r.RegisterPurposeHandler(deviceproto.PurposeForward, purpose.NewDialServer(dial).Serve)
		r.RegisterPurposeHandler(deviceproto.PurposeListen, purpose.NewListenServer(dial, hub).Serve)
		r.RegisterPurposeHandler(deviceproto.PurposeAccept, purpose.NewAcceptServer(dial, hub).Serve)
		agentside.Install(r, agentside.Options{})
	}
}

func startupContextForAuth(ctx context.Context, auth, listen string) context.Context {
	if auth == core.AuthOff || auth == core.AuthLoopback && core.LoopbackListen(listen) {
		return owner.WithOpenAccess(ctx)
	}
	return ctx
}

const serverUsageSupplement = `
Server subcommands:
  healthcheck   Probe a running server's /healthz; exit 0 when ready, 1 otherwise
                (see "nexterm-server healthcheck --help")

Health endpoints:
  GET /livez    Liveness: answers 200 while the process serves HTTP, no database access
  GET /healthz  Readiness: 503 when the database ping fails, or when --require-vault is
                set and the vault is locked. Callers that are not on loopback (directly
                or through NEXTERM_TRUSTED_PROXY_CIDRS) and hold no superadmin session
                see only ok, service and version
`

func main() {
	os.Exit(run(os.Args[1:]))
}

// allowedOrigins reads the public domain names of this instance and adds them
// to the same-origin allowlist (comma-separated).
//
// Behind a reverse proxy the gateway rewrites Host to the upstream address
// (observed: nexterm-server:8080), while browser requests carry an Origin with
// the public domain; the upstream same-origin check only compares r.Host, so
// the whole site is judged cross-origin and even the entry JS is blocked
// (blank page). Here the domains are handed to server.Options.AllowedOrigins,
// which feeds both transportGuard and the WebSocket OriginPatterns, so one
// setting takes effect on both paths.
//
// When unset only same-origin requests are admitted. A browser frontend served
// from another origin, such as the Vite dev server, must be listed explicitly
// (NEXTERM_ALLOWED_ORIGINS=http://localhost:1420).
func allowedOrigins() []string {
	var origins []string
	for _, item := range strings.Split(os.Getenv("NEXTERM_ALLOWED_ORIGINS"), ",") {
		if item = strings.TrimSpace(item); item != "" {
			origins = append(origins, item)
		}
	}
	return origins
}

func trustedProxyCIDRs() []string {
	var cidrs []string
	for _, item := range strings.Split(os.Getenv("NEXTERM_TRUSTED_PROXY_CIDRS"), ",") {
		if item = strings.TrimSpace(item); item != "" {
			cidrs = append(cidrs, item)
		}
	}
	return cidrs
}

// trustForwardedFor reads NEXTERM_TRUST_FORWARDED_FOR as a boolean; an unrecognized value fails startup instead of
// silently leaving X-Forwarded-For untrusted.
func trustForwardedFor(getenv func(string) string) (bool, error) {
	raw := strings.TrimSpace(getenv("NEXTERM_TRUST_FORWARDED_FOR"))
	if raw == "" {
		return false, nil
	}
	trust, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("invalid NEXTERM_TRUST_FORWARDED_FOR value %q (want 1 or 0)", raw)
	}
	return trust, nil
}

func run(args []string) int {
	startedAt := time.Now()
	if len(args) > 0 && args[0] == supervisor.HelperCommand {
		return supervisor.RunHelperCLI(args[1:])
	}
	if len(args) > 0 && args[0] == "agent" {
		return fleetagent.RunCLIWithServicePrefix(args[1:], []string{"agent"}, os.Getenv, os.Stdout, os.Stderr)
	}
	if len(args) > 0 && args[0] == "init-admin" {
		return runInitAdmin(args[1:], os.Getenv, os.Stdout, os.Stderr)
	}
	if len(args) > 0 && args[0] == "healthcheck" {
		return runHealthcheck(args[1:], os.Getenv, os.Stdout, os.Stderr)
	}
	if len(args) > 0 && args[0] == "backup" {
		return runBackup(context.Background(), args[1:], os.Getenv, os.Stdout, os.Stderr)
	}
	invocation, err := core.ParseCLI(args, core.CommandServe, os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	if invocation.Help {
		fmt.Fprint(os.Stdout, core.Usage("nexterm-server", core.CommandServe))
		fmt.Fprint(os.Stdout, serverUsageSupplement)
		return 0
	}
	if invocation.Version {
		fmt.Fprintln(os.Stdout, version.Version)
		return 0
	}

	switch invocation.Command {
	case core.CommandDesktop:
		fmt.Fprintln(os.Stderr, "nexterm-server: use the nexterm-desktop binary for the desktop command")
		return 2
	case core.CommandServe:
	default:
		fmt.Fprintln(os.Stderr, "nexterm-server: unsupported command", applog.RedactText(string(invocation.Command)))
		return 2
	}

	paths, err := platform.ServerPaths(invocation.DataDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 1
	}
	if err := paths.Prepare(); err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 1
	}
	logOptions, err := applog.ParseEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	logOptions.SkipFileUnderJournal = true
	logger, logErr := applog.NewLoggerWithOptions(paths, os.Stderr, logOptions)
	if logErr != nil {
		logger.Warn("file logging is unavailable; using console only", "error", logErr)
	} else if logger.FilePath() == "" {
		logger.Info("file logging is off; records go to stderr only", "logFile", logOptions.File)
	}
	defer func() {
		if err := logger.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-server: close log:", applog.RedactText(err.Error()))
		}
	}()
	previousLogger := slog.Default()
	slog.SetDefault(logger.Logger)
	defer slog.SetDefault(previousLogger)
	if capture := diagcapture.StartIfRequested(context.Background(), paths, logger, diagcapture.Info{Mode: "server", Args: args}, invocation.DebugCapture); capture != nil {
		defer capture.StopWithin(captureStopTimeout)
	}
	pprofServer, err := pprof.Start(logger.Logger, invocation.PprofAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 1
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = pprofServer.Close(shutdownCtx)
	}()
	if invocation.Auth == core.AuthOff {
		logger.Warn("access control is disabled via --auth=off: anyone who can reach the listen address can operate the server", "listen", invocation.Listen)
	}
	masterKey, err := server.ResolveMasterKey(invocation.MasterKeyFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	if masterKey == "" {
		masterKey, err = ensureVaultMasterKey(paths.DataDir, logger.Logger)
		if err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
			return 2
		}
	}
	dbBackend, err := store.ParseBackend(invocation.DB)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	dbPassword, err := server.ResolveDBPassword(invocation.DBPasswordFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}

	ctx, stop := platform.NotifyContext(context.Background())
	defer stop()
	trustXFF, err := trustForwardedFor(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	webSocket, err := server.ParseWebSocketEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	queueSize, err := server.ParseEventQueueEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	bufferSize, err := server.ParseEventBufferEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	accessLog, err := server.ParseAccessLogEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	p2pSettings, err := fleetserver.ParseP2PEnv(os.LookupEnv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	relaySettings, err := fleetserver.ParseRelayEnv(os.LookupEnv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 2
	}
	broker := server.NewEventBroker()
	if queueSize > 0 {
		broker.QueueSize = queueSize
	}
	if bufferSize > 0 {
		broker.BufferSize = bufferSize
	}
	if limit, err := platform.RaiseNoFileLimit(platform.DefaultNoFileLimit); err != nil {
		logger.Warn("raise open file limit failed", "error", err)
	} else if limit > 0 {
		logger.Info("open file limit ensured", "limit", limit)
	}
	// The same BlobStore instance serves both the /files/blob HTTP surface and
	// the server-side IPC staging resolution, so owner metadata and the staging
	// root layout have a single source of truth.
	var blobs *server.BlobStore
	if paths.DataDir != "" {
		blobs = server.NewBlobStore(paths.DataDir, logger.Logger)
	}
	ctx = startupContextForAuth(ctx, invocation.Auth, invocation.Listen)
	application, err := production.NewProduction(ctx, production.ProductionConfig{
		Config: core.Config{
			Logger: logger.Logger,
			Events: broker,
		},
		DataDir: paths.DataDir,
		Desktop: false,
		DB: store.BackendConfig{
			Backend:      dbBackend,
			DSN:          invocation.DBDSN,
			Password:     dbPassword,
			MaxOpenConns: invocation.DBMaxOpenConns,
		},
		StagedBlobs: blobs,
		// Applies only without accounts: one helper cannot be shared between accounts.
		LocalHelper: true,
		// Accounts' MCP clients reach the AI tools at /mcp; the administrator turns the endpoint on.
		MCPHandler: mcphttp.NewHandler,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 1
	}
	var accounts *account.Accounts
	if application.Services.Store != nil {
		accounts = account.New(
			application.Services.Store.GORM(),
			account.WithTOTPKeyFile(filepath.Join(paths.DataDir, "totp.key")),
			account.WithActiveSuperadminListener(application.RetryDeferredUpgrade),
		)
	}
	if invocation.Auth == core.AuthOff && accounts != nil {
		if err := server.ValidateAuthOffBounds(ctx, accounts); err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
			return 1
		}
	}
	// In platform-managed mode accounts are created automatically with platform
	// login, so there is no one-time init code to copy down.
	if accounts != nil && invocation.Auth != core.AuthOff && invocation.Auth != core.AuthPlatform {
		if err := printAccountInitCode(ctx, accounts, os.Stderr, logger.Logger); err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
			return 1
		}
	}
	var fleetService *fleetserver.Service
	var previewService *sharing.Service
	// deviceTerminals serves device preview links from durable terminals the server holds; set with the device connector.
	var deviceTerminals server.DeviceTerminalHolder
	if application.Services.Store != nil && accounts != nil && !invocation.SyncOnly {
		fleetService, err = fleetserver.New(fleetserver.Config{
			DB:       application.Services.Store.GORM(),
			Accounts: accounts,
			AuthOff:  invocation.Auth == core.AuthOff,
			Events:   broker,
		}, fleetserver.WithP2P(p2pSettings), fleetserver.WithRelay(relaySettings))
		if err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
			return 1
		}
		// Under --auth off every fleet route is closed, so no grant can be issued and no relay session can
		// authenticate: STUN and the QUIC relay would only open a port.
		if invocation.Auth != core.AuthOff {
			stopUDP, _ := startUDPServices(p2pSettings, relaySettings, fleetService, paths.DataDir, logger.Logger)
			defer stopUDP()
		}
		previewService, err = sharing.New(sharing.Config{
			DB:       application.Services.Store.GORM(),
			Accounts: accounts,
		}, sharing.WithTranscriptStore(filepath.Join(paths.DataDir, "transcript-shares")))
		if err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
			return 1
		}
		// Device sessions join the session system through the fleet authorization
		// surface: each (re)connect validates owner/revocation/terminal switch and
		// writes a terminal_open audit; bridge and state digest come straight from
		// the registry.
		deviceTerminals = production.NewDeviceTerminalHolder(application.Services.Sessions)
		application.Services.SetDeviceConnector(&production.DeviceConnectorConfig{
			Dial:     fleetService.RequestDeviceBridgePurpose,
			Platform: fleetService.DevicePlatform,
			Digest: func(_ context.Context, deviceID string) (string, error) {
				digest, ok := fleetService.DeviceStateDigest(deviceID)
				if !ok || digest == "" {
					return "", ipc.NewError(ipc.CodeDisconnected, msg.T("The device did not return the terminal state and may be offline"))
				}
				return digest, nil
			},
			Authorize: fleetService.AuthorizeDeviceTerminal,
			// The cross-host session listing reaches the account's devices
			// through the bridge, so a phone sees them with the desktop closed.
			Devices: func(ctx context.Context, userID string) ([]production.AggregateDevice, error) {
				devices, err := fleetService.TerminalDevices(ctx, userID)
				if err != nil {
					return nil, err
				}
				result := make([]production.AggregateDevice, 0, len(devices))
				for _, device := range devices {
					result = append(result, production.AggregateDevice{
						ID: device.ID, Name: device.Name, Kind: device.Kind, Platform: device.Platform,
						Online: device.Digest != "", Digest: device.Digest, HelperInstanceID: device.HelperInstanceID, TerminalEnabled: device.TerminalEnabled,
					})
				}
				return result, nil
			},
			CheckDevice: fleetService.CheckDeviceTerminal,
		})
		// Desktops and phones ask for their devices' sessions in one request
		// instead of dialing a bridge per device.
		fleetService.SetSessionLister(func(ctx context.Context, userID string, wait time.Duration) (any, int, error) {
			list, err := application.DeviceSessions(ctx, userID, wait)
			devices := 0
			for _, host := range list.Hosts {
				if host.DeviceID != "" {
					devices++
				}
			}
			return list, devices, err
		})
	}
	hubAdapter := server.NewHubAdapter(application.Services.Sessions.Hub())
	var settings server.SettingStore
	var audit server.AuditFunc
	var assetOwner server.AssetOwnerFunc
	var healthDB server.DBHealthSource
	if application.Services.Store != nil {
		settings = application.Services.Store
		healthDB = application.Services.Store
		assetOwner = application.Services.Store.AssetOwnerID
		audit = func(ctx context.Context, source, kind string, payload map[string]any) error {
			return application.Services.Store.AuditInsert(ctx, store.AuditInput{Source: source, Kind: kind, Payload: payload})
		}
	}
	peerDispatcher, err := application.Services.Sync.PeerDispatcher()
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 1
	}
	var mcpService server.MCPService
	if serverMCP := application.Services.ServerMCP(); serverMCP != nil {
		mcpService = serverMCP
	}
	transport, err := server.New(server.Config{
		ForwardTargetsChanged: func() {
			if forwardService := application.Services.Forward; forwardService != nil {
				go forwardService.RecheckRemoteTargets(context.WithoutCancel(ctx))
			}
		},
		// Open connections stay; new ones, reconnects included, read the changed settings at once.
		EgressTargetsChanged: application.Services.Egress.InvalidateSettings,
		Options: server.Options{
			Listen:            invocation.Listen,
			DataDir:           paths.DataDir,
			WebRoot:           invocation.WebRoot,
			SyncOnly:          invocation.SyncOnly,
			Auth:              invocation.Auth,
			AllowedOrigins:    allowedOrigins(),
			TrustedProxyCIDRs: trustedProxyCIDRs(),
			TrustForwardedFor: trustXFF,
			RequireVault:      invocation.RequireVault,
			AccessLog:         accessLog,
		},
		Blobs:                 blobs,
		Dispatcher:            application.Dispatcher,
		PeerDispatcher:        peerDispatcher,
		Environment:           application.Environment(""),
		SyncObjects:           application.SyncObjectHandler(),
		GatewayAuthKey:        application.Services.Sync.GatewayAuthKey(),
		Accounts:              accounts,
		Events:                broker,
		Channels:              hubAdapter,
		ChannelStats:          hubAdapter.Stats,
		Vault:                 application.Services.Vault,
		Retention:             serverRetentionConfig(application.Services.Retention),
		Fleet:                 fleetService,
		Previews:              previewService,
		Spectator:             application.Services.Sessions,
		DeviceTerminals:       deviceTerminals,
		DB:                    healthDB,
		AccountConnections:    accountConnectionClosersFor(application.Services, fleetService),
		RemoteDesktop:         remoteDesktopServer(application.Services.RemoteDesktop),
		AccountCleanup:        application.CleanupAccount,
		AccountCleanupPrepare: application.PrepareAccountCleanup,
		AccountPurge:          accountPurgeFor(application.Services.Sessions, accountForwardsFor(application.Services.Forward)),
		AccountStop:           application.StopOwner,
		WorkspaceShared:       application.WorkspaceShared(),
		MCP:                   mcpService,
		Settings:              settings,
		AuditFunc:             audit,
		AssetOwnerFunc:        assetOwner,
		Logger:                logger.Logger,
		WebSocket:             webSocket,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 1
	}
	if fleetService != nil {
		rollupRunner := fleetserver.NewRollupRunner(fleetService, 0, logger.Logger)
		if err := rollupRunner.Start(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
			return 1
		}
		defer func() {
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer shutdownCancel()
			_ = rollupRunner.Shutdown(shutdownCtx)
		}()
		alertEvaluator, err := fleetserver.NewAlertEvaluator(fleetService, logger.Logger)
		if err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
			return 1
		}
		if err := alertEvaluator.Start(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
			return 1
		}
		defer func() {
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer shutdownCancel()
			_ = alertEvaluator.Shutdown(shutdownCtx)
		}()
	}
	metricsServer, err := metrics.Start(logger.Logger, invocation.MetricsAddr, invocation.MetricsAllowRemote, func(w *metrics.Writer) {
		metrics.WriteProcess(w, startedAt, version.Version)
		transport.WriteMetrics(w)
		writeRuntimeMetrics(w, &application.Services)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-server:", applog.RedactText(err.Error()))
		return 1
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = metricsServer.Close(shutdownCtx)
	}()
	if invocation.RequireVault {
		if err := server.BootstrapVaultRequired(ctx, application.Services.Vault, masterKey); err != nil {
			logger.Error("vault is required but unavailable", "error", err, "hint", vaultMasterKeyHint)
			fmt.Fprintln(os.Stderr, "nexterm-server:", vaultMasterKeyHint)
			return 1
		}
	} else if err := server.BootstrapVault(ctx, application.Services.Vault, masterKey); err != nil {
		logger.Error("vault bootstrap failed", "error", err, "hint", vaultMasterKeyHint)
		fmt.Fprintln(os.Stderr, "nexterm-server:", vaultMasterKeyHint)
	}
	// An account deletion a crash or failed purge interrupted finishes before the server admits requests.
	if err := transport.ResumeAccountDeletions(ctx); err != nil {
		logger.Error("resume account deletions", "error", err)
	}
	transport.UseWorkspaceFiles(application.SyncObjectHandler())
	if err := transport.ResumeEncryptionCleanups(ctx, application.SyncObjectHandler()); err != nil {
		logger.Error("resume encryption cleanups", "error", err)
	}
	if err := application.Serve(ctx, core.ServeConfig{
		Listen:         invocation.Listen,
		WebRoot:        invocation.WebRoot,
		SyncOnly:       invocation.SyncOnly,
		Auth:           invocation.Auth,
		Transport:      transport.Handler(),
		CloseTransport: transport.CloseContext,
		Stderr:         os.Stderr,
		RequireVault:   invocation.RequireVault,
	}); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("server stopped", "error", err)
		return 1
	}
	return 0
}

// ensureVaultMasterKey guarantees a master key in the data dir when none is
// configured explicitly: reuse the existing master.key if present (idempotent
// across restarts; overwriting with a new key would make all old ciphertext
// undecryptable), otherwise generate 32 random bytes as hex and write with
// 0600.
func ensureVaultMasterKey(dataDir string, logger *slog.Logger) (string, error) {
	keyPath := filepath.Join(dataDir, "master.key")
	if data, err := os.ReadFile(keyPath); err == nil {
		if key := strings.TrimSpace(string(data)); key != "" {
			return key, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read vault master key: %w", err)
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("generate vault master key: %w", err)
	}
	key := hex.EncodeToString(random)
	if err := os.WriteFile(keyPath, []byte(key), 0o600); err != nil {
		return "", fmt.Errorf("write vault master key: %w", err)
	}
	logger.Info("generated vault master key", "file", keyPath)
	return key, nil
}

func serverRetentionConfig(runner *core.RetentionRunner) *server.RetentionConfig {
	if runner == nil {
		return nil
	}
	return &server.RetentionConfig{
		Enabled: true,
		Status: server.RetentionStatusFunc(func(ctx context.Context) (server.RetentionStatus, error) {
			health, err := runner.Status(ctx)
			status := server.RetentionStatus{LastError: health.LastError}
			if health.LastAttemptAt != nil {
				status.LastAttemptAt = *health.LastAttemptAt
			}
			if health.LastSuccessAt != nil {
				status.LastSuccessAt = *health.LastSuccessAt
			}
			return status, err
		}),
	}
}

// printAccountInitCode prints the one-time init code to the console when the
// account system is not initialized.
// The code is printed only on first generation; if lost after a restart,
// clear auth.init_code in the setting table and restart to regenerate.
func printAccountInitCode(ctx context.Context, accounts *account.Accounts, stderr io.Writer, logger *slog.Logger) error {
	count, err := accounts.CountUsers(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	code, err := accounts.GenerateInitCode(ctx)
	if err != nil {
		if ipc.NormalizeError(err).Code == ipc.CodeForbidden {
			logger.Warn("initialization code was already generated; if it is lost, clear auth.init_code in the setting table and restart to regenerate it")
			return nil
		}
		return err
	}
	fmt.Fprintf(stderr, "\nnexterm-server: The account system has not been initialized\nnexterm-server: One-time initialization code: %s\nnexterm-server: Open this service in a browser to finish creating the super administrator account (the initialization code can be used only once)\n\n", code)
	return nil
}

const (
	// initAdminExitUnavailable reports that no bootstrap was needed: accounts
	// already exist, or the auth mode manages accounts without an initial
	// admin. Nothing is printed to stdout.
	initAdminExitUnavailable = 3
	// initAdminExitCodeIssued reports that a one-time init code was already
	// generated elsewhere (for example the running server printed it to its
	// own log), so the local bootstrap must not create an account or touch
	// that code.
	initAdminExitCodeIssued = 4
)

// initAdminPasswordMarker prefixes the one-time initial-password line the
// init-admin command prints to stdout after the admin was actually created.
const initAdminPasswordMarker = "Initial password: "

// initAdminSettingKey mirrors internal/account's unexported initCodeSettingKey.
// The key is stable and documented by the server's own operational guidance
// ("clear auth.init_code in the setting table and restart to regenerate it").
const initAdminSettingKey = "auth.init_code"

func initAdminUsage() string {
	return `Usage:
  nexterm-server init-admin [flags]

Create the first superadmin through the server's account initialization
contract and print the initial password to this console exactly once,
only after the account was actually created. With no
NEXTERM_ADMIN_PASSWORD a cryptographically random password is generated
and must be changed at first login; a supplied initial password is kept
as-is (no forced rotation) so automated install systems can inject
it. Never prints on upgrade, existing-account or re-run paths, and never
persists the password to env files, disk or logs.

Exit codes:
  0  admin created; the initial password was printed to stdout
  3  nothing to do: accounts exist, or the auth mode manages accounts itself
  4  an init code was already issued and this run cannot prove it usable;
     install.sh fails the first install so the operator can recover
  1  creation failed; nothing was printed
  2  usage error

Flags:
  --data-dir PATH     Data directory (env NEXTERM_DATA_DIR)
  --db BACKEND        Server storage: sqlite, postgres, mysql, or mariadb
                      (env NEXTERM_DB, default sqlite)
  --db-dsn DSN        Database connection string (env NEXTERM_DB_DSN)
  --db-password-file PATH  Read the database password from a 0600 file
                      (env NEXTERM_DB_PASSWORD_FILE)
  --username NAME     Superadmin username (env NEXTERM_ADMIN_USERNAME, default admin)
  --auth MODE         Only used to refuse off/platform modes, which manage
                      accounts themselves (env NEXTERM_AUTH)
  -h, --help          Print this help

The initial password is read from the NEXTERM_ADMIN_PASSWORD environment
variable only: argv is visible to other processes via ps, so there is
deliberately no password flag.
`
}

type initAdminOptions struct {
	dataDir        string
	db             string
	dbDSN          string
	dbPasswordFile string
	username       string
	auth           string
	help           bool
	version        bool
}

func parseInitAdminArgs(args []string, getenv func(string) string) (initAdminOptions, error) {
	options := initAdminOptions{
		dataDir:        getenv("NEXTERM_DATA_DIR"),
		db:             getenv("NEXTERM_DB"),
		dbDSN:          getenv("NEXTERM_DB_DSN"),
		dbPasswordFile: getenv("NEXTERM_DB_PASSWORD_FILE"),
		username:       getenv("NEXTERM_ADMIN_USERNAME"),
		auth:           getenv("NEXTERM_AUTH"),
	}
	if options.username == "" {
		options.username = "admin"
	}
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "-h" || argument == "--help" {
			options.help = true
			continue
		}
		if argument == "--version" {
			options.version = true
			continue
		}
		if !strings.HasPrefix(argument, "--") {
			return initAdminOptions{}, fmt.Errorf("unknown argument %q", argument)
		}
		name, value, hasValue := strings.Cut(argument, "=")
		if !hasValue {
			index++
			if index >= len(args) {
				return initAdminOptions{}, fmt.Errorf("option %s requires a value", name)
			}
			value = args[index]
		}
		switch name {
		case "--data-dir":
			options.dataDir = value
		case "--db":
			options.db = value
		case "--db-dsn":
			options.dbDSN = value
		case "--db-password-file":
			options.dbPasswordFile = value
		case "--username":
			options.username = value
		case "--auth":
			options.auth = value
		default:
			return initAdminOptions{}, fmt.Errorf("unknown option %s", name)
		}
	}
	return options, nil
}

// runInitAdmin implements the init-admin command: the installer-side half of
// the first-install super-admin bootstrap. The account itself is only ever
// created through the account package's InitSuperadmin contract (one-time init
// code included); this command adds no second creation path and writes no
// account rows directly.
func runInitAdmin(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	options, err := parseInitAdminArgs(args, getenv)
	if err != nil {
		fmt.Fprintln(stderr, "nexterm-server init-admin:", applog.RedactText(err.Error()))
		return 2
	}
	if options.help {
		fmt.Fprint(stdout, initAdminUsage())
		return 0
	}
	if options.version {
		fmt.Fprintln(stdout, version.Version)
		return 0
	}
	switch options.auth {
	case core.AuthOff, core.AuthPlatform:
		fmt.Fprintf(stderr, "nexterm-server init-admin: With NEXTERM_AUTH=%s, accounts are managed by the deployment environment; skipping super administrator bootstrap\n", options.auth)
		return initAdminExitUnavailable
	}
	ctx := context.Background()
	paths, err := platform.ServerPaths(options.dataDir)
	if err != nil {
		fmt.Fprintln(stderr, "nexterm-server init-admin:", applog.RedactText(err.Error()))
		return 1
	}
	if err := paths.Prepare(); err != nil {
		fmt.Fprintln(stderr, "nexterm-server init-admin:", applog.RedactText(err.Error()))
		return 1
	}
	database, err := openInitAdminStore(ctx, options, paths.DataDir)
	if err != nil {
		fmt.Fprintln(stderr, "nexterm-server init-admin:", applog.RedactText(err.Error()))
		return 1
	}
	defer func() { _ = database.Close() }()
	accounts := account.New(database.GORM())
	count, err := accounts.CountUsers(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "nexterm-server init-admin:", applog.RedactText(err.Error()))
		return 1
	}
	if count > 0 {
		fmt.Fprintln(stderr, "nexterm-server init-admin: The account system is already initialized; skipping super administrator bootstrap")
		return initAdminExitUnavailable
	}
	policy := account.InitialPasswordRandom
	supplied := getenv("NEXTERM_ADMIN_PASSWORD")
	if supplied != "" {
		policy = account.InitialPasswordSupplied
	}
	code, err := accounts.GenerateInitCode(ctx)
	if err != nil {
		if ipc.NormalizeError(err).Code == ipc.CodeForbidden {
			fmt.Fprintln(stderr, "nexterm-server init-admin: A one-time initialization code has been generated; use the code in the server log to finish initialization in a browser")
			return initAdminExitCodeIssued
		}
		fmt.Fprintln(stderr, "nexterm-server init-admin:", applog.RedactText(err.Error()))
		return 1
	}
	user, generated, err := accounts.InitSuperadminWithPolicy(ctx, code, options.username, supplied, nil, policy)
	if err != nil {
		// The init code was generated by this very process and never disclosed.
		// Release it through the account contract so a retry (or the server's
		// own first-start flow) can issue a fresh code instead of dead-ending
		// on "already generated"; a code issued by anyone else fails the
		// contract's hash match and is left untouched.
		if releaseErr := accounts.ReleaseInitCode(ctx, code); releaseErr != nil {
			fmt.Fprintln(stderr, "nexterm-server init-admin: Failed to clear the unused initialization code (if rerunning reports that a code was already generated, clear the setting table "+initAdminSettingKey+" and try again):", applog.RedactText(releaseErr.Error()))
		}
		fmt.Fprintln(stderr, "nexterm-server init-admin:", applog.RedactText(err.Error()))
		return 1
	}
	password := generated
	if policy == account.InitialPasswordSupplied {
		password = supplied
	}
	fmt.Fprintf(stdout, "\nnexterm-server: Super administrator account created\nnexterm-server: Username: %s\nnexterm-server: %s%s (shown only once, save it somewhere safe now)\n", user.Username, initAdminPasswordMarker, password)
	if policy == account.InitialPasswordRandom {
		fmt.Fprintln(stdout, "nexterm-server: This is a random first-install password and must be changed at first login")
	} else {
		fmt.Fprintln(stdout, "nexterm-server: This password was set by the installer and is not forced to change at first login")
	}
	fmt.Fprintln(stdout)
	return 0
}

// openInitAdminStore mirrors how the serve command opens the account store:
// SQLite lives at <data-dir>/data.db, remote backends go through the shared
// BackendConfig path.
func openInitAdminStore(ctx context.Context, options initAdminOptions, dataDir string) (*store.Store, error) {
	backend, err := store.ParseBackend(options.db)
	if err != nil {
		return nil, err
	}
	if backend != store.BackendSQLite {
		dbPassword, err := server.ResolveDBPassword(options.dbPasswordFile)
		if err != nil {
			return nil, err
		}
		return store.OpenBackend(ctx, store.BackendConfig{Backend: backend, DSN: options.dbDSN, Password: dbPassword}, store.OpenOptions{})
	}
	return store.OpenWithOptions(ctx, filepath.Join(dataDir, "data.db"), store.OpenOptions{})
}

// accountConnectionClosers releases the per-login-session resources of every service that holds connections.
type accountConnectionClosers []interface{ CloseAccountSession(string) error }

func accountConnectionClosersFor(services production.ProductionServices, fleet *fleetserver.Service) accountConnectionClosers {
	var closers accountConnectionClosers
	if services.Database != nil {
		closers = append(closers, services.Database)
	}
	if services.RemoteDesktop != nil {
		closers = append(closers, services.RemoteDesktop)
	}
	if services.Kube != nil {
		closers = append(closers, services.Kube)
	}
	if services.Forward != nil {
		// Kube port forwards belong to the login session that started them.
		closers = append(closers, services.Forward)
	}
	if fleet != nil {
		closers = append(closers, fleet)
	}
	return closers
}

// CloseAccountUser fans out to the services that can end a user's connections without session ids.
func (closers accountConnectionClosers) CloseAccountUser(userID, exceptSession string) {
	for _, closer := range closers {
		if user, ok := closer.(interface{ CloseAccountUser(string, string) }); ok {
			user.CloseAccountUser(userID, exceptSession)
		}
	}
}

// CloseAccountDevice fans out to the services that can end the connections of sessions bound to a revoked login device.
func (closers accountConnectionClosers) CloseAccountDevice(userID, deviceID string) {
	for _, closer := range closers {
		if device, ok := closer.(interface{ CloseAccountDevice(string, string) }); ok {
			device.CloseAccountDevice(userID, deviceID)
		}
	}
}

func (closers accountConnectionClosers) CloseAccountSession(sessionID string) error {
	var errs []error
	for _, closer := range closers {
		errs = append(errs, closer.CloseAccountSession(sessionID))
	}
	return errors.Join(errs...)
}

// remoteDesktopServer avoids a typed-nil interface when the service is absent.
func remoteDesktopServer(service *remotedesktop.Service) server.RemoteDesktopServer {
	if service == nil {
		return nil
	}
	return service
}

// vaultMasterKeyHint tells the operator how to recover when the vault was initialized with another master key.
const vaultMasterKeyHint = "the vault could not be unlocked; if it was initialized with a different master key, pass the original key file with --master-key-file (the key itself is never printed)"
