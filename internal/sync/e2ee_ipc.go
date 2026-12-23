package sync

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// Commands for the devices and the account key of an encrypted account. All of them exist in every native app and are
// refused by the server, which registers the same commands: a browser never takes part. Expected failures come back as
// a problem with a reason. A new account key, an invite and a code are only ever part of the answer to their command.
// ipc.TopicSyncStatus tells open windows that the devices changed.
const (
	CommandE2EEDevices        = "sync_e2ee_devices"
	CommandE2EERequests       = "sync_e2ee_requests"
	CommandE2EERequestRefuse  = "sync_e2ee_request_refuse"
	CommandE2EEPairShow       = "sync_e2ee_pair_show"
	CommandE2EEPairScan       = "sync_e2ee_pair_scan"
	CommandE2EEPairCode       = "sync_e2ee_pair_code"
	CommandE2EEPairPoll       = "sync_e2ee_pair_poll"
	CommandE2EEPairEnterCode  = "sync_e2ee_pair_enter_code"
	CommandE2EEPairConfirm    = "sync_e2ee_pair_confirm"
	CommandE2EEPairCancel     = "sync_e2ee_pair_cancel"
	CommandE2EEKeyNew         = "sync_e2ee_key_new"
	CommandE2EEKeyReplace     = "sync_e2ee_key_replace"
	CommandE2EEKeyCheck       = "sync_e2ee_key_check"
	CommandE2EEKeyJoinCheck   = "sync_e2ee_key_join_check"
	CommandE2EEKeyJoinConfirm = "sync_e2ee_key_join_confirm"
	CommandE2EEKeyJoinCancel  = "sync_e2ee_key_join_cancel"
	CommandE2EEDeviceRemove   = "sync_e2ee_device_remove"
	CommandE2EEResetPassword  = "sync_e2ee_reset_password"
)

// E2EEActionResult is the answer of a command that only succeeds or not.
type E2EEActionResult struct {
	Problem *E2EEProblem `json:"problem,omitempty"`
}

func e2eeAction(problem *E2EEProblem, err error) (E2EEActionResult, error) {
	return E2EEActionResult{Problem: problem}, err
}

type E2EERequestIDRequest struct {
	RequestID string `json:"requestId"`
}

// E2EEPairShowRequest names this device; the label counts only when it is the new one. Empty means the host name.
type E2EEPairShowRequest struct {
	Label string `json:"label,omitempty"`
}

type E2EEPairScanRequest struct {
	QRText string `json:"qrText"`
	Label  string `json:"label,omitempty"`
}

// E2EEPairCodeRequest has a request id on the approving device and none on the new one.
type E2EEPairCodeRequest struct {
	RequestID string `json:"requestId,omitempty"`
	Label     string `json:"label,omitempty"`
}

// E2EEPairConfirmRequest names the flow the user confirmed by E2EEPairing.ID.
type E2EEPairConfirmRequest struct {
	ID string `json:"id"`
}

// E2EEPairCancelRequest names the flow to end by E2EEPairing.ID. Without it the open flow ends.
type E2EEPairCancelRequest struct {
	ID string `json:"id,omitempty"`
}

type E2EEPairEnterCodeRequest struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

type E2EEKeyReplaceRequest struct {
	KeyID string `json:"keyId"`
}

type E2EETypedKeyRequest struct {
	AccountKey string `json:"accountKey"`
}

type E2EEKeyJoinConfirmRequest struct {
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
}

// E2EEDeviceRemoveRequest needs the id of a prepared account key unless KeepAccountKey is set, which is only for a
// device the user still has. SeenMemberIDs are the ids of all members in the list the user decided by.
type E2EEDeviceRemoveRequest struct {
	MemberID       string   `json:"memberId"`
	SeenMemberIDs  []string `json:"seenMemberIds"`
	KeyID          string   `json:"keyId,omitempty"`
	KeepAccountKey bool     `json:"keepAccountKey,omitempty"`
}

