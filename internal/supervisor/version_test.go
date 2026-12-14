//go:build unix

package supervisor

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// v2HelperServer answers every hello exactly as protocol 2 helpers did: a
// version_mismatch error that names neither side.
func v2HelperServer(t *testing.T) string {
	t.Helper()
	runDir, err := os.MkdirTemp("/tmp", "nx-sup-v2-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runDir) })
	path := filepath.Join(runDir, "supervisor.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				if _, _, err := readFrame(conn); err != nil {
					return
				}
				_ = writeFrame(conn, frameError, []byte(`{"code":"version_mismatch","message":"protocol version 3 is not supported"}`))
			}()
		}
	}()
	return path
}

func assertHelperUpgrade(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrHelperUpgradeRequired) {
		t.Fatalf("error = %v, want ErrHelperUpgradeRequired", err)
	}
	if errors.Is(err, base.ErrDisconnected) {
		t.Fatalf("error = %v, must not read as a dropped connection", err)
	}
	if !strings.Contains(err.Error(), "needs upgrade") {
		t.Fatalf("error = %q, want a readable upgrade reason", err)
	}
}

func TestV3ClientReportsHelperUpgradeForV2Helper(t *testing.T) {
	path := v2HelperServer(t)
	stateDir := filepath.Join(t.TempDir(), "state")
	client := NewClient(path, stateDir)
	_, err := client.List(context.Background())
	assertHelperUpgrade(t, err)

	remote := NewRemoteClient(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}, "digest")
	_, err = NewRemoteProvider(remote).ListDurableDescriptors(context.Background())
	if !errors.Is(err, durable.ErrUnavailable) {
		t.Fatalf("provider error = %v, want durable.ErrUnavailable", err)
	}
	assertHelperUpgrade(t, err)
}

func TestHelperTellsOlderClientToUpdate(t *testing.T) {
	supervisor := testSupervisor(t)
	server := testServer(t, supervisor)
	conn := dialServer(t, server.SocketPath())
	payload, err := marshalFrame(frameHello, helloMsg{Version: ProtocolVersion - 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFrame(conn, frameHello, payload); err != nil {
		t.Fatal(err)
	}
	kind, response := readErrorFrame(t, conn)
	if kind != frameError {
		t.Fatalf("response frame = %d, want error", kind)
	}
	var msg errorMsg
	if err := unmarshalFrame(response, &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Code != codeVersionMismatch || msg.Version != ProtocolVersion || !strings.Contains(msg.Message, "update the client") {
		t.Fatalf("rejection = %+v, want a version mismatch telling the client to update", msg)
	}
}

func TestMissingHelperIsUnavailableNotUpgrade(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	endpoint, err := HelperEndpoint(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewClient(endpoint, stateDir).List(context.Background())
	if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("List without any helper = %v, want ErrUnavailable only", err)
	}
	if _, err := DialHelperBridge(context.Background(), stateDir); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("DialHelperBridge without any helper = %v, want ErrUnavailable", err)
	}
}
