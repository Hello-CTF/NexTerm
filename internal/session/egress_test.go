package session

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
)

// A target the server's outbound connection policy refuses stays refused until an administrator changes the
// settings, so a dropped session stops reconnecting and shows why.
func TestReconnectStopsOnAnOutboundPolicyRefusal(t *testing.T) {
	egress := netguardtest.New(&netguardtest.Switches{}, &netguardtest.Resolver{})
	refused := egress.Check(context.Background(), "127.0.0.1")
	if refused == nil {
		t.Fatal("loopback was not refused")
	}
	wrapped := fmt.Errorf("telnet dial 127.0.0.1:23: %w", refused)
	if !isNonRetryableReconnectError(wrapped) {
		t.Fatal("a refusal is retried")
	}
	if code := sessionStatusErrorCode(wrapped); code != "forbidden" {
		t.Fatalf("status code = %q, want forbidden", code)
	}
	// A name that does not resolve now may resolve on the next attempt.
	if isNonRetryableReconnectError(egress.Check(context.Background(), "unresolved.example")) {
		t.Fatal("a lookup failure stops reconnecting")
	}
	if message := userMessage(refused); !strings.Contains(message, "An administrator can allow connections to the server host") {
		t.Fatalf("status message = %q", message)
	}
}
