package diagcapture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/logmask"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/version"
)

// Options tunes the capture schedule; tests inject short durations.
type Options struct {
	CPUFirst         time.Duration // length of the first CPU profile
	CPULaterAt       time.Duration // offset of the second CPU profile
	CPULater         time.Duration // length of the second CPU profile
	TraceFor         time.Duration // length of the execution trace
	GoroutineFast    time.Duration // goroutine snapshot interval during the fast window
	GoroutineFastFor time.Duration // length of the fast window
	GoroutineSlow    time.Duration // goroutine snapshot interval afterwards
	ProfileEvery     time.Duration // heap, allocs, mutex and block profiles
	ThinAfter        time.Duration // after this, goroutine and profile snapshots are ThinFactor times sparser
	ThinFactor       int           // keeps a long capture within MaxBytes; 0 or 1 never thins
	StatsEvery       time.Duration // runtime-stats.jsonl cadence
	CheckpointEvery  time.Duration // summary and status cadence
	MaxDuration      time.Duration // hard stop
	MaxBytes         int64         // soft folder cap; writes beyond it are dropped
	MutexFraction    int
	BlockRate        time.Duration
	Now              func() time.Time
	HomeDir          string // rewritten to ~ in the log and args; empty uses the current user's home
}

func DefaultOptions() Options {
	return Options{
		CPUFirst: 60 * time.Second, CPULaterAt: 5 * time.Minute, CPULater: 30 * time.Second,
		TraceFor:      20 * time.Second,
		GoroutineFast: 10 * time.Second, GoroutineFastFor: 2 * time.Minute, GoroutineSlow: time.Minute,
		ProfileEvery: time.Minute, StatsEvery: 5 * time.Second, CheckpointEvery: time.Minute,
		ThinAfter: 30 * time.Minute, ThinFactor: 10,
		MaxDuration: 24 * time.Hour, MaxBytes: 500 << 20,
		MutexFraction: 5, BlockRate: time.Millisecond,
	}
}

// Info describes the launch for meta.txt.
type Info struct {
	Mode   string   // desktop or server
	Source string   // marker, flag or env
	Args   []string // command-line arguments; environment is never recorded
}

// Session is a running capture. It is process-global (profilers are), so only one can be active.
type Session struct {
	dir    string
	opts   Options
	logger *slog.Logger
	start  time.Time

	cancel context.CancelFunc
	wg     sync.WaitGroup
	done   chan struct{}

	bytes    atomic.Int64
	capped   atomic.Bool
	stopOnce sync.Once

	feMu   sync.Mutex
	feSize int64

	prevMutex int
	detachTee func()
	logFile   *os.File
	statsFile *os.File
	eventFile *os.File
	events    *eventAggregator
	ipc       *ipcAggregator
	calls     *callLog

	masker     *logmask.Masker
	nameSource atomic.Pointer[func() ([]logmask.Name, error)]
	namesRead  atomic.Bool // the source returned a complete list at least once

	finishMu sync.Mutex // orders the last checkpoint before the final files
	finished bool
	stopping atomic.Bool

	packMu sync.Mutex
	pack   *packRun
}

var (
	activeMu sync.Mutex
	active   *Session
)

