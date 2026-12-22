//go:build windows

package kube

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func TestWindowsBatchPluginGetsItsArgumentsUnchanged(t *testing.T) {
	t.Setenv("PATHEXT", ".EXE;.CMD")
	host := newPluginHost(t)
	script := filepath.Join(t.TempDir(), "plug in.cmd")
	if err := os.WriteFile(script, []byte("@echo off\r\n\""+os.Args[0]+"\" %*\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{pluginHelperArg, host.address, "a b", "--format=json", "(x)", "a,b;c", "", `C:\my dir\`}
	type result struct {
		output []byte
		err    error
	}
	done := make(chan result, 1)
	go func() {
		output, err := runPlugin(context.Background(), strings.TrimSuffix(script, ".cmd"), args, os.Environ(), &capture{limit: 1 << 10, tail: true})
		done <- result{output, err}
	}()
	run := host.next()
	if !slices.Equal(run.hello.Args, args) {
		t.Fatalf("args = %q, want %q", run.hello.Args, args)
	}
	run.answer("credential")
	if got := await(t, done); got.err != nil || string(got.output) != "credential" {
		t.Fatalf("output = %q, %v", got.output, got.err)
	}
}

func TestWindowsRefusesUnsafeBatchPlugins(t *testing.T) {
	t.Setenv("PATHEXT", ".CMD")
	bin := t.TempDir()
	writeWindowsFile(t, bin, "aws.cmd")
	for _, command := range []string{"aws", filepath.Join(bin, "aws")} {
		asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: execKubeconfig("'"+command+"'", ", env: [{name: X, value: 'a&calc'}]"), Options: Options{Context: "exec-ctx"}}
		if _, _, err := restConfig(context.Background(), asset, approvedPolicy(command, bin, "X=a&calc"), nil); ipcCode(err) != ipc.CodeBadParam {
			t.Fatalf("%s: err = %v", command, err)
		}
	}
}
