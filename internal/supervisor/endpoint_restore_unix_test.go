//go:build unix

package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// removeEndpoints deletes every endpoint of the helper of stateDir while it
// runs: the stable socket, and the temp directory the way an age-based temp
// cleaner (macOS dirhelper, systemd-tmpfiles) does.
func removeEndpoints(t *testing.T, stateDir string) {
	t.Helper()
	endpoints, err := helperEndpoints(stateDir, ProtocolVersion)
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range endpoints {
		if filepath.Dir(endpoint) == stateDir {
			err = os.Remove(endpoint)
		} else {
			err = os.RemoveAll(filepath.Dir(endpoint))
		}
		if err != nil {
			t.Fatal(err)
		}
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

	removeEndpoints(t, stateDir)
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

	// Ending it needs consent that covers its recorded terminals.
	var unreachable *UnreachableHelperError
	if _, err := InspectHelper(ctx, stateDir); !errors.As(err, &unreachable) || unreachable.Sessions != 1 || unreachable.PID <= 0 {
		t.Fatalf("unreachable helper = %+v (%v), want its pid and one recorded terminal", unreachable, err)
	}
	fewer := *unreachable
	fewer.Sessions = 0
	if err := StopUnreachableHelper(ctx, stateDir, fewer.ConsentToken()); !errors.Is(err, ErrHelperChanged) {
		t.Fatalf("stop with consent for fewer terminals = %v, want ErrHelperChanged", err)
	}
	other := *unreachable
	other.PID++
	if err := StopUnreachableHelper(ctx, stateDir, other.ConsentToken()); !errors.Is(err, ErrHelperChanged) {
		t.Fatalf("stop with consent for another pid = %v, want ErrHelperChanged", err)
	}
	if count := helperProcessCount(t, stateDir); count != 1 {
		t.Fatal("a refused stop ended the helper")
	}
	if err := StopUnreachableHelper(ctx, stateDir, unreachable.ConsentToken()); err != nil {
		t.Fatal(err)
	}
	waitForHelperExit(t, stateDir)
	if _, err := InspectHelper(ctx, stateDir); !errors.Is(err, ErrHelperNotRunning) {
		t.Fatalf("inspect after ending the unreachable helper = %v, want ErrHelperNotRunning", err)
	}
}

// A helper serves the stable socket in its state directory, so deleting the
// temp directory, as macOS dirhelper and systemd-tmpfiles do, loses nothing.
func TestAHelperStaysReachableWhenTheTempDirectoryIsCleaned(t *testing.T) {
	root, err := os.MkdirTemp("", "nx")
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	t.Cleanup(func() {
		killHelperProcesses(t, stateDir)
		_ = os.RemoveAll(root)
	})
	ctx := context.Background()
	helper, err := ConnectHelper(ctx, HelperConfig{StateDir: stateDir, SpawnTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewRemoteProvider(helper.Client()).Create(ctx, base.DurableCreateOptions{
		ID: ids.New(), Command: []string{"/bin/sh", "-c", "sleep 300"}, Env: []string{"TERM=xterm-256color", "LC_ALL=C"},
	}); err != nil {
		t.Fatal(err)
	}
	stable, ok := stableHelperEndpoint(stateDir, ProtocolVersion)
	if !ok {
		t.Fatalf("state directory %s is too long for the stable socket", stateDir)
	}
	if info, err := os.Lstat(stable); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("stable socket %s: %v %v", stable, info, err)
	}
	legacy, err := HelperEndpoint(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(legacy)); err != nil {
		t.Fatal(err)
	}
	running, err := InspectHelper(ctx, stateDir)
	if err != nil || running.Activity.PTY != 1 {
		t.Fatalf("inspect after the temp directory was cleaned = %+v, %v; want the helper and its terminal", running, err)
	}
	again, err := ConnectHelper(ctx, HelperConfig{StateDir: stateDir, NoSpawn: true})
	if err != nil || again.Spawned() {
		t.Fatalf("attach after the temp directory was cleaned = %v (spawned %v)", err, again != nil && again.Spawned())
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

	listed := func(stage string) {
		t.Helper()
		infos, err := testClient(t, server).List(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		if len(infos) != 1 || infos[0].ID != session.ID() || infos[0].Dead {
			t.Fatalf("%s: sessions through the restored endpoint = %+v", stage, infos)
		}
	}
	// Only the socket goes: the lock this server holds still guards the path.
	if err := os.Remove(socketPath); err != nil {
		t.Fatal(err)
	}
	if restored, err := server.maintainEndpoint(); err != nil || !restored {
		t.Fatalf("maintain a deleted socket = %v, %v; want it restored", restored, err)
	}
	listed("socket deleted")
	// The whole directory goes, lock included.
	if err := os.RemoveAll(filepath.Dir(socketPath)); err != nil {
		t.Fatal(err)
	}
	if restored, err := server.maintainEndpoint(); err != nil || !restored {
		t.Fatalf("maintain a deleted endpoint directory = %v, %v; want it restored", restored, err)
	}
	listed("directory deleted")
	// Only the lock goes: it is taken again, so no other server can bind.
	if err := os.Remove(socketPath + ".lock"); err != nil {
		t.Fatal(err)
	}
	if restored, err := server.maintainEndpoint(); err != nil || restored {
		t.Fatalf("maintain a deleted lock = %v, %v; want it locked again without a new listener", restored, err)
	}
	if _, err := os.Stat(socketPath + ".lock"); err != nil {
		t.Fatalf("lock after maintain: %v", err)
	}
	if unlock, err := lockSocket(socketPath); err == nil {
		unlock()
		t.Fatal("the recreated lock is not held")
	}
	listed("lock deleted")
}

// A current helper listens in its state directory first and in the temp
// directory for older clients; a current client reaches a helper of either
// kind, and keeps finding it when the stable socket appears or goes.
func TestHelperEndpointsServeOldAndNewClients(t *testing.T) {
	// A short state directory, so the stable socket fits whatever TMPDIR is.
	root, err := os.MkdirTemp("", "nxep")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	supervisor, err := New(Config{StateDir: filepath.Join(root, "state"), CommandTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = supervisor.Close() })
	stateDir := supervisor.StateDir()
	endpoints, err := helperEndpoints(stateDir, ProtocolVersion)
	if err != nil {
		t.Fatal(err)
	}
	stable, ok := stableHelperEndpoint(stateDir, ProtocolVersion)
	legacy, legacyErr := helperEndpoint(stateDir)
	if !ok || legacyErr != nil || len(endpoints) != 2 || endpoints[0] != stable || endpoints[1] != legacy {
		t.Fatalf("endpoints = %v, want [%s %s]", endpoints, stable, legacy)
	}
	if filepath.Dir(stable) != stateDir {
		t.Fatalf("stable endpoint %s is not in the state directory", stable)
	}
	older, err := helperEndpoints(stateDir, ProtocolVersion-1)
	if err != nil || len(older) != 1 {
		t.Fatalf("an older protocol is probed at %v (%v), want its temp endpoint only", older, err)
	}

	shutdown := func(server *Server) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}
	client, err := NewHelperClient(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	// An older helper listens only in the temp directory.
	old, err := NewServer(supervisor, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.List(context.Background()); err != nil {
		t.Fatalf("a current client did not reach an older helper: %v", err)
	}
	shutdown(old)

	current, err := newServer(supervisor, endpoints, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdown(current) })
	for _, endpoint := range endpoints {
		if _, err := NewClient(endpoint, stateDir).List(context.Background()); err != nil {
			t.Fatalf("no answer on %s: %v", endpoint, err)
		}
	}
	if err := os.Remove(stable); err != nil {
		t.Fatal(err)
	}
	if _, err := client.List(context.Background()); err != nil {
		t.Fatalf("a current client did not fall back to the temp endpoint: %v", err)
	}
}

func TestStableHelperEndpointFallsBackForALongStateDir(t *testing.T) {
	long := "/" + strings.Repeat("d", stableEndpointMax)
	if _, ok := stableHelperEndpoint(long, ProtocolVersion); ok {
		t.Fatal("a socket path over the limit was offered")
	}
	endpoints, err := helperEndpoints(long, ProtocolVersion)
	if err != nil || len(endpoints) != 1 || filepath.Dir(filepath.Dir(endpoints[0])) == long {
		t.Fatalf("endpoints of a long state directory = %v (%v), want the temp endpoint only", endpoints, err)
	}
}

// A stable socket that accepts but never answers is a helper that hangs, not
// a missing one: the temp socket is not dialled past it and nothing reports
// the helper gone.
func TestAHungStableEndpointIsNotTakenForNoHelper(t *testing.T) {
	root, err := os.MkdirTemp("", "nxh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	stateDir := filepath.Join(root, "state")
	stable, ok := stableHelperEndpoint(stateDir, ProtocolVersion)
	if !ok {
		t.Fatalf("state directory %s is too long for the stable socket", stateDir)
	}
	silentListener(t, stable)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := InspectHelper(ctx, stateDir); err == nil || errors.Is(err, ErrHelperNotRunning) {
		t.Fatalf("inspect of a hung stable endpoint = %v, want an error other than ErrHelperNotRunning", err)
	}
}

// The count an unreachable helper is offered for ending with is known only
// when every registry entry was read; otherwise the user is asked to end an
// unknown number, never "0".
func TestUnreachableHelperCountsOnlyAWholeRegistry(t *testing.T) {
	stateDir := t.TempDir()
	if count, known := recordedRunningSessions(stateDir); count != 0 || !known {
		t.Fatalf("count without a registry = %d, %v; want 0, known", count, known)
	}
	root := sessionsRoot(stateDir)
	for _, entry := range []registryEntry{{ID: "running", Running: true}, {ID: "ended"}} {
		if err := os.MkdirAll(filepath.Join(root, entry.ID), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeEntry(root, entry); err != nil {
			t.Fatal(err)
		}
	}
	if count, known := recordedRunningSessions(stateDir); count != 1 || !known {
		t.Fatalf("count = %d, %v; want 1, known", count, known)
	}
	if err := os.MkdirAll(filepath.Join(root, "torn"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "torn", entryName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, known := recordedRunningSessions(stateDir); known {
		t.Fatal("a registry with an unreadable entry gave a known count")
	}

	unknown := UnreachableHelperError{PID: 42, StartTime: 7}
	parsed, ok := parseUnreachableConsent(unknown.ConsentToken())
	if !ok || parsed.SessionsKnown || parsed.PID != 42 || parsed.StartTime != 7 {
		t.Fatalf("consent to an unknown count %q parsed as %+v, %v", unknown.ConsentToken(), parsed, ok)
	}
	known := UnreachableHelperError{PID: 42, StartTime: 7, Sessions: 0, SessionsKnown: true}
	if known.ConsentToken() == unknown.ConsentToken() {
		t.Fatalf("consent to no terminals and to an unknown number share the token %q", known.ConsentToken())
	}
}
