package production

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/execbatch"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/device"
)

type execBatchIPCService struct {
	batches *execbatch.Service
	history execBatchHistoryReader
}

type execBatchCancelRequest struct {
	BatchID string `json:"batchId"`
}

type execBatchTargetShellsRequest struct {
	SessionIDs []string `json:"sessionIds"`
}

type execBatchHistoryGetRequest struct {
	BatchID string `json:"batchId"`
	Scope   string `json:"scope,omitempty"`
}

type execBatchAssetReader interface {
	AssetGetLive(context.Context, string) (store.AssetRow, error)
}

type execBatchHistoryReader interface {
	ExecBatchHistoryList(context.Context, store.ExecBatchHistoryQuery) (store.ExecBatchHistoryPage, error)
	ExecBatchHistoryGet(context.Context, string, ...string) (store.ExecBatchHistory, error)
}

func newExecBatchService(sessions *session.Manager, assets execBatchAssetReader, auditor execbatch.Auditor, history ...execbatch.History) *execbatch.Service {
	return newExecBatchServiceWithSettings(sessions, assets, auditor, nil, history...)
}

// newExecBatchServiceWithSettings wires the per-owner production environment
// configuration into the exec batch production confirmation; a nil settings
// reader classifies with the built-in production names only.
func newExecBatchServiceWithSettings(sessions *session.Manager, assets execBatchAssetReader, auditor execbatch.Auditor, productionSettings guard.Settings, history ...execbatch.History) *execbatch.Service {
	var historyStore execbatch.History
	if len(history) > 0 {
		historyStore = history[0]
	}
	return execbatch.New(execbatch.Config{
		Resolver:           execBatchResolver{sessions: sessions, assets: assets},
		Auditor:            auditor,
		History:            historyStore,
		ProductionSettings: productionSettings,
	})
}

func newExecBatchIPCService(sessions *session.Manager, assets execBatchAssetReader, auditor execbatch.Auditor, history ...execBatchHistoryReader) *execBatchIPCService {
	var historyStore execBatchHistoryReader
	var historyWriter execbatch.History
	if len(history) > 0 {
		historyStore = history[0]
		historyWriter, _ = history[0].(execbatch.History)
	}
	return &execBatchIPCService{
		batches: newExecBatchService(sessions, assets, auditor, historyWriter),
		history: historyStore,
	}
}

func registerExecBatchCommands(dispatcher *ipc.Dispatcher, batches *execbatch.Service, history *store.Store, sessions *session.Manager) error {
	var reader execBatchHistoryReader
	if history != nil {
		reader = history
	}
	if err := (&execBatchIPCService{batches: batches, history: reader}).register(dispatcher); err != nil {
		return err
	}
	return registerServiceCommands(dispatcher, batches, sessions)
}

