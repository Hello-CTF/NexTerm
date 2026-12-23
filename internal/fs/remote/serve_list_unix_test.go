//go:build unix

package remote

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Hello-CTF/NexTerm/internal/deviceproto"
)

func TestServerStopsAListingWhenItsClientHangsUp(t *testing.T) {
	// Opening a pipe nobody writes to blocks in the system, like a directory on a dead mount.
	path := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	t.Cleanup(func() {
		if writer, err := os.OpenFile(path, os.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
			_ = writer.Close()
		}
	})
	client, server := net.Pipe()
	served := make(chan struct{})
	go func() {
		_ = NewServer().ServeConn(t.Context(), server)
		close(served)
	}()
	if err := deviceproto.WriteMessage(client, deviceproto.FrameList, deviceproto.PathMsg{Path: path}); err != nil {
		t.Fatal(err)
	}
	// The sign that the listing runs; the client hangs up after it.
	if _, _, err := deviceproto.ReadFrame(client); err != nil {
		t.Fatal(err)
	}
	_ = client.Close()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("the server goes on with a listing nobody waits for")
	}
}
