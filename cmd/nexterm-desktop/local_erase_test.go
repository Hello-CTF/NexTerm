package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/platform"
)

func writeEraseTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestApplyPendingLocalEraseRunsOnlyWithAMarker(t *testing.T) {
	dataDir := t.TempDir()
	writeEraseTestFile(t, filepath.Join(dataDir, "data.db"))
	stopped := 0
	stop := func(context.Context, string) error { stopped++; return nil }
	if err := applyPendingLocalErase(dataDir, "", true, stop); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "data.db")); err != nil || stopped != 0 {
		t.Fatalf("erase ran without a marker: stat=%v stopped=%d", err, stopped)
	}
}

func TestApplyPendingLocalEraseWaitsForThePreviousInstance(t *testing.T) {
	dataDir := t.TempDir()
	writeEraseTestFile(t, filepath.Join(dataDir, "data.db"))
	if err := platform.RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	err := applyPendingLocalErase(dataDir, "", false, func(context.Context, string) error { return nil })
	if err == nil {
		t.Fatal("erase ran while the previous instance was still running")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "data.db")); err != nil || !platform.LocalResetPending(dataDir) {
		t.Fatalf("data or marker removed: stat=%v pending=%v", err, platform.LocalResetPending(dataDir))
	}
}

func TestApplyPendingLocalEraseStopsHelpersAndRemovesTheSharedDirectory(t *testing.T) {
	dataDir := t.TempDir()
	shared := filepath.Join(t.TempDir(), "NexTerm", "shared", "supervisor")
	writeEraseTestFile(t, filepath.Join(dataDir, "data.db"))
	writeEraseTestFile(t, filepath.Join(dataDir, "window-state.json"))
	writeEraseTestFile(t, filepath.Join(dataDir, "keep.txt"))
	writeEraseTestFile(t, filepath.Join(shared, "state.json"))
	if err := platform.RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	var stopped []string
	err := applyPendingLocalErase(dataDir, shared, true, func(_ context.Context, dir string) error {
		stopped = append(stopped, dir)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(dataDir, "durable", "supervisor"), shared}; !slices.Equal(stopped, want) {
		t.Fatalf("stopped helpers = %v, want %v", stopped, want)
	}
	for _, gone := range []string{filepath.Join(dataDir, "data.db"), filepath.Join(dataDir, "window-state.json"), shared} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s survived the erase: %v", gone, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dataDir, "keep.txt")); err != nil {
		t.Fatalf("unrelated file removed: %v", err)
	}
	if platform.LocalResetPending(dataDir) {
		t.Fatal("marker kept after a complete erase")
	}
}

func TestLocalEraseListNamesTheWindowStateFile(t *testing.T) {
	if !slices.Contains(platform.LocalDataEntries, windowStateFile) {
		t.Fatalf("%q is not on platform.LocalDataEntries", windowStateFile)
	}
}

func TestEraseSharedHelperDirIsEmptyForAnExplicitDataDir(t *testing.T) {
	if dir := eraseSharedHelperDir("/custom/data"); dir != "" {
		t.Fatalf("shared helper dir for an explicit data dir = %q", dir)
	}
}

func TestStopHelperForEraseWithoutAHelperIsNotAnError(t *testing.T) {
	if err := stopHelperForErase(t.Context(), filepath.Join(t.TempDir(), "supervisor")); err != nil {
		t.Fatal(err)
	}
}

func TestFinishPendingEraseIsLeftToTheRelaunchOfARunningRequester(t *testing.T) {
	dataDir := t.TempDir()
	marker := filepath.Join(dataDir, platform.LocalResetMarkerName)
	// The parent of the test process outlives it.
	content := "pid=" + strconv.Itoa(os.Getppid()) + "\ncreated=" + strconv.FormatInt(time.Now().Unix(), 10) + "\n"
	if err := os.WriteFile(marker, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	requester, err := finishPendingErase(dataDir, dataDir, 0, true)
	if err != nil || requester != os.Getppid() {
		t.Fatalf("requester = %d, error %v", requester, err)
	}
	if !platform.LocalResetPending(dataDir) {
		t.Fatal("the marker is gone")
	}
}

// Two launches that waited for the same instance: the second finds the erase done and keeps the new data.
func TestApplyPendingLocalEraseDoesNotEraseWhatAnotherLaunchCreated(t *testing.T) {
	dataDir := t.TempDir()
	database := filepath.Join(dataDir, "data.db")
	if err := platform.RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	unlock, ok := lockLocalErase(dataDir)
	if !ok {
		t.Fatal("no lock")
	}
	second := make(chan error, 1)
	go func() {
		second <- applyPendingLocalErase(dataDir, "", true, func(context.Context, string) error { return nil })
	}()
	select {
	case err := <-second:
		t.Fatalf("the second launch did not wait: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := platform.ApplyLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	writeEraseTestFile(t, database)
	unlock()
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(database); err != nil {
		t.Fatalf("the second launch erased the new data: %v", err)
	}
}

// A second launch while the instance that asked for the erase still runs leaves the data and the marker for its
// relaunch; the relaunch itself, and a launch after that instance ended, erase.
func TestLocalEraseWaitsForRequesterRelaunch(t *testing.T) {
	dataDir := t.TempDir()
	marker := filepath.Join(dataDir, platform.LocalResetMarkerName)
	if err := os.WriteFile(marker, []byte("pid=4242\ncreated="+strconv.FormatInt(time.Now().Unix(), 10)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	alive := func(int) bool { return false }
	ended := func(int) bool { return true }
	if !localEraseRequesterRunning(dataDir, 0, alive) {
		t.Fatal("a second launch while the requester runs must wait")
	}
	if localEraseRequesterRunning(dataDir, 4242, alive) {
		t.Fatal("the requester's own relaunch must erase")
	}
	if localEraseRequesterRunning(dataDir, 0, ended) {
		t.Fatal("a launch after the requester ended must erase")
	}
	// Long after the request a live process with that id is another program that reused it.
	stale := time.Now().Add(-time.Hour).Unix()
	if err := os.WriteFile(marker, []byte("pid=4242\ncreated="+strconv.FormatInt(stale, 10)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if localEraseRequesterRunning(dataDir, 0, alive) {
		t.Fatal("an old request must not be put off by a reused process id")
	}
	if err := os.WriteFile(marker, []byte("legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if localEraseRequesterRunning(dataDir, 0, alive) {
		t.Fatal("a marker without a pid must not block the erase")
	}
}
