package main

import (
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/Hello-CTF/NexTerm"

// allowed lists the files of the iOS app that may import os/exec, each with the reason it is harmless there.
var allowed = map[string]string{
	"cmd/nexterm-desktop/native_text_unix.go":           "runs defaults only when GOOS is darwin, which is ios on a phone",
	"internal/diagcapture/open.go":                      "shellCommand has no program for ios and CanOpenFolder hides the action",
	"internal/fleet/agent/bridge.go":                    "the device agent part of the package never runs in the app, which only uses its protocol types and client",
	"internal/fleet/agent/cli.go":                       "the device agent part of the package never runs in the app, which only uses its protocol types and client",
	"internal/fleet/agent/helper_started_unix.go":       "the device agent part of the package never runs in the app, which only uses its protocol types and client",
	"internal/fleet/agent/metrics_darwin.go":            "the device agent part of the package never runs in the app, which only uses its protocol types and client",
	"internal/fleet/agent/service.go":                   "the device agent part of the package never runs in the app, which only uses its protocol types and client",
	"internal/fleet/agent/service_schtasks.go":          "the device agent part of the package never runs in the app, which only uses its protocol types and client",
	"internal/fleet/agent/upgrade_apply_unix.go":        "the device agent part of the package never runs in the app, which only uses its protocol types and client",
	"internal/fleet/agent/upgrade_replace.go":           "the device agent part of the package never runs in the app, which only uses its protocol types and client",
	"internal/fleet/inventory/discovery.go":             "inventoryService.localToolsError refuses docker and kubectl on a phone",
	"internal/kube/exec_run.go":                         "kubeMobileApprovals refuses exec plugins before a client is built",
	"internal/kube/exec_run_unix.go":                    "kubeMobileApprovals refuses exec plugins before a client is built",
	"internal/mount/exec.go":                            "mounts are refused on every GOOS but windows and linux",
	"internal/mount/exec_unix.go":                       "mounts are refused on every GOOS but windows and linux",
	"internal/mount/service.go":                         "mounts are refused on every GOOS but windows and linux",
	"internal/pty/process.go":                           "local terminals are not offered on a phone and a synced one is refused in productionConnector.Connect",
	"internal/pty/process_unix.go":                      "local terminals are not offered on a phone and a synced one is refused in productionConnector.Connect",
	"internal/pty/session.go":                           "local terminals are not offered on a phone and a synced one is refused in productionConnector.Connect",
	"internal/pty/terminal_unix.go":                     "local terminals are not offered on a phone and a synced one is refused in productionConnector.Connect",
	"internal/shellenv/run_unix.go":                     "the login shell is not resolved on a phone, see run in cmd/nexterm-desktop",
	"internal/supervisor/helper_process.go":             "the persistent terminal helper is never started on a phone: it only serves local terminals",
	"internal/supervisor/helper_spawn_unix.go":          "the persistent terminal helper is never started on a phone: it only serves local terminals",
	"internal/supervisor/session.go":                    "the persistent terminal helper is never started on a phone: it only serves local terminals",
	"internal/supervisor/supervisor.go":                 "the persistent terminal helper is never started on a phone: it only serves local terminals",
	"internal/transport/local/exec.go":                  "local terminals are not offered on a phone and a synced one is refused in productionConnector.Connect",
	"internal/transport/local/exec_channel.go":          "local terminals are not offered on a phone and a synced one is refused in productionConnector.Connect",
	"internal/transport/ssh/proxycommand_shell_unix.go": "applyMobileSSHLimits refuses ProxyCommand on iOS",
	"internal/update/install_darwin.go":                 "externalChannel sends iOS updates to the App Store",
	"internal/update/spawn_unix.go":                     "restarts after an in-app update, which iOS does not have",
	"internal/usershell/usershell.go":                   "local terminals are not offered on a phone and a synced one is refused in productionConnector.Connect",
}

// iosExecFiles returns the files that build constraints select for iOS, in the app's own packages reachable from
// entry, that import os/exec.
func iosExecFiles(t *testing.T, root, module, entry string) []string {
	t.Helper()
	context := build.Default
	context.GOOS, context.GOARCH, context.CgoEnabled = "ios", "arm64", true
	context.BuildTags = []string{"production"}
	var found []string
	seen := map[string]bool{}
	var visit func(dir string)
	visit = func(dir string) {
		if seen[dir] {
			return
		}
		seen[dir] = true
		pkg, err := context.ImportDir(filepath.Join(root, dir), 0)
		if err != nil {
			t.Fatalf("%s for iOS: %v", dir, err)
		}
		for _, name := range append(append([]string{}, pkg.GoFiles...), pkg.CgoFiles...) {
			file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, spec := range file.Imports {
				if path, _ := strconv.Unquote(spec.Path.Value); path == "os/exec" {
					found = append(found, filepath.ToSlash(filepath.Join(dir, name)))
				}
			}
		}
		for _, path := range pkg.Imports {
			if inner, ok := strings.CutPrefix(path, module+"/"); ok {
				visit(filepath.FromSlash(inner))
			}
		}
	}
	visit(filepath.FromSlash(entry))
	sort.Strings(found)
	return found
}

// An iOS app cannot start programs, and GOOS=ios also matches the darwin build tag and _darwin.go files: code meant
// for macOS reaches the phone unnoticed. Exclude such a file with "darwin && !ios" and give iOS its own
// implementation; add it here only when it cannot run on a phone, and say why.
func TestIOSAppDoesNotGainFilesThatStartPrograms(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	found := iosExecFiles(t, root, modulePath, "cmd/nexterm-desktop")
	remaining := map[string]bool{}
	for file, reason := range allowed {
		if reason == "" {
			t.Errorf("%s has no reason", file)
		}
		remaining[file] = true
	}
	for _, file := range found {
		if !remaining[file] {
			t.Errorf("%s is built into the iOS app and imports os/exec, but iOS cannot start programs", file)
		}
		delete(remaining, file)
	}
	for file := range remaining {
		t.Errorf("%s no longer imports os/exec on iOS; remove it from the list", file)
	}
}

func TestDarwinFilesCountAsIOS(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"app/main.go":            "package main\n\nimport _ \"example.com/m/leak\"\n",
		"leak/run_darwin.go":     "package leak\n\nimport _ \"os/exec\"\n",
		"leak/tagged.go":         "//go:build darwin\n\npackage leak\n\nimport _ \"os/exec\"\n",
		"leak/excluded.go":       "//go:build darwin && !ios\n\npackage leak\n\nimport _ \"os/exec\"\n",
		"leak/run_linux.go":      "package leak\n\nimport _ \"os/exec\"\n",
		"unreachable/program.go": "package unreachable\n\nimport _ \"os/exec\"\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(iosExecFiles(t, root, "example.com/m", "app"), " "); got != "leak/run_darwin.go leak/tagged.go" {
		t.Fatalf("found %q", got)
	}
}
