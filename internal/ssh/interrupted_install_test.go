//go:build unix

package ssh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	transportssh "github.com/Hello-CTF/NexTerm/internal/transport/ssh"
)

// localDiskHost runs commands in a real shell and keeps its files on this machine's disk.
type localDiskHost struct {
	spawnProcessHost
	beforeRun  func(command string)
	midUpload  func()        // runs after the first bytes of an upload
	lockAge    time.Duration // backdates the locks this host creates
	lockMkdirs atomic.Int32
}

func (h *localDiskHost) Run(ctx context.Context, command string, timeout time.Duration) (string, int, error) {
	if h.beforeRun != nil {
		h.beforeRun(command)
	}
	return h.spawnProcessHost.Run(ctx, command, timeout)
}

func (h *localDiskHost) Exists(_ context.Context, path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (h *localDiskHost) ModTime(_ context.Context, path string) (time.Time, error) {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

func (h *localDiskHost) Mkdir(_ context.Context, path string) error {
	if strings.HasSuffix(path, ".install") {
		h.lockMkdirs.Add(1)
		if err := os.Mkdir(path, 0o700); err != nil {
			return err
		}
		created := time.Now().Add(-h.lockAge)
		return os.Chtimes(path, created, created)
	}
	return os.Mkdir(path, 0o700)
}

func (h *localDiskHost) Chmod(_ context.Context, path string, mode fs.FileMode) error {
	return os.Chmod(path, mode)
}

func (h *localDiskHost) Upload(_ context.Context, from, to string) (int64, error) {
	data, err := os.ReadFile(from)
	if err != nil {
		return 0, err
	}
	if h.midUpload != nil {
		if err := os.WriteFile(to, data[:10], 0o600); err != nil {
			return 0, err
		}
		h.midUpload()
	}
	return int64(len(data)), os.WriteFile(to, data, 0o600)
}

func (h *localDiskHost) Rename(_ context.Context, from, to string) error { return os.Rename(from, to) }

func (h *localDiskHost) Delete(_ context.Context, path string, _ bool) error { return os.Remove(path) }

func (h *localDiskHost) ChecksumSHA256(_ context.Context, path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// lockedInstall is a host whose install lock another install took, with the partial file that install wrote.
type lockedInstall struct {
	host    *localDiskHost
	target  Target
	source  UploadSource
	lock    string
	partial string
}

func newLockedInstall(t *testing.T, partialSize int) *lockedInstall {
	t.Helper()
	check, quiet := installLockStaleCheckEvery, installLockQuietAfter
	installLockStaleCheckEvery, installLockQuietAfter = 0, 100*time.Millisecond
	t.Cleanup(func() { installLockStaleCheckEvery, installLockQuietAfter = check, quiet })

	content := bytes.Repeat([]byte("helper"), 100)
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	helper := filepath.Join(t.TempDir(), "nexterm-helper")
	if err := os.WriteFile(helper, content, 0o700); err != nil {
		t.Fatal(err)
	}
	install := &lockedInstall{
		host:   &localDiskHost{spawnProcessHost: spawnProcessHost{fakeHost: &fakeHost{}}},
		target: Target{GOOS: "linux", GOARCH: "amd64", DataRoot: filepath.Join(t.TempDir(), "data root"), Identity: "501"},
		source: UploadSource{Path: helper, GOOS: "linux", GOARCH: "amd64", Digest: digest},
	}
	paths, err := install.target.Paths()
	if err != nil {
		t.Fatal(err)
	}
	if install.lock, err = paths.installLock(digest); err != nil {
		t.Fatal(err)
	}
	if install.partial, err = paths.staging(digest, "0a0b0c0d"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(install.lock, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(install.partial, content[:min(partialSize, len(content))], 0o600); err != nil {
		t.Fatal(err)
	}
	return install
}

func (i *lockedInstall) stage(t *testing.T, host Host, timeout time.Duration) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	_, err := StageUpload(ctx, host, i.target, i.source, false, nil)
	return err
}

func (i *lockedInstall) assertNoLeftovers(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(i.lock))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "nexterm-helper-"+i.source.Digest {
		t.Fatalf("files after the install = %v, want only the installed helper", entries)
	}
}

func TestInstallTakesOverAnInterruptedUploadBeforeItsLockIsOld(t *testing.T) {
	install := newLockedInstall(t, 10)
	if err := os.WriteFile(install.partial+".gz", []byte("cut"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := install.stage(t, install.host, 20*time.Second); err != nil {
		t.Fatalf("install after an interrupted one: %v", err)
	}
	install.assertNoLeftovers(t)
}

func TestInstallRemovesThePartialFilesOfAnOldLock(t *testing.T) {
	install := newLockedInstall(t, 1<<20)
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	host := &agedLockHost{Host: install.host, lock: install.lock, lockTime: created, now: created.Add(installLockStaleAfter + time.Minute)}
	if err := install.stage(t, host, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	install.assertNoLeftovers(t)
}

func TestInstallLeavesARunningInstallAlone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    int
		growing bool
	}{
		{name: "upload in progress", size: 10, growing: true},
		{name: "complete upload being verified", size: 1 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			install := newLockedInstall(t, tc.size)
			if tc.growing {
				install.host.beforeRun = func(string) {
					file, err := os.OpenFile(install.partial, os.O_APPEND|os.O_WRONLY, 0)
					if err != nil {
						t.Error(err)
						return
					}
					_, _ = file.WriteString("x")
					_ = file.Close()
				}
			}
			if err := install.stage(t, install.host, 2*time.Second); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("install beside a running one = %v, want it to wait", err)
			}
			for _, path := range []string{install.lock, install.partial} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("a running install lost its files: %v", err)
				}
			}
		})
	}
}

