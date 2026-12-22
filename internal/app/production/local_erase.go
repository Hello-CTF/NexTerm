package production

import (
	"context"
	"errors"
	"sync"

	"github.com/Hello-CTF/NexTerm/internal/biometric"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/localhelper"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// LocalEraseScreen is the text of the page a mobile app shows after the erase, in the language of the interface that is
// about to go away. A desktop app restarts instead and ignores it.
type LocalEraseScreen struct {
	Lang  string `json:"lang,omitempty"`
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
	// Incomplete is added when some files could not be removed before the next start.
	Incomplete string `json:"incomplete,omitempty"`
}

// localErasePrepareResult tells the interface what the erase did before the restart, so a failed server
// sign-out or a step that could not run stays visible.
type localErasePrepareResult struct {
	// RemoteSignOut is none (no server session on this device), revoked or failed.
	RemoteSignOut string `json:"remoteSignOut"`
	RemoteError   string `json:"remoteError,omitempty"`
	// Skipped lists the steps that did not complete; the erase on the next launch still runs.
	Skipped []string `json:"skipped,omitempty"`
	// CanRestart tells that local_data_erase_restart finishes the erase: a desktop app relaunches, a mobile app
	// erases in place and then only asks to be reopened. When false the user restarts the app by hand.
	CanRestart bool `json:"canRestart"`
}

type localEraseService struct {
	desktop   bool
	multiUser bool
	dataDir   string

	signOut      func(context.Context) (syncservice.EraseSignOut, error)
	stopHelper   func(context.Context) error
	discardVault func(context.Context) error
	// eraseSecureItems deletes what a mobile app keeps in the Keychain or behind the Android Keystore.
	eraseSecureItems func() error
	restart          func(context.Context, LocalEraseScreen) error

	mu       sync.Mutex
	prepared bool
}

func newLocalEraseService(services ProductionServices) *localEraseService {
	service := &localEraseService{desktop: services.desktop, multiUser: services.multiUser, dataDir: services.dataDir}
	if services.Sync != nil {
		service.signOut = services.Sync.SignOutForErase
	}
	if helper := services.LocalHelper; helper != nil {
		service.stopHelper = func(ctx context.Context) error { return stopLocalHelperForErase(ctx, helper) }
	}
	if services.Vault != nil {
		service.discardVault = services.Vault.DiscardSystemProtection
	}
	if services.finishLocalErase != nil {
		service.eraseSecureItems = biometric.EraseSecureItems
		service.restart = services.finishLocalErase
	} else if manager := services.Update; manager != nil && manager.RestartFunc != nil && manager.ExePath != "" {
		restart, executable := manager.RestartFunc, manager.ExePath
		service.restart = func(ctx context.Context, _ LocalEraseScreen) error { return restart(ctx, executable) }
	}
	return service
}

// stopLocalHelperForErase stops the helper lifecycle so it spawns no new helper, then ends the running helper
// and every local persistent terminal in it.
func stopLocalHelperForErase(ctx context.Context, helper *localhelper.Service) error {
	helper.Close()
	dir := helper.StateDir()
	if dir == "" {
		return nil
	}
	running, err := supervisor.InspectHelper(ctx, dir)
	if errors.Is(err, supervisor.ErrHelperNotRunning) {
		return nil
	}
	if err != nil {
		return err
	}
	return supervisor.StopHelper(ctx, dir, running)
}

func (s *localEraseService) allowed(ctx context.Context) error {
	if !s.desktop || s.dataDir == "" {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("Erasing local data is only available in the NexTerm app"))
	}
	if s.multiUser || ipc.OwnerID(ctx) != "" {
		return ipc.NewError(ipc.CodeForbidden, msg.T("Erasing local data is only available to the person using this device"))
	}
	return nil
}

// prepare signs this device out, records the erase for the next launch and removes what lives outside the data
// directory. The marker is written before anything irreversible, so an erase that stops halfway is finished by
// the next launch.
func (s *localEraseService) prepare(ctx context.Context) (localErasePrepareResult, error) {
	if err := s.allowed(ctx); err != nil {
		return localErasePrepareResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	result := localErasePrepareResult{RemoteSignOut: string(syncservice.RemoteSignOutNone), CanRestart: s.restart != nil}
	if s.signOut != nil {
		signOut, err := s.signOut(ctx)
		if err != nil {
			result.Skipped = append(result.Skipped, msg.Sprintf("Signing out on this device did not finish: %s", err.Error()))
		}
		if signOut.Remote != "" {
			result.RemoteSignOut = string(signOut.Remote)
		}
		if signOut.RemoteErr != nil {
			result.RemoteError = signOut.RemoteErr.Error()
		}
	}
	if err := platform.RequestLocalReset(s.dataDir); err != nil {
		return result, ipc.WrapError(ipc.CodeIO, msg.Sprintf("Could not schedule the erase of local data: %s", err.Error()), err)
	}
	s.prepared = true
	if s.stopHelper != nil {
		if err := s.stopHelper(ctx); err != nil {
			result.Skipped = append(result.Skipped, msg.Sprintf("Local persistent terminals could not be ended: %s", err.Error()))
		}
	}
	if s.discardVault != nil {
		if err := s.discardVault(ctx); err != nil {
			result.Skipped = append(result.Skipped, msg.Sprintf("The data key in the system keychain could not be deleted: %s", err.Error()))
		}
	}
	if s.eraseSecureItems != nil {
		if err := s.eraseSecureItems(); err != nil {
			result.Skipped = append(result.Skipped, msg.Sprintf("The keys in the secure storage of this device could not be deleted: %s", err.Error()))
		}
	}
	return result, nil
}

func (s *localEraseService) restartApp(ctx context.Context, screen LocalEraseScreen) error {
	if err := s.allowed(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	prepared := s.prepared
	s.mu.Unlock()
	if !prepared {
		return ipc.NewError(ipc.CodeBadParam, msg.T("Erase the local data before restarting"))
	}
	if s.restart == nil {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("Restart NexTerm to finish erasing this device's data"))
	}
	if err := s.restart(ctx, screen); err != nil {
		return ipc.WrapError(ipc.CodeInternal, msg.Sprintf("Restart failed: %s", err.Error()), err)
	}
	return nil
}

func (s *localEraseService) registerCommands(dispatcher *ipc.Dispatcher) error {
	if err := ipc.Register(dispatcher, "local_data_erase_prepare", func(ctx context.Context, _ *ipc.Call, _ struct{}) (localErasePrepareResult, error) {
		return s.prepare(ctx)
	}); err != nil {
		return err
	}
	return ipc.Register(dispatcher, "local_data_erase_restart", func(ctx context.Context, _ *ipc.Call, screen LocalEraseScreen) (struct{}, error) {
		return struct{}{}, s.restartApp(ctx, screen)
	})
}

func localEraseModule(services ProductionServices) Module {
	service := newLocalEraseService(services)
	return Module{Name: "local-erase", RegisterCommands: service.registerCommands}
}
