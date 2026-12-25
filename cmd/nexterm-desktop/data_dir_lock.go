package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

// dataDirLockWait covers an app that quits: its services have five seconds and a grace period, pprof has five more.
const dataDirLockWait = 15 * time.Second

var errDataDirInUse = errors.New("another NexTerm is using this data directory")

// dataDirUnlock only keeps the lock reachable. Nothing calls it: the end of the process, a crash included, gives the
// lock up, after every file in the directory is closed.
var dataDirUnlock func()

// claimDataDir locks the data directory for the rest of the process and finishes a pending erase in it. err, which is
// errDataDirInUse when another app keeps the lock, ends the start. noLock says why there is no lock, on a file system
// without them for example; that must not prevent the start. Helpers, the agent and the server do not take this lock.
// A mobile system runs one process per app, so there is nothing to lock out.
func claimDataDir(dataDir, dataDirOverride string, restartWaitPID int, wait time.Duration) (noLock, err error) {
	if !platform.IsMobile() {
		unlock, err := lockDataDir(dataDir, wait)
		if errors.Is(err, errDataDirInUse) {
			return nil, err
		}
		dataDirUnlock, noLock = unlock, err
	}
	return noLock, finishPendingErase(dataDir, dataDirOverride, restartWaitPID, noLock == nil)
}

func lockDataDir(dataDir string, wait time.Duration) (unlock func(), err error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for waiting := false; ; waiting = true {
		unlock, err := supervisor.LockFile(dataDir, platform.DesktopLockName)
		if !errors.Is(err, supervisor.ErrAlreadyExists) {
			return unlock, err
		}
		if !time.Now().Before(deadline) {
			return nil, errDataDirInUse
		}
		if !waiting {
			fmt.Fprintf(os.Stderr, "nexterm-desktop: %v; waiting up to %s for it to end\n", errDataDirInUse, wait)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