func (s *execBatchIPCService) register(dispatcher *ipc.Dispatcher) error {
	if err := ipc.Register(dispatcher, "exec_batch_execute", func(ctx context.Context, _ *ipc.Call, input execbatch.Request) (execbatch.Batch, error) {
		ctx = productionSessionRequestContext(ctx)
		batch, err := s.batches.Execute(ctx, ipc.OwnerID(ctx), input)
		if err != nil {
			return execbatch.Batch{}, execBatchIPCError(err)
		}
		return batch, nil
	}); err != nil {
		return err
	}
	if err := ipc.Register(dispatcher, "exec_batch_cancel", func(ctx context.Context, _ *ipc.Call, input execBatchCancelRequest) (execbatch.CancelResult, error) {
		result, err := s.batches.Cancel(ctx, ipc.OwnerID(ctx), input.BatchID)
		if err != nil {
			return execbatch.CancelResult{}, execBatchIPCError(err)
		}
		return result, nil
	}); err != nil {
		return err
	}
	if err := ipc.Register(dispatcher, "exec_batch_target_shells", func(ctx context.Context, _ *ipc.Call, input execBatchTargetShellsRequest) ([]execbatch.TargetCapability, error) {
		ctx = productionSessionRequestContext(ctx)
		capabilities, err := s.batches.TargetCapabilities(ctx, input.SessionIDs)
		if err != nil {
			return nil, execBatchIPCError(err)
		}
		return capabilities, nil
	}); err != nil {
		return err
	}
	if err := ipc.Register(dispatcher, "exec_batch_history_list", func(ctx context.Context, _ *ipc.Call, input store.ExecBatchHistoryQuery) (store.ExecBatchHistoryPage, error) {
		if s.history == nil {
			return store.ExecBatchHistoryPage{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Batch run history is unavailable"))
		}
		return s.history.ExecBatchHistoryList(ctx, input)
	}); err != nil {
		return err
	}
	return ipc.Register(dispatcher, "exec_batch_history_get", func(ctx context.Context, _ *ipc.Call, input execBatchHistoryGetRequest) (store.ExecBatchHistory, error) {
		if s.history == nil {
			return store.ExecBatchHistory{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Batch run history is unavailable"))
		}
		return s.history.ExecBatchHistoryGet(ctx, input.BatchID, input.Scope)
	})
}

type execBatchResolver struct {
	sessions *session.Manager
	assets   execBatchAssetReader
}

func (r execBatchResolver) Resolve(ctx context.Context, sessionID string) (execbatch.Target, error) {
	if r.sessions == nil {
		return execbatch.Target{}, fmt.Errorf("%w: session manager unavailable", execbatch.ErrUnsupported)
	}
	connected, err := r.sessions.SessionFor(ctx, sessionID)
	if err != nil {
		return execbatch.Target{}, err
	}
	info := connected.Info()
	switch info.Kind {
	case session.KindSSH, session.KindDevice, session.KindWinRM, session.KindLocal:
	default:
		return execbatch.Target{}, fmt.Errorf("%w: %s is %s", execbatch.ErrUnsupported, sessionID, info.Kind)
	}
	if info.Status != session.StatusConnected {
		return execbatch.Target{}, fmt.Errorf("%w: %s is %s", execbatch.ErrDisconnected, sessionID, info.Status)
	}
	transport, err := r.sessions.TransportFor(ctx, sessionID)
	if err != nil {
		return execbatch.Target{}, err
	}
	if !transport.IsAlive() {
		return execbatch.Target{}, fmt.Errorf("%w: %s transport is not alive", execbatch.ErrDisconnected, sessionID)
	}
	target := execbatch.Target{
		SessionID: info.ID, SessionName: info.Name, AssetID: info.AssetID,
		Transport: transport, Generation: transport.Generation(),
		Exec: execBatchTargetExec(info.Kind, connected.Asset(), transport, runtime.GOOS),
	}
	if info.Kind == session.KindDevice {
		// Devices have no asset row or environment tag; the unknown environment is classified as
		// production-equivalent so the typed confirmation always gates execution.
		target.Environment = guard.ManagedDeviceEnvironment
		return target, nil
	}
	if info.AssetID == "" {
		return target, nil
	}
	if r.assets == nil {
		return execbatch.Target{}, fmt.Errorf("resolve asset environment for %s: asset reader unavailable", sessionID)
	}
	asset, err := r.assets.AssetGetLive(ctx, info.AssetID)
	if err != nil {
		return execbatch.Target{}, fmt.Errorf("resolve asset environment for %s: %w", sessionID, err)
	}
	target.Environment = store.AssetEnvironment(asset)
	if asset.Host != nil {
		target.Hostname = *asset.Host
	}
	return target, nil
}

// execBatchTargetExec tells the batch how a session's exec channel runs a command string: the shell its
// transport starts, and for SSH whether the host is known to be Windows OpenSSH.
func execBatchTargetExec(kind string, asset session.Asset, transport base.Transport, goos string) execbatch.TargetExec {
	switch kind {
	case session.KindWinRM:
		return execbatch.ExecPowerShellScript
	case session.KindLocal:
		if goos == "windows" {
			return execbatch.ExecPowerShellCommand
		}
		return execbatch.ExecPOSIX
	case session.KindDevice:
		// Device agents report their GOOS; Windows agents run commands through powershell.exe -Command.
		if deviceTransport, ok := transport.(*device.Transport); ok && deviceTransport.Platform() == "windows" {
			return execbatch.ExecPowerShellCommand
		}
		return execbatch.ExecPOSIX
	}
	var options struct {
		Shell string `json:"shell"`
	}
	if raw, err := json.Marshal(asset.Options); err == nil {
		_ = json.Unmarshal(raw, &options)
	}
	if windowsShell(options.Shell) {
		return execbatch.ExecWindowsSSH
	}
	// A file browser probe of a Windows OpenSSH host leaves its default shell behind; nothing is probed here.
	if detector, ok := transport.(interface{ DetectedShell() string }); ok {
		switch session.ClassifyShellProgram(detector.DetectedShell()) {
		case session.ShellPowerShell, session.ShellCmd:
			return execbatch.ExecWindowsSSH
		}
	}
	return execbatch.ExecSSH
}

func execBatchIPCError(err error) error {
	if err == nil {
		return nil
	}
	var confirmation *execbatch.ConfirmationRequiredError
	if errors.As(err, &confirmation) {
		return ipc.WrapError(ipc.CodeNeedsConfirm, msg.T("Batch runs in a production environment require explicit confirmation"), err).WithDetail(confirmation.IPCDetail())
	}
	cause := err
	message := err.Error()
	var preflight *execbatch.PreflightError
	if errors.As(err, &preflight) {
		message = msg.Sprintf("Batch run preflight failed; no commands were run: %s", preflight.Error())
		if len(preflight.Failures) > 0 {
			cause = preflight.Failures[0].Err
		}
	}
	var appErr *ipc.Error
	if errors.As(cause, &appErr) {
		return ipc.WrapError(appErr.Code, message, err)
	}
	code := ipc.CodeInternal
	switch {
	case errors.Is(cause, execbatch.ErrStaleProductionConfirmation):
		code = ipc.Code("conflict")
		message = msg.T("The production confirmation is stale. Run the preflight again: the targets or environment have changed, so remove the old confirmation and retry.")
	case errors.Is(cause, execbatch.ErrInvalid):
		code = ipc.CodeBadParam
	case errors.Is(cause, execbatch.ErrConfirmationRequired):
		code = ipc.CodeNeedsConfirm
	case errors.Is(cause, execbatch.ErrBatchNotFound), errors.Is(cause, session.ErrSessionNotFound):
		code = ipc.CodeNotFound
	case errors.Is(cause, execbatch.ErrBatchConflict), errors.Is(cause, execbatch.ErrPendingCancelLimit):
		code = ipc.Code("conflict")
	case errors.Is(cause, execbatch.ErrForbidden), errors.Is(cause, session.ErrForbidden):
		code = ipc.CodeForbidden
	case errors.Is(cause, execbatch.ErrUnsupported), errors.Is(cause, session.ErrUnsupported):
		code = ipc.CodeUnsupported
	case errors.Is(cause, execbatch.ErrDisconnected), errors.Is(cause, session.ErrDisconnected), errors.Is(cause, session.ErrSessionClosed):
		code = ipc.CodeDisconnected
	case errors.Is(cause, context.DeadlineExceeded):
		code = ipc.CodeTimeout
	default:
		return ipc.NormalizeError(err)
	}
	return ipc.WrapError(code, message, err)
}
