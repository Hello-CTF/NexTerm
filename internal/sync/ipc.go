package sync

import (
	"context"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const (
	CommandLinkGet           = "sync_link_get"
	CommandLinkSet           = "sync_link_set"
	CommandLinkMFA           = "sync_link_mfa"
	CommandLinkResetPassword = "sync_link_reset_password"
	CommandStatus            = "sync_status"
	CommandWake              = "sync_wake"
	CommandBundleRead        = "sync_bundle_read"
	CommandBundleWrite       = "sync_bundle_write"

	CommandDigest = "sync_digest"
	CommandExport = "sync_export"
	CommandImport = "sync_import"

	CommandTranscriptSyncOptIn = "transcript_sync_opt_in"

	CommandKindOptInGet   = "sync_kind_opt_in_get"
	CommandKindOptInSet   = "sync_kind_opt_in_set"
	CommandPreferencesGet = "sync_preferences_get"
	CommandPreferencesSet = "sync_preferences_set"
)

type TranscriptSyncOptInRequest struct {
	ID    string `json:"id"`
	OptIn bool   `json:"optIn"`
}

type LinkMFARequest struct {
	Code string `json:"code"`
}

type LinkResetPasswordRequest struct {
	NewPassword string `json:"newPassword"`
}

// KindOptIn is the per-account-user isolated sync opt-in view: known_host (host trust), AI model profiles, AI permissions,
// AI grants (device authorization and permission modes), and appearance shortcuts are enabled by default.
// State rules and AI skill overrides are enabled by default too; AI memory and scheduled jobs are off by default.
type KindOptIn struct {
	KnownHost    bool `json:"knownHost"`
	AIProfile    bool `json:"aiProfile"`
	AIPermission bool `json:"aiPermission"`
	AIGrant      bool `json:"aiGrant"`
	Preferences  bool `json:"preferences"`
	StateRules   bool `json:"stateRules"`
	Skills       bool `json:"skills"`
	Memory       bool `json:"memory"`
	Cron         bool `json:"cron"`
	Voice        bool `json:"voice"`
}

type KindOptInPatch struct {
	KnownHost    *bool `json:"knownHost,omitempty"`
	AIProfile    *bool `json:"aiProfile,omitempty"`
	AIPermission *bool `json:"aiPermission,omitempty"`
	AIGrant      *bool `json:"aiGrant,omitempty"`
	Preferences  *bool `json:"preferences,omitempty"`
	StateRules   *bool `json:"stateRules,omitempty"`
	Skills       *bool `json:"skills,omitempty"`
	Memory       *bool `json:"memory,omitempty"`
	Cron         *bool `json:"cron,omitempty"`
	Voice        *bool `json:"voice,omitempty"`
}

// kindOptInUserID resolves the owning user of the opt-in: the /rpc session-injected identity takes precedence; desktop anonymous
// direct connections fall back to the logged-in account session held by the engine (same fallback as preferenceUserID).
func (s *Service) kindOptInUserID(ctx context.Context) (string, bool) {
	if userID, ok := UserIDFromContext(ctx); ok && userID != "" {
		return userID, true
	}
	s.engine.sessionMu.Lock()
	defer s.engine.sessionMu.Unlock()
	if s.engine.session != nil && s.engine.session.userID != "" {
		return s.engine.session.userID, true
	}
	return "", false
}

// SyncUserID names the account whose sync switches apply to this request: the request's identity, or else the linked
// account of the device, also while the device is offline or its session is not restored yet.
func (s *Service) SyncUserID(ctx context.Context) (string, bool) {
	userID, err := s.preferenceUserID(ctx)
	if err != nil {
		// A locked vault hides the link, which cannot change until it is unlocked. The id is stored next to it.
		if _, linkErr := s.LinkGet(ctx); linkErr != nil {
			userID = s.lastAccount(ctx).UserID
		}
	}
	return userID, userID != ""
}

// KindOptInGet returns the owning user's opt-in; with no identity (anonymous and desktop engine not logged in) it returns all false (default off) without error.
func (s *Service) KindOptInGet(ctx context.Context) (KindOptIn, error) {
	return s.kindOptInView(ctx)
}

func (s *Service) kindOptInView(ctx context.Context) (KindOptIn, error) {
	userID, ok := s.kindOptInUserID(ctx)
	if !ok {
		return KindOptIn{}, nil
	}
	optIn, err := loadKindOptIn(ctx, s.store, userID)
	if err != nil {
		return KindOptIn{}, err
	}
	return optIn.view(), nil
}

// KindOptInSet only writes the owning user's own opt-in; with no identity (anonymous and desktop engine not logged in) it is always forbidden, and client-reported userIDs are not accepted (cross-user writes cannot happen).
func (s *Service) KindOptInSet(ctx context.Context, patch KindOptInPatch) (KindOptIn, error) {
	if patch.Cron != nil && !*patch.Cron {
		// Runs after settingsMu is released.
		defer func() {
			if follows, err := s.cronFollowsAccount(ctx); err == nil && !follows {
				s.dropCronAdoptions(ctx)
			}
		}()
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	userID, ok := s.kindOptInUserID(ctx)
	if !ok {
		return KindOptIn{}, ipc.NewError(ipc.CodeForbidden, msg.T("An account session is required to change the sync content switch"))
	}
	for _, spec := range optInSpecs {
		if enabled := spec.patch(patch); enabled != nil {
			if err := spec.set(s.store, ctx, userID, *enabled); err != nil {
				return KindOptIn{}, err
			}
		}
	}
	return s.kindOptInView(ctx)
}

func (s *Service) RegisterCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, CommandLinkGet, func(ctx context.Context, _ *ipc.Call, _ struct{}) (Link, error) {
				if err := s.requireDesktop(); err != nil {
					return Link{}, err
				}
				return s.LinkGet(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandLinkSet, func(ctx context.Context, _ *ipc.Call, input LinkPatch) (LinkResult, error) {
				if err := s.requireDesktop(); err != nil {
					return LinkResult{}, err
				}
				return s.LinkSet(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandLinkMFA, func(ctx context.Context, _ *ipc.Call, input LinkMFARequest) (LinkResult, error) {
				if err := s.requireDesktop(); err != nil {
					return LinkResult{}, err
				}
				return s.LinkMFA(ctx, input.Code)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandLinkResetPassword, func(ctx context.Context, _ *ipc.Call, input LinkResetPasswordRequest) (LinkResult, error) {
				if err := s.requireDesktop(); err != nil {
					return LinkResult{}, err
				}
				return s.LinkResetPassword(ctx, input.NewPassword)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandStatus, func(ctx context.Context, _ *ipc.Call, _ struct{}) (Status, error) {
				if err := s.requireDesktop(); err != nil {
					return Status{}, err
				}
				return s.Status(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandWake, func(_ context.Context, _ *ipc.Call, input WakeRequest) (struct{}, error) {
				if input.User {
					s.userRound.Store(true)
				}
				s.resume(true)
				return struct{}{}, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandTranscriptSyncOptIn, func(ctx context.Context, _ *ipc.Call, input TranscriptSyncOptInRequest) (struct{}, error) {
				if err := s.requireDesktop(); err != nil {
					return struct{}{}, err
				}
				if input.ID == "" {
					return struct{}{}, ipc.NewError(ipc.CodeBadParam, msg.T("The session recording ID cannot be empty"))
				}
				return struct{}{}, s.store.TranscriptSetSyncOptIn(ctx, input.ID, input.OptIn)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandBundleRead, func(ctx context.Context, _ *ipc.Call, input BundleFileRequest) (string, error) {
				return s.ReadBundleFileWithOptions(ctx, input.Path, BundleReadOptions{Password: input.Password})
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandBundleWrite, func(ctx context.Context, _ *ipc.Call, input BundleFileRequest) (*BundleWriteResult, error) {
				return s.WriteBundleFileWithOptions(ctx, input.Path, input.Content, BundleWriteOptions{Password: input.Password})
			})
		},
		// Asset bundle digest/export/import: one implementation shared by desktop and server, operating on the current backend's asset store;
		// session and CSRF are enforced by the /rpc transport layer in account mode; offline shared workspaces (no account) stay anonymously usable.
		func() error {
			return s.registerBundleCommands(dispatcher)
		},
		func() error {
			return errors.Join(s.registerE2EECommands(dispatcher), s.registerE2EESwitchCommands(dispatcher), s.registerE2EEWorkspaceCommands(dispatcher), s.registerE2EEDecisionCommands(dispatcher))
		},
		// Browser collect reads: offline shared workspaces (no account) stay anonymously usable; session and CSRF are enforced by the /rpc transport layer in account mode.
		func() error {
			return ipc.RegisterNested(dispatcher, CommandCollectAssets, func(ctx context.Context, _ *ipc.Call, input CollectAssetsRequest) (CollectAssetsResult, error) {
				return s.CollectAssets(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandCollectTombstones, func(ctx context.Context, _ *ipc.Call, input CollectTombstonesRequest) (CollectTombstonesResult, error) {
				return s.CollectTombstones(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandCollectCredentials, func(ctx context.Context, _ *ipc.Call, input CollectCredentialsRequest) (CollectCredentialsResult, error) {
				return s.CollectCredentials(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandCollectKnownHosts, func(ctx context.Context, _ *ipc.Call, input CollectKnownHostsRequest) (CollectKnownHostsResult, error) {
				return s.CollectKnownHosts(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandCollectAIProfiles, func(ctx context.Context, _ *ipc.Call, input CollectAIProfilesRequest) (CollectAIProfilesResult, error) {
				return s.CollectAIProfiles(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandCollectAIPermission, func(ctx context.Context, _ *ipc.Call, _ struct{}) (CollectAIPermission, error) {
				return s.CollectAIPermission(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandCollectAIGrants, func(ctx context.Context, _ *ipc.Call, _ struct{}) (CollectAIGrants, error) {
				return s.CollectAIGrants(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandCollectPreferences, func(ctx context.Context, _ *ipc.Call, _ struct{}) ([]CollectPreference, error) {
				return s.CollectPreferences(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandCollectKindObjects, func(ctx context.Context, _ *ipc.Call, input CollectKindObjectsRequest) (CollectKindObjectsResult, error) {
				return s.CollectKindObjects(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandCronForeignList, func(ctx context.Context, _ *ipc.Call, _ struct{}) ([]ForeignCronJob, error) {
				return s.ForeignCronJobs(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandCronForeignRemove, func(ctx context.Context, _ *ipc.Call, input ForeignCronRemoveRequest) (struct{}, error) {
				return struct{}{}, s.ForeignCronRemove(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandCronForeignAdopt, func(ctx context.Context, _ *ipc.Call, input ForeignCronAdoptRequest) (struct{}, error) {
				return struct{}{}, s.ForeignCronAdopt(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandCronBoundJobs, func(ctx context.Context, _ *ipc.Call, _ struct{}) (CronBoundJobs, error) {
				return s.CronBoundJobs(ctx)
			})
		},
		// Sync opt-in read/write: the user identity is injected by the /rpc session (UserIDFromContext); desktop anonymous direct connections
		// fall back to the engine's logged-in session (kindOptInUserID); with neither identity, get returns all false and set is forbidden.
		func() error {
			return ipc.Register(dispatcher, CommandKindOptInGet, func(ctx context.Context, _ *ipc.Call, _ struct{}) (KindOptIn, error) {
				return s.KindOptInGet(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandKindOptInSet, func(ctx context.Context, _ *ipc.Call, input KindOptInPatch) (KindOptIn, error) {
				return s.KindOptInSet(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandPreferencesGet, func(ctx context.Context, _ *ipc.Call, _ struct{}) (PreferenceScopeView, error) {
				return s.PreferenceView(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandPreferencesSet, func(ctx context.Context, _ *ipc.Call, input PreferenceUpdate) (PreferenceScopeView, error) {
				return s.PreferenceUpdate(ctx, input)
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

func (s *Service) requireDesktop() error {
	if !s.desktop {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("This sync operation is only available on the desktop app"))
	}
	return nil
}

// registerBundleCommands registers the three asset bundle commands; the main command surface and the peer command surface share the same handlers.
func (s *Service) registerBundleCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, CommandDigest, func(ctx context.Context, _ *ipc.Call, _ struct{}) (SyncDigest, error) {
				return s.Digest(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandExport, func(ctx context.Context, _ *ipc.Call, input ExportBundleRequest) (SyncBundle, error) {
				return s.ExportBundle(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandImport, func(ctx context.Context, _ *ipc.Call, input ImportBundleRequest) (ImportReport, error) {
				return s.ImportBundle(ctx, input)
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

// PeerDispatcher returns the sync peer command surface (the three asset bundle commands) for surface probe enumeration and sync-only deployment mounting.
func (s *Service) PeerDispatcher() (*ipc.Dispatcher, error) {
	dispatcher := ipc.NewDispatcher()
	if err := s.registerBundleCommands(dispatcher); err != nil {
		return nil, err
	}
	return dispatcher, nil
}
