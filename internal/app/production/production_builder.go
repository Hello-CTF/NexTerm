package production

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ai/privacy"
	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ai/provider"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/docker"
	"github.com/Hello-CTF/NexTerm/internal/forward"
	"github.com/Hello-CTF/NexTerm/internal/hostmonitor"
	"github.com/Hello-CTF/NexTerm/internal/hostports"
	"github.com/Hello-CTF/NexTerm/internal/hostprocs"
	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/localhelper"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/mount"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	p2pclient "github.com/Hello-CTF/NexTerm/internal/p2p/client"
	"github.com/Hello-CTF/NexTerm/internal/session"
	sshdaemon "github.com/Hello-CTF/NexTerm/internal/ssh"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/update"
	"github.com/Hello-CTF/NexTerm/internal/upgrade"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"github.com/Hello-CTF/NexTerm/internal/version"
)

type ProductionConfig struct {
	Config                  Config
	DataDir                 string
	Desktop                 bool
	Connector               session.Connector
	Terminals               session.TerminalFactory
	Docker                  *docker.Service
	RetentionInterval       time.Duration
	RetentionAttemptTimeout time.Duration
	DB                      store.BackendConfig
	// StagedBlobs is injected by the server-side assembly (nexterm-server), resolving relative paths from blob Stage/Reserve responses to staged file paths; nil on desktop.
	StagedBlobs StagedBlobResolver
	// ForwardReaperInterval tunes the chunked-upload crash staging reaper sweep interval; non-positive values default to one hour.
	ForwardReaperInterval time.Duration
	// RestartFunc is injected by the desktop: start a new process and exit the current wails app; when server is nil,
	// app_restart degrades to an unavailability reason.
	RestartFunc func(context.Context, string) error
	// FinishLocalErase is injected by the mobile app, which cannot relaunch itself: it closes the application, erases
	// the local data in the running process and leaves only the given screen. Nil elsewhere.
	FinishLocalErase func(context.Context, LocalEraseScreen) error
	// ScreenInsets is injected by the desktop via the wails Screen API; nil on the server.
	ScreenInsets func(context.Context) (ScreenInsets, error)
	// SystemNotifier is injected by the desktop; nil on the server, whose
	// browser clients show their own notifications.
	SystemNotifier SystemNotifier
	// OpenExternalURL is injected on iOS, where the browser call of Wails starts a program. It gets checked addresses.
	OpenExternalURL func(string)
	// LocalHelper runs local terminals through a detached helper process so
	// they survive the app; it applies to the desktop and to a single-account
	// server. LocalHelperExecutable overrides the binary started as the helper.
	LocalHelper bool
	// SharedHelperStateDir, when set with LocalHelper, is the helper state
	// directory shared with the NexTerm agent of the same OS user. Leave empty
	// to keep an isolated helper in the data directory's durable/supervisor.
	SharedHelperStateDir  string
	LocalHelperExecutable string
	// MCPEndpoint is injected by the desktop to serve the AI tools to MCP clients on its own listener; MCPHandler by
	// the browser-mode server, which mounts the handler on its mux. Both are nil on mobile, which keeps the MCP SDK
	// out of the apps.
	MCPEndpoint mcpserver.NewEndpoint
	MCPHandler  mcpserver.NewHandler
}

