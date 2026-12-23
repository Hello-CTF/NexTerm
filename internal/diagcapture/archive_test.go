package diagcapture

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/logmask"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

func readArchive(t *testing.T, path string) map[string]string {
	t.Helper()
	archive, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	out := map[string]string{}
	for _, file := range archive.File {
		in, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(in)
		_ = in.Close()
		if err != nil {
			t.Fatalf("%s: %v", file.Name, err)
		}
		_, name, _ := strings.Cut(file.Name, "/")
		if _, twice := out[name]; twice {
			t.Fatalf("%s is in the archive twice", name)
		}
		out[name] = string(data)
	}
	return out
}

func startQuiet(t *testing.T, change func(*Options)) (*Session, func(string, ...any)) {
	t.Helper()
	paths, logger := newEnv(t)
	options := fastOptions()
	options.CPUFirst, options.CPULater, options.TraceFor = 0, 0, 0
	if change != nil {
		change(&options)
	}
	s, err := Start(context.Background(), paths, logger, Info{Mode: "test"}, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	return s, logger.Debug
}

func (s *Session) testPack(ctx context.Context) (Packed, error) {
	return Pack(ctx, platform.Paths{LogDir: filepath.Dir(filepath.Dir(s.dir))}, s.dir, Names{})
}

func TestPackingARunningCaptureIsConsistentAndItKeepsRecording(t *testing.T) {
	s, debug := startQuiet(t, nil)
	stop := make(chan struct{})
	var writers sync.WaitGroup
	for range 4 {
		writers.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				debug("steady", "i", i)
				RecordEvent("session://status", 10)
				_ = AppendFrontend([]byte(`{"kind":"window"}`))
				time.Sleep(100 * time.Microsecond)
			}
		})
	}
	debug("before the first archive")
	time.Sleep(60 * time.Millisecond)
	first, err := s.testPack(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !first.Recording || Active() != s {
		t.Fatalf("the capture ended: %+v", first)
	}
	files := readArchive(t, first.Path)
	close(stop)
	writers.Wait()

	for _, name := range []string{"meta.txt", "app.debug.log", IPCSummaryFile, statusFile, packedFile, "goroutines/goroutine-packed.txt",
		"profiles/heap-packed.pprof", "profiles/mutex-packed.pprof", FrontendFile, EventStatsFile} {
		if files[name] == "" {
			t.Errorf("%s is missing or empty", name)
		}
	}
	for name, content := range files {
		if strings.HasSuffix(name, ".jsonl") || name == "app.debug.log" {
			if !strings.HasSuffix(content, "\n") {
				t.Errorf("%s ends in the middle of a line", name)
			}
		}
		if strings.HasSuffix(name, ".jsonl") {
			lines := bufio.NewScanner(strings.NewReader(content))
			for lines.Scan() {
				if !json.Valid(lines.Bytes()) {
					t.Errorf("%s holds a broken line %q", name, lines.Text())
				}
			}
		}
	}
	if status := files[statusFile]; !strings.Contains(status, "state: recording") || strings.Contains(status, "end_utc") {
		t.Errorf("the status claims an end: %s", status)
	}

	debug("after the first archive")
	second, err := s.testPack(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	log := readArchive(t, second.Path)["app.debug.log"]
	if !strings.HasPrefix(log, files["app.debug.log"]) || !strings.Contains(log, "after the first archive") {
		t.Error("the second archive must hold the first one and what came after it")
	}
}

func TestPackingLeavesOutALineThatIsStillWritten(t *testing.T) {
	s, debug := startQuiet(t, nil)
	debug("whole line")
	if _, err := s.logFile.WriteString("time=half a li"); err != nil {
		t.Fatal(err)
	}
	packed, err := s.testPack(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	log := readArchive(t, packed.Path)["app.debug.log"]
	if !strings.HasSuffix(log, "\n") || !strings.Contains(log, "whole line") || strings.Contains(log, "half a li") {
		t.Fatalf("log: %q", log)
	}
}

func TestPackingLeavesOutAProfileThatIsStillWritten(t *testing.T) {
	s, _ := startQuiet(t, func(o *Options) { o.CPUFirst = time.Minute })
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(s.Dir(), "cpu-first.pprof"+partialSuffix)); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the CPU profile did not start")
		}
		time.Sleep(time.Millisecond)
	}
	packed, err := s.testPack(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	files := readArchive(t, packed.Path)
	for name := range files {
		if strings.HasPrefix(name, "cpu-first") {
			t.Errorf("half a profile was packed as %s", name)
		}
	}
	if !strings.Contains(files[packedFile], "left_out_unfinished: cpu-first.pprof") {
		t.Errorf("the archive does not say what is missing: %s", files[packedFile])
	}
	s.Stop()
	if _, err := os.Stat(filepath.Join(s.Dir(), "cpu-first.pprof")); err != nil {
		t.Errorf("packing disturbed the profile: %v", err)
	}
}