// Start consumes the arm marker first, so that a crash or an error below can never leave it sticky, then
// begins recording. A nil logger falls back to slog.Default.
func Start(ctx context.Context, paths platform.Paths, logger *applog.Logger, info Info, opts ...Options) (*Session, error) {
	markerErr := Disarm(paths)
	o := DefaultOptions()
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.HomeDir == "" {
		o.HomeDir = userHome()
	}
	if markerErr != nil {
		return nil, markerErr
	}
	activeMu.Lock()
	defer activeMu.Unlock()
	if active != nil {
		return nil, errors.New("a debug capture is already running")
	}
	root := Root(paths)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create capture folder: %w", err)
	}
	removeLeftovers(root, "")
	startTime := o.Now().UTC()
	dir, err := makeUniqueDir(root, startTime.Format("20060102T150405Z"))
	if err != nil {
		return nil, fmt.Errorf("create capture folder: %w", err)
	}
	slogger := slog.Default()
	if logger != nil && logger.Logger != nil {
		slogger = logger.Logger
	}
	s := &Session{dir: dir, opts: o, logger: slogger, start: time.Now(), done: make(chan struct{}), masker: logmask.New(logmask.Options{Home: o.HomeDir})}
	if err := s.writeMeta(startTime, info); err != nil {
		return nil, fmt.Errorf("write meta: %w", err)
	}
	if s.logFile, err = s.create("app.debug.log"); err != nil {
		return nil, err
	}
	if s.statsFile, err = s.create("runtime-stats.jsonl"); err != nil {
		_ = s.logFile.Close()
		return nil, err
	}
	if s.eventFile, err = s.create(EventStatsFile); err != nil {
		_ = s.logFile.Close()
		_ = s.statsFile.Close()
		return nil, err
	}
	s.events = newEventAggregator(s.eventFile, o.Now)
	s.ipc = newIPCAggregator()
	s.calls = newCallLog(slogger, s.ipc, time.Now, s.dumpHang)
	if logger != nil {
		s.detachTee = logger.AttachDebugTee(&capWriter{s: s, w: s.logFile}, s.masker)
	}
	if o.MutexFraction > 0 {
		s.prevMutex = runtime.SetMutexProfileFraction(o.MutexFraction)
	} else {
		s.prevMutex = -1
	}
	if o.BlockRate > 0 {
		runtime.SetBlockProfileRate(int(o.BlockRate.Nanoseconds()))
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	active = s
	eventSink.Store(s.events)
	ipc.SetCallObserver(s.calls.observe)
	store.SetSlowQueryCapture(true)
	s.spawn(runCtx)
	return s, nil
}