func NewProduction(ctx context.Context, config ProductionConfig) (_ *Production, returnErr error) {
	if config.DataDir == "" {
		return nil, fmt.Errorf("production data directory is required")
	}
	dataDir, err := filepath.Abs(config.DataDir)
	if err != nil {
		return nil, err
	}
	config.DataDir = dataDir
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		return nil, err
	}
	if config.Config.Logger == nil {
		config.Config.Logger = slog.Default()
	}
	if config.Config.Version == "" {
		config.Config.Version = version.Version
	}
	database, err := openProductionStore(ctx, config)
	if err != nil {
		return nil, err
	}
	var sessionManager *session.Manager
	var services ProductionServices
	// Components built before services is filled are closed through these
	// locals, so a failure on the way does not leak them.
	var dockerService *docker.Service
	var forwardService *forward.Service
	var localHelper *localhelper.Service
	defer func() {
		if returnErr == nil {
			return
		}
		if dockerService != nil {
			_ = dockerService.Close()
		}
		if forwardService != nil {
			_ = forwardService.Close()
		}
		if sessionManager != nil {
			_ = sessionManager.Close()
		}
		if localHelper != nil {
			localHelper.Close()
		}
		if services.RemoteDesktop != nil {
			services.RemoteDesktop.Close()
		}
		if services.Database != nil {
			_ = services.Database.Close()
		}
		if services.Kube != nil {
			_ = services.Kube.Close()
		}
		_ = database.Close()
	}()

	shared := config.Desktop || owner.OpenAccess(ctx)
	database.SetAIHistoryShared(shared)
	dataUpgrade := &productionUpgradeCoordinator{
		database: database, shared: shared, logger: config.Config.Logger, events: config.Config.Events,
	}
	if err := dataUpgrade.migrate(ctx); err != nil {
		return nil, err
	}
	// Before sync or an import can add a host: what is here now was used without the records.
	takeOverConnectionTrust(ctx, database, config.Config.Logger)
	credentialVault := vault.Load(ctx, database)
	if config.Desktop && !credentialVault.Status().Initialized {
		if err := credentialVault.InitMaster(ctx, ""); err != nil {
			return nil, err
		}
		config.Config.Logger.Info("credential vault was not initialized; completed passwordless initialization automatically")
	}
	// On a server with accounts, the connections the server opens for an account follow the administrator's outbound
	// connection policy; the desktop, mobile and a server without accounts dial as before.
	var egress *netguard.Egress
	if !shared {
		logger := config.Config.Logger
		egress = netguard.NewEgress(netguard.Config{
			Settings: func(ctx context.Context) (netguard.Settings, error) {
				return account.EgressTargetSettings(ctx, database)
			},
		}, func(err error) {
			// A name that does not resolve now is no decision of the policy and may resolve on the next attempt.
			if netguard.PolicyRefused(err) {
				logger.Warn("outbound connection refused", "error", err)
				return
			}
			logger.Debug("outbound connection target not resolved or not checked", "error", err)
		})
	}
	privacyManager := privacy.NewManager(database, filepath.Join(config.DataDir, "ai-privacy", "models"), config.Desktop, loadPrivacyEngine)
	profileManager, err := profiles.NewManager(ctx, database, profiles.WithTrust(database), profiles.WithShared(config.Desktop), profiles.WithEgress(egress), profiles.WithClientOptions(provider.WithPrivacy(privacyManager.Exchange)))
	if err != nil {
		return nil, err
	}
	connector := config.Connector
	var hostKeys *productionHostKeyStore
	var sshConnector *productionConnector
	if connector == nil {
		defaultConnector, err := newProductionConnector(ctx, database, credentialVault, config.DataDir, config.Config.Events, config.Desktop || owner.OpenAccess(ctx))
		if err != nil {
			return nil, err
		}
		defaultConnector.egress = egress
		connector = defaultConnector
		hostKeys = defaultConnector.hostKeys
		sshConnector = defaultConnector
	}
	var gate ownerGate
	sessionConnector := connector
	if !shared {
		gate = newOwnerGate(database)
		sessionConnector = gatedConnector{Connector: connector, gate: gate}
	}
	dockerService = config.Docker
	var hostPortsService *hostports.Service
	var hostProcsService *hostprocs.Service
	var hostMonitorService *hostmonitor.Service
	var forwardRuntime *forwardRuntime
	fsUploads := newFSChunkUploadRegistry(config.Config.Logger)
	emitter := session.AdaptEmitter(config.Config.Events)
	transcriptWriter := newTranscriptWriter(transcriptWriterConfig{
		Database: database, Logger: config.Config.Logger,
		RequireOwner: !(config.Desktop || owner.OpenAccess(ctx)),
		BatchLinger:  transcriptBatchLinger,
	})
	var durableResolver session.DurableResolver
	var sshResolver *sshdaemon.Resolver
	executablePath, executableErr := os.Executable()
	bundledHelpers := newBundledHelpers(runtime.GOOS, config.DataDir)
	if executableErr == nil || bundledHelpers != nil {
		sshResolver = &sshdaemon.Resolver{
			Executable:           executablePath,
			Bundled:              bundledHelpers,
			UploadBytesPerSecond: helperUploadLimitFromEnv(config.Config.Logger),
			CacheDir:             filepath.Join(config.DataDir, "helper-cache"),
		}
		// Copies of this resolver are made per session; they all share this one memory of verified deployments.
		sshResolver.EnableDeploymentMemory()
	} else {
		config.Config.Logger.Warn("resolve executable for the remote session daemon; SSH durable tabs are disabled", "error", executableErr)
	}
	stateRules := newStateRulesRuntime(database, config.Config.Logger, loadStateRulesIdentity(config.DataDir, config.Config.Logger), !shared)
	localHelper = newProductionLocalHelper(config, config.Desktop || owner.OpenAccess(ctx), config.Config.Logger, config.Config.Events, stateRules.localSource())
	if localHelper != nil {
		stateRules.bindLocal(localHelper.SyncStateRules)
	}
	var localDurable session.LocalDurableSource
	var localTerminalMode func(context.Context) (string, error)
	if localHelper != nil {
		localDurable = localHelper
		// The setting chooses between the helper and the app; without a
		// helper there is nothing to choose.
		localTerminalMode = newProductionLocalTerminalMode(database)
	}
	helperService := &productionHelperService{ssh: sshResolver}
	fileChannels := &productionFileChannels{database: database, resolver: sshResolver, helpers: helperService}
	if sshConnector != nil {
		sshConnector.files = fileChannels
	}
	durableResolver = productionDurableResolver{ssh: sshResolver, events: config.Config.Events, helpers: helperService, rules: stateRules}
	sessionManager = session.NewManager(session.Config{
		Connector:            sessionConnector,
		Terminals:            config.Terminals,
		DurableResolver:      durableResolver,
		LocalDurable:         localDurable,
		LocalTerminalMode:    localTerminalMode,
		TerminalModeResolver: newProductionTerminalModeResolver(database),
		DurableHistoryLimit:  newProductionDurableHistoryLimit(database),
		Transcripts:          transcriptWriter,
		Commands:             commandLogSink{database: database, logger: config.Config.Logger},
		Logger:               config.Config.Logger,
		OpenAccess:           config.Desktop || owner.OpenAccess(ctx),
		Emitter: session.EmitterFunc(func(ctx context.Context, event session.Event) error {
			if event.Topic == session.TopicSessionStatus {
				if status, ok := event.Payload.(session.StatusEvent); ok {
					if status.Status == session.StatusConnected {
						if connected, err := sessionManager.Session(status.SessionID); err == nil {
							confirmConnectedAsset(ctx, database, connected.Asset(), config.Config.Logger)
						}
					}
					if dockerService != nil && status.Status != session.StatusConnected && status.Status != session.StatusConnecting {
						if err := dockerService.CloseSession(status.SessionID); err != nil {
							config.Config.Logger.Warn("close docker session on status change failed", "session", status.SessionID, "error", err)
						}
					}
					if hostPortsService != nil {
						forgetHostPortsOnStatus(hostPortsService.Forget, status)
					}
					if hostProcsService != nil {
						forgetHostPortsOnStatus(hostProcsService.Forget, status)
					}
					if hostMonitorService != nil {
						forgetHostPortsOnStatus(hostMonitorService.Forget, status)
					}
					if forwardService != nil {
						switch status.Status {
						case session.StatusReconnecting:
							forwardService.SuspendRemote(status.SessionID)
						case session.StatusConnected:
							go forwardService.RestoreRemote(productionSessionRequestContext(context.WithoutCancel(ctx)), status.SessionID)
							if forwardRuntime != nil {
								go forwardRuntime.SessionConnected(productionSessionRequestContext(context.WithoutCancel(ctx)), status.SessionID)
							}
						case session.StatusDisconnected, session.StatusFailed:
							reason := status.Error
							if reason == "" {
								reason = msg.T("The session is disconnected; connect and retry the forward")
							}
							forwardService.FailSession(status.SessionID, reason)
						}
					}
					if status.Status == session.StatusDisconnected || status.Status == session.StatusFailed {
						if err := fsUploads.closeSession(status.SessionID); err != nil {
							config.Config.Logger.Warn("close chunked uploads on session status failed", "session", status.SessionID, "error", err)
						}
					}
				}
			}
			if services.watches != nil {
				services.watches.onSessionEvent(ctx, event)
			}
			return emitter.EmitSessionEvent(ctx, event)
		}),
	})
	helperService.sessions = sessionManager
	streams := config.Config.Streams
	if streams == nil {
		streams = hub.StreamFactory{Hub: sessionManager.Hub()}
	}
	config.Config.Streams = &channelOwnerStreamFactory{factory: streams, sessions: sessionManager}
	if dockerService == nil {
		dockerService = newProductionDockerService(sessionManager, database)
	}
	hostPortsService = newProductionHostPortsServiceWithAudit(sessionManager, database)
	hostProcsService = newProductionHostProcsService(sessionManager, database)
	hostMonitorService = newProductionHostMonitorService(sessionManager)
	deviceInstall := loadDeviceInstall(config.DataDir, config.Config.Logger)
	syncService := syncservice.New(database, credentialVault, syncservice.WithDeviceInstall(deviceInstall), syncservice.WithMetadata(config.Config.Version, config.Desktop), syncservice.WithGatewayAuthKey(os.Getenv("NEXTERM_GATEWAY_AUTH")), syncservice.WithEvents(config.Config.Events), syncservice.WithProfilesReload(profileManager.Reload), syncservice.WithLogger(config.Config.Logger))
	syncService.SetStateRulesChanged(func(ctx context.Context) { stateRules.changed(ipc.OwnerID(ctx)) })
	deviceModes := newDeviceModeStore(database)
	var devicePaths *p2pclient.Manager
	if config.Desktop && sshConnector != nil {
		// Device streams start on the relay and move to a direct leg when one can be built (desktop and mobile;
		// the browser-mode server and host shares keep the relay).
		devicePaths = newDevicePathManager(syncService.Remote(), deviceModes, config.Config.Events, config.Config.Logger)
		sshConnector.device.Store(&DeviceConnectorConfig{
			Dial: devicePaths.Dial,
			Platform: func(ctx context.Context, deviceID string) (string, error) {
				devices, err := syncService.Remote().ListDevices(ctx)
				if err != nil {
					return "", err
				}
				for _, listed := range devices.Devices {
					if listed.ID == deviceID && listed.Agent != nil {
						return listed.Agent.Platform, nil
					}
				}
				return "", nil
			},
			Digest: func(ctx context.Context, deviceID string) (string, error) {
				devices, err := syncService.Remote().ListDevices(ctx)
				if err != nil {
					return "", err
				}
				for _, listed := range devices.Devices {
					if listed.ID != deviceID {
						continue
					}
					if listed.Agent == nil || listed.Agent.StateDigest == "" {
						return "", ipc.NewError(ipc.CodeDisconnected, msg.T("The device did not return the terminal state and may be offline"))
					}
					return listed.Agent.StateDigest, nil
				}
				return "", ipc.NewError(ipc.CodeNotFound, msg.T("The device does not exist or has been revoked"))
			},
			RemoteSessions: func(ctx context.Context, waitMS int) (session.AggregateList, error) {
				// The linked account decides which devices this desktop sees;
				// the server lists only that account's devices, in one request.
				link, err := syncService.LinkGet(ctx)
				if err != nil {
					return session.AggregateList{}, err
				}
				if !link.IsConfigured() {
					return session.AggregateList{Hosts: []session.AggregateHostStatus{}, Sessions: []session.AggregateSession{}, Complete: true}, nil
				}
				raw, err := syncService.Remote().ListSessions(ctx, waitMS)
				if err != nil {
					return session.AggregateList{}, err
				}
				var list session.AggregateList
				if err := json.Unmarshal(raw, &list); err != nil {
					return session.AggregateList{}, ipc.WrapError(ipc.CodeInternal, msg.T("The session list returned by the server cannot be parsed"), err)
				}
				self := ""
				if services.LocalHelperExposure != nil {
					// This desktop's own local terminals are listed locally.
					self = services.LocalHelperExposure.Status().DeviceID
				}
				return withoutDevice(list, self), nil
			},
		})
	}
	retention, err := NewRetentionRunner(RetentionConfig{
		Store: database, Policy: StoreRetentionPolicy(database), Interval: config.RetentionInterval,
		AttemptTimeout: config.RetentionAttemptTimeout, Logger: config.Config.Logger,
	})
	if err != nil {
		return nil, err
	}
	kubeService := newProductionKubeService(database, credentialVault, sessionManager, config.Desktop, egress, config.Config.Events)
	forwardService = forward.NewService(forward.Config{
		Provider: forward.DialerProviderFunc(sessionManager.CurrentDialerFor),
		Kube:     kubePortForwarder{service: kubeService},
		Rules:    database,
		IsProduction: func(ctx context.Context, environment string) (bool, error) {
			return guard.IsProductionEnvironment(ctx, database, environment)
		},
		SessionHost: func(ctx context.Context, sessionID string) (string, error) {
			connected, err := sessionManager.SessionFor(productionSessionRequestContext(ctx), sessionID)
			if err != nil {
				return "", err
			}
			return connected.Asset().ID, nil
		},
		Policy: forward.Policy{Desktop: config.Desktop},
		// Read through a short cache on each target check; the server also calls RecheckRemoteTargets after the
		// administrator changes them, which closes the open connections of forwards whose target is now refused.
		TargetSettings: func(ctx context.Context) (netguard.Settings, error) {
			return account.ForwardTargetSettings(ctx, database)
		},
		OnError: func(err error) { config.Config.Logger.Warn("forward lifecycle error", "error", err) },
	})
	syncService.SetForwardRuleBusy(forwardService.RuleRunning)
	sessionManager.AddSessionInUseProbe(forwardService.InUse)
	// The forward runtime drives auto-start rules on connect, opt-in startup
	// recovery, and the crash staging reaper over the chunked-upload registry's
	// known staging directories; upload begin resumes crashed staging through
	// the runtime so resume and reaping share one lifecycle.
	fsUploads.targetsPath = filepath.Join(config.DataDir, "chunked-staging-targets.json")
	if config.Desktop {
		fsUploads.downloadStaging = newDownloadStagingRecord(filepath.Join(config.DataDir, downloadStagingEntry))
	}
	fsUploads.sessionAsset = func(ctx context.Context, sessionID string) (string, error) {
		connected, err := sessionManager.SessionFor(productionSessionRequestContext(ctx), sessionID)
		if err != nil {
			return "", err
		}
		return connected.Asset().ID, nil
	}
	fsUploads.reapFilesystem = func(ctx context.Context, owner, assetID string) (base.FileSystem, error) {
		ownerCtx := ownerContext(ctx, owner)
		infos, err := sessionManager.ListSessionsFor(ownerCtx)
		if err != nil {
			return nil, err
		}
		for _, info := range infos {
			if info.AssetID != assetID {
				continue
			}
			transport, err := sessionManager.TransportFor(ownerCtx, info.ID)
			if err != nil {
				return nil, err
			}
			provider, ok := transport.(base.FileTransport)
			if !ok {
				return nil, fmt.Errorf("%w: session transport has no filesystem", base.ErrUnsupported)
			}
			return provider.FileSystem(ownerCtx)
		}
		return nil, fmt.Errorf("no live session for asset %s: %w", assetID, session.ErrSessionNotFound)
	}
	forwardRuntime = newForwardRuntime(forwardRuntimeConfig{
		Forward:        forwardService,
		Sessions:       sessionManager,
		Store:          database,
		Logger:         config.Config.Logger,
		ReaperInterval: config.ForwardReaperInterval, ReaperMinAge: defaultForwardReaperMinAge,
		ReapTargets:          fsUploads.stagingTargets,
		RecoverySettingsPath: filepath.Join(config.DataDir, "forward-recovery.json"),
	})
	fsUploads.resumeStaging = forwardRuntime.ResumeUploadStaging
	services = ProductionServices{
		LocalHelper:   localHelper,
		stateRules:    stateRules,
		deviceInstall: deviceInstall,
		Store:         database, Vault: credentialVault, Sync: syncService, Profiles: profileManager, Privacy: privacyManager,
		Database:      newProductionDatabaseService(database, credentialVault, sessionManager, egress),
		RemoteDesktop: newProductionRemoteDesktopService(database, credentialVault, sessionManager, egress, gate),
		Kube:          kubeService,
		Wake:          newProductionWakeService(database, sessionManager, egress),
		Egress:        egress,
		gate:          gate,
		Mount: mount.NewService(mount.Config{Auditor: database, MultiUser: !shared, SessionHost: func(ctx context.Context, sessionID string) (string, error) {
			connected, err := sessionManager.SessionFor(productionSessionRequestContext(ctx), sessionID)
			if err != nil {
				return "", err
			}
			return connected.Asset().ID, nil
		}}),
		Sessions:  sessionManager,
		Forward:   forwardService,
		hostPorts: hostPortsService, hostProcs: hostProcsService, hostMonitor: hostMonitorService,
		Docker: dockerService, Retention: retention, hostKeys: hostKeys, sshConnector: sshConnector, dataDir: config.DataDir,
		desktop:        config.Desktop,
		mcpEndpoint:    config.MCPEndpoint,
		mcpHandler:     config.MCPHandler,
		multiUser:      !shared,
		hostKeysShared: config.Desktop || owner.OpenAccess(ctx),
		stagedBlobs:    config.StagedBlobs,
		fsUploads:      fsUploads,
		Transcripts:    transcriptWriter,
		aiRetention:    newAIRetentionComponent(database, config.RetentionInterval),
		Events:         config.Config.Events,
		DevicePaths:    devicePaths,
		deviceModes:    deviceModes,
	}
	services.LocalHelperExposure = newProductionLocalHelperExposure(config.Desktop, config.DataDir, config.Config.Version, localHelper, database, credentialVault, syncService, config.Config.Logger)
	services.channelBridge = newTerminalBridge(sessionManager, streams)
	services.retryDeferredUpgrade = dataUpgrade.retry
	services.ScreenInsets = config.ScreenInsets
	services.SystemNotifier = config.SystemNotifier
	services.OpenExternalURL = config.OpenExternalURL
	services.finishLocalErase = config.FinishLocalErase
	if executableErr == nil {
		services.Update = &update.Manager{
			CurrentVersion: config.Config.Version,
			GOOS:           runtime.GOOS,
			GOARCH:         runtime.GOARCH,
			CanInstall:     config.Desktop,
			ExePath:        executablePath,
			// A downloaded update waits here for the restart that applies it, across launches.
			StageDir:    filepath.Join(config.DataDir, "update"),
			RestartFunc: config.RestartFunc,
			Emit: func(ctx context.Context, progress update.Progress) {
				_ = ipc.Emit(ctx, config.Config.Events, ipc.TopicUpdateProgress, progress)
			},
		}
		if config.Desktop {
			// The channel is read from this machine's own database even when the desktop is connected to a
			// remote server, and it is never synced.
			services.updateChannels = database
			services.Update.ChannelProvider = update.ChannelProviderFor(database)
			services.Update.ChannelLookup = update.ChannelLookupFor(database)
		}
	}
	// The skills manager is built before the AI runtime so composeAIRuntime
	// can hand the very same instance to the tools registry (load_skill) that
	// the ai-skills IPC module later registers: one manager, one per-owner
	// cache, no split state.
	skillsManager, err := skills.NewManager(ctx, database, skills.WithShared(config.Desktop || owner.OpenAccess(ctx)))
	if err != nil {
		return nil, err
	}
	services.Skills = skillsManager
	syncService.SetSkills(skillsManager)
	if err := composeAIRuntime(ctx, &services); err != nil {
		services.closeAIRuntime()
		return nil, err
	}
	config.Config.Modules = append([]Module{
		{Name: "ai-skills", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
			return skills.RegisterIPC(dispatcher, services.Skills)
		}},
		{Name: "watch", RegisterCommands: services.watches.registerCommands, Component: services.watches},
		{Name: "forward-runtime", RegisterCommands: forwardRuntime.registerCommands, Component: forwardRuntime},
	}, config.Config.Modules...)
	production, err := NewProductionWithServices(config.Config, services)
	if err != nil {
		services.closeAIRuntime()
		return nil, err
	}
	production.Services.terminalCommands.helpers = helperService
	if config.Desktop {
		var reconcileExposure func()
		if services.LocalHelperExposure != nil {
			reconcileExposure = services.LocalHelperExposure.Reconcile
		}
		syncService.SetLinkChanged(onSyncLinkChanged(reconcileExposure, production.Services.sessionAggregate))
	}
	return production, nil
}

