//go:build unix

package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// Opening a pipe nobody writes to blocks in the system, like a directory on a dead mount.
func TestListGivesUpOnAPathThatBlocksInTheSystem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	t.Cleanup(func() {
		if writer, err := os.OpenFile(path, os.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
			_ = writer.Close()
		}
	})
	limit := readStallTimeout
	readStallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { readStallTimeout = limit })
	done := make(chan error, 1)
	go func() {
		_, err := New().List(t.Context(), path)
		done <- err
	}()
	select {
	case err := <-done:
		var noAnswer *base.NoAnswerError
		if !errors.As(err, &noAnswer) {
			t.Fatalf("List = %v, want a NoAnswerError", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("List still waits for a path that blocks")
	}
}
