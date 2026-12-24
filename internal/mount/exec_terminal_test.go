package mount

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/pty"
)

func startTestTerminal(t *testing.T, ctx context.Context, unixScript, windowsScript string) *pty.Session {
	t.Helper()
	name, args := "sh", []string{"-c", unixScript}
	if runtime.GOOS == "windows" {
		name, args = "powershell.exe", []string{"-NoLogo", "-NoProfile", "-Command", windowsScript}
	}
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	session, err := pty.Start(ctx, pty.Config{Path: path, Args: args, Cols: 80, Rows: 40})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestTerminalCommandReadsInputAndReportsItsExitCode(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	session := startTestTerminal(t, ctx,
		`read value; echo "length=${#value}"; exit 3`,
		`$value = [Console]::In.ReadLine(); [Console]::Out.WriteLine('length=' + $value.Length); exit 3`)
	result, err := runTerminal(ctx, session, []byte("secret\r\n"))
	var exitErr *commandExitError
	if !errors.As(err, &exitErr) || exitErr.code != 3 {
		t.Fatalf("error = %v, want exit code 3", err)
	}
	if !strings.Contains(result.stderr, "length=6") {
		t.Fatalf("output = %q", result.stderr)
	}
}

func TestTerminalCommandSucceeds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	session := startTestTerminal(t, ctx, `read value; echo done`, `$null = [Console]::In.ReadLine(); [Console]::Out.WriteLine('done')`)
	result, err := runTerminal(ctx, session, []byte("secret\r\n"))
	if err != nil || !strings.Contains(result.stderr, "done") {
		t.Fatalf("output = %q, error = %v", result.stderr, err)
	}
}

func TestTerminalCommandEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	session := startTestTerminal(t, ctx, `sleep 60`, `Start-Sleep -Seconds 60`)
	time.AfterFunc(200*time.Millisecond, cancel)
	started := time.Now()
	if _, err := runTerminal(ctx, session, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(started); elapsed > 20*time.Second {
		t.Fatalf("the command ended %s after it was cancelled", elapsed)
	}
}