type productionUpgradeCoordinator struct {
	database *store.Store
	shared   bool
	logger   *slog.Logger
	events   ipc.Emitter

	mu       sync.Mutex
	deferred bool
}

func (c *productionUpgradeCoordinator) migrate(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	report, err := upgrade.Migrate(ctx, c.database.GORM(), c.shared)
	if err != nil {
		return err
	}
	c.deferred = report.DeferredNoActiveSuperadmin
	c.report(ctx, report)
	return nil
}

func (c *productionUpgradeCoordinator) retry(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.deferred {
		return
	}
	report, err := upgrade.Migrate(ctx, c.database.GORM(), c.shared)
	if err != nil {
		c.logger.Error("data upgrade retry after active superadmin creation failed", "error", err)
		c.emit(ctx, msg.T("The data upgrade retry after the first super administrator was created failed. The original data was kept; check the server logs."))
		return
	}
	c.deferred = report.DeferredNoActiveSuperadmin
	c.report(ctx, report)
}

func (c *productionUpgradeCoordinator) report(ctx context.Context, report upgrade.Report) {
	aiSettings := report.AISettings.Total()
	values := []any{
		"ownership_assigned", report.Ownership.Assigned,
		"ownership_conflicts", report.Ownership.Conflicts,
		"layout_copied", report.Layout.Copied,
		"layout_existing", report.Layout.Existing,
		"layout_conflicts", report.Layout.Conflicts,
		"cron_assigned", report.AI.CronJobsAssigned,
		"cron_disabled", report.AI.CronJobsDisabled,
		"runs_assigned", report.AI.RunsAssigned,
		"messages_assigned", report.AI.MessagesAssigned,
		"run_events_assigned", report.AI.RunEventsAssigned,
		"hitl_runs_assigned", report.AI.HitlRunsAssigned,
		"checkpoints_assigned", report.AI.CheckpointsAssigned,
		"ai_unattributed", report.AI.Unattributed,
		"ai_settings_migrated", aiSettings.Migrated,
		"ai_settings_existing", aiSettings.Existing,
		"ai_settings_conflicts", aiSettings.Conflicts,
		"ai_settings_tombstoned", aiSettings.Tombstoned,
	}
	if report.DeferredNoActiveSuperadmin {
		c.logger.Warn("data upgrade deferred until an active superadmin is created", values...)
		c.emit(ctx, msg.T("The data upgrade is deferred: waiting for the first active superadmin; check the server log for retained and orphaned record counts"))
		return
	}
	conflicts := report.Ownership.Conflicts + report.Layout.Conflicts + aiSettings.Conflicts
	// Only what this run found is surfaced as a warning; rows already left
	// ownerless by an earlier run (ai_unattributed) are logged as a count.
	if conflicts > 0 || report.AI.CronJobsDisabled > 0 || aiSettings.Tombstoned > 0 {
		c.logger.Warn("data upgrade completed with preserved or unattended entries", values...)
		c.emit(ctx, msg.T("The data upgrade has conflicts or orphaned records that were not handled automatically; the original records were kept, so check the server log"))
		return
	}
	changed := report.Ownership.Assigned+report.Layout.Copied+aiSettings.Migrated > 0 || report.AI.Changed()
	if changed {
		c.logger.Info("completed data upgrade", values...)
	}
}

