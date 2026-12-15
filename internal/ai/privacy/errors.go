package privacy

import (
	"context"
	"errors"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"net"
	"syscall"
)

// UserError contains only fixed, safe remediation text suitable for a UI.
// Filesystem, database and native-library diagnostics must not use this type.
type UserError struct{ Message string }

func (e *UserError) Error() string   { return e.Message }
func userError(message string) error { return &UserError{Message: message} }

// describeDownloadError maps a download failure to a fixed Chinese summary.
// The raw error is returned separately as secondary detail for administrators.
func describeDownloadError(err error) (message, detail string) {
	detail = err.Error()
	var status *HTTPStatusError
	var netErr net.Error
	var safe *UserError
	switch {
	case errors.As(err, &safe):
		return safe.Message, ""
	case errors.Is(err, syscall.ENOSPC):
		return msg.T("Not enough disk space to save the model. Free up space and try again."), detail
	case errors.Is(err, ErrIntegrity):
		return msg.T("Model file verification failed. It may have been corrupted in transit. Download it again."), detail
	case errors.Is(err, ErrStalled), errors.Is(err, context.DeadlineExceeded):
		return msg.T("The download has made no progress for a long time; check the network and try again"), detail
	case errors.As(err, &status):
		return msg.Sprintf("The model download server returned an error (HTTP %d). Try again later.", status.Code), detail
	case errors.As(err, &netErr):
		return msg.T("Unable to connect to the model download server. Check your network or proxy settings and try again."), detail
	default:
		return msg.T("Model download failed"), detail
	}
}
