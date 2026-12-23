package production

import (
	"context"
	"net/http"

	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/privacy"
	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/ai/takeover"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	core "github.com/Hello-CTF/NexTerm/internal/app"
	"github.com/Hello-CTF/NexTerm/internal/db"
	"github.com/Hello-CTF/NexTerm/internal/docker"
	"github.com/Hello-CTF/NexTerm/internal/execbatch"
	"github.com/Hello-CTF/NexTerm/internal/fleet/exposure"
	"github.com/Hello-CTF/NexTerm/internal/forward"
	"github.com/Hello-CTF/NexTerm/internal/hostmonitor"
	"github.com/Hello-CTF/NexTerm/internal/hostports"
	"github.com/Hello-CTF/NexTerm/internal/hostprocs"
	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/kube"
	"github.com/Hello-CTF/NexTerm/internal/localhelper"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/mount"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
	p2pclient "github.com/Hello-CTF/NexTerm/internal/p2p/client"
	"github.com/Hello-CTF/NexTerm/internal/remotedesktop"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/update"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"github.com/Hello-CTF/NexTerm/internal/wol"
)

type Application = core.Application
type Config = core.Config
type Module = core.Module
type Component = core.Component
type ComponentFuncs = core.ComponentFuncs
type RetentionRunner = core.RetentionRunner
type RetentionConfig = core.RetentionConfig

var NewRetentionRunner = core.NewRetentionRunner
var StoreRetentionPolicy = core.StoreRetentionPolicy

// ScreenInsets is the system bar (status bar/navigation bar/notch) occupation on the four edges, in dp.
// Injected by the desktop via the wails Screen API; when server is nil, the system_insets command is not registered.
type ScreenInsets struct {
	Top    int `json:"top"`
	Bottom int `json:"bottom"`
	Left   int `json:"left"`
	Right  int `json:"right"`
}

type ProductionServices struct {
	// deviceInstall is the installation fingerprint the cron device ID is checked against.
	deviceInstall string
	Store         *store.Store
	Vault         *vault.Vault
	Sync          *syncservice.Service
	Profiles      *profiles.Manager
	Privacy       *privacy.Manager
	Database      *db.Service
	RemoteDesktop *remotedesktop.Service
	Kube          *kube.Service
	Wake          *wol.Service
	Mount         *mount.Service
	Sessions      *session.Manager
	ExecBatches   *execbatch.Service
	Runbook       *runbookIPCService
	Forward       *forward.Service
	// Egress is the multi-user server's outbound connection policy for the connections the server opens for an
	// account; nil on the desktop, mobile and a server without accounts.
	Egress *netguard.Egress
	// gate refuses background work for encrypted accounts; nil where there are no accounts.
	gate        ownerGate
	voice       *voiceRuntime
	Docker      *docker.Service
	hostPorts   *hostports.Service
	hostProcs   *hostprocs.Service
	hostMonitor *hostmonitor.Service
	Retention   *RetentionRunner
	Guard       *guard.Manager
	Agent       *agent.Runner
	Takeover    *takeover.Manager
	// Skills is the single skills manager instance shared by the ai-skills
	// IPC surface and the agent tools registry (load_skill), so per-owner
	// caches and overrides never split across two managers.
	Skills *skills.Manager
	// LocalHelper runs local terminals in a detached helper; nil keeps them
	// in this process.
	LocalHelper *localhelper.Service
	// LocalHelperExposure exposes the local terminals of a desktop to its
	// server account when the user turns it on; nil elsewhere.
	LocalHelperExposure *exposure.Controller
	// DevicePaths moves device streams between the relay and direct legs; desktop and mobile only.
	DevicePaths      *p2pclient.Manager
	deviceModes      deviceModeStore
	stateRules       *stateRulesRuntime
	Events           ipc.Emitter
	Update           *update.Manager
	ScreenInsets     func(context.Context) (ScreenInsets, error)
	SystemNotifier   SystemNotifier
	OpenExternalURL  func(string)
	finishLocalErase func(context.Context, LocalEraseScreen) error
	channelBridge    *terminalBridge
	previewRelay     *previewRelayManager
	terminalCommands *terminalCommandService
	fsUploads        *fsChunkUploadRegistry
	fsWatches        *fsWatchHub
	hostKeys         *productionHostKeyStore
	sshConnector     *productionConnector
	stagedBlobs      StagedBlobResolver
	dataDir          string
	desktop          bool
	mcpEndpoint      mcpserver.NewEndpoint
	mcpHandler       mcpserver.NewHandler
	// serverMCP is the browser-mode server's MCP endpoint; nil on the desktop and where MCP is not offered.
	serverMCP *ServerMCP
	multiUser bool // account-isolated server: server-path import sources and Kubernetes exec are refused
	// updateChannels stores the per-machine release channel; set on the desktop only.
	updateChannels update.ChannelStore
	hostKeysShared bool
	aiRelease      func()
	// aiTools is the assistant's tool registry, which the MCP server shares.
	aiTools          *tools.Registry
	cron             *cronRuntime
	watches          *watchService
	Transcripts      *transcriptWriter
	aiRetention      *aiRetentionComponent
	inventory        *inventoryService
	sessionAggregate *sessionAggregateService

	retryDeferredUpgrade func(context.Context)
}

