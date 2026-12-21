//go:build !windows

package kube

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

func execKubeconfig(command, env string) string {
	exec := "{apiVersion: client.authentication.k8s.io/v1, command: " + command + ", args: [eks, get-token]" + env + "}"
	return strings.Replace(sampleKubeconfig, "{apiVersion: client.authentication.k8s.io/v1, command: aws, args: [eks, get-token]}", exec, 1)
}

func approvedPolicy(command string, shellPath string) Policy {
	return Policy{
		LocalKubeconfig: true,
		Approvals:       &memoryApprovals{hashes: []string{NewExecPlugin(command, []string{"eks", "get-token"}).Hash}},
		ExecPath:        func() string { return shellPath },
	}
}

func TestExecPluginResolvesInTheLoginShellPath(t *testing.T) {
	empty, bin := t.TempDir(), t.TempDir()
	plugin := writePlugin(t, bin, "aws", 0o755)
	writePlugin(t, empty, "aws", 0o644) // not executable: skipped like exec.LookPath does
	shellPath := strings.Join([]string{"relative/bin", empty, bin}, string(os.PathListSeparator))
	asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: execKubeconfig("aws", ""), Options: Options{Context: "exec-ctx"}}

	// The approval is keyed on the command as written, so an approval of the resolved path does not count.
	resolvedOnly := approvedPolicy(plugin, shellPath)
	if _, err := restConfig(context.Background(), asset, resolvedOnly, nil); ipcCode(err) != ipc.CodeNeedsConfirm {
		t.Fatalf("approval of the resolved path accepted: %v", err)
	}

	config, err := restConfig(context.Background(), asset, approvedPolicy("aws", shellPath), nil)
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
	config, err := restConfig(context.Background(), asset, approvedPolicy("aws", shellBin), nil)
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
		config, err := restConfig(context.Background(), asset, approvedPolicy(command, bin), nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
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
	config, err := restConfig(context.Background(), asset, policy, nil)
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
	config, err := restConfig(context.Background(), asset, approvedPolicy("aws", ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.ExecProvider.Command != plugin {
		t.Fatalf("command = %q", config.ExecProvider.Command)
	}
}
