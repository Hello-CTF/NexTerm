//go:build !windows

package kube

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func writePlugin(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho '{}'\n"), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func execEnv(exec *clientcmdapi.ExecConfig, name string) []string {
	var values []string
	for _, item := range exec.Env {
		if item.Name == name {
			values = append(values, item.Value)
		}
	}
	return values
}

func TestExecPluginResolvesInTheLoginShellPath(t *testing.T) {
	empty, bin := t.TempDir(), t.TempDir()
	plugin := writePlugin(t, bin, "aws", 0o755)
	writePlugin(t, empty, "aws", 0o644) // not executable: skipped like exec.LookPath does
	shellPath := strings.Join([]string{"relative/bin", empty, bin}, string(os.PathListSeparator))
	asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: execKubeconfig("aws", ""), Options: Options{Context: "exec-ctx"}}

	// The approval is keyed on the command as written, so an approval of the resolved path does not count.
	resolvedOnly := approvedPolicy(plugin, shellPath)
	if _, _, err := restConfig(context.Background(), asset, resolvedOnly, nil); ipcCode(err) != ipc.CodeNeedsConfirm {
		t.Fatalf("approval of the resolved path accepted: %v", err)
	}

	config, _, err := restConfig(context.Background(), asset, approvedPolicy("aws", shellPath), nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.ExecProvider.Command != plugin {
		t.Fatalf("command = %q, want %q", config.ExecProvider.Command, plugin)
	}
	if got := execEnv(config.ExecProvider, "PATH"); len(got) != 1 || got[0] != shellPath {
		t.Fatalf("PATH env = %q", got)
	}
	if strings.Join(config.ExecProvider.Args, " ") != "eks get-token" {
		t.Fatalf("args = %q", config.ExecProvider.Args)
	}
}

