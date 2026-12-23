package diagcapture

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

const (
	callCheckEvery = time.Second
	// slowKeystroke logs one terminal_write on its own; the others are counted per second.
	slowKeystroke = 50 * time.Millisecond
	// hangDumpAfter is the age at which a call that has not returned is worth a dump of all goroutines.
	hangDumpAfter = 10 * time.Second
	hangDumpEvery = time.Minute
	maxRunning    = 4096

	keystrokeCommand = "terminal_write"
	probeCommand     = "diagnostics_report_frontend" // the recording's own traffic
)

// callAges are the ages at which a call that is still running is logged. The log otherwise shows a call only when it
// ends, so a hang would leave no trace of what hangs.
var callAges = []time.Duration{3 * time.Second, 10 * time.Second, 30 * time.Second, time.Minute}

type runningCall struct {
	command string
	start   time.Time
	noted   int // how many of callAges were logged
}

type keystrokes struct {
	count, bytes, failed int
	slowest              time.Duration
}

// callLog follows IPC calls: names, sizes and times only.
type callLog struct {
	logger *slog.Logger
	totals *ipcAggregator
	now    func() time.Time
	dump   func()

	mu       sync.Mutex
	next     uint64
	running  map[uint64]*runningCall
	keys     keystrokes
	lastDump time.Time
}

func newCallLog(logger *slog.Logger, totals *ipcAggregator, now func() time.Time, dump func()) *callLog {
	return &callLog{logger: logger, totals: totals, now: now, dump: dump, running: make(map[uint64]*runningCall)}
}

func (l *callLog) observe(command string, argsBytes int) func(ipc.CallResult) {
	start := l.now()
	l.mu.Lock()
	id := l.next
	l.next++
	if len(l.running) < maxRunning {
		l.running[id] = &runningCall{command: command, start: start}
	}
	l.mu.Unlock()
	return func(result ipc.CallResult) { l.finished(id, command, argsBytes, start, result) }
}

func (l *callLog) finished(id uint64, command string, argsBytes int, start time.Time, result ipc.CallResult) {
	now := l.now()
	elapsed := now.Sub(start)
	l.mu.Lock()
	delete(l.running, id)
	quiet := command == keystrokeCommand && result.OK && elapsed < slowKeystroke
	if command == keystrokeCommand {
		l.keys.count++
		l.keys.bytes += argsBytes
		l.keys.slowest = max(l.keys.slowest, elapsed)
		if !result.OK {
			l.keys.failed++
		}
	}
	l.mu.Unlock()
	l.totals.add(ipcCall{cmd: command, elapsedMs: elapsed.Milliseconds(), ok: result.OK, argsBytes: argsBytes, resultLen: result.ResultBytes, at: now})
	if quiet || command == probeCommand && result.OK {
		return
	}
	attrs := []any{"cmd", command, "elapsed_ms", elapsed.Milliseconds(), "ok", result.OK, "args_bytes", argsBytes, "result_bytes", result.ResultBytes}
	if !result.OK {
		attrs = append(attrs, "err_code", result.Code)
	}
	l.logger.Debug("ipc call", attrs...)
}

// check runs once a second: it writes the keystroke count and reports calls that have not returned.
func (l *callLog) check() {
	now := l.now()
	type late struct {
		command string
		age     time.Duration
	}
	var overdue []late
	dump := false
	l.mu.Lock()
	keys := l.keys
	l.keys = keystrokes{}
	for _, call := range l.running {
		age := now.Sub(call.start)
		noted := call.noted
		for call.noted < len(callAges) && age >= callAges[call.noted] {
			call.noted++
		}
		if call.noted == noted {
			continue
		}
		overdue = append(overdue, late{call.command, age})
		if !longCalls[call.command] && age >= hangDumpAfter && callAges[noted] <= hangDumpAfter && (l.lastDump.IsZero() || now.Sub(l.lastDump) >= hangDumpEvery) {
			dump = true
		}
	}
	if dump {
		l.lastDump = now
	}
	l.mu.Unlock()

	if keys.count > 0 {
		l.logger.Debug("terminal input", "cmd", keystrokeCommand, "calls", keys.count, "args_bytes", keys.bytes, "slowest_ms", keys.slowest.Milliseconds(), "failed", keys.failed)
	}
	sort.Slice(overdue, func(i, j int) bool { return overdue[i].age > overdue[j].age })
	for _, call := range overdue {
		attrs := []any{"cmd", call.command, "age_ms", call.age.Milliseconds()}
		if longCalls[call.command] {
			attrs = append(attrs, "usually_long", true)
		}
		l.logger.Debug("ipc call still running", attrs...)
	}
	if dump {
		l.dump()
	}
}

// writeRunning lists the calls that have not returned, oldest first.
func (l *callLog) writeRunning(w io.Writer) {
	now := l.now()
	l.mu.Lock()
	calls := make([]runningCall, 0, len(l.running))
	for _, call := range l.running {
		calls = append(calls, *call)
	}
	l.mu.Unlock()
	sort.Slice(calls, func(i, j int) bool { return calls[i].start.Before(calls[j].start) })
	fmt.Fprintf(w, "running_calls: %d\n", len(calls))
	for _, call := range calls {
		note := ""
		if longCalls[call.command] {
			note = " usually_long"
		}
		fmt.Fprintf(w, "running_call: %s %dms%s\n", call.command, now.Sub(call.start).Milliseconds(), note)
	}
}

func (s *Session) runCalls(ctx context.Context) {
	for sleep(ctx, callCheckEvery) {
		s.calls.check()
	}
}

func (s *Session) dumpHang() {
	name := fmt.Sprintf("goroutine-slowcall-%s.txt", stamp(s.elapsed()))
	if s.writeProfile("goroutines", name, "goroutine", 2, false) {
		s.logger.Debug("goroutines dumped because a call has not returned", "dump", name)
	}
}
