//go:build unix

package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// removeEndpointDir deletes the socket directory the way an age-based temp
// cleaner (macOS dirhelper, systemd-tmpfiles) does, while the helper runs.
func removeEndpointDir(t *testing.T, stateDir string) {
	t.Helper()
	endpoint, err := HelperEndpoint(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(endpoint)); err != nil {
		t.Fatal(err)
	}
}

// A helper whose endpoint was deleted still runs its terminals. Reporting it
// as not running tells the app that no persistent terminal is alive, so they
// vanish from the interface and a new helper is started beside the old one.
func TestInspectHelperDoesNotReportAHelperWithADeletedEndpointAsNotRunning(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	t.Cleanup(func() { killHelperProcesses(t, stateDir) })
	ctx := context.Background()
	helper, err := ConnectHelper(ctx, HelperConfig{StateDir: stateDir, SpawnTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := NewRemoteProvider(helper.Client()).Create(ctx, base.DurableCreateOptions{
		ID: ids.New(), Command: []string{"/bin/sh", "-c", "printf 'endpoint-gone-marker\\n'; sleep 300"}, Env: []string{"TERM=xterm-256color", "LC_ALL=C"},
	})
	if err != nil {
		t.Fatal(err)
	}
	readUntil(t, attachment, "endpoint-gone-marker")
	_ = attachment.Close()

	removeEndpointDir(t, stateDir)
	_, err = InspectHelper(ctx, stateDir)
	if err == nil || errors.Is(err, ErrHelperNotRunning) || !errors.Is(err, ErrHelperUnreachable) {
		t.Fatalf("inspect of a running helper without its endpoint = %v, want ErrHelperUnreachable", err)
	}
	if _, err := ConnectHelper(ctx, HelperConfig{StateDir: stateDir, SpawnTimeout: 5 * time.Second}); err == nil || !errors.Is(err, ErrHelperUnreachable) {
		t.Fatalf("connect beside an unreachable helper = %v, want ErrHelperUnreachable without a spawn", err)
	}
	if count := helperProcessCount(t, stateDir); count != 1 {
		t.Fatalf("%d helper processes run, want only the original", count)
	}
}

func TestInspectHelperReportsNotRunningForALeftoverPidFile(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	if err := ensurePrivateDir(stateDir); err != nil {
		t.Fatal(err)
	}
	// A pid file left by a killed helper names a process that is not a helper.
	if err := os.WriteFile(filepath.Join(stateDir, "helper.pid"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectHelper(context.Background(), stateDir); !errors.Is(err, ErrHelperNotRunning) {
		t.Fatalf("inspect with a leftover pid file = %v, want ErrHelperNotRunning", err)
	}
}

func TestServerRestoresADeletedEndpoint(t *testing.T) {
	supervisor := testSupervisor(t)
	socketPath := filepath.Join(t.TempDir(), "run", "supervisor.sock")
	server, err := NewServer(supervisor, socketPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	session := testScriptSession(t, supervisor, "sleep 300")

	if restored, err := server.maintainEndpoint(); err != nil || restored {
		t.Fatalf("maintain an intact endpoint = %v, %v; want nothing restored", restored, err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(socketPath, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := server.maintainEndpoint(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(socketPath); err != nil || time.Since(info.ModTime()) > time.Hour {
		t.Fatalf("the endpoint was not kept fresh for age-based cleaners: %v %v", info, err)
	}

	if err := os.RemoveAll(filepath.Dir(socketPath)); err != nil {
		t.Fatal(err)
	}
	if restored, err := server.maintainEndpoint(); err != nil || !restored {
		t.Fatalf("maintain a deleted endpoint = %v, %v; want it restored", restored, err)
	}
	infos, err := testClient(t, server).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].ID != session.ID() || infos[0].Dead {
		t.Fatalf("sessions through the restored endpoint = %+v", infos)
	}
}
