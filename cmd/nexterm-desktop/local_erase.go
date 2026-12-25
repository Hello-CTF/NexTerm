package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/biometric"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

const (
	localEraseAttempts   = 5
	localEraseRetryDelay = 500 * time.Millisecond
	localEraseHelperWait = 30 * time.Second
	localEraseLockWait   = 40 * time.Second
	localEraseLockName   = "reset-lock"
)

// localEraseHelperDirs are the helper state directories of this data directory: the shared one when the data
// directory is the default, and the isolated one inside it in every case.
func localEraseHelperDirs(dataDir, sharedHelperDir string) []string {
	dirs := []string{filepath.Join(dataDir, "durable", "supervisor")}
	if sharedHelperDir != "" {
		dirs = append(dirs, sharedHelperDir)
	}
	return dirs
}

// finishPendingErase finishes an erase that a previous run left behind, before anything in the data directory is opened.
// It leaves the erase alone while the instance that asked for it still runs, and returns the process id of that one.
func finishPendingErase(dataDir, dataDirOverride string, restartWaitPID int, previousExited bool) (requester int, err error) {
	if platform.IsMobile() {
		return 0, applyPendingMobileErase(dataDir, platform.MobileErasePaths(true), runtime.GOOS == "ios", biometric.EraseSecureItems)
	}
	requesterExited := func(pid int) bool { return waitForProcessExit(pid, 0) }
	if localEraseRequesterRunning(dataDir, restartWaitPID, requesterExited) {
		return platform.LocalResetRequester(dataDir, time.Now()), nil
	}
	return 0, applyPendingLocalErase(dataDir, eraseSharedHelperDir(dataDirOverride), previousExited, stopHelperForErase)
}

// applyPendingLocalErase finishes an erase of local data that the previous run scheduled. It runs before the
// data directory, its log or its database is opened. sharedHelperDir is the helper directory shared with the
// NexTerm agent of this OS user, or "" when the data directory was chosen explicitly and the helper is isolated
// in it. A partial erase keeps its marker and fails the launch, so the app never starts on half-erased data.
// Its errors reach only the native startup-error window, which shows text untranslated.
func applyPendingLocalErase(dataDir, sharedHelperDir string, previousExited bool, stopHelper func(context.Context, string) error) error {
	if !platform.LocalResetPending(dataDir) {
		return nil
	}
	if !previousExited {
		return errors.New("the previous NexTerm window is still running, so local data was not erased; close it and start NexTerm again")
	}
	// Two launches can wait for the same instance to end. The second must not erase what the first has created since.
	if unlock, ok := lockLocalErase(dataDir); ok {
		defer func() {
			unlock()
			if !platform.LocalResetPending(dataDir) {
				_ = os.Remove(filepath.Join(dataDir, localEraseLockName))
			}
		}()
		if !platform.LocalResetPending(dataDir) {
			return nil
		}
	}
	for _, dir := range localEraseHelperDirs(dataDir, sharedHelperDir) {
		// Best effort: a helper that keeps running is reported below when its files cannot be removed.
		_ = stopHelper(context.Background(), dir)
	}
	var err error
	for attempt := 0; attempt < localEraseAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(localEraseRetryDelay)
		}
		_, err = platform.ApplyLocalReset(dataDir, sharedHelperDir)
		var leftover *platform.LocalResetLeftoverError
		if errors.As(err, &leftover) {
			// The data directory is erased; what is left belongs to another program and must not block startup.
			fmt.Fprintln(os.Stderr, "nexterm-desktop:", leftover.Error())
			return nil
		}
		if err == nil {
			return nil
		}
	}
	return fmt.Errorf("local data could not be erased completely; close every NexTerm window and start NexTerm again to finish: %w", err)
}

// lockLocalErase waits until no other launch erases dataDir. A file system without locks must not prevent the erase.
func lockLocalErase(dataDir string) (unlock func(), ok bool) {
	deadline := time.Now().Add(localEraseLockWait)
	for {
		unlock, err := supervisor.LockFile(dataDir, localEraseLockName)
		if err == nil {
			return unlock, true
		}
		if !errors.Is(err, supervisor.ErrAlreadyExists) || time.Now().After(deadline) {
			return nil, false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// localEraseRequesterRunning reports whether the instance that scheduled the erase still runs while this
// launch is not its relaunch: a second launch (a deep link, a notification click, the user opening the app
// again) between the request and the restart must not erase files under the running app. It leaves the marker
// for the relaunch and goes on to the single-instance handoff.
func localEraseRequesterRunning(dataDir string, restartWaitPID int, exited func(pid int) bool) bool {
	pid := platform.LocalResetRequester(dataDir, time.Now())
	return pid > 0 && pid != os.Getpid() && pid != restartWaitPID && !exited(pid)
}

// stopHelperForErase ends the helper serving dir, and every local persistent terminal in it, so its files
// can be removed. No running helper is not an error.
func stopHelperForErase(ctx context.Context, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, localEraseHelperWait)
	defer cancel()
	running, err := supervisor.InspectHelper(ctx, dir)
	if errors.Is(err, supervisor.ErrHelperNotRunning) {
		return nil
	}
	if err != nil {
		return err
	}
	return supervisor.StopHelper(ctx, dir, running)
}

// eraseSharedHelperDir is sharedHelperStateDir without logging, for the erase that runs before the logger
// exists: the shared helper directory belongs to this data directory only when it is the default one.
func eraseSharedHelperDir(dataDirOverride string) string {
	if dataDirOverride != "" {
		return ""
	}
	dir, err := platform.DefaultSharedHelperStateDir()
	if err != nil {
		return ""
	}
	return dir
}
