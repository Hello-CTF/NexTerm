//go:build unix

package ssh

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	transportssh "github.com/Hello-CTF/NexTerm/internal/transport/ssh"
)

func TestEnsureDaemonNamesWhyAnUpdateWasDeferred(t *testing.T) {
	t.Run("busy", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		h.oldClient.activity = activeFakeDaemon(2)
		daemon, err := h.ensure(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if !daemon.Update.Deferred || daemon.Update.DeferReason != DeferBusy {
			t.Fatalf("update = %+v; want deferred as busy", daemon.Update)
		}
	})
	t.Run("busy with background commands only", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		h.oldClient.activity = func(context.Context) (supervisor.ActivitySnapshot, error) {
			return supervisor.ActivitySnapshot{Exec: 1}, nil
		}
		daemon, err := h.ensure(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if daemon.Update.DeferReason != DeferBusy || !daemon.ActivityKnown || daemon.Activity.PTY != 0 || daemon.Activity.Exec != 1 {
			t.Fatalf("update = %+v activity=%+v; want a busy deferral that records the background command", daemon.Update, daemon.Activity)
		}
	})
	t.Run("more sessions than agreed", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		h.oldClient.activity = activeFakeDaemon(2)
		daemon, err := h.ensureWith(t.Context(), EnsureOptions{InterruptActive: true, AgreedActive: 1})
		if err != nil {
			t.Fatal(err)
		}
		if daemon.Update.DeferReason != DeferBusyOverAgreed || h.host.sawCommand("kill -TERM") {
			t.Fatalf("update = %+v; want deferred as more sessions than agreed, nothing interrupted", daemon.Update)
		}
	})
	t.Run("running version not provable", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		h.current.known = false
		daemon, err := h.update(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		if daemon.Update.DeferReason != DeferUnverifiable {
			t.Fatalf("update = %+v; want deferred as unverifiable", daemon.Update)
		}
	})
	t.Run("running executable not verifiable", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		h.host.digests[h.oldBinary] = strings.Repeat("33", 32)
		daemon, err := h.update(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		if daemon.Update.DeferReason != DeferUnverifiable || h.host.sawCommand("kill -TERM") {
			t.Fatalf("update = %+v; want deferred as unverifiable, nothing interrupted", daemon.Update)
		}
	})
	t.Run("updated", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		daemon, err := h.update(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if !daemon.Update.Updated || daemon.Update.Deferred || daemon.Update.DeferReason != "" {
			t.Fatalf("update = %+v; want updated without a deferral reason", daemon.Update)
		}
	})
}

// lockAgeHook answers the abandoned-lock check: removed says whether the lock counts as older than the bound.
func lockAgeHook(h *helperUpdateHarness, lock string, removed bool) {
	original := h.host.runHook
	h.host.runHook = func(ctx context.Context, command string) (string, int, error, bool) {
		if strings.HasPrefix(command, "find "+quoteShell(lock)+" -maxdepth 0 -type d -mmin +20 ") {
			if !removed {
				return "", 0, nil, true
			}
			h.host.mu.Lock()
			delete(h.host.directories, lock)
			h.host.mu.Unlock()
			return "removed\n", 0, nil, true
		}
		return original(ctx, command)
	}
}

func TestEnsureDaemonUpdateLock(t *testing.T) {
	t.Run("fresh lock defers", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		lock := h.location.paths.Root + "/.helper-update"
		h.host.directories = map[string]bool{lock: true}
		lockAgeHook(h, lock, false)
		daemon, err := h.update(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		if !daemon.Update.Deferred || daemon.Update.DeferReason != DeferLocked || daemon.Update.Updated {
			t.Fatalf("update = %+v; want deferred as locked", daemon.Update)
		}
		if h.host.sawCommand("kill -TERM") || !h.host.directories[lock] {
			t.Fatal("a fresh lock of another update was overridden")
		}
	})
	t.Run("failed age check defers", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		lock := h.location.paths.Root + "/.helper-update"
		h.host.directories = map[string]bool{lock: true}
		original := h.host.runHook
		h.host.runHook = func(ctx context.Context, command string) (string, int, error, bool) {
			if strings.HasPrefix(command, "find ") {
				return "", 1, errors.New("connection lost"), true
			}
			return original(ctx, command)
		}
		daemon, err := h.update(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		if daemon.Update.DeferReason != DeferLocked || !h.host.directories[lock] {
			t.Fatalf("update = %+v; want the lock kept and the update deferred", daemon.Update)
		}
	})
	t.Run("abandoned lock is taken over", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		lock := h.location.paths.Root + "/.helper-update"
		h.host.directories = map[string]bool{lock: true}
		lockAgeHook(h, lock, true)
		daemon, err := h.update(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if !daemon.Update.Updated || daemon.Update.Deferred || daemon.Binary != h.newBinary {
			t.Fatalf("update = %+v; want the update to go ahead past an abandoned lock", daemon.Update)
		}
		if h.host.directories[lock] {
			t.Fatal("the update lock was not released after the update")
		}
	})
}

