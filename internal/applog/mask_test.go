package applog

import (
	"bytes"
	"errors"
	"io"
	"log"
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

func TestOnlyLibraryOutputLosesOneWordNamesInMessages(t *testing.T) {
	logger, err := NewLogger(platform.NewPaths(t.TempDir()), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()
	masker := logmask.New(logmask.Options{})
	masker.SetNames([]logmask.Name{{Kind: "asset", Value: "page"}, {Kind: "host", Value: "buildhost"}})
	var tee bytes.Buffer
	defer logger.AttachDebugTee(&tee, masker)()
	previous, flags, writer := slog.Default(), log.Flags(), log.Writer()
	defer func() {
		slog.SetDefault(previous)
		log.SetFlags(flags)
		log.SetOutput(writer)
	}()
	slog.SetDefault(logger.Logger)

	slog.Info("page loaded", "error", "page is gone")
	if got := tee.String(); !strings.Contains(got, `msg="page loaded" error="<asset-1> is gone"`) {
		t.Errorf("own message: %s", got)
	}
	server := LibraryLog(logger.With("component", "http"), slog.LevelWarn)
	for name, print := range map[string]func(string, ...any){"log": log.Printf, "ErrorLog": server.Printf} {
		tee.Reset()
		print("panic serving %s", "buildhost")
		if got := tee.String(); !strings.Contains(got, "panic serving <host-1>") {
			t.Errorf("%s: %s", name, got)
		}
	}
}