func makeUniqueDir(root, name string) (string, error) {
	for i := 0; i < 100; i++ {
		candidate := filepath.Join(root, name)
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d", candidate, i)
		}
		err := os.Mkdir(candidate, 0o700)
		if err == nil {
			return candidate, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("no free capture folder name")
}

// Dir is the capture folder.
func (s *Session) Dir() string { return s.dir }

// Done is closed once the capture has fully stopped (explicitly, by timeout, or by context cancellation).
func (s *Session) Done() <-chan struct{} { return s.done }

// Capped reports whether the size cap stopped further writes.
func (s *Session) Capped() bool { return s.capped.Load() }

// Active returns the running capture, if any.
func Active() *Session {
	activeMu.Lock()
	defer activeMu.Unlock()
	return active
}

func (s *Session) create(name string) (*os.File, error) {
	return os.OpenFile(filepath.Join(s.dir, name), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
}

func (s *Session) warn(msg string, err error) {
	s.logger.Warn("debug capture: "+msg, "error", err)
}

func (s *Session) writeMeta(start time.Time, info Info) error {
	var b strings.Builder
	fmt.Fprintf(&b, "app_version: %s\n", version.Version)
	fmt.Fprintf(&b, "mode: %s\n", info.Mode)
	fmt.Fprintf(&b, "os_arch: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&b, "go_version: %s\n", runtime.Version())
	fmt.Fprintf(&b, "gomaxprocs: %d\n", runtime.GOMAXPROCS(0))
	fmt.Fprintf(&b, "num_cpu: %d\n", runtime.NumCPU())
	fmt.Fprintf(&b, "start_utc: %s\n", start.Format(time.RFC3339))
	fmt.Fprintf(&b, "trigger: %s\n", info.Source)
	fmt.Fprintf(&b, "args: %s\n", strings.Join(sanitizeArgs(s.masker, info.Args), " "))
	o := s.opts
	fmt.Fprintf(&b, "settings: cpu_first=%s cpu_later_at=%s cpu_later=%s trace=%s goroutine_fast=%s/%s goroutine_slow=%s profile_every=%s thin_after=%s thin_factor=%d stats_every=%s max_duration=%s max_bytes=%d mutex_fraction=%d block_rate=%s\n",
		o.CPUFirst, o.CPULaterAt, o.CPULater, o.TraceFor, o.GoroutineFast, o.GoroutineFastFor, o.GoroutineSlow, o.ProfileEvery, o.ThinAfter, o.ThinFactor, o.StatsEvery, o.MaxDuration, o.MaxBytes, o.MutexFraction, o.BlockRate)
	b.WriteString(filesLegend)
	return os.WriteFile(filepath.Join(s.dir, "meta.txt"), []byte(b.String()), 0o600)
}

const filesLegend = `files:
  app.debug.log: debug-level application log (IPC calls are reduced to name, duration and sizes; slow database queries to duration, rows, table and operation)
  runtime-stats.jsonl: every stats interval, Go runtime plus process CPU, RSS, open file descriptors, GC pause and thread counts
  event-stats.jsonl: per stats window, count and bytes of events emitted to the web view per topic (stream:binary is terminal output)
  frontend-perf.jsonl: performance windows reported by the web view
  ipc-summary.json: rewritten every minute and at stop; per IPC command count, errors, total/p50/p95/max ms, byte totals and the slowest calls
  cpu-*.pprof, trace-first-20s.out, profiles/, goroutines/: Go profiles and goroutine dumps
  capture-status.txt: whether the recording ended, and how; rewritten every minute while it runs
privacy: arguments and results of calls, terminal content and typed text are never recorded. In the log, addresses,
  host and user names, paths, URLs, fingerprints and the names of your assets are replaced with placeholders such as
  <host-1>; one placeholder always means the same value within one recording, and the original values are not stored. Masking works with patterns and your asset list, so read app.debug.log before you share it.
  Share the packed archive, not the recording folder: the profiles in the folder hold the full path of the program,
  which can contain the account name, and only packing removes it.
`

// sanitizeArgs masks connection strings, private values and anything the log redactor recognises; the environment is
// never read.
func sanitizeArgs(masker *logmask.Masker, args []string) []string {
	out := make([]string, 0, len(args))
	previous := "" // flag that expects this argument as its value
	for _, arg := range args {
		name, value, hasValue := strings.Cut(arg, "=")
		isFlag := strings.HasPrefix(arg, "-")
		switch {
		case previous == "db-dsn":
			arg, previous = "***", ""
		case isFlag && hasValue:
			previous = ""
			if key := strings.TrimLeft(name, "-"); key == "db-dsn" {
				arg = name + "=***"
			} else {
				arg = name + "=" + masker.Attr(argKind(key), applog.RedactText(value))
			}
		case isFlag:
			previous = strings.TrimLeft(arg, "-")
		default:
			arg, previous = masker.Attr(argKind(previous), applog.RedactText(arg)), ""
		}
		out = append(out, applog.RedactText(arg))
	}
	return out
}

// argKind is what the last word of a flag says about its value: --data-dir holds a dir.
func argKind(flag string) string { return flag[strings.LastIndexByte(flag, '-')+1:] }

// capWriter drops writes once the folder cap is reached instead of failing the writer's owner.
type capWriter struct {
	s     *Session
	w     io.Writer
	force bool // the final snapshots are written even past the cap
}

func (c *capWriter) Write(p []byte) (int, error) {
	if !c.force && c.s.opts.MaxBytes > 0 && c.s.bytes.Load() >= c.s.opts.MaxBytes {
		c.s.capped.Store(true)
		return len(p), nil
	}
	n, err := c.w.Write(p)
	c.s.bytes.Add(int64(n))
	return n, err
}

func (s *Session) overCap() bool {
	if s.opts.MaxBytes > 0 && s.bytes.Load() >= s.opts.MaxBytes {
		s.capped.Store(true)
		return true
	}
	return false
}

func (s *Session) elapsed() time.Duration { return time.Since(s.start) }

func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (s *Session) spawn(ctx context.Context) {
	run := func(name string, fn func(context.Context)) {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				if r := recover(); r != nil {
					s.logger.Warn("debug capture: worker panicked", "worker", name, "panic", fmt.Sprint(r))
				}
			}()
			fn(ctx)
		}()
	}
	run("cpu", s.runCPU)
	run("trace", s.runTrace)
	run("goroutines", s.runGoroutines)
	run("profiles", s.runProfiles)
	run("stats", s.runStats)
	run("calls", s.runCalls)
	if s.opts.CheckpointEvery > 0 {
		run("checkpoint", func(ctx context.Context) {
			for s.Checkpoint(); sleep(ctx, s.opts.CheckpointEvery); {
				s.Checkpoint()
			}
		})
	}
	run("events", func(ctx context.Context) { s.runEventStats(ctx, s.events) })
	go func() {
		if sleep(ctx, s.opts.MaxDuration) {
			s.finish("max duration reached")
			return
		}
		// Parent context cancelled (app shutdown) or Stop called.
		s.finish("stopped")
	}()
}

func (s *Session) runCPU(ctx context.Context) {
	if s.opts.CPUFirst > 0 {
		s.cpuProfile(ctx, "cpu-first.pprof", s.opts.CPUFirst)
	}
	if s.opts.CPULater <= 0 {
		return
	}
	if !sleep(ctx, s.opts.CPULaterAt-s.elapsed()) {
		return
	}
	s.cpuProfile(ctx, "cpu-later.pprof", s.opts.CPULater)
}

func (s *Session) cpuProfile(ctx context.Context, name string, d time.Duration) {
	if s.overCap() {
		return
	}
	s.writePartial(name, func(w io.Writer) error {
		if err := pprof.StartCPUProfile(w); err != nil {
			return fmt.Errorf("another profiler may be running: %w", err)
		}
		sleep(ctx, d)
		pprof.StopCPUProfile()
		return nil
	}, false)
}

// writePartial gives a file its name once it is complete, so that packing a running capture never picks up half of one.
func (s *Session) writePartial(name string, write func(io.Writer) error, force bool) bool {
	path := filepath.Join(s.dir, name)
	f, err := os.OpenFile(path+partialSuffix, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		s.warn("create "+name, err)
		return false
	}
	err = write(&capWriter{s: s, w: f, force: force})
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(path+partialSuffix, path)
	}
	if err != nil {
		_ = os.Remove(path + partialSuffix)
		s.warn("write "+name, err)
	}
	return err == nil
}

