package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/fleet/agent"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/p2p/grant"
	"github.com/Hello-CTF/NexTerm/internal/p2p/natprobe"
)

type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := strings.TrimSpace(b.buf.String())
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func newLogCaptureManager(t *testing.T, h *harness) (*Manager, *lockedLogBuffer) {
	t.Helper()
	return newLogCaptureManagerWithBackend(t, h, h)
}

func newLogCaptureManagerWithBackend(t *testing.T, h *harness, backend Backend) (*Manager, *lockedLogBuffer) {
	t.Helper()
	out := &lockedLogBuffer{}
	logger := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	mgr := New(backend, Options{
		Clock: h.clock, Logger: logger, DialLeg: h.net.Dial,
		Probe: func(context.Context, []string) natprobe.Mapping { return natprobe.Independent },
	})
	t.Cleanup(mgr.Close)
	return mgr, out
}

type shortAgentKeyBackend struct{ Backend }

func (b shortAgentKeyBackend) Grant(ctx context.Context, deviceID string, pub ed25519.PublicKey) (*Grant, error) {
	g, err := b.Backend.Grant(ctx, deviceID, pub)
	if err != nil {
		return nil, err
	}
	g.AgentPub = grant.Key{1, 2, 3}
	return g, nil
}

// Failures before leg.Dial log one Debug record with the device, reason and structured code only; upstream
// messages, details and wrapped causes stay out of the log.
func TestConnectPreLegFailureLog(t *testing.T) {
	const secret = "synthetic-token-should-not-leak"
	secretErr := ipc.WrapError(ipc.CodeDisconnected, "secret message "+secret, errors.New(secret)).WithDetail("detail " + secret)
	cases := []struct {
		name       string
		apply      func(*harness)
		wantReason string
		wantCode   string
	}{
		{"config error", func(h *harness) { h.configErr = secretErr }, ReasonOffline, "disconnected"},
		{"server disabled", func(h *harness) { h.enabled = false }, ReasonServerDisabled, ""},
		{"key state error", func(h *harness) { h.keyErr = secretErr }, ReasonOffline, "disconnected"},
		{"key pending", func(h *harness) { h.keyState = agent.P2PKeyStatePending }, ReasonKeyPending, ""},
		{"device unsupported", func(h *harness) { h.keyState = agent.P2PKeyStateNone }, ReasonDeviceUnsupported, ""},
		{"proxy", func(h *harness) { h.proxied = true }, ReasonProxy, ""},
		{"insecure", func(h *harness) { h.insecure = true }, ReasonInsecure, ""},
		{"grant refused", func(h *harness) { h.grantErr = secretErr }, ReasonOffline, "disconnected"},
		{"signal dial error", func(h *harness) { h.signalErr = secretErr }, ReasonOffline, "disconnected"},
		{"bad agent key", nil, ReasonConnectFailed, "error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var h *harness
			if tc.apply != nil {
				h = newHarness(t, tc.apply)
			} else {
				h = newHarness(t)
			}
			var backend Backend = h
			if tc.name == "bad agent key" {
				backend = shortAgentKeyBackend{Backend: h}
			}
			mgr, out := newLogCaptureManagerWithBackend(t, h, backend)
			d := &device{m: mgr, id: testDevice, ctx: context.Background()}
			sess, reason := d.connect()
			if sess != nil {
				sess.close()
				t.Fatalf("connect succeeded, want %s", reason)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			lines := out.lines()
			if len(lines) != 1 {
				t.Fatalf("log lines = %d, want 1: %v", len(lines), lines)
			}
			line := lines[0]
			for _, want := range []string{"level=DEBUG", "device_id=" + testDevice, "reason=" + tc.wantReason} {
				if !strings.Contains(line, want) {
					t.Fatalf("log %q missing %q", line, want)
				}
			}
			if tc.wantCode != "" && !strings.Contains(line, "code="+tc.wantCode) {
				t.Fatalf("log %q missing code=%s", line, tc.wantCode)
			}
			if strings.Contains(line, secret) || strings.Contains(line, "detail") {
				t.Fatalf("log leaked upstream error text: %q", line)
			}
		})
	}
}

// Repeated failures with the same reason do not spam the log; a reason change logs again, and a successful
// attempt resets the deduplication so a later recurrence is visible.
func TestPreLegFailureLogDeduplicatesAndResets(t *testing.T) {
	h := newHarness(t, func(h *harness) { h.grantErr = offlineErr })
	mgr, out := newLogCaptureManager(t, h)
	d := &device{m: mgr, id: testDevice, ctx: context.Background()}

	for attempt := 0; attempt < 5; attempt++ {
		if sess, reason := d.connect(); sess != nil || reason != ReasonOffline {
			t.Fatalf("attempt %d = %v %q, want offline", attempt, sess, reason)
		}
	}
	if lines := out.lines(); len(lines) != 1 || !strings.Contains(lines[0], "reason="+ReasonOffline) {
		t.Fatalf("lines after repeated offline = %v", lines)
	}

	h.set(func(h *harness) { h.grantErr = errForbidden })
	if sess, reason := d.connect(); sess != nil || reason != ReasonServerDisabled {
		t.Fatalf("forbidden connect = %v %q", sess, reason)
	}
	if _, _ = d.connect(); len(out.lines()) != 2 {
		t.Fatalf("lines after reason change and repeat = %v", out.lines())
	}
	if !strings.Contains(out.lines()[1], "reason="+ReasonServerDisabled) || !strings.Contains(out.lines()[1], "code="+string(ipc.CodeForbidden)) {
		t.Fatalf("second log line = %q", out.lines()[1])
	}

	h.set(func(h *harness) { h.grantErr = nil })
	sess, reason := d.connect()
	if sess == nil || reason != "" {
		t.Fatalf("healthy connect = %v %q", sess, reason)
	}
	if len(sess.agentPub) != ed25519.PublicKeySize {
		t.Fatal("connected session is missing its agent key")
	}
	sess.close()

	h.set(func(h *harness) { h.grantErr = offlineErr })
	if sess, reason := d.connect(); sess != nil || reason != ReasonOffline {
		t.Fatalf("offline after recovery = %v %q", sess, reason)
	}
	if lines := out.lines(); len(lines) != 3 || !strings.Contains(lines[2], "reason="+ReasonOffline) {
		t.Fatalf("lines after recovery and recurrence = %v", lines)
	}
}
