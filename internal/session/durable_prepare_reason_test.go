package session

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

// A helper that needs an upgrade is reported as a message the user can act on, not as the raw protocol error
// chain.
func TestDurableReadinessReasonExplainsHelperUpgrade(t *testing.T) {
	err := fmt.Errorf("%w: running supervisor daemon is incompatible or owns different state; refusing to replace it: %w",
		durable.ErrUnavailable, supervisor.ErrHelperUpgradeRequired)
	reason := durableReadinessReason(err)
	if strings.Contains(reason, "protocol") {
		t.Fatalf("reason = %q; want a user-facing message without the protocol error text", reason)
	}
	if !strings.Contains(reason, "upgrade it") {
		t.Fatalf("reason = %q; want it to ask for the upgrade", reason)
	}
}

// A helper that runs but answers on no endpoint still runs its persistent terminals; the reason says so instead
// of passing the dial error on, which reads as if the terminals were gone.
func TestDurableReadinessReasonExplainsAnUnreachableHelper(t *testing.T) {
	err := fmt.Errorf("%w: %w: helper pid 4242 for /tmp/nexterm-501/nexterm/daemon: dial supervisor helper: no such file or directory",
		durable.ErrUnavailable, supervisor.ErrHelperUnreachable)
	reason := durableReadinessReason(err)
	if strings.Contains(reason, "no such file") || !strings.Contains(reason, "keep running") {
		t.Fatalf("reason = %q; want the running terminals named, not the dial error", reason)
	}
}

func TestIPCErrorReportsAnUnreachableHelper(t *testing.T) {
	err := fmt.Errorf("%w: %w: helper pid 4242", durable.ErrUnavailable, supervisor.ErrHelperUnreachable)
	ipcErr := IPCError(err)
	if ipcErr == nil || ipcErr.Code != "helper_unreachable" || !strings.Contains(ipcErr.Message, "keep running") {
		t.Fatalf("IPC error = %+v; want the unreachable component named with its running terminals", ipcErr)
	}
}

type namedUnreachableError struct{}

func (namedUnreachableError) Error() string       { return "helper pid 4242 unreachable" }
func (namedUnreachableError) Unwrap() error       { return supervisor.ErrHelperUnreachable }
func (namedUnreachableError) UserMessage() string { return "pid 4242 in /tmp/state" }

func TestDurableReadinessReasonNamesTheUnreachableProcess(t *testing.T) {
	if reason := durableReadinessReason(fmt.Errorf("%w: %w", durable.ErrUnavailable, namedUnreachableError{})); reason != "pid 4242 in /tmp/state" {
		t.Fatalf("reason = %q; want the process and state directory named", reason)
	}
}
