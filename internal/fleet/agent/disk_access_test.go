package agent

import (
	"io/fs"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestFullDiskAccessFromOpenResult(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{
		{nil, FullDiskAccessGranted},
		{&fs.PathError{Op: "open", Path: "TCC.db", Err: syscall.EPERM}, FullDiskAccessDenied},
		{&fs.PathError{Op: "open", Path: "TCC.db", Err: syscall.EACCES}, FullDiskAccessDenied},
		{os.ErrNotExist, ""},
	} {
		if got := fullDiskAccessFrom(test.err); got != test.want {
			t.Errorf("fullDiskAccessFrom(%v) = %q, want %q", test.err, got, test.want)
		}
	}
}

func TestDiskAccessDoesNotWaitForAStuckCheck(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 10)
	access := &diskAccess{wait: 20 * time.Millisecond, probe: func() string {
		started <- struct{}{}
		<-release
		return FullDiskAccessDenied
	}}
	for range 3 {
		if got := access.state(); got != "" {
			t.Fatalf("state = %q while the check is stuck", got)
		}
	}
	if len(started) != 1 {
		t.Fatalf("%d checks were started beside the stuck one", len(started))
	}
	access.wait = 10 * time.Second
	close(release)
	if got := access.state(); got != FullDiskAccessDenied {
		t.Fatalf("state = %q after the check returned", got)
	}
}

func TestPermissionTarget(t *testing.T) {
	for executable, want := range map[string]string{
		"/Users/a/.local/bin/nexterm-agent":                "/Users/a/.local/bin/nexterm-agent",
		"/Applications/NexTerm.app/Contents/MacOS/NexTerm": "/Applications/NexTerm.app",
	} {
		if got := permissionTarget(executable); got != want {
			t.Errorf("permissionTarget(%q) = %q, want %q", executable, got, want)
		}
	}
}