func (c *productionUpgradeCoordinator) emit(ctx context.Context, message string) {
	_ = ipc.Emit(ctx, c.events, ipc.TopicAppError, ipc.AppErrorEvent{Code: "data_upgrade", Message: message})
}

type channelOwnerStreamFactory struct {
	mu       sync.Mutex
	factory  ipc.StreamFactory
	sessions *session.Manager
}

type channelOwnerBinaryStream struct {
	ipc.BinaryStream
	sessions   *session.Manager
	channelID  string
	generation uint64
}

func (s *channelOwnerBinaryStream) Close() error {
	err := s.BinaryStream.Close()
	s.sessions.UnregisterChannelOwner(s.channelID, s.generation)
	return err
}

// jsonStream returns the underlying channel when it also carries in-band JSON
// control frames; the wrapper does not claim ipc.JSONStream itself.
func (s *channelOwnerBinaryStream) jsonStream() (ipc.JSONStream, bool) {
	stream, ok := s.BinaryStream.(ipc.JSONStream)
	return stream, ok
}

func (s *channelOwnerBinaryStream) UnwrapStream() any { return s.BinaryStream }

func (s *channelOwnerBinaryStream) CloseGracefully() error {
	stream, ok := s.BinaryStream.(interface{ CloseGracefully() error })
	if !ok {
		return s.Close()
	}
	return stream.CloseGracefully()
}

