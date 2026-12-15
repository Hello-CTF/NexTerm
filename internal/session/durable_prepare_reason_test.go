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
