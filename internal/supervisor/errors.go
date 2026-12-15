package supervisor

import (
	"errors"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"path/filepath"
	"runtime"
	"strings"
)

var (
	ErrUnavailable   = errors.New("supervisor session unavailable")
	ErrNotFound      = errors.New("supervisor session not found")
	ErrAlreadyExists = errors.New("supervisor session already exists")
	ErrIdentity      = errors.New("supervisor session identity changed")
	ErrExited        = errors.New("supervisor session process exited")
	ErrClosed        = errors.New("supervisor session attachment closed")
	ErrInvalidInput  = errors.New("invalid supervisor session input")
	ErrProtocol      = errors.New("supervisor protocol violation")
	ErrStateMismatch = errors.New("supervisor state mismatch")
	ErrUnsupported   = errors.New("supervisor capability unsupported")
	// ErrStateSeenUnsupported reports that seen attention states cannot be shared
	// through this helper because its session has state detection disabled.
	// Unlike ErrUnavailable it is permanent.
	ErrStateSeenUnsupported = errors.New("supervisor does not share seen attention states")
	ErrActiveSessions       = errors.New("supervisor has active sessions")
	// ErrLimit reports a create the helper refused because a configured
	// session-count or create-rate limit was reached.
	ErrLimit = errors.New("supervisor limit reached")
	// ErrGenerationMismatch reports a request that expected another helper
	// generation: the helper restarted since the client last saw it.
	ErrGenerationMismatch = errors.New("supervisor helper generation changed")

	ErrVersionMismatch = fmt.Errorf("%w: protocol version mismatch", ErrProtocol)
	// ErrHelperUpgradeRequired reports a helper that speaks an older protocol
	// than this client; ErrClientUpgradeRequired the reverse. Both are version
	// mismatches, so callers that refuse to replace an incompatible helper keep
	// doing so.
	ErrHelperUpgradeRequired = fmt.Errorf("%w: supervisor helper needs upgrade", ErrVersionMismatch)
	ErrClientUpgradeRequired = fmt.Errorf("%w: client needs upgrade", ErrVersionMismatch)
	// ErrLegacyHelperRunning reports a helper of an older build that still
	// owns the state directory and no longer matches the consent given to
	// replace it.
	ErrLegacyHelperRunning = fmt.Errorf("%w: an older helper still owns the state directory", ErrHelperUpgradeRequired)
)

// ErrUntrustedEndpoint reports a helper endpoint or its directory that belongs
// to another user, or whose owner cannot be confirmed. It does not recover on
// its own and needs the user to act, so it is deliberately not an ErrProtocol.
var ErrUntrustedEndpoint = errors.New("supervisor helper endpoint is not trusted")

// EndpointKind says which part of a helper endpoint was refused.
type EndpointKind int

const (
	// EndpointStateDir is the helper state directory, which holds session data and must never be
	// advised for deletion. It is the zero value so an unclassified directory error is the safe one.
	EndpointStateDir EndpointKind = iota
	// EndpointSocketDir is the directory that only holds the helper socket.
	EndpointSocketDir
	// EndpointSocket is a unix socket served by another user.
	EndpointSocket
	// EndpointPipe is a Windows named pipe served by another user.
	EndpointPipe
	// EndpointElevated is a Windows helper whose process cannot be inspected
	// because it runs with higher privileges.
	EndpointElevated
)

// UntrustedEndpointError is the user-facing form of ErrUntrustedEndpoint.
type UntrustedEndpointError struct {
	Kind EndpointKind
	// Path is the directory, socket path or pipe name that was refused.
	Path string
	// OwnerUID is the foreign owner on unix, or -1 when unknown.
	OwnerUID int
	// Elevated is set when Windows denied access to the helper process.
	Elevated bool
}

func (e *UntrustedEndpointError) Error() string {
	return untrustedAdvice(runtime.GOOS, e.Kind, e.Path, e.OwnerUID)
}

func (e *UntrustedEndpointError) Unwrap() error { return ErrUntrustedEndpoint }

// Is keeps the directory cases an ErrInvalidInput for callers that already
// handled the earlier owner check.
func (e *UntrustedEndpointError) Is(target error) bool {
	return (e.Kind == EndpointStateDir || e.Kind == EndpointSocketDir) && target == ErrInvalidInput
}

// untrustedAdvice is the user-facing text for a refused endpoint. goos only selects the advice, so
// every platform's wording is testable anywhere.
func untrustedAdvice(goos string, kind EndpointKind, path string, uid int) string {
	owner := ""
	if uid >= 0 {
		owner = fmt.Sprintf(" (uid %d)", uid)
	}
	windows := goos == "windows"
	switch kind {
	case EndpointSocket:
		dir := filepath.Dir(path)
		if windows {
			return msg.Sprintf("The persistent terminal component endpoint %s is provided by another user and the connection was refused. Run this program as the current user, or sign out or restart and try again.", path)
		}
		return msg.Sprintf("The persistent terminal component endpoint %s is provided by another user%s and the connection was refused. The directory holding the endpoint stores only connection endpoints; delete it and try again (administrator privileges may be required), for example: sudo rm -r %s", path, owner, shellQuote(dir))
	case EndpointPipe:
		return msg.Sprintf("The persistent terminal component pipe %s is provided by another user and the connection was refused. Sign out or restart and try again.", path)
	case EndpointElevated:
		return msg.T("The persistent terminal component is running with administrator privileges; start this program with the same privileges, or restart the persistent terminal component.")
	case EndpointSocketDir:
		if windows {
			return msg.Sprintf("The persistent terminal component endpoint directory %s belongs to another Windows account and was refused. The directory stores only connection endpoints; run this program as the current user, or change the owner to the current user in the directory's Properties > Security > Advanced.", path)
		}
		return msg.Sprintf("The persistent terminal component endpoint directory %s is occupied by another user%s and was refused. The directory stores only connection endpoints; you can delete it and try again, for example: sudo rm -r %s", path, owner, shellQuote(path))
	default:
		if windows {
			return msg.Sprintf("The persistent terminal component state directory %s belongs to another Windows account and was refused. Do not delete it, because it holds persistent terminal data. Run this program as the current user, or change the owner to the current user in the directory's Properties > Security > Advanced.", path)
		}
		return msg.Sprintf("The persistent terminal component state directory %s belongs to another user%s and was refused. Do not delete it, because it holds persistent terminal session data. If this program was ever run with sudo or as another user, fix the ownership and try again, for example: sudo chown -R \"$(id -u):$(id -g)\" %s", path, owner, shellQuote(path))
	}
}

// shellQuote wraps path in single quotes for a POSIX shell.
func shellQuote(path string) string {
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
