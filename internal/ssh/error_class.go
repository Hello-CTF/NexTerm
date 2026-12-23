package ssh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// loggedErrors are the causes ErrorClass names. Their texts are fixed and hold nothing about a host.
var loggedErrors = []error{
	context.Canceled, context.DeadlineExceeded,
	base.ErrDisconnected, base.ErrClosed, base.ErrUnsupported, base.ErrExitStatusMissing,
	supervisor.ErrVersionMismatch, supervisor.ErrProtocol, supervisor.ErrStateMismatch, supervisor.ErrHelperUnreachable,
	ErrProtocol, ErrDigestMismatch, ErrTrust, ErrNoExec, ErrHelperNotFound, ErrSFTPUnavailable,
	fs.ErrPermission, fs.ErrNotExist, fs.ErrExist, fs.ErrClosed, net.ErrClosed, io.ErrUnexpectedEOF, io.EOF,
	durable.ErrUnavailable,
}

// ErrorClass describes a helper deployment error for the log: the failed transfer stage, the exit code and the known
// causes. The error text itself may quote paths and command output of the host, which can name the account.
func ErrorClass(err error) string {
	if err == nil {
		return ""
	}
	var parts []string
	var transfer *TransferError
	if errors.As(err, &transfer) {
		parts = append(parts, "transfer "+string(transfer.Stage))
	}
	if code, ok := base.ExitCode(err); ok {
		parts = append(parts, fmt.Sprintf("exit code %d", code))
	}
	for _, known := range loggedErrors {
		if errors.Is(err, known) {
			parts = append(parts, known.Error())
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("unclassified %T", err)
	}
	return strings.Join(parts, "; ")
}

// classifiedError lets a caller that does not know this package log the class of err; nothing else changes.
type classifiedError struct{ error }

func (e classifiedError) Unwrap() error { return e.error }

func (e classifiedError) LogClass() string { return ErrorClass(e.error) }
