package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/releasesig/releasesigtest"
	"github.com/ulikunitz/xz"
)

type releaseFixture struct {
	releases    []Release
	checksums   string
	signature   string
	archive     []byte
	archiveName string
	status      int
}

func (fixture *releaseFixture) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	var server *httptest.Server
	mux.HandleFunc("/releases", func(response http.ResponseWriter, _ *http.Request) {
		if fixture.status != 0 && fixture.status != http.StatusOK {
			response.WriteHeader(fixture.status)
			return
		}
		_ = json.NewEncoder(response).Encode(fixture.releases)
	})
	mux.HandleFunc("/assets/", func(response http.ResponseWriter, request *http.Request) {
		name := strings.TrimPrefix(request.URL.Path, "/assets/")
		if name == checksumsAssetName {
			_, _ = response.Write([]byte(fixture.checksums))
			return
		}
		if name == checksumSignatureAssetName && fixture.signature != "" {
			_, _ = response.Write([]byte(fixture.signature))
			return
		}
		if name == fixture.archiveName {
			_, _ = response.Write(fixture.archive)
			return
		}
		response.WriteHeader(http.StatusNotFound)
	})
	server = httptest.NewServer(mux)
	t.Cleanup(server.Close)
	for index := range fixture.releases {
		for assetIndex := range fixture.releases[index].Assets {
			asset := &fixture.releases[index].Assets[assetIndex]
			asset.BrowserDownloadURL = server.URL + "/assets/" + asset.Name
		}
	}
	return server
}

