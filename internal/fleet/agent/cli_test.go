package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/shellenv"
)

// TestMain keeps the process-wide shell resolver from spawning login shells: a resolution that agent run starts
// in a test finishes in the background and persists its status into whatever data directory NEXTERM_SHELL_FILE
// names by then, which can be a temporary directory the testing package is already removing.
func TestMain(m *testing.M) {
	shellenv.SetDefault(shellenv.New(shellenv.Options{Disabled: true}))
	os.Exit(m.Run())
}

func stubCLIManager(t *testing.T) {
	t.Helper()
	restore := cliNewManager
	cliNewManager = func(func(string) string) ServiceManager { return &fakeManager{} }
	t.Cleanup(func() { cliNewManager = restore })
}

func TestCLIEnrollStatusAndRunGuards(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission assertions")
	}
	stubCLIManager(t)
	server := newFakeFleetServer(t)
	dataDir := t.TempDir()
	getenv := func(key string) string {
		if key == "NEXTERM_DATA_DIR" {
			return dataDir
		}
		return ""
	}
	var stdout, stderr bytes.Buffer

	code := RunCLI([]string{"status"}, getenv, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("status on unenrolled device = %d, stderr %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Device: not enrolled") {
		t.Fatalf("status output = %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{"run"}, getenv, &stdout, &stderr)
	if code != ExitError || !strings.Contains(stderr.String(), "the device is not enrolled") {
		t.Fatalf("run unenrolled = %d, stderr %q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{"enroll", "--server", server.server.URL, "--code", "enroll-code", "--name", "cli-device"}, getenv, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("enroll = %d, stderr %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "01J5DEVICE0000000000000000") {
		t.Fatalf("enroll output = %q", stdout.String())
	}
	store := StoreAt(dataDir)
	config, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.Secret != "device-secret" || config.Name != "cli-device" || config.Platform != runtime.GOOS {
		t.Fatalf("enrolled config = %+v", config)
	}
	info, err := os.Stat(filepath.Join(dataDir, "fleet", "agent.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %v, want 0600", info.Mode().Perm())
	}

	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{"status"}, getenv, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("status = %d, stderr %s", code, stderr.String())
	}
	output := stdout.String()
	if !strings.Contains(output, "01J5DEVICE0000000000000000") {
		t.Fatalf("status output missing device id: %q", output)
	}
	if strings.Contains(output, "device-secret") {
		t.Fatal("status output must not leak the device secret")
	}
}

func TestCLIUsageErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := RunCLI(nil, nil, &stdout, &stderr); code != ExitUsage {
		t.Fatalf("no args = %d", code)
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"bogus"}, nil, &stdout, &stderr); code != ExitUsage {
		t.Fatalf("unknown command = %d", code)
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"enroll", "--server", "https://x.example.com"}, nil, &stdout, &stderr); code != ExitUsage {
		t.Fatal("enroll without --code must be usage error")
	}
	stdout.Reset()
	stderr.Reset()
	noEnv := func(string) string { return "" }
	if code := RunCLI([]string{"run", "-data-dir", t.TempDir(), "-pprof-addr", "192.168.1.10:6060"}, noEnv, &stdout, &stderr); code != ExitUsage {
		t.Fatal("run with a non-loopback pprof address must be usage error")
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"enroll", "--insecure=https://user:synthetic-password@example.invalid"}, noEnv, &stdout, &stderr); code != ExitUsage {
		t.Fatalf("invalid boolean flag = %d", code)
	}
	if strings.Contains(stderr.String(), "synthetic-password") || !strings.Contains(stderr.String(), "user:***@example.invalid") {
		t.Fatalf("flag parser exposed URL credentials: %q", stderr.String())
	}
}

func TestCLIConfigErrorsRedactURLCredentials(t *testing.T) {
	dataDir := t.TempDir()
	store := StoreAt(dataDir)
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	config := Config{
		Version: configVersion, DeviceID: "synthetic-device", Secret: "synthetic-device-secret",
		BaseURLs: []BaseURLEntry{{URL: "http://user:synthetic-password@example.invalid"}},
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"run", "--data-dir", dataDir}, nil, &stdout, &stderr); code != ExitError {
		t.Fatalf("run with invalid URL = %d", code)
	}
	if strings.Contains(stderr.String(), "synthetic-password") || !strings.Contains(stderr.String(), "user:***@example.invalid") {
		t.Fatalf("run exposed URL credentials: %q", stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"status", "--data-dir", dataDir}, nil, &stdout, &stderr); code != ExitOK {
		t.Fatalf("status with invalid URL = %d", code)
	}
	if strings.Contains(stdout.String(), "synthetic-password") || !strings.Contains(stdout.String(), "user:***@example.invalid") {
		t.Fatalf("status exposed URL credentials: %q", stdout.String())
	}
	config.BaseURLs = []BaseURLEntry{{URL: "https://example.invalid"}}
	config.CurrentURL = "https://user:synthetic-password@example.invalid"
	encoded, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"status", "--data-dir", dataDir}, nil, &stdout, &stderr); code != ExitOK {
		t.Fatalf("status with configured URL = %d", code)
	}
	if strings.Contains(stdout.String(), "synthetic-password") || !strings.Contains(stdout.String(), "user:***@example.invalid") {
		t.Fatalf("status exposed current URL credentials: %q", stdout.String())
	}
}