type Production struct {
	*Application
	Services       ProductionServices
	accountCleanup accountCleanupState
}

func NewProductionWithServices(config Config, services ProductionServices) (*Production, error) {
	if config.VaultStatus == nil && services.Vault != nil {
		config.VaultStatus = func(context.Context) (any, error) {
			return services.Vault.Status(), nil
		}
	}
	if config.Streams == nil && services.Sessions != nil {
		config.Streams = hub.StreamFactory{Hub: services.Sessions.Hub()}
	}
	if services.ExecBatches == nil && services.Sessions != nil {
		var auditor execbatch.Auditor
		var history execbatch.History
		if services.Store != nil {
			auditor = services.Store
			history = services.Store
		}
		services.ExecBatches = newExecBatchServiceWithSettings(services.Sessions, services.Store, auditor, services.Store, history)
	}
	if services.Runbook == nil && services.Sessions != nil {
		services.Runbook = newProductionRunbookIPC(services.ExecBatches, services.Store)
	}
	if services.channelBridge == nil {
		services.channelBridge = newTerminalBridge(services.Sessions, config.Streams)
	}
	if services.previewRelay == nil && services.Sync != nil {
		services.previewRelay = newPreviewRelayManager(services.Sessions, services.Sync.Remote(), services.Sync, nil)
	}
	if services.fsUploads == nil {
		services.fsUploads = newFSChunkUploadRegistry(config.Logger)
	}
	if services.fsWatches == nil && services.Sessions != nil {
		services.fsWatches = newSessionFSWatchHub(services.Sessions, services.Events, config.Logger)
	}
	if services.fsWatches != nil && services.sshConnector != nil && services.sshConnector.files != nil {
		changed := services.fsWatches.transportChanged
		services.sshConnector.files.changed.Store(&changed)
	}
	if services.terminalCommands == nil {
		services.terminalCommands = newTerminalCommandService(services.Store, services.Sessions, services.Docker, services.channelBridge, services.hostKeys, services.sshConnector, services.Events, services.stagedBlobs, services.desktop)
	}
	services.terminalCommands.fsUploads = services.fsUploads
	services.terminalCommands.egress = services.Egress
	services.terminalCommands.localHelper = services.LocalHelper
	if services.previewRelay != nil {
		services.terminalCommands.previewOwners = services.previewRelay
	}
	if services.Database != nil {
		services.terminalCommands.databases = services.Database
	}
	if config.RetentionStatus == nil && services.Retention != nil {
		config.RetentionStatus = services.Retention.Status
	}
	if services.sessionAggregate == nil && services.Sessions != nil {
		services.sessionAggregate = newSessionAggregateService(services.Sessions, services.sshConnector, services.Events)
		services.sessionAggregate.localDigest = localHelperDigest(services.LocalHelper)
		services.sessionAggregate.localInstance = localHelperInstanceID(services.LocalHelper)
	}
	if services.voice == nil && services.Store != nil {
		services.voice = newVoiceRuntime(services.Store, services.Profiles, services.Privacy, services.desktop)
	}
	if services.inventory == nil && services.Store != nil {
		services.inventory = newInventoryService(services.Store, services.Events, services.desktop, services.dataDir,
			withInventoryDockerAccess(services.Sessions, services.Docker), withInventoryMultiUser(services.multiUser), withInventoryOwnerGate(services.gate))
	}
	config.Modules = append(productionModules(services), config.Modules...)
	application, err := core.New(config)
	if err != nil {
		return nil, err
	}
	production := &Production{Application: application, Services: services}
	// The runbook service is built above (or supplied); wire it into the
	// account cleanup lifecycle so an owner cleanup also cancels that owner's
	// live runbook runs.
	if services.Runbook != nil {
		production.SetRunbookCleanup(services.Runbook)
	}
	return production, nil
}

