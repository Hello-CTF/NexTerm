package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func warnIfExposedOutput(t *testing.T, address string, syncOnly bool, auth string) (string, string) {
	t.Helper()
	var logOutput, stderr bytes.Buffer
	WarnIfExposed(slog.New(slog.NewTextHandler(&logOutput, nil)), &stderr, address, syncOnly, auth)
	return logOutput.String(), stderr.String()
}

func TestWarnIfExposedAuthOffNeverClaimsAccessControl(t *testing.T) {
	_, stderr := warnIfExposedOutput(t, "0.0.0.0:8080", false, AuthOff)
	if !strings.Contains(stderr, "WARNING: NexTerm is listening on non-loopback address 0.0.0.0:8080") || !strings.Contains(stderr, "--auth=off") {
		t.Fatalf("auth=off full warning = %q", stderr)
	}
	for _, lie := range []string{"access control enabled", "require an account session", "holds an account session"} {
		if strings.Contains(stderr, lie) {
			t.Fatalf("auth=off full warning claims access control via %q: %q", lie, stderr)
		}
	}

	_, stderr = warnIfExposedOutput(t, "0.0.0.0:8080", true, AuthOff)
	if !strings.Contains(stderr, "onlyServer mode") || !strings.Contains(stderr, "--auth=off") {
		t.Fatalf("auth=off sync-only warning = %q", stderr)
	}
	for _, lie := range []string{"holds an account session can sync", "access control enabled", "require an account session"} {
		if strings.Contains(stderr, lie) {
			t.Fatalf("auth=off sync-only warning claims session-gated sync via %q: %q", lie, stderr)
		}
	}
}

func TestWarnIfExposedEnabledModesRetainAccurateWarnings(t *testing.T) {
	logOutput, stderr := warnIfExposedOutput(t, "0.0.0.0:8080", false, AuthOn)
	if !strings.Contains(stderr, "full edition has access control enabled") || !strings.Contains(stderr, "require an account session") {
		t.Fatalf("auth=on full warning = %q", stderr)
	}
	if !strings.Contains(logOutput, "auth=on") {
		t.Fatalf("auth=on logger output = %q", logOutput)
	}

	_, stderr = warnIfExposedOutput(t, "0.0.0.0:8080", true, AuthOn)
	if !strings.Contains(stderr, "holds an account session can sync") {
		t.Fatalf("auth=on sync-only warning = %q", stderr)
	}

	// Loopback mode listening on a non-loopback address equals on; the on wording must be kept, not falsely claimed login-free.
	_, stderr = warnIfExposedOutput(t, "0.0.0.0:8080", false, AuthLoopback)
	if !strings.Contains(stderr, "full edition has access control enabled") || !strings.Contains(stderr, "require an account session") {
		t.Fatalf("auth=loopback exposed full warning = %q", stderr)
	}
	_, stderr = warnIfExposedOutput(t, "0.0.0.0:8080", true, AuthLoopback)
	if !strings.Contains(stderr, "holds an account session can sync") {
		t.Fatalf("auth=loopback exposed sync-only warning = %q", stderr)
	}
}

func TestWarnIfExposedLoopbackAddressSilentForAllAuthModes(t *testing.T) {
	for _, mode := range []string{AuthOn, AuthLoopback, AuthOff} {
		for _, address := range []string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080"} {
			logOutput, stderr := warnIfExposedOutput(t, address, false, mode)
			if logOutput != "" || stderr != "" {
				t.Fatalf("%s on %s warned: log=%q stderr=%q", mode, address, logOutput, stderr)
			}
		}
	}
}
