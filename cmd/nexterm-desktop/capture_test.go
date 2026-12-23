package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	core "github.com/Hello-CTF/NexTerm/internal/app"
	"github.com/Hello-CTF/NexTerm/internal/app/production"
	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/diagcapture"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/wailsapp/wails/v3/pkg/application"
)

func startCapture(t *testing.T) *diagcapture.Session {
	t.Helper()
	paths := platform.NewPaths(t.TempDir())
	logger, err := applog.NewLogger(paths, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logger.Close() })
	session, err := diagcapture.Start(context.Background(), paths, logger, diagcapture.Info{Mode: "test"}, diagcapture.Options{MaxDuration: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Stop)
	return session
}

func captureStatus(t *testing.T, session *diagcapture.Session) string {
	t.Helper()
	status, err := os.ReadFile(filepath.Join(session.Dir(), "capture-status.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(status)
}

// On macOS, iOS and Android nothing after ServiceShutdown runs in this process.
func TestServiceShutdownFinishesTheCapture(t *testing.T) {
	session := startCapture(t)
	streams := newDesktopStreamFactory()
	applicationCore, err := core.New(core.Config{Streams: streams})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{app: applicationCore, streams: streams}
	if err := service.ServiceStartup(t.Context(), application.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := service.ServiceShutdown(); err != nil {
		t.Fatal(err)
	}
	if status := captureStatus(t, session); !strings.Contains(status, "state: stopped") {
		t.Fatal(status)
	}
}

func TestGoingToTheBackgroundSavesTheCapture(t *testing.T) {
	session := startCapture(t)
	mobileLifecycleTargets(production.ProductionServices{}).SetBackground(true)
	if status := captureStatus(t, session); !strings.Contains(status, "state: recording") {
		t.Fatal(status)
	}
}

// Labels of a goroutine can hold anything a library puts there, and a recording is made to be shared.
func TestGoroutineDumpsCarryNoLabels(t *testing.T) {
	var dump bytes.Buffer
	pprof.Do(context.Background(), pprof.Labels("query", "label-content"), func(context.Context) {
		if err := pprof.Lookup("goroutine").WriteTo(&dump, 2); err != nil {
			t.Error(err)
		}
	})
	if strings.Contains(dump.String(), "label-content") {
		t.Fatal("the dump holds goroutine labels")
	}
}