func (s *channelOwnerBinaryStream) TrySendBinary(ctx context.Context, data []byte) error {
	if stream, ok := s.BinaryStream.(interface {
		TrySendBinary(context.Context, []byte) error
	}); ok {
		return stream.TrySendBinary(ctx, data)
	}
	return s.BinaryStream.SendBinary(ctx, data)
}

type channelOwnerJSONStream struct {
	ipc.JSONStream
	sessions   *session.Manager
	channelID  string
	generation uint64
}

func (s *channelOwnerJSONStream) Close() error {
	err := s.JSONStream.Close()
	s.sessions.UnregisterChannelOwner(s.channelID, s.generation)
	return err
}

func (s *channelOwnerJSONStream) UnwrapStream() any { return s.JSONStream }

func (s *channelOwnerJSONStream) CloseGracefully() error {
	stream, ok := s.JSONStream.(interface{ CloseGracefully() error })
	if !ok {
		return s.Close()
	}
	return stream.CloseGracefully()
}

func (s *channelOwnerJSONStream) TrySendJSON(ctx context.Context, data json.RawMessage) error {
	if stream, ok := s.JSONStream.(interface {
		TrySendJSON(context.Context, json.RawMessage) error
	}); ok {
		return stream.TrySendJSON(ctx, data)
	}
	return s.JSONStream.SendJSON(ctx, data)
}