func TestInstallTakesOverALockWhoseUploadNeverBegan(t *testing.T) {
	install := newLockedInstall(t, 10)
	if err := os.Remove(install.partial); err != nil {
		t.Fatal(err)
	}
	if err := install.stage(t, install.host, 20*time.Second); err != nil {
		t.Fatalf("install after one that ended before its upload: %v", err)
	}
	install.assertNoLeftovers(t)
}

func TestInstallWaitsWhileTheInstalledHelperMayBeVerified(t *testing.T) {
	install := newLockedInstall(t, 10)
	helper := filepath.Join(filepath.Dir(install.lock), "nexterm-helper-"+install.source.Digest)
	if err := os.Rename(install.partial, helper); err != nil {
		t.Fatal(err)
	}
	if err := install.stage(t, install.host, 2*time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("install beside one that verifies the helper = %v, want it to wait", err)
	}
	if _, err := os.Stat(install.lock); err != nil {
		t.Fatalf("a running install lost its lock: %v", err)
	}
}

// The listing travels inside a quoted string through the account's own shell, and csh allows no line break there.
func TestInstallTakeoverCommandsAreSingleLines(t *testing.T) {
	install := newLockedInstall(t, 10)
	install.host.beforeRun = func(command string) {
		if strings.Contains(command, "\n") {
			t.Errorf("command has a line break: %q", command)
		}
	}
	if err := install.stage(t, install.host, 20*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestAStalledInstallKeepsTheLockOfItsSuccessor(t *testing.T) {
	install := newLockedInstall(t, 10)
	for _, path := range []string{install.partial, install.lock} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	pausing := func() (host *localDiskHost, entered, resume chan struct{}) {
		entered, resume = make(chan struct{}), make(chan struct{})
		host = &localDiskHost{spawnProcessHost: spawnProcessHost{fakeHost: &fakeHost{}}}
		host.midUpload = func() {
			close(entered)
			<-resume
		}
		return host, entered, resume
	}
	await := func(what string, done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s did not happen", what)
		}
	}
	stalled, stalledEntered, stalledResume := pausing()
	// A real takeover comes minutes after the lock was created.
	stalled.lockAge = 5 * time.Minute
	successor, successorEntered, successorResume := pausing()
	stalledDone, successorErr := make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(stalledDone)
		_ = install.stage(t, stalled, 60*time.Second)
	}()
	await("the first upload", stalledEntered)
	go func() { successorErr <- install.stage(t, successor, 60*time.Second) }()
	await("the takeover", successorEntered)
	close(stalledResume)
	await("the end of the stalled install", stalledDone)
	if _, err := os.Stat(install.lock); err != nil {
		t.Errorf("the stalled install removed the lock of its successor: %v", err)
	}
	close(successorResume)
	if err := <-successorErr; err != nil {
		t.Fatal(err)
	}
}