func (s *Service) registerE2EECommands(dispatcher *ipc.Dispatcher) error {
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, CommandE2EEDevices, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEDevicesResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEDevicesResult{}, err
				}
				return s.E2EEDevices(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EERequests, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EERequestsResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EERequestsResult{}, err
				}
				return s.E2EERequests(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EERequestRefuse, func(ctx context.Context, _ *ipc.Call, input E2EERequestIDRequest) (E2EEActionResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEActionResult{}, err
				}
				return e2eeAction(s.E2EEPairRefuse(ctx, input.RequestID))
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEPairShow, func(ctx context.Context, _ *ipc.Call, input E2EEPairShowRequest) (E2EEPairResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEPairResult{}, err
				}
				return s.E2EEPairShow(ctx, input.Label)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEPairScan, func(ctx context.Context, _ *ipc.Call, input E2EEPairScanRequest) (E2EEPairResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEPairResult{}, err
				}
				return s.E2EEPairScan(ctx, input.QRText, input.Label)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEPairCode, func(ctx context.Context, _ *ipc.Call, input E2EEPairCodeRequest) (E2EEPairResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEPairResult{}, err
				}
				return s.E2EEPairCode(ctx, input.RequestID, input.Label)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEPairPoll, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEPairResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEPairResult{}, err
				}
				return s.E2EEPairPoll(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEPairEnterCode, func(ctx context.Context, _ *ipc.Call, input E2EEPairEnterCodeRequest) (E2EEPairResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEPairResult{}, err
				}
				return s.E2EEPairEnterCode(ctx, input.ID, input.Code)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEPairConfirm, func(ctx context.Context, _ *ipc.Call, input E2EEPairConfirmRequest) (E2EEPairResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEPairResult{}, err
				}
				return s.E2EEPairConfirm(ctx, input.ID)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEPairCancel, func(ctx context.Context, _ *ipc.Call, input E2EEPairCancelRequest) (E2EEPairResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEPairResult{}, err
				}
				return s.E2EEPairCancel(ctx, input.ID)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEKeyNew, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EENewKeyResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EENewKeyResult{}, err
				}
				return s.E2EENewAccountKey(ctx)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEKeyReplace, func(ctx context.Context, _ *ipc.Call, input E2EEKeyReplaceRequest) (E2EEActionResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEActionResult{}, err
				}
				return e2eeAction(s.E2EEReplaceKey(ctx, input.KeyID))
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEKeyCheck, func(ctx context.Context, _ *ipc.Call, input E2EETypedKeyRequest) (E2EEKeyCheckResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEKeyCheckResult{}, err
				}
				return s.E2EECheckKey(ctx, input.AccountKey)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEKeyJoinCheck, func(ctx context.Context, _ *ipc.Call, input E2EETypedKeyRequest) (E2EEKeyJoinResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEKeyJoinResult{}, err
				}
				return s.E2EEKeyJoinCheck(ctx, input.AccountKey)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEKeyJoinConfirm, func(ctx context.Context, _ *ipc.Call, input E2EEKeyJoinConfirmRequest) (E2EEKeyJoinResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEKeyJoinResult{}, err
				}
				return s.E2EEKeyJoinConfirm(ctx, input.ID, input.Label)
			})
		},
		func() error {
			return ipc.Register(dispatcher, CommandE2EEKeyJoinCancel, func(ctx context.Context, _ *ipc.Call, _ struct{}) (E2EEActionResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEActionResult{}, err
				}
				return e2eeAction(s.E2EEKeyJoinCancel(ctx))
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEDeviceRemove, func(ctx context.Context, _ *ipc.Call, input E2EEDeviceRemoveRequest) (E2EEActionResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEActionResult{}, err
				}
				return e2eeAction(s.E2EERemoveDevice(ctx, input.MemberID, input.SeenMemberIDs, input.KeyID, input.KeepAccountKey))
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, CommandE2EEResetPassword, func(ctx context.Context, _ *ipc.Call, input E2EEResetPasswordRequest) (E2EEResetPasswordResult, error) {
				if err := s.requireDesktop(); err != nil {
					return E2EEResetPasswordResult{}, err
				}
				return s.E2EEResetPassword(ctx, input)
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
