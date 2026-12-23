package sync

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// Decisions only the user can make about an account whose sync has stopped, or whose keys this device should give up.
// Every one names the account the user was shown: the link can change while a dialog is open, and an answer about one
// account must not count for another.
const (
	CommandE2EEAcceptRestored   = "sync_e2ee_accept_restored"
	CommandE2EEConfirmDisabled  = "sync_e2ee_confirm_disabled"
	CommandE2EEConfirmOrdinary  = "sync_e2ee_confirm_ordinary"
	CommandE2EEForget           = "sync_e2ee_forget"
	CommandE2EEForgetEverywhere = "sync_e2ee_forget_everywhere"
	CommandE2EERejoin           = "sync_e2ee_rejoin"
)

// E2EEAccountRequest names the linked account as Link shows it.
type E2EEAccountRequest struct {
	Account E2EEAddress `json:"account"`
}

// E2EEForgetEverywhereRequest names in Confirmed every other address that loses its keys as well.
type E2EEForgetEverywhereRequest struct {
	Account   E2EEAddress   `json:"account"`
	Confirmed []E2EEAddress `json:"confirmed,omitempty"`
}

type E2EEForgetEverywhereResult struct {
	// Unconfirmed is not empty when nothing was removed, because the user has to confirm exactly these addresses first.
	Unconfirmed []E2EEAddress `json:"unconfirmed"`
	Problem     *E2EEProblem  `json:"problem,omitempty"`
}

type E2EEAcceptRestoredResult struct {
	Report SyncReport `json:"report"`
	// Unknown is set when nothing was changed because the user has to decide about these objects first.
	Unknown *E2EEUnknownObjects `json:"unknown,omitempty"`
	Problem *E2EEProblem        `json:"problem,omitempty"`
}

// betweenSwitches runs fn while no switch of this device can start.
func (s *Service) betweenSwitches(fn func() error) error {
	if err := s.requireDesktop(); err != nil {
		return err
	}
	if !s.switching.mu.TryLock() {
		return e2eeFail(E2EEReasonSwitchRunning)
	}
	defer s.switching.mu.Unlock()
	return fn()
}

// decide runs the decision when the named account is still the linked one. With ends, the open flows of the account end
// too: they work with what the decision removes.
func (s *Service) decide(ctx context.Context, account E2EEAddress, ends bool, decision func(ctx context.Context) error) error {
	return s.betweenSwitches(func() error {
		return s.flowStep(ctx, e2eeChangeTimeout, true, func(ctx context.Context) error {
			secret, err := s.readLinkSecret(ctx)
			if err != nil {
				return err
			}
			if account.link() != e2eeLink(remoteConfigFromSecret(secret)) {
				return e2eeFail(E2EEReasonAccountChanged)
			}
			if err := decision(ctx); err != nil {
				return err
			}
			if ends {
				s.endFlowsLocked()
			}
			return nil
		})
	})
}

func (s *Service) acceptRestored(ctx context.Context, request E2EERestoreRequest) (E2EEAcceptRestoredResult, error) {
	var restored E2EERestoreResult
	// The token of the request names the account and the state the user saw.
	err := s.betweenSwitches(func() (err error) {
		restored, err = s.E2EEAcceptRestored(ctx, request)
		return err
	})
	problem, err := e2eeResult(err)
	return E2EEAcceptRestoredResult{Report: restored.Report, Unknown: restored.Unknown, Problem: problem}, err
}

func (s *Service) forgetEverywhere(ctx context.Context, request E2EEForgetEverywhereRequest) (E2EEForgetEverywhereResult, error) {
	result := E2EEForgetEverywhereResult{Unconfirmed: []E2EEAddress{}}
	err := s.decide(ctx, request.Account, false, func(ctx context.Context) error {
		unconfirmed, err := s.E2EEForgetEverywhere(ctx, request.Confirmed)
		if err == nil && len(unconfirmed) == 0 {
			s.endFlowsLocked()
		}
		result.Unconfirmed = append(result.Unconfirmed, unconfirmed...)
		return err
	})
	result.Problem, err = e2eeResult(err)
	return result, err
}

func (s *Service) registerE2EEDecisionCommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEAcceptRestored, func(ctx context.Context, _ *ipc.Call, input E2EERestoreRequest) (E2EEAcceptRestoredResult, error) {
				return s.acceptRestored(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEConfirmDisabled, func(ctx context.Context, _ *ipc.Call, input E2EEAccountRequest) (E2EEActionResult, error) {
				return e2eeAction(e2eeResult(s.decide(ctx, input.Account, true, s.E2EEConfirmDisabled)))
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEConfirmOrdinary, func(ctx context.Context, _ *ipc.Call, input E2EEAccountRequest) (E2EEActionResult, error) {
				return e2eeAction(e2eeResult(s.decide(ctx, input.Account, false, s.E2EEConfirmOrdinary)))
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEForget, func(ctx context.Context, _ *ipc.Call, input E2EEAccountRequest) (E2EEActionResult, error) {
				return e2eeAction(e2eeResult(s.decide(ctx, input.Account, true, s.E2EEForget)))
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEForgetEverywhere, func(ctx context.Context, _ *ipc.Call, input E2EEForgetEverywhereRequest) (E2EEForgetEverywhereResult, error) {
				return s.forgetEverywhere(ctx, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EERejoin, func(ctx context.Context, _ *ipc.Call, input E2EEAccountRequest) (E2EEActionResult, error) {
				return e2eeAction(e2eeResult(s.decide(ctx, input.Account, false, s.E2EERejoin)))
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
