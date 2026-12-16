package session

import (
	"context"
	"errors"
	"io"
	"net"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/localhelper"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/ssh"
)

func AdaptEmitter(emitter ipc.Emitter) Emitter {
	return EmitterFunc(func(ctx context.Context, event Event) error {
		if emitter == nil {
			return ipc.ErrEventsUnavailable
		}
		return emitter.Emit(ctx, ipc.Event{Event: ipc.Topic(event.Topic), Payload: event.Payload})
	})
}

func IPCError(err error) *ipc.Error {
	if err == nil {
		return nil
	}
	var appErr *ipc.Error
	if errors.As(err, &appErr) {
		return appErr
	}
	var hostKeyErr *ssh.HostKeyError
	if errors.As(err, &hostKeyErr) {
		return hostKeyIPCError(hostKeyErr)
	}
	var localUnavailable *localhelper.UnavailableError
	if errors.As(err, &localUnavailable) {
		return ipc.WrapError(ipc.Code("local_helper_unavailable"), localUnavailable.Error(), err)
	}
	switch {
	case errors.Is(err, ErrForbidden):
		return ipc.WrapError(ipc.CodeForbidden, msg.T("You have no permission to access this session"), err)
	case errors.Is(err, durable.ErrLimit):
		return ipc.WrapError(ipc.Code("durable_limit"), userMessage(err), err)
	case errors.Is(err, ErrSessionNotFound), errors.Is(err, ErrTabNotFound), errors.Is(err, durable.ErrNotFound):
		return ipc.WrapError(ipc.CodeNotFound, userMessage(err), err)
	case errors.Is(err, ErrDisconnected), errors.Is(err, base.ErrDisconnected), errors.Is(err, ErrSessionClosed), errors.Is(err, ErrTabClosed):
		return ipc.WrapError(ipc.CodeDisconnected, userMessage(err), err)
	case errors.Is(err, base.ErrClosed), errors.Is(err, net.ErrClosed), errors.Is(err, io.ErrClosedPipe), errors.Is(err, io.ErrUnexpectedEOF):
		return ipc.WrapError(ipc.CodeDisconnected, msg.T("The session is disconnected; reconnect"), err)
	case errors.Is(err, ErrDurableDisabled):
		return ipc.WrapError(ipc.CodeUnsupported, userMessage(err), err)
	case errors.Is(err, supervisor.ErrHelperUpgradeRequired):
		return ipc.WrapError(ipc.Code("helper_upgrade_required"), userMessage(err), err)
	case errors.Is(err, supervisor.ErrClientUpgradeRequired):
		return ipc.WrapError(ipc.Code("client_upgrade_required"), userMessage(err), err)
	case errors.Is(err, supervisor.ErrHelperUnreachable):
		// Its persistent terminals still run: a host listing shows this, not an empty list.
		return ipc.WrapError(ipc.Code("helper_unreachable"), userMessage(err), err)
	case errors.Is(err, ErrAmbiguousDurable):
		return ipc.WrapError(ipc.CodeBadParam, userMessage(err), err)
	case errors.Is(err, ErrTabOpenElsewhere):
		return ipc.WrapError(ipc.Code("tab_open_elsewhere"), userMessage(err), err)
	case errors.Is(err, ErrUnsupported), errors.Is(err, base.ErrUnsupported):
		return ipc.WrapError(ipc.CodeUnsupported, userMessage(err), err)
	// durable.ErrUnavailable is transient: the host or its helper cannot be
	// reached right now, which is a disconnect, not a missing capability.
	case errors.Is(err, durable.ErrUnavailable):
		return ipc.WrapError(ipc.CodeDisconnected, userMessage(err), err)
	case errors.Is(err, ErrInvalidSize), errors.Is(err, ErrHidden), errors.Is(err, ErrInvalidOptions), errors.Is(err, ErrInvalidTitle), errors.Is(err, ErrTabExists), errors.Is(err, durable.ErrInvalidInput), errors.Is(err, durable.ErrAlreadyExists), errors.Is(err, hub.ErrInvalidChannel):
		return ipc.WrapError(ipc.CodeBadParam, msg.Sprintf("Argument error: %s", userMessage(err)), err)
	case errors.Is(err, context.DeadlineExceeded):
		return ipc.WrapError(ipc.CodeTimeout, userMessage(err), err)
	case errors.Is(err, ErrAssetSessionConflict), errors.Is(err, ErrStaleGeneration):
		return ipc.WrapError(ipc.CodeInternal, userMessage(err), err)
	case errors.Is(err, ErrRecoveryOverrun):
		return ipc.WrapError(ipc.Code("recovery_overrun"), userMessage(err), err)
	case errors.Is(err, ErrDurableUnrecoverable):
		return ipc.WrapError(ipc.Code("durable_unrecoverable"), userMessage(err), err)
	case errors.Is(err, durable.ErrGenerationMismatch):
		return ipc.WrapError(ipc.Code("durable_helper_restarted"), userMessage(err), err)
	default:
		return ipc.NormalizeError(err)
	}
}