func (f *channelOwnerStreamFactory) OpenBinary(ctx context.Context, channel ipc.ChannelRef) (ipc.BinaryStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ownerID, _ := ipc.UserIDFromContext(ctx)
	if err := f.sessions.CheckChannelOwner(channel.ID, ownerID); err != nil {
		return nil, err
	}
	stream, err := f.factory.OpenBinary(ctx, channel)
	if err != nil {
		return nil, err
	}
	generation, err := f.sessions.RegisterChannelOwner(channel.ID, ownerID)
	if err != nil {
		_ = stream.Close()
		return nil, err
	}
	return &channelOwnerBinaryStream{BinaryStream: stream, sessions: f.sessions, channelID: channel.ID, generation: generation}, nil
}

func (f *channelOwnerStreamFactory) OpenJSON(ctx context.Context, channel ipc.ChannelRef) (ipc.JSONStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ownerID, _ := ipc.UserIDFromContext(ctx)
	if err := f.sessions.CheckChannelOwner(channel.ID, ownerID); err != nil {
		return nil, err
	}
	stream, err := f.factory.OpenJSON(ctx, channel)
	if err != nil {
		return nil, err
	}
	generation, err := f.sessions.RegisterChannelOwner(channel.ID, ownerID)
	if err != nil {
		_ = stream.Close()
		return nil, err
	}
	return &channelOwnerJSONStream{JSONStream: stream, sessions: f.sessions, channelID: channel.ID, generation: generation}, nil
}

func openProductionStore(ctx context.Context, config ProductionConfig) (*store.Store, error) {
	if config.DB.Backend != "" && config.DB.Backend != store.BackendSQLite {
		return store.OpenBackend(ctx, config.DB, store.OpenOptions{Logger: config.Config.Logger})
	}
	return store.OpenWithOptions(ctx, filepath.Join(config.DataDir, "data.db"), store.OpenOptions{Logger: config.Config.Logger})
}

// helperUploadLimitFromEnv reads the optional helper upload cap in KiB/s; unset or invalid means unlimited.
func helperUploadLimitFromEnv(logger *slog.Logger) int64 {
	raw := strings.TrimSpace(os.Getenv("NEXTERM_HELPER_UPLOAD_KIB_PER_SEC"))
	if raw == "" {
		return 0
	}
	kib, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || kib <= 0 || kib > maxHelperUploadKiBPerSec {
		logger.Warn("ignoring NEXTERM_HELPER_UPLOAD_KIB_PER_SEC; the helper upload stays unlimited", "value", raw)
		return 0
	}
	return kib << 10
}

// maxHelperUploadKiBPerSec keeps the byte conversion far from overflow.
const maxHelperUploadKiBPerSec = 1 << 30
