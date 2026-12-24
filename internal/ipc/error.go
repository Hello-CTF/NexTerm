package ipc

import (
	"errors"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"log/slog"
	"strings"
)

type Code string

const (
	CodeIO               Code = "io"
	CodeDB               Code = "db"
	CodeDBMigrate        Code = "db_migrate"
	CodeSSH              Code = "ssh"
	CodeHostKeyPending   Code = "host_key_pending"
	CodeSFTP             Code = "sftp"
	CodeWinRM            Code = "winrm"
	CodeDisconnected     Code = "disconnected"
	CodeUnsupported      Code = "unsupported"
	CodeNotFound         Code = "not_found"
	CodeBadParam         Code = "bad_param"
	CodeVaultLocked      Code = "vault_locked"
	CodeVaultNotInit     Code = "vault_not_init"
	CodeVaultAlreadyInit Code = "vault_already_init"
	CodeBadMasterPass    Code = "bad_master_password"
	CodeDecrypt          Code = "decrypt"
	CodeForbidden        Code = "forbidden"
	// CodeMFAEnrollmentRequired means that under the mfa_required policy, unenrolled sessions are restricted to enrollment-related routes.
	CodeMFAEnrollmentRequired Code = "mfa_enrollment_required"
	CodeNeedsConfirm          Code = "needs_confirm"
	// CodeConnectionUnconfirmed keeps work nobody asked for from a target no person has used here with its present settings.
	CodeConnectionUnconfirmed Code = "connection_unconfirmed"
	CodeTimeout               Code = "timeout"
	CodeCrypto                Code = "crypto"
	CodeInternal              Code = "internal"
)

type Error struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
	Detail  any    `json:"detail,omitempty"`

	cause error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	// A raw string detail stays in the Go error text (logs, wrapped errors) although the UI message is plain.
	if raw, ok := e.Detail.(string); ok && raw != "" {
		return e.Message + ": " + raw
	}
	return e.Message
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func NewError(code Code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// rawPrefixes are legacy "<label>: <raw error>" messages. WrapError keeps the code, shows a plain sentence and moves the
// raw text into Detail so the UI can offer it under a details disclosure.
var rawPrefixes = []struct {
	code    Code
	prefix  string
	message string
}{
	{CodeDB, msg.T("Database error: "), msg.T("Failed to read or write local data. Try again; if it still fails, restart the app and check the details.")},
	{CodeDBMigrate, msg.T("Database migration error: "), msg.T("Failed to upgrade local data; restart the app and try again, and if it still fails, check the details")},
}

func WrapError(code Code, message string, cause error) *Error {
	for _, rule := range rawPrefixes {
		if code == rule.code && strings.HasPrefix(message, rule.prefix) {
			raw := strings.TrimPrefix(message, rule.prefix)
			return &Error{Code: code, Message: rule.message, Detail: raw, cause: cause}
		}
	}
	return &Error{Code: code, Message: message, cause: cause}
}

func (e *Error) WithDetail(detail any) *Error {
	if e == nil {
		return nil
	}
	clone := *e
	clone.Detail = detail
	return &clone
}

func BadParam(cause error) *Error {
	return WrapError(CodeBadParam, msg.Sprintf("Argument error: %s", cause.Error()), cause)
}

func badDecode(cause error) *Error {
	return WrapError(CodeBadParam, msg.T("The request parameters are malformed. Check your input and try again."), cause)
}

func NormalizeError(err error) *Error {
	if err == nil {
		return nil
	}
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr
	}
	slog.Error("internal IPC error", "error", err)
	return WrapError(CodeInternal, msg.T("Internal error; try again later"), err)
}
