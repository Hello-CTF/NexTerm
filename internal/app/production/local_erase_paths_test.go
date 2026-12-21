//go:build darwin || linux

package production

import (
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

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
