//go:build unix

package ssh

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

// unreachableHarness is a host whose helper of the temporary root runs as pid 4242 but answers on no endpoint.
type unreachableHarness struct {
	host     *fakeHost
	resolver *Resolver
	state    string

	mu       sync.Mutex
	running  bool
	ignore   bool // the process ignores TERM
	start    string
	sessions string
	known    string
	signals  []string
}

func newUnreachableHarness(t *testing.T) *unreachableHarness {
	t.Helper()
	previous := [3]time.Duration{remoteUnreachableWait, unreachableStopGrace, unreachableKillWait}
	remoteUnreachableWait, unreachableStopGrace, unreachableKillWait = 300*time.Millisecond, 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() {
		remoteUnreachableWait, unreachableStopGrace, unreachableKillWait = previous[0], previous[1], previous[2]
	})
	host, resolver, _, _ := temporaryFallbackHarness(t, "501")
	h := &unreachableHarness{host: host, resolver: resolver, state: "/tmp/nexterm-501/nexterm/daemon", running: true, start: "12345", sessions: "2", known: "1"}
	binary := "/tmp/nexterm-501/nexterm/bin/nexterm-helper-" + host.uploadDigest
	host.directories = map[string]bool{h.state: true}
	host.digests = map[string]string{binary: host.uploadDigest}
	host.runHook = func(_ context.Context, command string) (string, int, error, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case strings.HasPrefix(command, "kill -"):
			h.signals = append(h.signals, command)
			if command == "kill -KILL 4242" || command == "kill -TERM 4242" && !h.ignore {
				h.running = false
			}
			return "", 0, nil, true
		case strings.Contains(command, "helper.pid") && strings.Contains(command, quoteShell(h.state)):
			if !h.running {
				return "missing\n", 73, nil, true
			}
			if strings.Contains(command, "session.json") {
				return fmt.Sprintf("4242\n%s\n%s\n%s\n%s\n", binary, h.start, h.sessions, h.known), 0, nil, true
			}
			return "4242\n" + binary + "\n", 0, nil, true
		}
		return "", 0, nil, false
	}
	resolver.clientFor = func(*Daemon) remoteDaemonClient {
		return &fakeDaemonClient{list: func(context.Context) ([]supervisor.Info, error) {
			return nil, fmt.Errorf("%w: dial supervisor helper: no such file or directory", supervisor.ErrUnavailable)
		}}
	}
	return h
}

func (h *unreachableHarness) consent(t *testing.T) *UnreachableHelperError {
	t.Helper()
	_, err := h.resolver.EnsureDaemon(t.Context(), nil)
	var unreachable *UnreachableHelperError
	if !errors.As(err, &unreachable) {
		t.Fatalf("ensure error = %v, want an unreachable helper", err)
	}
	return unreachable
}

func (h *unreachableHarness) sent() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.signals...)
}

func TestUnreachableHelperNamesItsProcessAndRunningTerminals(t *testing.T) {
	h := newUnreachableHarness(t)
	unreachable := h.consent(t)
	if unreachable.PID != 4242 || !unreachable.SessionsKnown || unreachable.Sessions != 2 || unreachable.ConsentToken() == "" {
		t.Fatalf("unreachable = %+v token=%q", unreachable, unreachable.ConsentToken())
	}
	if message := unreachable.UserMessage(); !strings.Contains(message, "4242") || !strings.Contains(message, h.state) {
		t.Fatalf("message %q does not name the process and its state directory", message)
	}
	h.known = "0"
	if unknown := h.consent(t); unknown.SessionsKnown {
		t.Fatalf("an unreadable registry was reported as a known count: %+v", unknown)
	}
}

func TestEndUnreachableHelper(t *testing.T) {
	t.Run("ends with TERM", func(t *testing.T) {
		h := newUnreachableHarness(t)
		token := h.consent(t).ConsentToken()
		if err := h.resolver.EndUnreachableHelper(t.Context(), nil, token); err != nil {
			t.Fatal(err)
		}
		if signals := h.sent(); len(signals) != 1 || signals[0] != "kill -TERM 4242" {
			t.Fatalf("signals = %v, want one TERM", signals)
		}
	})
	t.Run("kills a process that ignores TERM", func(t *testing.T) {
		h := newUnreachableHarness(t)
		h.ignore = true
		token := h.consent(t).ConsentToken()
		if err := h.resolver.EndUnreachableHelper(t.Context(), nil, token); err != nil {
			t.Fatal(err)
		}
		if signals := h.sent(); len(signals) != 2 || signals[1] != "kill -KILL 4242" {
			t.Fatalf("signals = %v, want TERM then KILL", signals)
		}
	})
	for _, tc := range []struct {
		name   string
		change func(h *unreachableHarness)
	}{
		{name: "more terminals than agreed", change: func(h *unreachableHarness) { h.sessions = "3" }},
		{name: "another process with the pid", change: func(h *unreachableHarness) { h.start = "99999" }},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			h := newUnreachableHarness(t)
			token := h.consent(t).ConsentToken()
			tc.change(h)
			err := h.resolver.EndUnreachableHelper(t.Context(), nil, token)
			if !errors.Is(err, ErrUnreachableHelperChanged) || len(h.sent()) != 0 {
				t.Fatalf("error=%v signals=%v, want a refusal without a signal", err, h.sent())
			}
		})
	}
	t.Run("refuses a directory that is no helper location", func(t *testing.T) {
		h := newUnreachableHarness(t)
		consent := h.consent(t)
		consent.StateDir = "/home/other/daemon"
		if err := h.resolver.EndUnreachableHelper(t.Context(), nil, consent.ConsentToken()); err == nil || len(h.sent()) != 0 {
			t.Fatalf("error=%v signals=%v, want a refusal", err, h.sent())
		}
	})
}