func tarGz(t *testing.T, name, content string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	compressed := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(compressed)
	for _, entry := range []payloadEntry{{name: name, body: content}} {
		if err := writer.WriteHeader(&tar.Header{Name: entry.name, Mode: 0o755, Size: int64(len(entry.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// tarXz recompresses a tarGz payload with xz, the compression release debs use for data.tar.
func tarXz(t *testing.T, name, content string) []byte {
	t.Helper()
	plain, err := gzip.NewReader(bytes.NewReader(tarGz(t, name, content)))
	if err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	writer, err := xz.NewWriter(&buffer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(writer, plain); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func debArchive(t *testing.T, version, content string) []byte {
	t.Helper()
	dataTarXz := tarXz(t, "usr/bin/nexterm-desktop", content)
	controlTarGz := tarGz(t, "control", "Package: nexterm\nVersion: "+version+"\n")
	var buffer bytes.Buffer
	buffer.WriteString("!<arch>\n")
	writeMember := func(name string, payload []byte) {
		fmt.Fprintf(&buffer, "%-16s%-12d%-6d%-6d%-8s%-10d`\n", name+"/", 0, 0, 0, "100644", len(payload))
		buffer.Write(payload)
		if len(payload)%2 == 1 {
			buffer.WriteByte('\n')
		}
	}
	writeMember("debian-binary", []byte("2.0\n"))
	writeMember("control.tar.gz", controlTarGz)
	writeMember("data.tar.xz", dataTarXz)
	return buffer.Bytes()
}

func sumsFor(archiveName string, archive []byte) string {
	digest := sha256.Sum256(archive)
	return fmt.Sprintf("%s  %s\n", hex.EncodeToString(digest[:]), archiveName)
}

func linuxFixture(t *testing.T, version string, corruptChecksum bool) *releaseFixture {
	t.Helper()
	archiveName := "nexterm-desktop_linux_amd64_" + version + ".deb"
	archive := debArchive(t, version, "new-binary-"+version)
	checksums := sumsFor(archiveName, archive)
	if corruptChecksum {
		checksums = strings.Repeat("0", 64) + "  " + archiveName + "\n"
	}
	fixture := &releaseFixture{
		releases: []Release{{
			TagName: "v" + version,
			Body:    "release notes",
			Assets: []Asset{
				{Name: archiveName, Size: int64(len(archive))},
				{Name: checksumsAssetName},
			},
		}},
		checksums:   checksums,
		archive:     archive,
		archiveName: archiveName,
	}
	fixture.sign(fixtureKey, version)
	return fixture
}

// unsign removes the signature and its asset, as from a release published without one.
func (fixture *releaseFixture) unsign() {
	fixture.signature = ""
	assets := fixture.releases[0].Assets[:0]
	for _, asset := range fixture.releases[0].Assets {
		if asset.Name != checksumSignatureAssetName {
			assets = append(assets, asset)
		}
	}
	fixture.releases[0].Assets = assets
}

// sign signs the fixture's checksums for version with key, as the release workflow does.
func (fixture *releaseFixture) sign(key releasesigtest.Key, version string) {
	fixture.signature = key.Sign([]byte(fixture.checksums), fmt.Sprintf("NexTerm %s %s", version, checksumsAssetName))
	if _, ok := findReleaseAsset(fixture.releases[0], checksumSignatureAssetName); !ok {
		fixture.releases[0].Assets = append(fixture.releases[0].Assets, Asset{Name: checksumSignatureAssetName})
	}
}

func TestCheckFindsUpdate(t *testing.T) {
	fixture := linuxFixture(t, "0.3.0", false)
	server := fixture.server(t)
	manager := &Manager{CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: t.TempDir(), APIURL: server.URL + "/releases"}
	status := manager.Check(context.Background())
	if !status.Available || status.Version != "0.3.0" || status.AssetName != fixture.archiveName {
		t.Fatalf("status = %+v", status)
	}
	if !status.CanInstall || status.UnavailableReason != "" {
		t.Fatalf("status = %+v", status)
	}
	if status.CurrentVersion != "0.2.2" || status.Notes != "release notes" {
		t.Fatalf("status = %+v", status)
	}
}

func TestCheckUpToDateHasNoReason(t *testing.T) {
	fixture := linuxFixture(t, "0.3.0", false)
	server := fixture.server(t)
	manager := &Manager{CurrentVersion: "0.3.0", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: t.TempDir(), APIURL: server.URL + "/releases"}
	status := manager.Check(context.Background())
	if status.Available || status.UnavailableReason != "" {
		t.Fatalf("status = %+v", status)
	}
}

func TestCheckDegradesToUnavailableReason(t *testing.T) {
	cases := []struct {
		name     string
		manager  func(server *httptest.Server) *Manager
		fixture  func(t *testing.T) *releaseFixture
		contains string
	}{
		{
			name: "api failure",
			manager: func(server *httptest.Server) *Manager {
				return &Manager{CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", APIURL: server.URL + "/releases"}
			},
			fixture: func(t *testing.T) *releaseFixture {
				fixture := linuxFixture(t, "0.3.0", false)
				fixture.status = http.StatusInternalServerError
				return fixture
			},
			contains: "Failed to check for updates",
		},
		{
			name: "missing checksum entry",
			manager: func(server *httptest.Server) *Manager {
				return &Manager{CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", APIURL: server.URL + "/releases"}
			},
			fixture: func(t *testing.T) *releaseFixture {
				fixture := linuxFixture(t, "0.3.0", false)
				fixture.checksums = strings.Repeat("0", 64) + "  other-file\n"
				fixture.sign(fixtureKey, "0.3.0")
				return fixture
			},
			contains: "is missing a checksum",
		},
		{
			name: "unsupported platform",
			manager: func(server *httptest.Server) *Manager {
				return &Manager{CurrentVersion: "0.2.2", GOOS: "plan9", GOARCH: "amd64", APIURL: server.URL + "/releases"}
			},
			fixture:  func(t *testing.T) *releaseFixture { return linuxFixture(t, "0.3.0", false) },
			contains: "does not support in-app installation",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := test.fixture(t).server(t)
			status := test.manager(server).Check(context.Background())
			if status.Available || !strings.Contains(status.UnavailableReason, test.contains) {
				t.Fatalf("status = %+v, want reason containing %q", status, test.contains)
			}
		})
	}
}

func TestCheckReportsAnExternalChannelInsteadOfAFailureOnMobile(t *testing.T) {
	for _, target := range []struct{ goos, goarch, channel string }{{"ios", "arm64", "app-store"}, {"android", "amd64", "release"}} {
		// The API address is unreachable on purpose: these platforms must not be checked over the network.
		manager := &Manager{CurrentVersion: "1.2.4", GOOS: target.goos, GOARCH: target.goarch, CanInstall: true, APIURL: "http://127.0.0.1:1/releases"}
		status := manager.Check(context.Background())
		if status.Channel != target.channel || status.UnavailableReason != "" || status.Available {
			t.Fatalf("%s status = %+v, want channel %q with no failure", target.goos, status, target.channel)
		}
	}
	other := (&Manager{CurrentVersion: "1.2.4", GOOS: "plan9", GOARCH: "amd64", APIURL: "http://127.0.0.1:1/releases"}).Check(context.Background())
	if other.Channel != "" || other.UnavailableReason == "" {
		t.Fatalf("an unknown platform must still report that it is unsupported: %+v", other)
	}
}

func TestCheckServerModeReportsCanInstallFalse(t *testing.T) {
	fixture := linuxFixture(t, "0.3.0", false)
	server := fixture.server(t)
	manager := &Manager{CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", CanInstall: false, APIURL: server.URL + "/releases"}
	status := manager.Check(context.Background())
	if !status.Available || status.CanInstall {
		t.Fatalf("status = %+v", status)
	}
}

func TestInstallStagesAndRestartApplies(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux deb install test")
	}
	fixture := linuxFixture(t, "0.3.0", false)
	server := fixture.server(t)
	executable := filepath.Join(t.TempDir(), "nexterm-desktop")
	if err := os.WriteFile(executable, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	stageDir := t.TempDir()
	var progress []Progress
	restarts := 0
	restartTarget := ""
	contentAtRestart := ""
	manager := &Manager{
		CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: stageDir,
		ExePath: executable, APIURL: server.URL + "/releases",
		Emit: func(_ context.Context, event Progress) { progress = append(progress, event) },
		RestartFunc: func(_ context.Context, target string) error {
			restarts++
			restartTarget = target
			data, _ := os.ReadFile(target)
			contentAtRestart = string(data)
			return nil
		},
	}
	result, err := manager.Install(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Ready || result.Installed || result.Restarted || result.Version != "0.3.0" {
		t.Fatalf("result = %+v", result)
	}
	if restarts != 0 {
		t.Fatal("install must not restart the app")
	}
	if content, _ := os.ReadFile(executable); string(content) != "old-binary" {
		t.Fatalf("install must not touch the installed app before the restart, content = %q", content)
	}
	if state := manager.State(); state.Phase != StateReady || state.ReadyVersion != "0.3.0" || state.Error != "" {
		t.Fatalf("state = %+v", state)
	}
	phases := map[string]bool{}
	for _, event := range progress {
		phases[event.Phase] = true
	}
	if !phases[PhaseDownload] || !phases[PhaseVerify] || phases[PhaseInstall] {
		t.Fatalf("progress events = %+v, want download and verify phases and no install yet", progress)
	}
	if progress[0].Phase != PhaseDownload || progress[0].Total != int64(len(fixture.archive)) {
		t.Fatalf("first progress = %+v", progress[0])
	}
	// A repeated install of the staged version reuses the package instead of downloading it again.
	before := len(progress)
	again, err := manager.Install(context.Background(), "0.3.0")
	if err != nil || !again.Ready || again.Version != "0.3.0" || len(progress) != before {
		t.Fatalf("repeat install = %+v, %v, events %d -> %d", again, err, before, len(progress))
	}
	restart := manager.Restart(context.Background())
	if !restart.Installed || !restart.Restarted || restartTarget != executable || restarts != 1 {
		t.Fatalf("restart = %+v, target = %q, restarts = %d", restart, restartTarget, restarts)
	}
	if contentAtRestart != "new-binary-0.3.0" {
		t.Fatalf("the restart must apply the package before relaunching, content = %q", contentAtRestart)
	}
	last := progress[len(progress)-1]
	if last.Phase != PhaseInstall || !last.Done || last.Error != "" {
		t.Fatalf("last progress = %+v", last)
	}
	if _, ok := manager.stagedPackage(); ok {
		t.Fatal("a successful apply must remove the staged package")
	}
	requireStageEmpty(t, stageDir)
}

func TestInstallChecksumMismatchKeepsOldBinary(t *testing.T) {
	fixture := linuxFixture(t, "0.3.0", true)
	server := fixture.server(t)
	executable := filepath.Join(t.TempDir(), "nexterm-desktop")
	if err := os.WriteFile(executable, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	var progress []Progress
	manager := &Manager{
		CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: t.TempDir(),
		ExePath: executable, APIURL: server.URL + "/releases",
		Emit: func(_ context.Context, event Progress) { progress = append(progress, event) },
	}
	if _, err := manager.Install(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "SHA-256 verification of") {
		t.Fatalf("install error = %v", err)
	}
	content, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "old-binary" {
		t.Fatalf("executable must not be replaced, content = %q", content)
	}
	last := progress[len(progress)-1]
	if !last.Done || last.Error == "" {
		t.Fatalf("last progress = %+v", last)
	}
}

func TestInstallRejectsVersionMismatch(t *testing.T) {
	fixture := linuxFixture(t, "0.3.0", false)
	server := fixture.server(t)
	manager := &Manager{CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: t.TempDir(), APIURL: server.URL + "/releases"}
	if _, err := manager.Install(context.Background(), "9.9.9"); err == nil || !strings.Contains(err.Error(), "does not match the latest version") {
		t.Fatalf("install error = %v", err)
	}
}

func TestInstallServerModeDegrades(t *testing.T) {
	manager := &Manager{CurrentVersion: "0.2.2", GOOS: "linux", GOARCH: "amd64", CanInstall: false, APIURL: "http://127.0.0.1:1/releases"}
	result, err := manager.Install(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Installed || !strings.Contains(result.UnavailableReason, "Server mode") {
		t.Fatalf("result = %+v", result)
	}
	restart := manager.Restart(context.Background())
	if restart.Restarted || !strings.Contains(restart.UnavailableReason, "Server mode") {
		t.Fatalf("restart = %+v", restart)
	}
}

func TestRestartUsesInjectedFunc(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "nexterm-desktop")
	target := ""
	manager := &Manager{ExePath: executable, StageDir: t.TempDir(), RestartFunc: func(_ context.Context, path string) error {
		target = path
		return nil
	}}
	result := manager.Restart(context.Background())
	if !result.Restarted || target != executable {
		t.Fatalf("result = %+v, target = %q", result, target)
	}
}

func TestInstallTargetFor(t *testing.T) {
	installed := filepath.Join("D:", "NexTerm", "nexterm-desktop-windows-amd64.exe")
	loose := filepath.Join("D:", "tools", "nexterm-test.exe")
	fallbackDir := filepath.Join("C:", "Users", "x", "AppData", "Local", "Programs", "NexTerm")
	fallbackExe := filepath.Join(fallbackDir, "nexterm-desktop-windows-amd64.exe")
	tests := []struct {
		name        string
		running     string
		registered  string
		fallbackDir string
		wantTarget  string
		wantInPlace bool
	}{
		{"installed executable replaces in place", installed, installed, fallbackDir, installed, true},
		{"loose copy installs to registered location and restarts there", loose, installed, fallbackDir, installed, false},
		{"unregistered loose copy installs to default directory", loose, "", fallbackDir, fallbackExe, false},
		{"missing registration and default falls back to in-place replacement", loose, "", "", loose, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, inPlace := installTargetFor(tt.running, tt.registered, tt.fallbackDir, "nexterm-desktop-windows-amd64.exe")
			if target != tt.wantTarget || inPlace != tt.wantInPlace {
				t.Fatalf("installTargetFor() = %q, %v; want %q, %v", target, inPlace, tt.wantTarget, tt.wantInPlace)
			}
		})
	}
}

func rcFixture(t *testing.T, version string) *releaseFixture {
	t.Helper()
	fixture := linuxFixture(t, version, false)
	fixture.releases[0].Prerelease = true
	return fixture
}

func TestCheckFollowsChannelProviderAtCallTime(t *testing.T) {
	fixture := rcFixture(t, "1.4.0-rc.1")
	server := fixture.server(t)
	channel := ChannelStable
	manager := &Manager{
		CurrentVersion: "1.3.6", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: t.TempDir(), APIURL: server.URL + "/releases",
		ChannelProvider: func(context.Context) ReleaseChannel { return channel },
	}
	status := manager.Check(context.Background())
	if status.Available || status.ReleaseChannel != ChannelStable || status.RunningPrerelease {
		t.Fatalf("stable channel must hide rc: %+v", status)
	}
	channel = ChannelRC
	status = manager.Check(context.Background())
	if !status.Available || status.Version != "1.4.0-rc.1" || !status.Prerelease || status.ReleaseChannel != ChannelRC {
		t.Fatalf("channel change must apply at once: %+v", status)
	}
	channel = "garbage"
	status = manager.Check(context.Background())
	if status.Available || status.ReleaseChannel != ChannelStable {
		t.Fatalf("invalid provider value must mean stable: %+v", status)
	}
}

func TestCheckReportsRunningPrerelease(t *testing.T) {
	fixture := linuxFixture(t, "1.4.0", false)
	server := fixture.server(t)
	manager := &Manager{CurrentVersion: "1.4.0-rc.2", GOOS: "linux", GOARCH: "amd64", APIURL: server.URL + "/releases"}
	status := manager.Check(context.Background())
	if !status.RunningPrerelease || !status.Available || status.Version != "1.4.0" || status.Prerelease {
		t.Fatalf("status = %+v", status)
	}
}

func TestInstallCannotBypassStableChannel(t *testing.T) {
	fixture := rcFixture(t, "1.4.0-rc.1")
	server := fixture.server(t)
	manager := &Manager{CurrentVersion: "1.3.6", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: t.TempDir(), APIURL: server.URL + "/releases"}
	result, err := manager.Install(context.Background(), "1.4.0-rc.1")
	if err != nil || result.Installed || result.UnavailableReason == "" {
		t.Fatalf("Install on stable must not install an rc: %+v, %v", result, err)
	}
	if status, found := manager.check(context.Background(), ChannelStable); status.Available || found != nil {
		t.Fatalf("check must refuse an rc on the stable channel: %+v", status)
	}
	if status, found := manager.check(context.Background(), ChannelRC); !status.Available || found == nil {
		t.Fatalf("check must allow an rc on the rc channel: %+v", status)
	}
}

func TestInstallRefusesRCWhenProviderFlipsBackToStable(t *testing.T) {
	fixture := rcFixture(t, "1.4.0-rc.1")
	server := fixture.server(t)
	channel := ChannelRC
	manager := &Manager{
		CurrentVersion: "1.3.6", GOOS: "linux", GOARCH: "amd64", CanInstall: true, StageDir: t.TempDir(), APIURL: server.URL + "/releases",
		ChannelProvider: func(context.Context) ReleaseChannel { return channel },
	}
	if status := manager.Check(context.Background()); !status.Available {
		t.Fatalf("rc must be offered first: %+v", status)
	}
	channel = ChannelStable
	result, err := manager.Install(context.Background(), "1.4.0-rc.1")
	if err != nil || result.Installed {
		t.Fatalf("Install must follow the new channel: %+v, %v", result, err)
	}
}

func TestFetchReleasesRequestsLargePage(t *testing.T) {
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		query = request.URL.RawQuery
		_, _ = response.Write([]byte("[]"))
	}))
	t.Cleanup(server.Close)
	manager := &Manager{APIURL: server.URL + "/releases?x=1"}
	if _, err := manager.fetchReleases(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query, "per_page=100") || !strings.Contains(query, "x=1") {
		t.Fatalf("query = %q", query)
	}
}

func androidFixture(t *testing.T, version string) *releaseFixture {
	t.Helper()
	fixture := linuxFixture(t, version, false)
	apk := "nexterm-desktop_android_arm64_" + version + ".apk"
	fixture.releases[0].Assets = append(fixture.releases[0].Assets, Asset{Name: apk, Size: 42})
	fixture.checksums += strings.Repeat("a", 64) + "  " + apk + "\n"
	fixture.sign(fixtureKey, version)
	return fixture
}

func androidManager(server *httptest.Server) *Manager {
	return &Manager{CurrentVersion: "2.0.0", GOOS: "android", GOARCH: "arm64", CanInstall: true, APIURL: server.URL + "/releases"}
}

func TestCheckOffersTheAPKOnAndroidWithoutInAppInstall(t *testing.T) {
	server := androidFixture(t, "2.0.1").server(t)
	manager := androidManager(server)
	manager.StageDir = t.TempDir()
	status := manager.Check(context.Background())
	if !status.Available || status.Version != "2.0.1" || status.CanInstall || status.Channel != "" || status.UnavailableReason == "" {
		t.Fatalf("status = %+v", status)
	}
	if want := server.URL + "/assets/nexterm-desktop_android_arm64_2.0.1.apk"; status.DownloadURL != want || status.AssetSize != 42 {
		t.Fatalf("download = %q (%d bytes), want %q", status.DownloadURL, status.AssetSize, want)
	}
	if result, err := manager.Install(context.Background(), "2.0.1"); err != nil || result.Ready || result.UnavailableReason == "" {
		t.Fatalf("install = %+v, %v; want a refusal with a reason", result, err)
	}
}

func TestCheckOnAndroidSkipsAReleaseWithoutAnAPK(t *testing.T) {
	status := androidManager(linuxFixture(t, "2.0.1", false).server(t)).Check(context.Background())
	if status.Available || status.IncompleteVersion != "2.0.1" || status.UnavailableReason != "" {
		t.Fatalf("status = %+v", status)
	}
}

func TestCheckOnAndroidIsUpToDateAndReportsFailures(t *testing.T) {
	server := androidFixture(t, "2.0.0").server(t)
	if status := androidManager(server).Check(context.Background()); status.Available || status.UnavailableReason != "" || status.Channel != "" {
		t.Fatalf("status = %+v, want up to date", status)
	}
	server.Close()
	if status := androidManager(server).Check(context.Background()); status.UnavailableReason == "" {
		t.Fatalf("status = %+v, want a failed check", status)
	}
}