func TestUploadSourceGivesTheBundledHelperTheAppRelease(t *testing.T) {
	target := Target{GOOS: "linux", GOARCH: "amd64"}
	bundled := filepath.Join("/local", "nexterm-helper-"+target.ID())
	inspected := UploadSource{Path: bundled, GOOS: "linux", GOARCH: "amd64", Digest: strings.Repeat("ab", 32)}
	for _, tc := range []struct {
		name        string
		offline     bool
		release     string
		commit      string
		source      UploadSource
		wantVersion string
		wantCommit  string
	}{
		{name: "release app", release: "2.0.0-rc.2", commit: "abc123", source: inspected, wantVersion: "2.0.0-rc.2", wantCommit: "abc123"},
		{name: "dev app", release: "dev", commit: "unknown", source: inspected},
		{name: "dirty release app", release: "2.0.0", commit: "abc123+dirty", source: inspected},
		{name: "offline import", offline: true, release: "2.0.0", commit: "abc123", source: UploadSource{Path: "/offline/helper", GOOS: "linux", GOARCH: "amd64", Digest: inspected.Digest}},
		{
			name: "helper that carries its own build", release: "2.0.0", commit: "abc123",
			source:      UploadSource{Path: bundled, GOOS: "linux", GOARCH: "amd64", Digest: inspected.Digest, Version: "1.9.0", Commit: "own"},
			wantVersion: "1.9.0", wantCommit: "own",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := &Resolver{Executable: "/local/nexterm-desktop"}
			if tc.offline {
				resolver.HelperExecutable = tc.source.Path
			}
			resolver.inspect = func(string) (UploadSource, error) { return tc.source, nil }
			resolver.appRelease = func() (string, string) { return tc.release, tc.commit }
			source, err := resolver.uploadSourceForTarget(target)
			if err != nil {
				t.Fatal(err)
			}
			if source.Version != tc.wantVersion || source.Commit != tc.wantCommit {
				t.Fatalf("source release/commit = %q/%q, want %q/%q", source.Version, source.Commit, tc.wantVersion, tc.wantCommit)
			}
		})
	}
}

// bundledEnsure runs the update harness with the helper bundled beside a release build of the app: the inspected
// helper carries no release metadata of its own.
func bundledEnsure(t *testing.T, h *helperUpdateHarness, release, commit string) (*Daemon, error) {
	t.Helper()
	h.host.discovery = h.location.target.DataRoot + "\nLinux\namd64\n501\n"
	h.resolver.RetryBackoff = -1
	h.resolver.Executable = "/local/nexterm-desktop"
	h.resolver.hostFor = func(context.Context, *transportssh.Client) (Host, error) { return h.host, nil }
	h.source.Path = filepath.Join("/local", "nexterm-helper-"+h.location.target.ID())
	h.source.Version, h.source.Commit = "", ""
	h.resolver.inspect = func(string) (UploadSource, error) { return *h.source, nil }
	h.resolver.appRelease = func() (string, string) { return release, commit }
	return h.resolver.EnsureDaemonWithOptions(t.Context(), nil, EnsureOptions{AgreedActive: -1})
}

func TestEnsureDaemonKeepsANewerHostHelperAgainstTheBundledHelper(t *testing.T) {
	h := newHelperUpdateHarness(t)
	running := supervisor.RuntimeMetadata{Version: "2.1.0", Commit: "c21", Protocol: supervisor.ProtocolVersion, SHA256: h.oldDigest}
	h.oldClient.metadata = func(context.Context) (supervisor.RuntimeMetadata, bool, error) { return running, true, nil }
	daemon, err := bundledEnsure(t, h, "2.0.0-rc.2", "c20")
	if err != nil {
		t.Fatal(err)
	}
	if !daemon.Update.Retained || daemon.Update.Updated || h.newRunning || !h.oldRunning {
		t.Fatalf("update = %+v; want the newer host helper kept", daemon.Update)
	}
	if daemon.Update.Local.Version != "2.0.0-rc.2" || daemon.Update.Local.Commit != "c20" {
		t.Fatalf("local metadata = %+v; want the app release", daemon.Update.Local)
	}
}

func TestEnsureDaemonUpdatesAnOlderHostHelperToTheBundledHelper(t *testing.T) {
	h := newHelperUpdateHarness(t)
	running := supervisor.RuntimeMetadata{Version: "1.4.3-rc.1", Commit: "c143", Protocol: supervisor.ProtocolVersion, SHA256: h.oldDigest}
	h.oldClient.metadata = func(context.Context) (supervisor.RuntimeMetadata, bool, error) { return running, true, nil }
	started := supervisor.RuntimeMetadata{Version: "2.0.0-rc.2", Commit: "c20", Protocol: supervisor.ProtocolVersion, SHA256: h.newDigest}
	h.newClient.metadata = func(context.Context) (supervisor.RuntimeMetadata, bool, error) { return started, true, nil }
	daemon, err := bundledEnsure(t, h, "2.0.0-rc.2", "c20")
	if err != nil {
		t.Fatal(err)
	}
	if !daemon.Update.Updated || daemon.Update.Retained || daemon.Binary != h.newBinary || !h.newRunning || h.oldRunning {
		t.Fatalf("update = %+v; want the older host helper replaced", daemon.Update)
	}
}

func TestEnsureDaemonDoesNotRequireTheInheritedReleaseOfTheStartedHelper(t *testing.T) {
	h := newHelperUpdateHarness(t)
	running := supervisor.RuntimeMetadata{Version: "1.4.3-rc.1", Commit: "c143", Protocol: supervisor.ProtocolVersion, SHA256: h.oldDigest}
	h.oldClient.metadata = func(context.Context) (supervisor.RuntimeMetadata, bool, error) { return running, true, nil }
	// The staged content is proven by its digest; its own stamp differs from the app's.
	started := supervisor.RuntimeMetadata{Version: "2.0.0-rc.2", Commit: "other", Protocol: supervisor.ProtocolVersion, SHA256: h.newDigest}
	h.newClient.metadata = func(context.Context) (supervisor.RuntimeMetadata, bool, error) { return started, true, nil }
	daemon, err := bundledEnsure(t, h, "2.0.0-rc.2", "c20")
	if err != nil {
		t.Fatal(err)
	}
	if !daemon.Update.Updated || daemon.Update.RolledBack || daemon.Binary != h.newBinary {
		t.Fatalf("update = %+v; want the switch to complete on the proven digest", daemon.Update)
	}
}