func userMessage(err error) string {
	var connectErr *ssh.ConnectError
	if errors.As(err, &connectErr) {
		return connectErr.UserMessage()
	}
	switch {
	case errors.Is(err, ErrSessionNotFound):
		return msg.T("The session does not exist or has been closed; refresh and try again")
	case errors.Is(err, ErrTabNotFound):
		return msg.T("The terminal tab does not exist or has been closed. Refresh and try again.")
	case errors.Is(err, ErrSessionClosed):
		return msg.T("The session is closed; reconnect")
	case errors.Is(err, ErrTabClosed):
		return msg.T("The terminal tab has been closed. Open it again.")
	case errors.Is(err, ErrDisconnected), errors.Is(err, base.ErrDisconnected):
		return msg.T("The session is disconnected; reconnect")
	case errors.Is(err, supervisor.ErrHelperUpgradeRequired):
		return msg.T("The persistent terminal component or device agent on the host is too old; upgrade it to use persistent terminals. Existing sessions will not be ended")
	case errors.Is(err, supervisor.ErrClientUpgradeRequired):
		return msg.T("The persistent terminal component on the host is newer than this client; upgrade the client first")
	case errors.Is(err, supervisor.ErrHelperUnreachable):
		// The SSH helper names its process and state directory.
		var named interface{ UserMessage() string }
		if errors.As(err, &named) {
			return named.UserMessage()
		}
		return msg.T("The persistent terminal component is running but cannot be reached. Its persistent terminals keep running, so no second component was started; reconnect later, or end the component process on the host to start a new one")
	case errors.Is(err, ErrDurableDisabled):
		return msg.T("This SSH asset is set to a temporary terminal, so a persistent terminal cannot be created. Existing persistent terminals can be restored from background sessions.")
	case errors.Is(err, durable.ErrLimit):
		return msg.Sprintf("The persistent terminal component has reached its session count or creation rate limit and refused to create a new terminal; end unused background sessions and try again (%s）", err.Error())
	case errors.Is(err, ErrAmbiguousDurable):
		return msg.T("Multiple connected hosts have the same persistent terminal; specify a session and try again")
	case errors.Is(err, ErrUnsupported), errors.Is(err, base.ErrUnsupported):
		return msg.T("The current session does not support this operation")
	case errors.Is(err, durable.ErrUnavailable):
		message := msg.T("The persistent terminal component is temporarily unreachable: the host connection may have been lost, or the component may be unavailable. Reconnect and try again")
		if detail := err.Error(); detail != durable.ErrUnavailable.Error() {
			message += " (" + detail + ")"
		}
		return message
	case errors.Is(err, ErrInvalidSize):
		return msg.T("The terminal size is invalid")
	case errors.Is(err, ErrHidden):
		return msg.T("The terminal is hidden")
	case errors.Is(err, ErrInvalidOptions):
		return msg.T("The terminal options are invalid")
	case errors.Is(err, ErrTabExists):
		return msg.T("The terminal tab already exists")
	case errors.Is(err, ErrTabOpenElsewhere):
		return msg.T("This persistent terminal is already open in another workspace (the same host can be reached through both \"This device\" and the device agent). Continue there, or move it to the background first.")
	case errors.Is(err, ErrStaleGeneration):
		return msg.T("The session has been updated; try again")
	case errors.Is(err, ErrAssetSessionConflict):
		return msg.T("This asset already has an active session. Disconnect the existing session first.")
	case errors.Is(err, ErrRecoveryOverrun):
		return msg.T("Too much terminal output is backlogged, so earlier output cannot be recovered")
	case errors.Is(err, ErrDurableUnrecoverable):
		return msg.T("This persistent terminal has no recorded session identifier and cannot be restored. Close it and create a new terminal.")
	case errors.Is(err, durable.ErrGenerationMismatch):
		return msg.T("The persistent terminal component on the host restarted, and this persistent terminal's process has ended; close it and create a new terminal")
	case errors.Is(err, durable.ErrNotFound):
		return msg.T("The resource does not exist or has been deleted")
	case errors.Is(err, context.DeadlineExceeded):
		return msg.T("The operation timed out; try again")
	}
	return err.Error()
}

type hostKeyKnownDetail struct {
	KeyType     string `json:"keyType"`
	Fingerprint string `json:"fingerprint"`
}

type hostKeyDetail struct {
	Host        string               `json:"host"`
	Port        int                  `json:"port"`
	KeyType     string               `json:"keyType"`
	Fingerprint string               `json:"fingerprint"`
	Key         string               `json:"key,omitempty"`
	Changed     bool                 `json:"changed"`
	Known       []hostKeyKnownDetail `json:"known,omitempty"`
}

func hostKeyIPCError(err *ssh.HostKeyError) *ipc.Error {
	detail := hostKeyDetail{
		Host:        err.Presented.Host,
		Port:        err.Presented.Port,
		KeyType:     err.Presented.KeyType,
		Fingerprint: err.Presented.Fingerprint,
		Key:         err.Presented.Key,
		Changed:     !err.Pending,
	}
	for _, known := range err.Known {
		detail.Known = append(detail.Known, hostKeyKnownDetail{KeyType: known.KeyType, Fingerprint: known.Fingerprint})
	}
	return ipc.WrapError(ipc.CodeHostKeyPending, err.UserMessage(), err).WithDetail(detail)
}
