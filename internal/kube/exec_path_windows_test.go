//go:build windows

package kube

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWindowsFile(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("@echo {}\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWindowsLookupFollowsPathext(t *testing.T) {
	t.Setenv("PATHEXT", ".COM;.EXE;.BAT;.CMD")
	bin := t.TempDir()
	exe := writeWindowsFile(t, bin, "kubelogin.exe")
	cmd := writeWindowsFile(t, bin, "kubelogin.cmd")
	writeWindowsFile(t, bin, "tool.v2")
	for name, want := range map[string]string{
		"kubelogin":     exe, // .exe comes before .cmd in PATHEXT
		"kubelogin.cmd": cmd, // a name with an extension is tried as written
		"tool.v2":       filepath.Join(bin, "tool.v2"),
	} {
		if got, ok := lookPathIn(name, bin); !ok || !strings.EqualFold(got, want) {
			t.Fatalf("%s = %q, %t, want %q", name, got, ok, want)
		}
	}
	if _, ok := lookPathIn("missing", bin); ok {
		t.Fatal("missing command found")
	}
}

func TestWindowsLookupSkipsRelativePathEntries(t *testing.T) {
	t.Setenv("PATHEXT", ".EXE")
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeWindowsFile(t, filepath.Join(work, "bin"), "aws.exe")
	t.Chdir(work)
	if got, ok := lookPathIn("aws", `bin;.`); ok {
		t.Fatalf("found %q through a relative PATH entry", got)
	}
}

func TestWindowsKubeconfigPathIsMatchedCaseInsensitively(t *testing.T) {
	t.Setenv("PATHEXT", ".EXE")
	shellBin, ownBin := t.TempDir(), t.TempDir()
	plugin := writeWindowsFile(t, shellBin, "aws.exe")
	asset := Asset{Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: execKubeconfig("aws", ", env: [{name: Path, value: '"+ownBin+"'}]"), Options: Options{Context: "exec-ctx"}}
	config, _, err := restConfig(context.Background(), asset, approvedPolicy("aws", shellBin, "Path="+ownBin), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(config.ExecProvider.Command, plugin) {
		t.Fatalf("command = %q, want %q", config.ExecProvider.Command, plugin)
	}
	if len(config.ExecProvider.Env) != 1 || config.ExecProvider.Env[0].Name != "Path" || config.ExecProvider.Env[0].Value != ownBin {
		t.Fatalf("env = %+v, want the kubeconfig's Path only", config.ExecProvider.Env)
	}
}
