package agent

import (
	"errors"
	"io/fs"
	"strings"
	"sync"
	"time"
)

// Values of ServiceState.FullDiskAccess; empty means the system has no such permission or it could not be read.
const (
	FullDiskAccessGranted = "granted"
	FullDiskAccessDenied  = "denied"
)

// diskAccessWait bounds how long a sync waits for the check. macOS answers it without asking the user, but a sync
// must not depend on the permission service answering at all.
const diskAccessWait = 2 * time.Second

// diskAccess reports whether macOS lets this program, and so the terminals it starts, into protected folders.
// Without it a terminal that opens Desktop, Documents or Downloads waits for a prompt on the Mac's own screen.
type diskAccess struct {
	probe func() string
	wait  time.Duration

	mu      sync.Mutex
	last    string
	pending chan struct{}
}

// state returns the current permission, or the last known one while a check has not returned. Only one check runs.
func (d *diskAccess) state() string {
	if d == nil || d.probe == nil {
		return ""
	}
	d.mu.Lock()
	pending := d.pending
	if pending == nil {
		pending = make(chan struct{})
		d.pending = pending
		go func() {
			result := d.probe()
			d.mu.Lock()
			d.last, d.pending = result, nil
			d.mu.Unlock()
			close(pending)
		}()
	}
	d.mu.Unlock()
	timer := time.NewTimer(d.wait)
	defer timer.Stop()
	select {
	case <-pending:
	case <-timer.C:
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.last
}

// fullDiskAccessFrom reads the outcome of opening a file only Full Disk Access allows.
func fullDiskAccessFrom(err error) string {
	switch {
	case err == nil:
		return FullDiskAccessGranted
	case errors.Is(err, fs.ErrPermission):
		return FullDiskAccessDenied
	default:
		return ""
	}
}

// permissionTarget is what the user adds in System Settings for executable: the app for a program inside one.
func permissionTarget(executable string) string {
	if app, _, inside := strings.Cut(executable, ".app/Contents/"); inside {
		return app + ".app"
	}
	return executable
}