func TestErrorClassLeavesHostTextOut(t *testing.T) {
	err := helperUnavailable("install", transferError(TransferStageProbe, "/home/alice/bin/helper", remoteCommandFailure(126, "", "/home/alice: noexec")))
	class := ErrorClass(err)
	if strings.Contains(class, "alice") {
		t.Fatalf("class quotes the host: %q", class)
	}
	for _, want := range []string{"probe", "126", ErrNoExec.Error()} {
		if !strings.Contains(class, want) {
			t.Fatalf("class = %q, want it to name %q", class, want)
		}
	}
	if class := ErrorClass(errors.New("/home/alice")); strings.Contains(class, "alice") {
		t.Fatalf("class of an unknown error quotes it: %q", class)
	}
}

func TestInstallPollsAHeldLockSlowly(t *testing.T) {
	install := newLockedInstall(t, 1<<20)
	if err := install.stage(t, install.host, 1200*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("install under a held lock = %v, want it to wait", err)
	}
	if tries := install.host.lockMkdirs.Load(); tries > 3 {
		t.Fatalf("the lock was tried %d times in 1.2 s, want at most 3", tries)
	}
}

// resolveWaiting resolves the harness host the way a session does and reports whether the session will retry the update.
func resolveWaiting(t *testing.T, h *helperUpdateHarness) bool {
	t.Helper()
	if _, err := h.ensure(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	provider, err := h.resolver.ResolveDurable(t.Context(), (*transportssh.Client)(nil))
	if err != nil {
		t.Fatal(err)
	}
	waiting, ok := provider.(interface{ UpdateWaiting() bool })
	return ok && waiting.UpdateWaiting()
}

func TestResolveDurableRetriesAnUpdateThatCouldNotRun(t *testing.T) {
	t.Run("busy host", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		h.oldClient.activity = activeFakeDaemon(1)
		if !resolveWaiting(t, h) {
			t.Fatal("an update deferred for running terminals is never retried")
		}
		if len(h.host.uploads) != 0 {
			t.Fatalf("a busy host received uploads: %v", h.host.uploads)
		}
	})
	t.Run("another update runs", func(t *testing.T) {
		h := newHelperUpdateHarness(t)
		lock := h.location.paths.Root + "/.helper-update"
		h.host.directories = map[string]bool{lock: true}
		lockAgeHook(h, lock, false)
		if !resolveWaiting(t, h) {
			t.Fatal("an update that found another one running is never retried")
		}
	})
	t.Run("updated", func(t *testing.T) {
		if resolveWaiting(t, newHelperUpdateHarness(t)) {
			t.Fatal("a finished update is retried")
		}
	})
}

func TestEnsureDaemonLogsWhyARunningHelperCouldNotBeUsed(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	h := newHelperUpdateHarness(t)
	h.host.probeVersions = map[string]string{h.oldBinary: "1"}
	wait := remoteUnreachableWait
	remoteUnreachableWait = 0
	t.Cleanup(func() { remoteUnreachableWait = wait })
	_, _ = h.ensure(t.Context(), false)
	logged := output.String()
	if !strings.Contains(logged, "nexterm-helper-old") || !strings.Contains(logged, ErrProtocol.Error()) {
		t.Fatalf("log = %q, want the binary and the class of the probe error", logged)
	}
	if strings.Contains(logged, h.location.target.DataRoot) || strings.Contains(logged, h.oldBinary) {
		t.Fatalf("log names a directory of the host: %q", logged)
	}
}

type closedFileUploadHost struct {
	*fakeHost
	started chan struct{}
}

func (h *closedFileUploadHost) Upload(ctx context.Context, _, _ string) (int64, error) {
	close(h.started)
	<-ctx.Done()
	return 0, os.ErrClosed
}

func TestEnsureDaemonReportsACanceledUploadAsCanceled(t *testing.T) {
	dataRoot, _, shared, digest := missingAncestorTarget(t, false)
	fake := missingAncestorHost(dataRoot, shared, digest)
	host := &closedFileUploadHost{fakeHost: fake, started: make(chan struct{})}
	resolver := missingAncestorResolver(fake, shared, digest)
	resolver.hostFor = func(context.Context, *transportssh.Client) (Host, error) { return host, nil }
	var failure string
	resolver.Progress = func(_ context.Context, progress HelperProgress) {
		if progress.Stage == "failed" {
			failure = progress.Cause
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		<-host.started
		cancel()
	}()
	if _, err := resolver.EnsureDaemon(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("ensure = %v, want a cancellation", err)
	}
	if !strings.HasPrefix(failure, context.Canceled.Error()) {
		t.Fatalf("reported cause = %q, want the cancellation first", failure)
	}
}
