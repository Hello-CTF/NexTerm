package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeStaleStagedBlob(t *testing.T, blobs *BlobStore, id string) string {
	t.Helper()
	dir := filepath.Join(blobs.stageRoot(), id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "stale.bin")
	if err := os.WriteFile(file, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * DefaultBlobTTL)
	for _, path := range []string{file, dir} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// New starts the staged blob sweeper and Close stops it.
func TestServerSweepsStaleStagedBlobsUntilClosed(t *testing.T) {
	config := testConfig(t, false)
	blobs := NewBlobStore(config.Options.DataDir, testLogger())
	blobs.sweepEvery = 5 * time.Millisecond
	config.Blobs = blobs
	stale := writeStaleStagedBlob(t, blobs, "stale-before-close")

	server, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(stale); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			_ = server.Close()
			t.Fatal("stale staged blob was not swept")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	// Close waited for the sweeper to exit, so nothing removes this entry.
	survivor := writeStaleStagedBlob(t, blobs, "stale-after-close")
	time.Sleep(20 * blobs.sweepEvery)
	if _, err := os.Stat(survivor); err != nil {
		t.Fatalf("sweeper still ran after Close: %v", err)
	}
}

// A sync-only server mounts no staging store and starts no sweeper.
func TestSyncOnlyServerStartsNoBlobSweeper(t *testing.T) {
	config := testConfig(t, true)
	blobs := NewBlobStore(config.Options.DataDir, testLogger())
	blobs.sweepEvery = 5 * time.Millisecond
	config.Blobs = blobs
	stale := writeStaleStagedBlob(t, blobs, "stale-sync-only")
	server, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	time.Sleep(20 * blobs.sweepEvery)
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("sync-only server swept staged blobs: %v", err)
	}
}