func (s *Session) runTrace(ctx context.Context) {
	if s.opts.TraceFor <= 0 || s.overCap() {
		return
	}
	s.writePartial("trace-first-20s.out", func(w io.Writer) error {
		if err := trace.Start(w); err != nil {
			return fmt.Errorf("another trace may be running: %w", err)
		}
		sleep(ctx, s.opts.TraceFor)
		trace.Stop()
		return nil
	}, false)
}

// writeProfile saves one snapshot and reports whether it did; force writes it even past the size cap.
func (s *Session) writeProfile(sub, name, profile string, debug int, force bool) bool {
	if !force && s.overCap() {
		return false
	}
	p := pprof.Lookup(profile)
	if p == nil {
		return false
	}
	dir := filepath.Join(s.dir, sub)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.warn("create "+sub, err)
		return false
	}
	return s.writePartial(filepath.Join(sub, name), func(w io.Writer) error { return p.WriteTo(w, debug) }, force)
}

func stamp(d time.Duration) string { return fmt.Sprintf("%06ds", int64(d.Seconds())) }

// thinned stretches a snapshot interval once the capture has run past ThinAfter.
func (o Options) thinned(interval, elapsed time.Duration) time.Duration {
	if o.ThinFactor > 1 && o.ThinAfter > 0 && elapsed >= o.ThinAfter {
		return interval * time.Duration(o.ThinFactor)
	}
	return interval
}

func (s *Session) runGoroutines(ctx context.Context) {
	for n := 0; ; n++ {
		s.writeProfile("goroutines", fmt.Sprintf("goroutine-%04d-%s.txt", n, stamp(s.elapsed())), "goroutine", 2, false)
		interval := s.opts.thinned(s.opts.GoroutineSlow, s.elapsed())
		if s.elapsed() < s.opts.GoroutineFastFor {
			interval = s.opts.GoroutineFast
		}
		if interval <= 0 || !sleep(ctx, interval) {
			return
		}
	}
}

