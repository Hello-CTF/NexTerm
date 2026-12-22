package ssh

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/helperbundle"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

func helperName(target Target) string {
	if target.GOOS == "windows" {
		return "nexterm-helper-" + target.ID() + ".exe"
	}
	return "nexterm-helper-" + target.ID()
}

func TestHelperBundleCoversEverySupportedTarget(t *testing.T) {
	var want []string
	for _, target := range SupportedTargets() {
		want = append(want, helperName(target))
	}
	got := helperbundle.Names()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("bundle holds %v, targets need %v", got, want)
	}
}

// bundleWith stores content as the helper for target.
func bundleWith(t *testing.T, target Target, content []byte) string {
	t.Helper()
	helpers := map[string][]byte{}
	for _, name := range helperbundle.Names() {
		helpers[name] = []byte("helper " + name)
	}
	helpers[helperName(target)] = content
	var out strings.Builder
	if err := helperbundle.Write(&out, "2.0.0", "abc", helpers); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func bundledResolver(data, dir string) *Resolver {
	return &Resolver{
		Executable: "/system/bin/app_process64",
		Bundled:    helperbundle.NewStore(data, dir),
		appRelease: func() (string, string) { return "2.0.0", "abc" },
	}
}

// The test binary stands in for the helper: it is a real Go binary for this host with readable build info.
func TestBundledHelperPassesTheChecksOfAPackagedOne(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if len(content) > 64<<20 {
		t.Skipf("the test binary has %d bytes, more than a helper may have", len(content))
	}
	target := Target{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	source, err := bundledResolver(bundleWith(t, target, content), t.TempDir()).uploadSourceForTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	if source.GOOS != runtime.GOOS || source.GOARCH != runtime.GOARCH {
		t.Fatalf("source = %+v", source)
	}
	if want, _ := fileSHA256(executable); source.Digest != want {
		t.Fatalf("digest = %s, want %s", source.Digest, want)
	}
}

// A phone connects to a host that has no component yet: it is unpacked from the app, uploaded and started.
func TestEnsureDaemonInstallsTheBundledHelperOnANewHost(t *testing.T) {
	dataRoot := t.TempDir()
	fixture := newDaemonFixture(t, dataRoot)
	target := Target{GOOS: "linux", GOARCH: runtime.GOARCH}
	content := []byte("helper for the new host")
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	host := &fakeHost{
		discovery:    testDiscovery(t, dataRoot),
		probeVersion: strconv.Itoa(supervisor.ProtocolVersion),
		socketPath:   fixture.socketPath,
		uploadDigest: digest,
	}
	host.spawn = func() {
		host.mu.Lock()
		host.running = true
		host.mu.Unlock()
	}
	resolver := testResolver(host, "/system/bin/app_process64")
	resolver.Bundled = helperbundle.NewStore(bundleWith(t, target, content), t.TempDir())
	resolver.inspect = func(path string) (UploadSource, error) {
		actual, err := fileSHA256(path)
		return UploadSource{Path: path, GOOS: target.GOOS, GOARCH: target.GOARCH, Digest: actual}, err
	}
	daemon, err := resolver.EnsureDaemon(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := dataRoot + "/nexterm/bin/nexterm-helper-" + digest; daemon.Binary != want {
		t.Fatalf("daemon binary = %q, want %q", daemon.Binary, want)
	}
	if len(host.localUploads) != 1 {
		t.Fatalf("uploads = %v, want the unpacked helper", host.localUploads)
	}
	if uploaded, err := os.ReadFile(host.localUploads[0]); err != nil || string(uploaded) != string(content) {
		t.Fatalf("uploaded %q, %v", uploaded, err)
	}
}

func TestBundledHelperTakesTheAppReleaseForUpgrades(t *testing.T) {
	target := Target{GOOS: "linux", GOARCH: "arm64"}
	resolver := bundledResolver(bundleWith(t, target, []byte("new helper")), t.TempDir())
	resolver.inspect = func(path string) (UploadSource, error) {
		digest, err := fileSHA256(path)
		return UploadSource{Path: path, GOOS: "linux", GOARCH: "arm64", Digest: digest}, err
	}
	source, err := resolver.uploadSourceForTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	if source.Version != "2.0.0" || source.Commit != "abc" || !source.appRelease {
		t.Fatalf("source = %+v, want the app's release", source)
	}
	running := func(version, commit string) supervisor.RuntimeMetadata {
		return supervisor.RuntimeMetadata{Version: version, Commit: commit, Protocol: supervisor.ProtocolVersion, SHA256: strings.Repeat("1", 64)}
	}
	if reason := retainedHelperReason(running("1.9.0", "old"), localHelperMetadata(*source)); reason != "" {
		t.Fatalf("an older helper on the host is kept: %s", reason)
	}
	if reason := retainedHelperReason(running("2.1.0", "new"), localHelperMetadata(*source)); reason == "" {
		t.Fatal("a newer helper on the host would be downgraded")
	}
}

func TestBundledHelperChangedAfterUnpackingIsRejected(t *testing.T) {
	target := Target{GOOS: "linux", GOARCH: "arm64"}
	resolver := bundledResolver(bundleWith(t, target, []byte("helper")), t.TempDir())
	resolver.inspect = func(path string) (UploadSource, error) {
		return UploadSource{Path: path, GOOS: "linux", GOARCH: "arm64", Digest: strings.Repeat("2", 64)}, nil
	}
	if _, err := resolver.uploadSourceForTarget(target); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("error = %v", err)
	}
}

func TestBundledHelperFailuresFallBackWithAReason(t *testing.T) {
	target := Target{GOOS: "linux", GOARCH: "arm64"}
	data := bundleWith(t, target, []byte("helper"))
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		data, dir, text string
		kind            error
	}{
		"no bundle": {"", t.TempDir(), "This build of the app does not include the persistent terminal component for this host", ErrHelperNotFound},
		"damaged":   {data[:len(data)-1], t.TempDir(), "The persistent terminal component inside the app is damaged. Reinstall the app (", ErrTrust},
		"no space":  {data, blocked, "Failed to unpack the persistent terminal component: ", durable.ErrUnavailable},
	} {
		_, err := bundledResolver(test.data, test.dir).uploadSourceForTarget(target)
		// ErrUnavailable is what lets a tab open as a temporary terminal instead of failing.
		if !errors.Is(err, durable.ErrUnavailable) || !errors.Is(err, test.kind) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !strings.HasPrefix(err.Error(), test.text) {
			t.Errorf("%s: message %q, want prefix %q", name, err, test.text)
		}
	}
}

func TestOfflineImportWinsOverTheBundle(t *testing.T) {
	resolver := bundledResolver("", t.TempDir())
	resolver.HelperExecutable = "/data/imported"
	resolver.inspect = func(path string) (UploadSource, error) { return UploadSource{Path: path}, nil }
	source, err := resolver.uploadSourceForTarget(Target{GOOS: "linux", GOARCH: "arm64"})
	if err != nil || source.Path != "/data/imported" {
		t.Fatalf("source = %+v, %v", source, err)
	}
}
