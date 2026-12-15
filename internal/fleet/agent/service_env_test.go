package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/shellenv"
)

func TestPlistAndUnitDoNotRecordInstallerEnvironment(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("PATH", "/polluted/bin:/usr/bin")
	plist := renderLaunchdPlist("/bin/nexterm", "/data")
	unit := renderSystemdUnit("/bin/nexterm", "/data")
	for name, text := range map[string]string{"plist": plist, "unit": unit} {
		for _, forbidden := range []string{"SHELL", "PATH", "polluted", "Environment"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("%s must not record %q:\n%s", name, forbidden, text)
			}
		}
	}
}

func envGetter(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func executableShell(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestApplyShellFlag(t *testing.T) {
	dir := t.TempDir()
	zsh := executableShell(t, "zsh")
	if message, err := applyShellFlag(dir, ""); err != nil || message != "" {
		t.Fatalf("empty flag must be a no-op: %q %v", message, err)
	}
	if _, err := applyShellFlag(dir, "zsh"); err == nil {
		t.Fatal("relative shell must be rejected")
	}
	if _, err := applyShellFlag(dir, executableShell(t, "nologin")); err == nil {
		t.Fatal("nologin must be rejected")
	}
	if _, err := applyShellFlag(dir, zsh); err != nil {
		t.Fatal(err)
	}
	if got := shellenv.ReadShellFile(shellFile(dir)); got != zsh {
		t.Fatalf("shell file = %q", got)
	}
	if _, err := applyShellFlag(dir, "auto"); err != nil {
		t.Fatal(err)
	}
	if got := shellenv.ReadShellFile(shellFile(dir)); got != "" {
		t.Fatalf("auto must clear the setting, got %q", got)
	}
}

func TestStatusReportsChosenShellAndSource(t *testing.T) {
	dir := t.TempDir()
	zsh := executableShell(t, "zsh")
	if _, err := applyShellFlag(dir, zsh); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printRuntimeShell(&out, dir, envGetter(map[string]string{"SHELL": "/bin/bash", "PATH": "/usr/bin"}), 200*time.Millisecond)
	text := out.String()
	if !strings.Contains(text, "New terminal shell: "+zsh+" (source: explicit)") {
		t.Fatalf("status output:\n%s", text)
	}
}