func TestExecPluginKeepsKubeconfigPath(t *testing.T) {
	shellBin, ownBin := t.TempDir(), t.TempDir()
	plugin := writePlugin(t, shellBin, "aws", 0o755)
	writePlugin(t, ownBin, "aws", 0o755)
	env := ", env: [{name: AWS_PROFILE, value: prod}, {name: PATH, value: " + ownBin + "}]"
	asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: execKubeconfig("aws", env), Options: Options{Context: "exec-ctx"}}
	// The kubeconfig's environment, its PATH included, is part of what the user approves.
	if _, _, err := restConfig(context.Background(), asset, approvedPolicy("aws", shellBin), nil); ipcCode(err) != ipc.CodeNeedsConfirm {
		t.Fatalf("approval without the environment accepted: %v", err)
	}
	config, _, err := restConfig(context.Background(), asset, approvedPolicy("aws", shellBin, "PATH="+ownBin, "AWS_PROFILE=prod"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.ExecProvider.Command != plugin {
		// The approval names the command, so the kubeconfig's PATH must not choose which program runs.
		t.Fatalf("command = %q, want the one in the user's PATH %q", config.ExecProvider.Command, plugin)
	}
	if got := execEnv(config.ExecProvider, "PATH"); len(got) != 1 || got[0] != ownBin {
		t.Fatalf("PATH env = %q", got)
	}
	if got := execEnv(config.ExecProvider, "AWS_PROFILE"); len(got) != 1 || got[0] != "prod" {
		t.Fatalf("AWS_PROFILE env = %q", got)
	}
}

func TestExecPluginLeavesPathCommandsAndMissingCommands(t *testing.T) {
	bin := t.TempDir()
	writePlugin(t, bin, "aws", 0o755)
	absolute := filepath.Join(t.TempDir(), "aws")
	for name, command := range map[string]string{"absolute": absolute, "relative": "./bin/aws", "missing": "kubelogin"} {
		asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: execKubeconfig(command, ""), Options: Options{Context: "exec-ctx"}}
		config, unresolved, err := restConfig(context.Background(), asset, approvedPolicy(command, bin), nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// Only a bare command that was not found is looked up again later; a path is used as written.
		if unresolved != (name == "missing") {
			t.Fatalf("%s: unresolved = %t", name, unresolved)
		}
		if config.ExecProvider.Command != command {
			t.Fatalf("%s: command = %q", name, config.ExecProvider.Command)
		}
		if got := execEnv(config.ExecProvider, "PATH"); len(got) != 1 || got[0] != bin {
			t.Fatalf("%s: PATH env = %q", name, got)
		}
	}
}

func TestExecPluginWithoutPathSourceIsUnchanged(t *testing.T) {
	asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: sampleKubeconfig, Options: Options{Context: "exec-ctx"}}
	policy := approvedPolicy("aws", "")
	policy.ExecPath = nil
	config, _, err := restConfig(context.Background(), asset, policy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.ExecProvider.Command != "aws" || len(config.ExecProvider.Env) != 0 {
		t.Fatalf("exec = %+v", config.ExecProvider)
	}
}

func TestExecPluginFallsBackToProcessPath(t *testing.T) {
	bin := t.TempDir()
	plugin := writePlugin(t, bin, "aws", 0o755)
	t.Setenv("PATH", bin)
	asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: sampleKubeconfig, Options: Options{Context: "exec-ctx"}}
	config, _, err := restConfig(context.Background(), asset, approvedPolicy("aws", ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.ExecProvider.Command != plugin {
		t.Fatalf("command = %q", config.ExecProvider.Command)
	}
}

// clientKubeconfig is the sample exec kubeconfig without its placeholder CA, so a client can be built from it.
func clientKubeconfig(command string) string {
	return strings.Replace(execKubeconfig(command, ""), "certificate-authority-data: Q0EtUEVN", "insecure-skip-tls-verify: true", 1)
}

// sequencePath serves one PATH per call and repeats the last one.
type sequencePath struct {
	mu    sync.Mutex
	paths []string
}

func (s *sequencePath) next() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.paths[0]
	if len(s.paths) > 1 {
		s.paths = s.paths[1:]
	}
	return path
}

func TestUnresolvedExecPluginClientIsRebuiltOnTheNextConnection(t *testing.T) {
	empty, bin := t.TempDir(), t.TempDir()
	plugin := writePlugin(t, bin, "aws", 0o755)
	// The first lookup sees a PATH without the plugin, as when the login shell has not answered yet.
	paths := &sequencePath{paths: []string{empty, bin}}
	policy := approvedPolicy("aws", "")
	policy.ExecPath = paths.next
	asset := Asset{ID: "c1", Version: "v1", Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: clientKubeconfig("aws"), Options: Options{Context: "exec-ctx"}}
	service := NewService(newResolver(asset), WithPolicy(policy))
	ctx := context.Background()

	_, first, err := service.connect(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if first.config.ExecProvider.Command != "aws" {
		t.Fatalf("first command = %q", first.config.ExecProvider.Command)
	}
	_, second, err := service.connect(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatal("a client whose plugin was not found was reused")
	}
	if second.config.ExecProvider.Command != plugin {
		t.Fatalf("second command = %q, want %q", second.config.ExecProvider.Command, plugin)
	}
	_, third, err := service.connect(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if third != second {
		t.Fatal("a client whose plugin was found was not reused")
	}
}

func TestCredentialPluginFailuresAreExplained(t *testing.T) {
	bin := t.TempDir()
	failing := filepath.Join(bin, "aws")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, testCase := range map[string]struct {
		command string
		want    []string
	}{
		"failed":  {"aws", []string{"credential plugin " + failing + " failed", "exit code 1"}},
		"missing": {"nexterm-missing-credential-plugin", []string{"credential plugin nexterm-missing-credential-plugin was not found in your PATH"}},
	} {
		asset := Asset{ID: "c1", Version: "v1", Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: clientKubeconfig(testCase.command), Options: Options{Context: "exec-ctx"}}
		service := NewService(newResolver(asset), WithPolicy(approvedPolicy(testCase.command, bin)))
		_, err := service.Info(context.Background(), "c1", false)
		var ipcErr *ipc.Error
		if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeIO {
			t.Fatalf("%s: err = %v", name, err)
		}
		for _, want := range testCase.want {
			if !strings.Contains(ipcErr.Message, want) {
				t.Fatalf("%s: message %q lacks %q", name, ipcErr.Message, want)
			}
		}
	}
}