func TestCLIRunLockBusyExitsCleanly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix flock")
	}
	server := newFakeFleetServer(t)
	dataDir := t.TempDir()
	getenv := func(key string) string {
		if key == "NEXTERM_DATA_DIR" {
			return dataDir
		}
		return ""
	}
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"enroll", "--server", server.server.URL, "--code", "c"}, getenv, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("enroll = %d, %s", code, stderr.String())
	}
	unlock, err := acquireLock(filepath.Join(dataDir, "fleet", "agent.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{"run"}, getenv, &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("run with busy lock = %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Another device agent instance is already running") {
		t.Fatalf("run output = %q", stdout.String())
	}
}

func TestCLIRunLockBusyLeavesShellResolutionToTheRunningAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix flock")
	}
	t.Setenv(shellenv.ShellFileEnv, "")
	gate := make(chan struct{})
	// The account lookup blocks until the test releases it, so a resolution started by RunCLI is still in
	// flight when RunCLI returns, as a login shell would be.
	resolver := shellenv.New(shellenv.Options{
		GOOS:     "linux",
		Getenv:   func(string) string { return "" },
		Explicit: func() string { return "" },
		Account:  func() string { <-gate; return "" },
		OnResult: shellenv.PersistStatus,
	})
	previous := shellenv.Default()
	shellenv.SetDefault(resolver)
	t.Cleanup(func() { shellenv.SetDefault(previous) })
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "fleet"), 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := acquireLock(filepath.Join(dataDir, "fleet", "agent.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"run", "--data-dir", dataDir}, func(string) string { return "" }, &stdout, &stderr); code != ExitOK {
		t.Fatalf("run with busy lock = %d, stderr %q", code, stderr.String())
	}
	if got := os.Getenv(shellenv.ShellFileEnv); got != "" {
		t.Fatalf("run with busy lock pointed %s at %q", shellenv.ShellFileEnv, got)
	}
	// Let any resolution finish, then look for what it persisted.
	close(gate)
	resolver.Env(time.Minute)
	if _, err := os.Stat(filepath.Join(dataDir, shellenv.StatusFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("run with busy lock left a shell resolution that wrote %s into the data dir (stat error %v)", shellenv.StatusFileName, err)
	}
}

func TestCLIRunRevokedExitCode(t *testing.T) {
	server := newFakeFleetServer(t)
	server.forbidSync()
	dataDir := t.TempDir()
	getenv := func(key string) string {
		if key == "NEXTERM_DATA_DIR" {
			return dataDir
		}
		return ""
	}
	restoreFactory := cliRuntimeFactory
	cliRuntimeFactory = func(store *Store, dataDir string, prober *Prober, manager ServiceManager) (*Runtime, error) {
		slog.Warn("agent logger redaction", "token", "synthetic-secret")
		// Without its own logger the runtime logs through the agent's, as in production.
		runtime, err := New(Options{
			Store: store, DataDir: dataDir, Prober: prober, Manager: manager,
			Collector:    fakeCollector{},
			EnsureHelper: func(context.Context) error { return nil },
		})
		if err == nil {
			runtime.logger.Info("runtime record reaches the agent log")
		}
		return runtime, err
	}
	t.Cleanup(func() { cliRuntimeFactory = restoreFactory })
	stubCLIManager(t)
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"enroll", "--server", server.server.URL, "--code", "c"}, getenv, &stdout, &stderr); code != ExitOK {
		t.Fatalf("enroll = %d, %s", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code := RunCLI([]string{"run"}, getenv, &stdout, &stderr)
	if code != ExitRevoked {
		t.Fatalf("run revoked = %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "the device has been revoked") {
		t.Fatalf("run stderr = %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "synthetic-secret") || !strings.Contains(stderr.String(), "token=***") {
		t.Fatalf("agent logger did not redact structured credential: %q", stderr.String())
	}
	// launchd and the Windows scheduled task keep no output: the records persist in the data directory too.
	logFile := filepath.Join(dataDir, "logs", "agent.log")
	written, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("agent log file: %v", err)
	}
	if !strings.Contains(string(written), "agent logger redaction") || !strings.Contains(string(written), "runtime record reaches the agent log") ||
		strings.Contains(string(written), "synthetic-secret") {
		t.Fatalf("agent log file = %q, want the redacted record", written)
	}
	if info, err := os.Stat(logFile); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("agent log file mode = %v, %v; want private", info, err)
	}
}

func TestCLIEnrollSurfacesServerRejection(t *testing.T) {
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	getenv := func(string) string { return t.TempDir() }
	code := RunCLI([]string{"enroll", "--server", "http://127.0.0.1:1", "--code", "c"}, getenv, stdout, stderr)
	if code != ExitError {
		t.Fatalf("enroll against dead server = %d", code)
	}
	if !strings.Contains(stderr.String(), "Enrollment failed") {
		t.Fatalf("enroll stderr = %q", stderr.String())
	}
}

func stubCLIRuntimeWithUpgrader(t *testing.T, upgrader *Upgrader) {
	t.Helper()
	restoreFactory := cliRuntimeFactory
	cliRuntimeFactory = func(store *Store, dataDir string, prober *Prober, manager ServiceManager) (*Runtime, error) {
		return New(Options{
			Store: store, DataDir: dataDir, Prober: prober, Manager: manager,
			Collector:    fakeCollector{},
			EnsureHelper: func(context.Context) error { return nil },
			Upgrader:     upgrader,
			Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
	}
	t.Cleanup(func() { cliRuntimeFactory = restoreFactory })
	stubCLIManager(t)
}

func TestCLIRunSelfUpgradeStagedExitsOK(t *testing.T) {
	version := "1.2.3"
	server := newFakeFleetServer(t)
	server.setWSControl(mismatchControl(version))
	asset := releaseAssetName(version, runtime.GOOS, runtime.GOARCH)
	archive := buildReleaseArchive(t, runtime.GOOS, []byte("new-agent"))
	release := newReleaseServer(t, mergeFiles(map[string][]byte{"/v" + version + "/" + asset: archive},
		signedChecksums(version, fmt.Sprintf("%s  %s\n", sha256Hex(archive), asset))))
	target := filepath.Join(t.TempDir(), agentBinaryName(runtime.GOOS))
	if err := os.WriteFile(target, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	var replaced []stagedReplace
	stubCLIRuntimeWithUpgrader(t, &Upgrader{
		PublicKey: testReleaseKey.PublicKeyFile(), BaseURL: release.URL, Executable: target,
		MaxAttempts: 3, Backoff: time.Millisecond,
		sleep: instantSleep, verifyStaged: skipStagedCheck, scheduleReplace: captureReplace(&replaced),
	})
	dataDir := t.TempDir()
	getenv := func(key string) string {
		if key == "NEXTERM_DATA_DIR" {
			return dataDir
		}
		return ""
	}
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"enroll", "--server", server.server.URL, "--code", "c"}, getenv, &stdout, &stderr); code != ExitOK {
		t.Fatalf("enroll = %d, %s", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"run"}, getenv, &stdout, &stderr); code != ExitOK {
		t.Fatalf("run with staged self-upgrade = %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "it will replace the current one and start the service shortly") {
		t.Fatalf("run stdout = %q", stdout.String())
	}
	if len(replaced) != 1 {
		t.Fatalf("scheduleReplace calls = %+v", replaced)
	}
}

func TestCLIRunProtocolMismatchExitCode(t *testing.T) {
	server := newFakeFleetServer(t)
	server.setWSControl(mismatchControl("9.9.9"))
	release := newReleaseServer(t, map[string][]byte{})
	stubCLIRuntimeWithUpgrader(t, &Upgrader{
		PublicKey: testReleaseKey.PublicKeyFile(), BaseURL: release.URL, Executable: filepath.Join(t.TempDir(), "nexterm-agent"),
		MaxAttempts: 3, Backoff: time.Millisecond,
		sleep: instantSleep, verifyStaged: skipStagedCheck, scheduleReplace: func(string, string) error { return nil },
	})
	dataDir := t.TempDir()
	getenv := func(key string) string {
		if key == "NEXTERM_DATA_DIR" {
			return dataDir
		}
		return ""
	}
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"enroll", "--server", server.server.URL, "--code", "c"}, getenv, &stdout, &stderr); code != ExitOK {
		t.Fatalf("enroll = %d, %s", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"run"}, getenv, &stdout, &stderr); code != ExitProtocol {
		t.Fatalf("run with failed self-upgrade = %d, want ExitProtocol", code)
	}
	if !strings.Contains(stderr.String(), "install-device.sh") {
		t.Fatalf("run stderr = %q, want manual reinstall guidance", stderr.String())
	}
	if !strings.Contains(stderr.String(), "agent: reason: ") || !strings.Contains(stderr.String(), "self-upgrade to 9.9.9 failed") {
		t.Fatalf("run stderr = %q, want the upgrade failure reason", stderr.String())
	}
	if strings.Contains(stderr.String(), "control channel protocol version mismatch") {
		t.Fatalf("run stderr = %q, reason must not repeat the sentinel text", stderr.String())
	}
}

func TestCLIStatusShellWindowsDefault(t *testing.T) {
	dir := t.TempDir()
	noEnv := envGetter(nil)
	t.Run("pwsh installed", func(t *testing.T) {
		pwsh := executableShell(t, "pwsh.exe")
		lookPath := func(name string) (string, error) {
			if name != "pwsh.exe" {
				t.Fatalf("LookPath(%q), want pwsh.exe", name)
			}
			return pwsh, nil
		}
		var out bytes.Buffer
		printStatusShell(&out, dir, noEnv, 50*time.Millisecond, "windows", lookPath)
		text := out.String()
		if !strings.Contains(text, "New terminal shell: "+pwsh+" (source: default)") {
			t.Fatalf("status shell output:\n%s", text)
		}
		if strings.Contains(text, "/bin/sh") || strings.Contains(text, "fallback") {
			t.Fatalf("windows status reported the Unix fallback:\n%s", text)
		}
	})
	t.Run("pwsh missing falls back to powershell.exe", func(t *testing.T) {
		lookPath := func(string) (string, error) { return "", errors.New("not found") }
		var out bytes.Buffer
		printStatusShell(&out, dir, noEnv, 50*time.Millisecond, "windows", lookPath)
		if !strings.Contains(out.String(), "New terminal shell: powershell.exe (source: default)") {
			t.Fatalf("status shell output:\n%s", out.String())
		}
	})
	t.Run("explicit shell wins", func(t *testing.T) {
		custom := executableShell(t, "custom-shell")
		lookPath := func(string) (string, error) {
			t.Fatal("LookPath must not run when an explicit shell is set")
			return "", nil
		}
		var out bytes.Buffer
		printStatusShell(&out, dir, envGetter(map[string]string{"NEXTERM_SHELL": custom}), 50*time.Millisecond, "windows", lookPath)
		if !strings.Contains(out.String(), "New terminal shell: "+custom+" (source: explicit)") {
			t.Fatalf("status shell output with NEXTERM_SHELL:\n%s", out.String())
		}

		fileDir := t.TempDir()
		if _, err := applyShellFlag(fileDir, custom); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		printStatusShell(&out, fileDir, noEnv, 50*time.Millisecond, "windows", lookPath)
		if !strings.Contains(out.String(), "New terminal shell: "+custom+" (source: explicit)") {
			t.Fatalf("status shell output with shell file:\n%s", out.String())
		}
	})
}

func TestCLIStatusShellUnixUnchanged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell resolution")
	}
	dir := t.TempDir()
	getenv := envGetter(map[string]string{"PATH": os.Getenv("PATH")})
	lookPath := func(string) (string, error) {
		t.Fatal("LookPath must not run on Unix")
		return "", nil
	}
	var want, got bytes.Buffer
	printRuntimeShell(&want, dir, getenv, 0)
	printStatusShell(&got, dir, getenv, 0, "linux", lookPath)
	wantLine, _, _ := strings.Cut(want.String(), "\n")
	gotLine, _, _ := strings.Cut(got.String(), "\n")
	if gotLine != wantLine || gotLine == "" {
		t.Fatalf("unix shell line = %q, want %q", gotLine, wantLine)
	}

	stubCLIManager(t)
	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"status", "--verbose", "--data-dir", dir}, envGetter(map[string]string{"PATH": os.Getenv("PATH")}), &stdout, &stderr); code != ExitOK {
		t.Fatalf("status --verbose = %d, stderr %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), wantLine) {
		t.Fatalf("status --verbose missing %q:\n%s", wantLine, stdout.String())
	}
}
