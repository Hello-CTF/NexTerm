//go:build darwin || linux

package production

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

// Every entry a desktop launch leaves in its data directory is on the erase list, so an erase cannot miss
// one the app writes at startup.
func TestLocalEraseListCoversTheEntriesADesktopLaunchCreates(t *testing.T) {
	dataDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	production, err := NewProduction(t.Context(), ProductionConfig{Config: Config{Logger: logger}, DataDir: dataDir, Desktop: true, LocalHelper: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := production.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("a desktop launch created nothing in the data directory")
	}
	for _, entry := range entries {
		t.Logf("data directory entry %s", entry.Name())
		if !slices.Contains(platform.LocalDataEntries, entry.Name()) {
			t.Errorf("data directory entry %q is not on platform.LocalDataEntries", entry.Name())
		}
	}
}

// The mobile erase closes the whole application from inside one of its own commands and then removes the files.
func TestMobileEraseClosesTheApplicationFromItsCommand(t *testing.T) {
	dataDir := t.TempDir()
	var production *Production
	config := ProductionConfig{Config: Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}, DataDir: dataDir, Desktop: true}
	var shown LocalEraseScreen
	// The shell sets this on every platform; an iOS app must never quit or relaunch itself.
	config.RestartFunc = func(context.Context, string) error {
		t.Error("the app relaunched instead of erasing in place")
		return nil
	}
	config.FinishLocalErase = func(_ context.Context, screen LocalEraseScreen) error {
		shown = screen
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := production.Shutdown(ctx); err != nil {
			t.Errorf("shutdown inside the command: %v", err)
		}
		return platform.EraseLocalDataNow(dataDir)
	}
	production, err := NewProduction(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	if err := production.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	var result localErasePrepareResult
	requireStoreTestResponse(t, dispatchStoreTest(production.Dispatcher, "local_data_erase_prepare", `null`), &result)
	// The secure storage of a phone does not exist on the test host, and a step that did not run is reported.
	if !result.CanRestart || result.RemoteSignOut != "none" || len(result.Skipped) != 1 {
		t.Fatalf("result = %+v", result)
	}
	response := production.Dispatcher.Dispatch(t.Context(), ipc.Request{Command: "local_data_erase_restart", Args: []byte(`{"title":"Erased"}`)}, ipc.Environment{})
	if !response.OK || shown.Title != "Erased" {
		t.Fatalf("response = %+v, screen = %+v", response, shown)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "data.db")); !os.IsNotExist(err) {
		t.Fatalf("database left: %v", err)
	}
	if !platform.LocalResetPending(dataDir) {
		t.Fatal("the marker must stay for the next start")
	}
}
