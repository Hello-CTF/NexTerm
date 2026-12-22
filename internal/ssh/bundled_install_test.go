//go:build unix

package ssh

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"runtime"
	"strconv"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/helperbundle"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
)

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