func (s *Session) runProfiles(ctx context.Context) {
	if s.opts.ProfileEvery <= 0 {
		return
	}
	for n := 0; sleep(ctx, s.opts.thinned(s.opts.ProfileEvery, s.elapsed())); n++ {
		s.snapshotProfiles(n, false)
	}
}

func (s *Session) snapshotProfiles(n int, force bool) {
	suffix := fmt.Sprintf("%04d-%s.pprof", n, stamp(s.elapsed()))
	for _, name := range []string{"heap", "allocs", "mutex", "block"} {
		s.writeProfile("profiles", name+"-"+suffix, name, 0, force)
	}
}

func (s *Session) runStats(ctx context.Context) {
	if s.opts.StatsEvery <= 0 {
		return
	}
	w := &capWriter{s: s, w: s.statsFile}
	enc := json.NewEncoder(w)
	var sampler processSampler
	for {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		line := sampler.fields(&m)
		line["t"] = time.Now().UTC().Format(time.RFC3339Nano)
		line["elapsedSec"] = int64(s.elapsed().Seconds())
		line["goroutines"] = runtime.NumGoroutine()
		line["heapAlloc"] = m.HeapAlloc
		line["gcCount"] = m.NumGC
		line["threads"] = threadCount() // OS threads created so far
		_ = enc.Encode(line)
		if !sleep(ctx, s.opts.StatsEvery) {
			return
		}
	}
}

func threadCount() int {
	if p := pprof.Lookup("threadcreate"); p != nil {
		return p.Count()
	}
	return 0
}

func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// StopWithin is Stop for a process that is about to end: it gives up waiting after limit. The last checkpoint then
// remains as the status.
func (s *Session) StopWithin(limit time.Duration) {
	go s.finish("the app quit")
	select {
	case <-s.done:
	case <-time.After(limit):
	}
}

// Stop ends the capture, waits for workers, restores process-wide profiler settings and writes the status file.
func (s *Session) Stop() {
	s.finish("stopped")
	<-s.done
}

func (s *Session) finish(reason string) {
	s.stopOnce.Do(func() {
		defer close(s.done)
		s.stopping.Store(true)
		s.cancel()
		s.wg.Wait()
		eventSink.Store(nil)
		ipc.SetCallObserver(nil)
		store.SetSlowQueryCapture(false)
		s.finishMu.Lock()
		s.finished = true
		s.finishMu.Unlock()
		s.calls.check()
		s.events.flush()
		if err := s.ipc.write(s.dir); err != nil {
			s.warn("write "+IPCSummaryFile, err)
		}
		if s.detachTee != nil {
			s.detachTee()
		}
		// A last snapshot shows the state at shutdown, which is what a hang report needs.
		s.writeProfile("goroutines", "goroutine-final.txt", "goroutine", 2, true)
		s.snapshotProfiles(9999, true)
		if s.prevMutex >= 0 {
			runtime.SetMutexProfileFraction(s.prevMutex)
		}
		if s.opts.BlockRate > 0 {
			runtime.SetBlockProfileRate(0)
		}
		if err := replaceFile(filepath.Join(s.dir, statusFile), s.statusText("stopped", reason, "end_utc")); err != nil {
			s.warn("write "+statusFile, err)
		}
		_ = s.logFile.Close()
		_ = s.statsFile.Close()
		_ = s.eventFile.Close()
		activeMu.Lock()
		if active == s {
			active = nil
		}
		activeMu.Unlock()
	})
}

// StartIfRequested starts a capture when the arm marker exists or force is set (flag or environment). It never
// fails the caller: errors are logged and nil is returned.
func StartIfRequested(ctx context.Context, paths platform.Paths, logger *applog.Logger, info Info, force bool) *Session {
	armed := IsArmed(paths)
	if !armed && !force {
		return nil
	}
	if armed {
		info.Source = "arm-marker"
	} else {
		info.Source = "flag-or-env"
	}
	session, err := Start(ctx, paths, logger, info)
	if err != nil {
		slog.Warn("debug capture could not start", "error", err)
		return nil
	}
	session.logger.Info("debug capture is active for this run only; profiles and debug logs are being saved", "dir", session.Dir())
	return session
}