func (p *Production) SyncObjectHandler() http.Handler {
	if p.Services.Sync == nil {
		return nil
	}
	return p.Services.Sync.ObjectHandler()
}

// RetryDeferredUpgrade runs only after startup deferred data migration for
// lack of an active superadmin. Errors are reported through logs and AppError.
func (p *Production) RetryDeferredUpgrade(ctx context.Context) {
	if p.Services.retryDeferredUpgrade != nil {
		p.Services.retryDeferredUpgrade(ctx)
	}
}

func productionModules(services ProductionServices) []Module {
	modules := make([]Module, 0, 10)
	if services.Store != nil {
		modules = append(modules, Module{
			Name: "store",
			RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
				if err := registerStoreCommandsWithHostKeyMode(dispatcher, services.Store, services.hostKeys, services.dataDir, services.desktop, services.hostKeysShared); err != nil {
					return err
				}
				if services.Vault != nil {
					return registerSSHImportCommands(dispatcher, services.Store, services.Vault, services.desktop, services.multiUser)
				}
				return nil
			},
			Component: closeStoreComponent(services.Store, services.Agent),
		})
		modules = append(modules, Module{
			Name: "production-settings",
			RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
				return registerProductionSettingsCommands(dispatcher, services.Store)
			},
		})
	}
	if services.inventory != nil {
		modules = append(modules, Module{
			Name: "inventory", RegisterCommands: services.inventory.registerCommands, Component: services.inventory,
		})
	}
	if services.Vault != nil {
		modules = append(modules, Module{
			Name: "vault",
			RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
				return registerVaultCommands(dispatcher, services.Vault, services.Store, services.Events, services.desktop)
			},
			Component: newVaultComponent(services.Vault),
		})
	}
	if services.Sync != nil {
		modules = append(modules, Module{Name: "sync", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
			if err := services.Sync.RegisterCommands(dispatcher); err != nil {
				return err
			}
			if err := registerSyncApplyCommands(dispatcher, services.Sync); err != nil {
				return err
			}
			if err := registerSyncCompareCommands(dispatcher, services.Sync); err != nil {
				return err
			}
			if err := registerRemoteCommands(dispatcher, services.Sync); err != nil {
				return err
			}
			if services.Store != nil {
				if err := registerTranscriptShareCommands(dispatcher, services.Sync.Remote(), services.Store); err != nil {
					return err
				}
			}
			if services.previewRelay != nil {
				if err := registerPreviewRelayCommands(dispatcher, services.previewRelay); err != nil {
					return err
				}
			}
			return nil
		}, Component: services.Sync})
		if services.previewRelay != nil {
			modules = append(modules, Module{Name: "preview-relay", Component: services.previewRelay})
		}
		hostShare := newHostShareIPC(services.Sync.Remote())
		modules = append(modules, Module{
			Name: "host-share-terminal",
			RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
				return registerHostShareCommands(dispatcher, hostShare)
			},
			Component: hostShare,
		})
	}
	if services.Store != nil {
		modes := services.deviceModes
		if modes.store == nil {
			modes = newDeviceModeStore(services.Store)
		}
		paths := &devicePathService{manager: services.DevicePaths, modes: modes}
		if services.Sync != nil && services.DevicePaths != nil {
			remote := services.Sync.Remote()
			paths.deviceName = func(ctx context.Context, deviceID string) string {
				devices, err := remote.ListDevices(ctx)
				if err != nil {
					return ""
				}
				for _, device := range devices.Devices {
					if device.ID == deviceID {
						return device.Name
					}
				}
				return ""
			}
		}
		module := Module{Name: "device-path", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
			return registerDevicePathCommands(dispatcher, paths)
		}}
		if services.DevicePaths != nil {
			manager := services.DevicePaths
			stopWatch := func() {}
			module.Component = core.ComponentFuncs{
				StartFunc: func(ctx context.Context) error {
					watchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
					stopWatch = cancel
					go manager.WatchNetwork(watchCtx, devicePathNetworkPoll)
					return nil
				},
				ShutdownFunc: func(context.Context) error {
					stopWatch()
					manager.Close()
					return nil
				},
			}
		}
		modules = append(modules, module)
	}
	if services.Profiles != nil {
		modules = append(modules, Module{
			Name: "ai-profiles",
			RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
				var runs conversationRunGuard
				if services.Agent != nil {
					runs = services.Agent
				}
				if err := registerAICommandsGuarded(dispatcher, services.Profiles, services.Store, runs, productionScopeValidator(&services)); err != nil {
					return err
				}
				return registerAIWorkbenchCommands(dispatcher, services.Store, services.stagedBlobs)
			},
		})
	}
	if services.Privacy != nil {
		modules = append(modules, Module{Name: "ai-privacy", Component: services.Privacy, RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
			return registerPrivacyCommands(dispatcher, services.Privacy)
		}})
	}
	if services.Database != nil {
		modules = append(modules, Module{Name: "database", RegisterCommands: services.Database.RegisterCommands, Component: services.Database})
	}
	if services.RemoteDesktop != nil {
		modules = append(modules, Module{Name: "remotedesktop", RegisterCommands: services.RemoteDesktop.RegisterCommands, Component: services.RemoteDesktop})
	}
	if services.Kube != nil {
		modules = append(modules, Module{Name: "kube", RegisterCommands: services.Kube.RegisterCommands, Component: services.Kube})
	}
	if services.Wake != nil {
		modules = append(modules, Module{Name: "wake", RegisterCommands: services.Wake.RegisterCommands})
	}
	if services.Mount != nil {
		modules = append(modules, Module{Name: "mount", RegisterCommands: services.Mount.RegisterCommands, Component: services.Mount})
	}
	if services.Transcripts != nil {
		modules = append(modules, Module{Name: "transcript-writer", Component: services.Transcripts})
	}
	if services.Sessions != nil {
		logTails := newLogTailIPCService(services.Sessions, services.desktop)
		runbookIPC := services.Runbook
		if runbookIPC == nil {
			runbookIPC = newProductionRunbookIPC(services.ExecBatches, services.Store)
		}
		modules = append(modules, Module{
			Name: "session",
			RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
				if err := services.terminalCommands.registerSession(dispatcher); err != nil {
					return err
				}
				if err := services.terminalCommands.registerTranscripts(dispatcher); err != nil {
					return err
				}
				if err := registerExecBatchCommands(dispatcher, services.ExecBatches, services.Store, services.Sessions); err != nil {
					return err
				}
				if services.Store != nil {
					if err := registerTargetSetCommands(dispatcher, execbatch.NewTargetSetService(services.Store)); err != nil {
						return err
					}
				}
				if err := registerExecBatchProgressCommands(dispatcher, services.ExecBatches); err != nil {
					return err
				}
				if err := registerExecBatchHealthCommands(dispatcher, services.ExecBatches, services.terminalCommands, services.Store); err != nil {
					return err
				}
				if err := runbookIPC.register(dispatcher); err != nil {
					return err
				}
				return registerAssetMaintenanceCommands(dispatcher, services.Store, services.ExecBatches, services.terminalCommands)
			},
			Component: services.Sessions,
		})
		modules = append(modules, Module{
			Name:      "runbook-runs",
			Component: ComponentFuncs{ShutdownFunc: runbookIPC.Shutdown},
		})
		modules = append(modules, Module{
			Name:             "log-tail",
			RegisterCommands: logTails.register,
			Component:        ComponentFuncs{ShutdownFunc: logTails.Shutdown},
		})
	}
	if services.Sessions != nil {
		aggregate := services.sessionAggregate
		modules = append(modules, Module{
			Name:             "session-aggregate",
			RegisterCommands: aggregate.register,
			Component:        ComponentFuncs{ShutdownFunc: aggregate.shutdown},
		})
	}
	if services.fsUploads != nil {
		modules = append(modules, Module{Name: "fs-chunk-uploads", Component: services.fsUploads})
	}
	if services.fsWatches != nil {
		watches := services.fsWatches
		modules = append(modules, Module{
			Name:             "fs-watches",
			RegisterCommands: watches.register,
			Component:        ComponentFuncs{ShutdownFunc: watches.shutdown},
		})
	}
	if services.stateRules != nil {
		if services.Profiles != nil {
			services.stateRules.draftModel = stateRuleModelFactory(aiModelFactory(services.Profiles))
		}
		modules = append(modules, Module{Name: "state-rules", RegisterCommands: services.stateRules.registerCommands})
	}
	// Registered without the AI runtime too, so the terminal can say that AI is unavailable.
	aiCommands := &aiCommandRuntime{}
	if services.Profiles != nil {
		aiCommands.model = aiCommandModelFactory(aiModelFactory(services.Profiles))
	}
	modules = append(modules, Module{Name: "ai-command", RegisterCommands: aiCommands.registerCommands})
	if services.Store != nil {
		voiceInput := services.voice
		if services.Sync != nil {
			voiceInput.settings.WithSyncUser(services.Sync.SyncUserID)
		}
		voiceInput.egress = services.Egress
		modules = append(modules, Module{
			Name:             "voice",
			RegisterCommands: voiceInput.register,
			Component:        ComponentFuncs{ShutdownFunc: voiceInput.Shutdown},
		})
	}
	if services.Sessions != nil {
		localHelper := services.LocalHelper
		exposureController := services.LocalHelperExposure
		modules = append(modules, Module{
			Name: "local-helper",
			RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
				var settings localTerminalModeStore
				if services.Store != nil {
					settings = services.Store
				}
				onModeChange := func() {}
				if exposureController != nil {
					onModeChange = exposureController.Reconcile
				}
				if err := registerLocalHelperCommands(dispatcher, localHelper, settings, onModeChange); err != nil {
					return err
				}
				return registerLocalHelperExposureCommands(dispatcher, exposureController)
			},
			// Shutdown stops watching the helper; the helper and its local
			// terminals keep running after the app exits.
			Component: ComponentFuncs{
				// The desktop looks for a running helper at launch, so local
				// terminals of an earlier run are listed; it spawns none until a
				// durable local terminal needs one. A server starts the lifecycle
				// with its first local terminal.
				StartFunc: func(context.Context) error {
					if localHelper != nil && services.desktop {
						localHelper.Start()
					}
					if exposureController != nil {
						exposureController.Start()
					}
					return nil
				},
				ShutdownFunc: func(context.Context) error {
					// The exposed agent stops first: its bridges end, while the
					// helper and its terminals keep running.
					if exposureController != nil {
						exposureController.Close()
					}
					if localHelper != nil {
						localHelper.Close()
					}
					return nil
				},
			},
		})
	}
	if services.channelBridge != nil {
		modules = append(modules, Module{Name: "terminal-channel-bridge", Component: services.channelBridge})
	}
	if services.Forward != nil {
		modules = append(modules, Module{Name: "forward", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
			if err := services.Forward.RegisterCommands(dispatcher); err != nil {
				return err
			}
			return services.Forward.RegisterRuleCommands(dispatcher)
		}, Component: services.Forward})
	}
	if services.Docker != nil {
		modules = append(modules, Module{Name: "docker", RegisterCommands: services.terminalCommands.registerDocker, Component: closeDockerComponent(services.Docker)})
	}
	if services.hostPorts != nil {
		modules = append(modules, hostPortsModule(services.hostPorts))
	}
	if services.hostProcs != nil {
		modules = append(modules, hostProcsModule(services.hostProcs))
	}
	if services.hostMonitor != nil {
		modules = append(modules, hostMonitorModule(services.hostMonitor))
	}
	if module, ok := previewModule(services.desktop); ok {
		modules = append(modules, module)
	}
	if services.Retention != nil {
		modules = append(modules, Module{Name: "retention", Component: services.Retention})
	}
	if services.Agent != nil {
		modules = append(modules, agent.Module(services.Agent))
	}
	if services.cron != nil {
		modules = append(modules, cronModule(services.cron))
	}
	if services.aiRetention != nil {
		modules = append(modules, Module{Name: "ai-retention", Component: services.aiRetention})
	}
	if services.Takeover != nil {
		modules = append(modules, takeover.Module(services.Takeover))
	}
	if services.Update != nil {
		modules = append(modules, Module{Name: "update", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
			if err := registerUpdateCommands(dispatcher, services.Update); err != nil {
				return err
			}
			if services.updateChannels != nil {
				return registerUpdateChannelCommands(dispatcher, services.updateChannels, services.Update.ChannelChanged)
			}
			return nil
		}})
	}
	modules = append(modules, localEraseModule(services))
	modules = append(modules, Module{Name: "biometric", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
		return registerBiometricCommands(dispatcher, platformBiometric{}, biometricVaultState(services))
	}})
	modules = append(modules, Module{Name: "qr-scan", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
		return registerQRScanCommands(dispatcher, platformQRScan{})
	}})
	if services.dataDir != "" {
		diagnostics := newDiagnosticsService(services.dataDir, services.desktop, services.stagedBlobs, services.Store)
		modules = append(modules, Module{Name: "diagnostics", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
			nameRunningCapture(services.Store)
			return registerDiagnosticsCommands(dispatcher, diagnostics)
		}})
	}
	modules = append(modules, Module{Name: "system-insets", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
		return ipc.Register(dispatcher, "system_insets", func(ctx context.Context, _ *ipc.Call, _ struct{}) (ScreenInsets, error) {
			if services.ScreenInsets == nil {
				return ScreenInsets{}, nil
			}
			return services.ScreenInsets(ctx)
		})
	}})
	modules = append(modules, Module{Name: "system-notifications", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
		return registerSystemNotificationCommands(dispatcher, services.SystemNotifier)
	}})
	modules = append(modules, Module{Name: "external-url", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
		return registerExternalURLCommand(dispatcher, services.OpenExternalURL)
	}})
	modules = append(modules, mcpModule(&services))
	if services.aiRelease != nil {
		modules = append(modules, Module{Name: "ai-session-hooks", Component: aiHooksComponent{release: services.aiRelease}})
	}
	return modules
}

type aiHooksComponent struct{ release func() }

func biometricVaultState(services ProductionServices) vaultUnlockState {
	if services.Vault == nil {
		return nil
	}
	return services.Vault
}

func (c aiHooksComponent) Start(context.Context) error { return nil }

func (c aiHooksComponent) Shutdown(context.Context) error {
	c.release()
	return nil
}

// localHelperDigest reports the state digest of the local helper in its
// current state directory, empty while the helper is not running.
func localHelperDigest(helper *localhelper.Service) func() string {
	if helper == nil {
		return nil
	}
	return func() string {
		if helper.Status().State != localhelper.StateReady {
			return ""
		}
		digest, err := supervisor.LocalStateDigest(helper.StateDir())
		if err != nil {
			return ""
		}
		return digest
	}
}
