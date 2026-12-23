package applog

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/logmask"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

type lazyAddress struct{}

func (lazyAddress) LogValue() slog.Value { return slog.StringValue("203.0.113.40:22") }

type brokenValue struct{}

func (brokenValue) LogValue() slog.Value { panic("203.0.113.41") }

func TestDebugTeeIsMaskedAndTheOrdinaryLogIsNot(t *testing.T) {
	var ordinary bytes.Buffer
	logger, err := NewLogger(platform.NewPaths(t.TempDir()), &ordinary)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()
	early := logger.With("host", "buildhost").WithGroup("peer").With("address", "203.0.113.39:22")

	var tee bytes.Buffer
	detach := logger.AttachDebugTee(&tee, logmask.New(logmask.Options{}))
	defer detach()

	early.Warn("probe of 203.0.113.38 failed",
		"error", errors.New("dial tcp 203.0.113.37:22: refused"),
		slog.Group("route", slog.String("path", "/srv/payroll/list.csv")),
		"lazy", lazyAddress{}, "count", 3)

	for _, secret := range []string{"buildhost", "203.0.113.", "payroll"} {
		if strings.Contains(tee.String(), secret) {
			t.Errorf("the recording holds %q: %s", secret, tee.String())
		}
		if !strings.Contains(ordinary.String(), secret) {
			t.Errorf("the ordinary log lost %q: %s", secret, ordinary.String())
		}
	}
	for _, want := range []string{"host=<host-1>", "peer.address=<ip-1>:22", "peer.route.path=/", ".csv", "peer.count=3", ":22: refused"} {
		if !strings.Contains(tee.String(), want) {
			t.Errorf("the recording lacks %q: %s", want, tee.String())
		}
	}
}

func TestAFailureWhileMaskingDropsTheValue(t *testing.T) {
	var out bytes.Buffer
	handler := &maskHandler{next: slog.NewTextHandler(&out, nil), masker: logmask.New(logmask.Options{})}
	slog.New(handler).Info("kept", "broken", brokenValue{}, "count", 3)
	if strings.Contains(out.String(), "203.0") || !strings.Contains(out.String(), "count=3") {
		t.Fatalf("got %s", out.String())
	}

	out.Reset()
	slog.New(&maskHandler{next: slog.NewTextHandler(&out, nil)}).Info("text 203.0.113.9", "a", "203.0.113.9") // no masker: every use panics
	if strings.Contains(out.String(), "203.0") || !strings.Contains(out.String(), logmask.Failed) {
		t.Fatalf("got %s", out.String())
	}
}
