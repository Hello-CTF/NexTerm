package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// LocalResetMarkerName is the file in the desktop data directory that asks the next launch to erase this
// device's local data. Its content is informational; the entries to delete never come from it.
const LocalResetMarkerName = "reset-pending"

// DesktopLockName is the empty file a running desktop app keeps locked in its data directory. Nothing deletes it, an
// erase included: a new file of that name would be a second lock, held by another process at the same time.
const DesktopLockName = "app.lock"

// LocalDataEntries is every entry the desktop app creates directly in its data directory, and so exactly
// what an erase removes, apart from DesktopLockName. The data directory can be chosen freely (--data-dir, NEXTERM_DATA_DIR), so an
// erase never removes the directory itself or anything not listed here.
var LocalDataEntries = []string{
	"data.db",
	"data.db-wal",
	"data.db-shm",
	"data.db-journal",
	"logs",
	"ai-privacy",
	"helper-cache",
	"update",
	"durable",
	"download-staging",
	"chunked-staging-targets.json",
	"forward-recovery.json",
	"known_hosts.json",
	"window-state.json",
	"device-install-id",
	"state-rules-identity",
	"inventory-ssh-watches.json",
	"shell",
	"shellenv-status.json",
	"debug-capture-next",
	pickedKeysEntry,
	pendingSavesEntry,
}

// RequestLocalReset writes the marker that makes the next launch erase this device's local data.
func RequestLocalReset(dataDir string) error {
	if dataDir == "" {
		return errors.New("data directory is empty")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	content := "pid=" + strconv.Itoa(os.Getpid()) + "\ncreated=" + strconv.FormatInt(time.Now().Unix(), 10) + "\n"
	return os.WriteFile(filepath.Join(dataDir, LocalResetMarkerName), []byte(content), 0o600)
}

// localResetRequesterWindow bounds how long after the request its instance counts as about to relaunch. Past it a
// process with the same id is taken to be another program that reused the id, so the erase is not put off.
const localResetRequesterWindow = 2 * time.Minute

// LocalResetRequester returns the process id of the app instance that wrote the marker while that request is
// recent, or 0.
func LocalResetRequester(dataDir string, now time.Time) int {
	if dataDir == "" {
		return 0
	}
	data, err := os.ReadFile(filepath.Join(dataDir, LocalResetMarkerName))
	if err != nil {
		return 0
	}
	pid, created := 0, int64(0)
	for _, line := range strings.Split(string(data), "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch key {
		case "pid":
			pid, _ = strconv.Atoi(value)
		case "created":
			created, _ = strconv.ParseInt(value, 10, 64)
		}
	}
	if pid <= 0 || created <= 0 {
		return 0
	}
	age := now.Sub(time.Unix(created, 0))
	if age < 0 || age > localResetRequesterWindow {
		return 0
	}
	return pid
}

// LocalResetPending reports whether the marker asks for an erase.
func LocalResetPending(dataDir string) bool {
	if dataDir == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(dataDir, LocalResetMarkerName))
	return err == nil
}

// ApplyLocalReset erases the listed entries of dataDir, the temporary files an interrupted atomic write left
// beside them, and each of extraDirs; the marker is removed last, so a failed or interrupted erase is
// retried by the next launch. It is a no-op without a marker.
func ApplyLocalReset(dataDir string, extraDirs ...string) (applied bool, err error) {
	if !LocalResetPending(dataDir) {
		return false, nil
	}
	if err := removeLocalData(dataDir); err != nil {
		return true, fmt.Errorf("erase local data in %s (delete %s to cancel the erase): %w", dataDir,
			filepath.Join(dataDir, LocalResetMarkerName), err)
	}
	// The extra directories live outside the data directory and may be held by another program (the device
	// agent's helper): failing to remove them must not keep the app from starting, so they are reported only.
	leftovers := removeExtraPaths(extraDirs)
	if err := os.Remove(filepath.Join(dataDir, LocalResetMarkerName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("erase local data: %w", err)
	}
	if leftovers != nil {
		return true, &LocalResetLeftoverError{Err: leftovers}
	}
	return true, nil
}

// EraseLocalDataNow erases what ApplyLocalReset erases but keeps the marker. A mobile app calls it in the running
// process, once everything that uses the data is closed: the next start then removes what was written meanwhile or
// could not be removed.
func EraseLocalDataNow(dataDir string, extraPaths ...string) error {
	if !LocalResetPending(dataDir) {
		return errors.New("no erase of local data was requested")
	}
	return errors.Join(removeLocalData(dataDir), removeExtraPaths(extraPaths))
}

func removeLocalData(dataDir string) error {
	var failures []error
	remove := func(path string) {
		if err := os.RemoveAll(path); err != nil {
			failures = append(failures, err)
		}
	}
	for _, name := range LocalDataEntries {
		remove(filepath.Join(dataDir, name))
	}
	if entries, err := os.ReadDir(dataDir); err != nil {
		failures = append(failures, err)
	} else {
		for _, entry := range entries {
			if isAtomicWriteLeftover(entry.Name()) {
				remove(filepath.Join(dataDir, entry.Name()))
			}
		}
	}
	return errors.Join(failures...)
}

func removeExtraPaths(paths []string) error {
	var failures []error
	for _, path := range paths {
		if path == "" || !filepath.IsAbs(path) {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// LocalResetLeftoverError reports directories outside the data directory that an otherwise finished erase could
// not remove; the data directory is erased and the marker is gone.
type LocalResetLeftoverError struct{ Err error }

func (e *LocalResetLeftoverError) Error() string {
	return "erase local data: some files were left: " + e.Err.Error()
}
func (e *LocalResetLeftoverError) Unwrap() error { return e.Err }

// isAtomicWriteLeftover matches the ".<name>-<random>" temporary file internal/atomicfile writes beside a
// listed entry before renaming it into place.
func isAtomicWriteLeftover(name string) bool {
	for _, entry := range LocalDataEntries {
		if strings.HasPrefix(name, "."+entry+"-") {
			return true
		}
	}
	return false
}
