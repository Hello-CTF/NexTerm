package diagcapture

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

var callOK = ipc.CallResult{OK: true, ResultBytes: 4}

func newTestCallLog(t *testing.T) (*callLog, *bytes.Buffer, *time.Time, *int) {
	t.Helper()
	var out bytes.Buffer
	now := time.Unix(1_700_000_000, 0)
	dumps := 0
	logger := slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return newCallLog(logger, newIPCAggregator(), func() time.Time { return now }, func() { dumps++ }), &out, &now, &dumps
}

func TestACallThatHangsIsLoggedBeforeItEnds(t *testing.T) {
	calls, out, now, dumps := newTestCallLog(t)
	finish := calls.observe("sync_now", 2)
	advance := func(d time.Duration) string {
		out.Reset()
		*now = now.Add(d)
		calls.check()
		return out.String()
	}
	if got := advance(2 * time.Second); got != "" {
		t.Fatalf("too early: %s", got)
	}
	if got := advance(time.Second); !strings.Contains(got, `msg="ipc call still running" cmd=sync_now age_ms=3000`) || *dumps != 0 {
		t.Fatalf("after 3 s: %s, %d dumps", got, *dumps)
	}
	if got := advance(time.Second); got != "" {
		t.Fatalf("repeated: %s", got)
	}
	if got := advance(6 * time.Second); !strings.Contains(got, "age_ms=10000") || *dumps != 1 {
		t.Fatalf("after 10 s: %s, %d dumps", got, *dumps)
	}
	calls.observe("asset_list", 2) // hangs as well, within the same minute
	if advance(20 * time.Second); *dumps != 1 {
		t.Fatalf("%d dumps within a minute", *dumps)
	}
	var running bytes.Buffer
	calls.writeRunning(&running)
	if got := running.String(); got != "running_calls: 2\nrunning_call: sync_now 30000ms\nrunning_call: asset_list 20000ms\n" {
		t.Fatalf("running: %s", got)
	}
	out.Reset()
	finish(ipc.CallResult{Code: "timeout"})
	if got := out.String(); !strings.Contains(got, `msg="ipc call" cmd=sync_now elapsed_ms=30000 ok=false`) || !strings.Contains(got, "err_code=timeout") {
		t.Fatalf("end: %s", got)
	}
}

func TestKeystrokesAreCountedPerSecond(t *testing.T) {
	calls, out, now, _ := newTestCallLog(t)
	for range 50 {
		finish := calls.observe(keystrokeCommand, 10)
		*now = now.Add(time.Millisecond)
		finish(callOK)
	}
	calls.observe(probeCommand, 900)(callOK)
	if out.Len() != 0 {
		t.Fatalf("logged one by one: %s", out.String())
	}
	calls.check()
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "calls=50 args_bytes=500 slowest_ms=1 failed=0") {
		t.Fatalf("summary: %s", got)
	}
	out.Reset()
	slow := calls.observe(keystrokeCommand, 10)
	*now = now.Add(80 * time.Millisecond)
	slow(callOK)
	calls.observe(keystrokeCommand, 10)(ipc.CallResult{Code: "not_found"})
	if got := out.String(); !strings.Contains(got, "elapsed_ms=80") || !strings.Contains(got, "err_code=not_found") {
		t.Fatalf("slow and failed keystrokes need a line of their own: %s", got)
	}
	calls.check()
	out.Reset()
	calls.check()
	if out.Len() != 0 {
		t.Fatalf("a quiet second was logged: %s", out.String())
	}
	if commands := calls.totals.summary().Commands; len(commands) != 2 || commands[0].Cmd != keystrokeCommand || commands[0].Count != 52 {
		t.Fatalf("totals: %+v", commands)
	}
}

func TestACallThatNormallyTakesLongCausesNoDump(t *testing.T) {
	calls, out, now, dumps := newTestCallLog(t)
	calls.observe("fs_download", 2)
	*now = now.Add(20 * time.Second)
	calls.check()
	if got := out.String(); *dumps != 0 || !strings.Contains(got, "cmd=fs_download age_ms=20000 usually_long=true") {
		t.Fatalf("%d dumps, %s", *dumps, got)
	}
	var running bytes.Buffer
	calls.writeRunning(&running)
	if !strings.Contains(running.String(), "running_call: fs_download 20000ms usually_long\n") {
		t.Fatal(running.String())
	}
	calls.observe("asset_list", 2) // a real hang meanwhile
	*now = now.Add(20 * time.Second)
	if calls.check(); *dumps != 1 {
		t.Fatalf("%d dumps", *dumps)
	}
}

func TestLongCallsAreCommands(t *testing.T) {
	manifest, err := os.ReadFile("../../src/ipc/generated/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	for name := range longCalls {
		if !strings.Contains(string(manifest), `"`+name+`"`) {
			t.Errorf("%s is not a command", name)
		}
	}
}

func TestTheDumpOfAHangIsNamedAsItIsStored(t *testing.T) {
	s, _ := startQuiet(t, nil)
	s.dumpHang()
	dumps, _ := filepath.Glob(filepath.Join(s.Dir(), "goroutines", "goroutine-slowcall-*.txt"))
	log, _ := os.ReadFile(filepath.Join(s.Dir(), "app.debug.log"))
	if len(dumps) != 1 || !strings.Contains(string(log), "dump="+filepath.Base(dumps[0])) {
		t.Fatalf("%v\n%s", dumps, log)
	}
	// A dump that cannot be stored must not be announced.
	folder := filepath.Join(s.Dir(), "goroutines")
	if err := os.Rename(folder, folder+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(folder, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.dumpHang()
	if after, _ := os.ReadFile(filepath.Join(s.Dir(), "app.debug.log")); strings.Count(string(after), "goroutines dumped") != 1 {
		t.Fatalf("%s", after)
	}
}