func TestTwoRequestsShareOneArchive(t *testing.T) {
	s, _ := startQuiet(t, nil)
	run := &packRun{done: make(chan struct{})}
	s.packMu.Lock()
	s.pack = run
	s.packMu.Unlock()
	second := make(chan Packed, 1)
	go func() {
		packed, _ := s.testPack(context.Background())
		second <- packed
	}()
	select {
	case <-second:
		t.Fatal("the second request did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	run.result = Packed{Path: "shared"}
	s.packMu.Lock()
	s.pack = nil
	s.packMu.Unlock()
	close(run.done)
	if packed := <-second; packed.Path != "shared" {
		t.Fatalf("got %+v", packed)
	}
}

func TestAFailedPackKeepsTheEarlierArchive(t *testing.T) {
	s, _ := startQuiet(t, nil)
	first, err := s.testPack(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(first.Path)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.testPack(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	after, err := os.ReadFile(first.Path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("the earlier archive changed: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(s.Dir()), "*.tmp")); len(leftovers) != 0 {
		t.Fatalf("left behind: %v", leftovers)
	}
	if Active() != s {
		t.Fatal("the capture ended")
	}
}

func TestPackingWhileTheCaptureStops(t *testing.T) {
	paths, logger := newEnv(t)
	s, err := Start(context.Background(), paths, logger, Info{Mode: "test"}, fastOptions())
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		s.Stop()
	}()
	for range 3 {
		packed, err := Pack(t.Context(), paths, s.Dir(), Names{})
		if err != nil {
			t.Fatal(err)
		}
		files := readArchive(t, packed.Path)
		if running := strings.Contains(files[statusFile], "state: recording"); running != packed.Recording || running != strings.Contains(files[packedFile], "recording_continues: true") {
			t.Fatalf("%+v\n%s\n%s", packed, files[statusFile], files[packedFile])
		}
	}
	<-stopped
	packed, err := Pack(t.Context(), paths, s.Dir(), Names{})
	if err != nil {
		t.Fatal(err)
	}
	if status := readArchive(t, packed.Path)[statusFile]; packed.Recording || !strings.Contains(status, "state: stopped") {
		t.Fatalf("%+v, %s", packed, status)
	}
}

// stopMidway stops the recording while the packer copies files.
type stopMidway struct {
	context.Context
	stop  func()
	after int
}

func (c *stopMidway) Err() error {
	if c.after--; c.after == 0 {
		c.stop()
	}
	return c.Context.Err()
}

// The recording is stopped after the archive was begun: the archive must not say that the recording goes on.
func TestStoppingWhileTheArchiveIsWritten(t *testing.T) {
	s, _ := startQuiet(t, nil)
	packed, err := s.testPack(&stopMidway{Context: t.Context(), stop: s.Stop, after: 4})
	if err != nil {
		t.Fatal(err)
	}
	files := readArchive(t, packed.Path)
	if packed.Recording || !strings.Contains(files[statusFile], "state: stopped") || !strings.Contains(files[packedFile], "recording_continues: false") {
		t.Fatalf("%+v\n%s\n%s", packed, files[statusFile], files[packedFile])
	}
	if files["goroutines/goroutine-final.txt"] == "" {
		t.Error("the final snapshots are missing")
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(s.Dir()), "*.tmp")); len(leftovers) != 0 {
		t.Errorf("left behind: %v", leftovers)
	}
}

func TestNamesThatCannotBeRead(t *testing.T) {
	s, _ := startQuiet(t, nil)
	first, err := s.testPack(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(first.Path)
	paths := platform.Paths{LogDir: filepath.Dir(filepath.Dir(s.dir))}
	host := []logmask.Name{{Kind: "host", Value: "my-laptop"}}
	incomplete := Names{Known: host, Incomplete: true}
	allowed := Names{Known: host, Incomplete: true, AllowIncomplete: true}
	for _, state := range []string{"running", "stopped"} {
		if state == "stopped" {
			s.Stop()
		}
		if _, err := Pack(t.Context(), paths, s.dir, incomplete); !errors.Is(err, ErrNamesIncomplete) {
			t.Fatalf("%s: %v", state, err)
		}
		if state == "running" {
			if after, _ := os.ReadFile(first.Path); string(after) != string(before) {
				t.Fatal("the earlier archive changed")
			}
		}
		packed, err := Pack(t.Context(), paths, s.dir, allowed)
		if err != nil || !packed.NamesMissing || !strings.Contains(readArchive(t, packed.Path)[packedFile], "names_not_masked: ") {
			t.Fatalf("%s: %+v, %v", state, packed, err)
		}
	}
}

// Names that a running recording has read before are enough.
func TestARunningRecordingRemembersItsNames(t *testing.T) {
	s, debug := startQuiet(t, nil)
	fail := true
	s.SetNameSource(func() ([]logmask.Name, error) {
		if fail {
			return nil, errors.New("busy")
		}
		return []logmask.Name{{Kind: "asset", Value: "My Zeus"}}, nil
	})
	if s.namesRead.Load() {
		t.Fatal("a failed read counts as read")
	}
	fail = false
	s.refreshNames()
	fail = true
	s.refreshNames()
	debug("gone", "error", "My Zeus is gone")
	packed, err := Pack(t.Context(), platform.Paths{LogDir: filepath.Dir(filepath.Dir(s.dir))}, s.dir, Names{Incomplete: true})
	if err != nil || packed.NamesMissing {
		t.Fatalf("%+v, %v", packed, err)
	}
	if log := readArchive(t, packed.Path)["app.debug.log"]; strings.Contains(log, "Zeus") || !strings.Contains(log, "is gone") {
		t.Fatal(log)
	}
}

func TestPackingMasksAnOlderCapture(t *testing.T) {
	paths, _ := newEnv(t)
	dir := filepath.Join(Root(paths), "20260101T000000Z")
	for name, content := range map[string]string{
		"meta.txt":                       "mode: desktop\nargs: --data-dir=/srv/payroll --db-dsn ***\n",
		"app.debug.log":                  "time=2026-01-01T00:00:01.000Z level=WARN msg=\"dial failed\" error=\"dial tcp 203.0.113.9:22: i/o timeout\" asset=\"My Zeus\"\ntime=2026-01-01T00:00:02.000Z level=WARN msg=cut error=\"dial tcp 203.0.11",
		"frontend-perf.jsonl":            `{"kind":"window","fps":60,"domChurn":[{"name":"/home/bob/payroll","value":3},{"name":"div.nx-pane","value":2}]}` + "\n",
		"goroutines/goroutine-0000.txt":  "goroutine 1 [running]:\n\t/home/bob/src/internal/session/tab.go:25 +0x1f\n",
		"notes of the user, payroll.txt": "payroll",
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	packed, err := Pack(t.Context(), paths, dir, Names{Known: []logmask.Name{{Kind: "asset", Value: "My Zeus"}}})
	if err != nil {
		t.Fatal(err)
	}
	files := readArchive(t, packed.Path)
	for name, content := range files {
		for _, secret := range []string{"203.0", "bob", "payroll", "Zeus"} {
			if strings.Contains(content, secret) || strings.Contains(name, secret) {
				t.Errorf("%s still holds %q: %s", name, secret, content)
			}
		}
	}
	for name, want := range map[string]string{
		"app.debug.log":                 `error="dial tcp <ip-100001>:22: i/o timeout" asset="<asset-100001>"`,
		"frontend-perf.jsonl":           `"div.nx-pane"`,
		"goroutines/goroutine-0000.txt": "/src/internal/session/tab.go:25",
		"meta.txt":                      "--db-dsn ***",
		packedFile:                      "left_out_unknown_files: 1",
	} {
		if !strings.Contains(files[name], want) {
			t.Errorf("%s lacks %q: %s", name, want, files[name])
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "app.debug.log")); !strings.Contains(string(raw), "203.0.113.9") {
		t.Error("packing changed the capture itself")
	}
}

func TestTheRecordingIsMasked(t *testing.T) {
	paths, logger := newEnv(t)
	options := fastOptions()
	options.HomeDir = "/Users/alice"
	s, err := Start(context.Background(), paths, logger, Info{Mode: "test", Args: []string{
		"--data-dir=/Users/alice/payroll", "--host", "buildhost", "--listen=:1", "nexterm://connect/buildhost?user=bob"}}, options)
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("moved", "dir", "/Users/alice/Library/Application Support/NexTerm")
	logger.Warn("dial failed", "error", "dial tcp 203.0.113.9:22: i/o timeout")
	named := false
	s.SetNameSource(func() ([]logmask.Name, error) {
		named = true
		return []logmask.Name{{Kind: "asset", Value: "zeus"}}, nil
	})
	if !named {
		t.Fatal("the names were not read")
	}
	logger.Warn("zeus is gone", "error", errors.New("asset zeus is gone"))
	s.Stop()
	log, _ := os.ReadFile(filepath.Join(s.Dir(), "app.debug.log"))
	meta, _ := os.ReadFile(filepath.Join(s.Dir(), "meta.txt"))
	for _, secret := range []string{"203.0.113.9", "alice", "payroll", "buildhost", "bob", "asset zeus"} {
		if strings.Contains(string(log)+string(meta), secret) {
			t.Errorf("the recording holds %q:\n%s\n%s", secret, log, meta)
		}
	}
	for _, want := range []string{`dir="~/Library/Application Support/NexTerm"`, "dial tcp <ip-1>:22: i/o timeout", "asset <asset-1> is gone"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
	if !strings.Contains(string(meta), "--listen=:1") {
		t.Errorf("meta: %s", meta)
	}
}

func TestACheckpointSurvivesAnUncleanEnd(t *testing.T) {
	s, _ := startQuiet(t, func(o *Options) { o.CheckpointEvery = time.Hour })
	finish := s.calls.observe("asset_list", 3)
	s.Checkpoint()
	status, err := os.ReadFile(filepath.Join(s.Dir(), statusFile))
	if err != nil || !strings.Contains(string(status), "state: recording") || !strings.Contains(string(status), "running_call: asset_list") {
		t.Fatalf("%v: %s", err, status)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), IPCSummaryFile)); err != nil {
		t.Fatal(err)
	}
	finish(callOK)
	s.StopWithin(10 * time.Second)
	s.Checkpoint() // must not undo the end
	status, _ = os.ReadFile(filepath.Join(s.Dir(), statusFile))
	if !strings.Contains(string(status), "state: stopped") || !strings.Contains(string(status), "reason: the app quit") {
		t.Fatalf("%s", status)
	}
}

func TestLeftoverTemporaryArchivesAreRemoved(t *testing.T) {
	paths, logger := newEnv(t)
	root := Root(paths)
	old := filepath.Join(root, "20260101T000000Z")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	leave := func(name string) string {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	mine, other := leave("20260101T000000Z.zip.123.tmp"), leave("20260102T000000Z.zip.456.tmp")
	finished := leave("20260103T000000Z.zip")
	if err := Delete(paths, old, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mine); !os.IsNotExist(err) {
		t.Errorf("deleting the capture left %s", mine)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("deleting one capture touched another: %v", err)
	}
	s, err := Start(context.Background(), paths, logger, Info{}, fastOptions())
	if err != nil {
		t.Fatal(err)
	}
	s.Stop()
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Errorf("a new capture left %s", other)
	}
	if _, err := os.Stat(finished); err != nil {
		t.Errorf("a finished archive was removed: %v", err)
	}
}

func TestCleanLabel(t *testing.T) {
	for _, keep := range []string{"terminal_list", "session://status", "stream:binary", "#root", "section.nx-card", "div.xterm", "div.xterm-rows", "helperProgress",
		"AppleWebKit/605.1.15 Version/18.1", "_other", "xterm", ""} {
		if got := CleanLabel(keep); got != keep {
			t.Errorf("%q became %q", keep, got)
		}
	}
	for _, drop := range []string{"/home/alice/prod", "prod.example.com", "203.0.113.9", "alice@example.com", "My Zeus", "生产库", strings.Repeat("a", 200)} {
		if got := CleanLabel(drop); got != otherName {
			t.Errorf("%q became %q", drop, got)
		}
	}
}
