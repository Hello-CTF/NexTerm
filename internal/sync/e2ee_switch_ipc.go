package sync

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// Commands for turning end-to-end encryption on and off, as a preview the user chooses for the account. Like the other
// commands of an encrypted account they exist in every native app, are refused by the server, and answer an expected
// failure with a problem. The steps are described in e2ee_enable.go and e2ee_disable.go.
//
// The start and resume commands answer when they are done or need the user, which can take minutes; the status command
// shows their progress at any time, and ipc.TopicSyncStatus is sent when they end.
const (
	CommandE2EEEnableCheck      = "sync_e2ee_enable_check"
	CommandE2EEEnableRetired    = "sync_e2ee_enable_retired"
	CommandE2EEEnablePrepare    = "sync_e2ee_enable_prepare"
	CommandE2EEEnableConfirmKey = "sync_e2ee_enable_confirm_key"
	CommandE2EEEnableStart      = "sync_e2ee_enable_start"
	CommandE2EEEnableCancel     = "sync_e2ee_enable_cancel"
	CommandE2EEDisableCheck     = "sync_e2ee_disable_check"
	CommandE2EEDisablePrepare   = "sync_e2ee_disable_prepare"
	CommandE2EEDisableStart     = "sync_e2ee_disable_start"
	CommandE2EEDisableCancel    = "sync_e2ee_disable_cancel"
	CommandE2EESwitchStatus     = "sync_e2ee_switch_status"
	CommandE2EESwitchResume     = "sync_e2ee_switch_resume"
	CommandE2EESwitchGiveUp     = "sync_e2ee_switch_give_up"
)

// E2EEEnablePrepareRequest names this device; empty means the host name.
type E2EEEnablePrepareRequest struct {
	Label string `json:"label,omitempty"`
}

// E2EEEnableConfirmKeyRequest has the groups of the account key that E2EEEnablePrepareResult.AskGroups names, in that
// order.
type E2EEEnableConfirmKeyRequest struct {
	ID     string   `json:"id"`
	Groups []string `json:"groups"`
}

func (s *Service) registerE2EESwitchCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, CommandE2EEEnableCheck, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEEnableCheckResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEEnableCheckResult{}, err
				}
				return s.E2EEEnableCheck(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEEnableRetired, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EERetiredResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EERetiredResult{}, err
				}
				return s.E2EEEnableRetired(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEEnablePrepare, func(ctx context.Context, _ *ipc.Call, input E2EEEnablePrepareRequest) (E2EEEnablePrepareResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEEnablePrepareResult{}, err
				}
				return s.E2EEEnablePrepare(ctx, input.Label)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEEnableConfirmKey, func(ctx context.Context, _ *ipc.Call, input E2EEEnableConfirmKeyRequest) (E2EEActionResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEActionResult{}, err
				}
				return e2eeAction(s.E2EEEnableConfirmKey(ctx, input.ID, input.Groups))
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEEnableStart, func(ctx context.Context, _ *ipc.Call, input E2EEEnableStartRequest) (E2EESwitchResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EESwitchResult{}, err
				}
				return s.E2EEEnableStart(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEEnableCancel, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEActionResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEActionResult{}, err
				}
				return e2eeAction(s.E2EEEnableCancel(ctx))
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEDisableCheck, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEDisableCheckResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEDisableCheckResult{}, err
				}
				return s.E2EEDisableCheck(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEDisablePrepare, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEDisablePrepareResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEDisablePrepareResult{}, err
				}
				return s.E2EEDisablePrepare(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEDisableStart, func(ctx context.Context, _ *ipc.Call, input E2EEDisableStartRequest) (E2EESwitchResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EESwitchResult{}, err
				}
				return s.E2EEDisableStart(ctx, input)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEDisableCancel, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEDisableCancelResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEDisableCancelResult{}, err
				}
				return s.E2EEDisableCancel(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EESwitchStatus, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EESwitchStatus, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EESwitchStatus{}, err
				}
				return s.E2EESwitchStatus(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EESwitchResume, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EESwitchResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EESwitchResult{}, err
				}
				return s.E2EESwitchResume(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EESwitchGiveUp, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEActionResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEActionResult{}, err
				}
				return e2eeAction(s.E2EESwitchGiveUp(ctx))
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
