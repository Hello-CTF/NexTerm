package mount

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// recordingRunner keeps what the commands really printed: the service hides the password in it before anybody sees it.
type recordingRunner struct {
	commandRunner
	seen []string
}

func (r *recordingRunner) Run(ctx context.Context, input command) (commandResult, error) {
	result, err := r.commandRunner.Run(ctx, input)
	r.seen = append(append(r.seen, input.args...), result.stdout, result.stderr)
	if err != nil {
		r.seen = append(r.seen, err.Error())
	}
	return result, err
}

func TestRealMountInterop(t *testing.T) {
	if os.Getenv("NEXTERM_MOUNT_INTEROP") != "1" {
		t.Skip("opt-in real OS mount skipped: set NEXTERM_MOUNT_INTEROP=1 plus NEXTERM_MOUNT_TEST_REMOTE and NEXTERM_MOUNT_TEST_POINT; Windows also requires USERNAME/PASSWORD to exercise ConPTY credentials")
	}
	if runtime.GOOS == "darwin" {
		t.Skip("real mount is explicitly unsupported on macOS")
	}
	remote := os.Getenv("NEXTERM_MOUNT_TEST_REMOTE")
	point := os.Getenv("NEXTERM_MOUNT_TEST_POINT")
	if remote == "" || point == "" {
		t.Fatal("NEXTERM_MOUNT_TEST_REMOTE and NEXTERM_MOUNT_TEST_POINT are required")
	}
	args := CreateArgs{
		SessionID:  "real-mount",
		RemotePath: remote,
		LocalPoint: point,
		Username:   os.Getenv("NEXTERM_MOUNT_TEST_USERNAME"),
		Password:   os.Getenv("NEXTERM_MOUNT_TEST_PASSWORD"),
	}
	if runtime.GOOS == "windows" && args.Username == "" {
		t.Skip("real Windows credential mount skipped: set NEXTERM_MOUNT_TEST_USERNAME and NEXTERM_MOUNT_TEST_PASSWORD")
	}
	service := NewService(Config{})
	recorder := &recordingRunner{commandRunner: service.runner}
	service.runner = recorder
	existing, err := service.List(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range existing {
		if strings.EqualFold(entry.LocalPoint, point) {
			t.Fatalf("refusing to replace existing mount at %q", point)
		}
	}
	if runtime.GOOS == "linux" {
		info, err := os.Stat(point)
		if err != nil || !info.IsDir() {
			t.Fatalf("Linux mount point must be an existing directory: %v", err)
		}
		entries, err := os.ReadDir(point)
		if err != nil || len(entries) != 0 {
			t.Fatalf("Linux mount point must be empty (entries=%d): %v", len(entries), err)
		}
	}
	if runtime.GOOS == "windows" {
		// Failures here name no text of a command, or a password that does show would get into the log of the test.
		defer func() {
			for i, text := range recorder.seen {
				if strings.Contains(text, args.Password[:8]) {
					t.Errorf("the password is in argument, output or error %d of the commands", i)
				}
			}
		}()
		testRefusedWindowsMounts(t, service, args)
	}
	created, err := service.Create(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	mounted := false
	defer func() {
		if mounted {
			if err := service.Remove(t.Context(), RemoveArgs{LocalPoint: point, SessionID: "real-mount"}); err != nil {
				t.Errorf("cleanup unmount: %v", err)
			}
		}
	}()
	mounted = true
	entries, err := service.List(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if strings.EqualFold(entry.LocalPoint, created.LocalPoint) {
			found = true
		}
	}
	if !found {
		t.Fatalf("created mount %q not present in real mount table: %+v", point, entries)
	}
	if runtime.GOOS == "windows" {
		file := point + `\written-through-the-mount`
		if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != "data" {
			t.Fatalf("read back %q, %v", data, err)
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.Remove(t.Context(), RemoveArgs{LocalPoint: point, SessionID: "real-mount"}); err != nil {
		t.Fatal(err)
	}
	entries, err = service.List(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.LocalPoint, point) {
			t.Fatalf("mount %q remains in the real mount table after removal", point)
		}
	}
	mounted = false
}

// testRefusedWindowsMounts makes the attempts that must leave no mount. There is one wrong password only, because the
// account may be locked after more.
func testRefusedWindowsMounts(t *testing.T, service *Service, args CreateArgs) {
	t.Helper()
	const patience = 60 * time.Second
	unmounted := func(what string) {
		t.Helper()
		entries, err := service.List(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.EqualFold(entry.LocalPoint, args.LocalPoint) {
				_ = service.remove(t.Context(), args.LocalPoint)
				t.Fatalf("%s left a mount", what)
			}
		}
	}

	wrong := args
	wrong.Password = args.Password + "-wrong"
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	_, err := service.Create(ctx, wrong)
	var exitErr *commandExitError
	if !errors.As(err, &exitErr) || exitErr.code == 0 || ctx.Err() != nil {
		t.Fatalf("a wrong password was not refused by the command within %s (failure %T, deadline %v)", patience, err, ctx.Err())
	}
	unmounted("a wrong password")

	// Without the password the command stays at its question.
	path, err := service.runner.LookPath("net")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	time.AfterFunc(3*time.Second, cancel)
	started := time.Now()
	_, err = service.runner.Run(ctx, command{name: path, interactive: true,
		args: []string{"use", args.LocalPoint, args.RemotePath, "*", "/user:" + args.Username, "/persistent:yes"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the command did not wait for a password until it was canceled (failure %T)", err)
	}
	if elapsed := time.Since(started); elapsed > 20*time.Second {
		t.Fatalf("the command ended %s after its start, and was canceled after 3 s", elapsed)
	}
	unmounted("a canceled command")
}
