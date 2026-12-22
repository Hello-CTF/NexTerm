package platform

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestApplyLocalResetRemovesOnlyListedEntries(t *testing.T) {
	// A custom data directory that also holds files the app never created.
	dataDir := t.TempDir()
	for _, name := range LocalDataEntries {
		writeTestFile(t, filepath.Join(dataDir, name, "inner"))
	}
	writeTestFile(t, filepath.Join(dataDir, ".known_hosts.json-123456"))
	writeTestFile(t, filepath.Join(dataDir, "notes.txt"))
	writeTestFile(t, filepath.Join(dataDir, "projects", "main.go"))
	writeTestFile(t, filepath.Join(dataDir, ".unrelated-hidden"))
	shared := filepath.Join(t.TempDir(), "shared", "supervisor")
	writeTestFile(t, filepath.Join(shared, "helper.pid"))
	sharedSibling := filepath.Join(filepath.Dir(shared), "agent-data")
	writeTestFile(t, sharedSibling)

	if err := RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	applied, err := ApplyLocalReset(dataDir, shared, "", "relative/dir")
	if err != nil || !applied {
		t.Fatalf("ApplyLocalReset = %v, %v", applied, err)
	}
	got := dirNames(t, dataDir)
	slices.Sort(got)
	want := []string{".unrelated-hidden", "notes.txt", "projects"}
	if !slices.Equal(got, want) {
		t.Fatalf("data directory after erase = %v, want %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "projects", "main.go")); err != nil {
		t.Fatalf("unrelated nested file removed: %v", err)
	}
	if _, err := os.Stat(shared); !os.IsNotExist(err) {
		t.Fatalf("shared helper directory still exists: %v", err)
	}
	if _, err := os.Stat(sharedSibling); err != nil {
		t.Fatalf("sibling of the shared helper directory removed: %v", err)
	}
	if LocalResetPending(dataDir) {
		t.Fatal("marker still present after a complete erase")
	}

	// Idempotent: without a marker nothing happens, and a second marker on an erased directory succeeds.
	if applied, err := ApplyLocalReset(dataDir); applied || err != nil {
		t.Fatalf("ApplyLocalReset without marker = %v, %v", applied, err)
	}
	if err := RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	if applied, err := ApplyLocalReset(dataDir); !applied || err != nil {
		t.Fatalf("second ApplyLocalReset = %v, %v", applied, err)
	}
	if got := dirNames(t, dataDir); len(got) != 3 {
		t.Fatalf("data directory after second erase = %v", got)
	}
}

func TestApplyLocalResetKeepsMarkerWhenAnEntryCannotBeRemoved(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs unix directory permissions that bind the current user")
	}
	dataDir := t.TempDir()
	logs := filepath.Join(dataDir, "logs")
	writeTestFile(t, filepath.Join(logs, "nexterm.log"))
	if err := os.Chmod(logs, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(logs, 0o700) })
	writeTestFile(t, filepath.Join(dataDir, "data.db"))
	if err := RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	applied, err := ApplyLocalReset(dataDir)
	if !applied || err == nil {
		t.Fatalf("ApplyLocalReset = %v, %v; want an error", applied, err)
	}
	if !LocalResetPending(dataDir) {
		t.Fatal("marker removed although the erase was incomplete")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "data.db")); !os.IsNotExist(err) {
		t.Fatalf("data.db survived: %v", err)
	}
	if err := os.Chmod(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	if applied, err := ApplyLocalReset(dataDir); !applied || err != nil {
		t.Fatalf("retry = %v, %v", applied, err)
	}
	if LocalResetPending(dataDir) {
		t.Fatal("marker kept after the retry succeeded")
	}
}

// A directory outside the data directory that cannot be removed (held by the device agent's helper, for example)
// is reported, but the data directory is erased and the marker removed, so the next launch starts normally.
func TestApplyLocalResetReportsUnremovableExtraDirWithoutKeepingMarker(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions do not block removal on Windows or for root")
	}
	dataDir := t.TempDir()
	writeTestFile(t, filepath.Join(dataDir, "data.db"))
	parent := t.TempDir()
	shared := filepath.Join(parent, "supervisor")
	writeTestFile(t, filepath.Join(shared, "helper.pid"))
	if err := os.Chmod(shared, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shared, 0o700) })
	if err := RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	applied, err := ApplyLocalReset(dataDir, shared)
	var leftover *LocalResetLeftoverError
	if !applied || !errors.As(err, &leftover) {
		t.Fatalf("ApplyLocalReset = %v, %v; want a leftover report", applied, err)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "data.db")); !os.IsNotExist(statErr) {
		t.Fatalf("data.db survived: %v", statErr)
	}
	if LocalResetPending(dataDir) {
		t.Fatal("marker kept although only an outside directory was left")
	}
}

func TestEraseLocalDataNowKeepsTheMarkerForTheNextStart(t *testing.T) {
	dataDir, outside := t.TempDir(), filepath.Join(t.TempDir(), "tmp")
	writeTestFile(t, filepath.Join(dataDir, "data.db"))
	writeTestFile(t, filepath.Join(outside, "upload"))
	if err := EraseLocalDataNow(dataDir, outside); err == nil {
		t.Fatal("erased without a request")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "data.db")); err != nil {
		t.Fatal(err)
	}
	if err := RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	if err := EraseLocalDataNow(dataDir, outside); err != nil {
		t.Fatal(err)
	}
	if got := dirNames(t, dataDir); !slices.Equal(got, []string{LocalResetMarkerName}) {
		t.Fatalf("data directory after the erase = %v, want only the marker", got)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatalf("path outside the data directory survived: %v", err)
	}
	// A log line written while the process winds down is removed by the next start.
	writeTestFile(t, filepath.Join(dataDir, "logs", "nexterm.log"))
	if applied, err := ApplyLocalReset(dataDir); !applied || err != nil {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	if got := dirNames(t, dataDir); len(got) != 0 {
		t.Fatalf("data directory after the next start = %v", got)
	}
}
