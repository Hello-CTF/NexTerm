package diagcapture

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/atomicfile"
	"github.com/Hello-CTF/NexTerm/internal/logmask"
)

const (
	statusFile = "capture-status.txt"
	// partialSuffix marks a file that is still being written; it is not readable before it is complete.
	partialSuffix = ".partial"
)

// statusText describes the recording. A recording that was cut off by a crash keeps saying "recording" with the time
// of its last checkpoint.
func (s *Session) statusText(state, reason, timeKey string) string {
	now := time.Now()
	var b strings.Builder
	fmt.Fprintf(&b, "state: %s\n", state)
	fmt.Fprintf(&b, "%s: %s\n", timeKey, now.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "utc_offset: %s\n", now.Format("-07:00"))
	fmt.Fprintf(&b, "elapsed: %s\n", s.elapsed().Round(time.Second))
	if reason != "" {
		fmt.Fprintf(&b, "reason: %s\n", reason)
	}
	fmt.Fprintf(&b, "bytes_written: %d\nsize_cap_bytes: %d\nsize_cap_reached: %t\n", s.bytes.Load(), s.opts.MaxBytes, s.capped.Load())
	if s.capped.Load() {
		b.WriteString("note: size cap reached; later log lines and snapshots were not recorded, except the final snapshots\n")
	}
	if state == "recording" {
		b.WriteString("note: the recording had not ended when this was written; what happened later is not included\n")
	}
	s.calls.writeRunning(&b)
	return b.String()
}

func replaceFile(path, text string) error {
	return atomicfile.Write(path, 0o600, func(w io.Writer) error {
		_, err := io.WriteString(w, text)
		return err
	})
}

// Checkpoint writes the summary and the status now, so that they exist even if the process ends without a chance to
// finish: a crash, a kill, or a phone that never resumes the app.
func (s *Session) Checkpoint() {
	s.finishMu.Lock()
	defer s.finishMu.Unlock()
	if s.finished {
		return
	}
	s.refreshNames()
	s.events.flush()
	if err := s.ipc.write(s.dir); err != nil {
		s.warn("write "+IPCSummaryFile, err)
	}
	if err := replaceFile(filepath.Join(s.dir, statusFile), s.statusText("recording", "", "checkpoint_utc")); err != nil {
		s.warn("write "+statusFile, err)
	}
}

// SetNameSource tells the recording how to learn the names it must mask. The source runs on the recording's own
// goroutines, never while a log line is written. With an error the names it returns are used only until a complete
// list was read once.
func (s *Session) SetNameSource(source func() ([]logmask.Name, error)) {
	s.nameSource.Store(&source)
	s.refreshNames()
}

func (s *Session) refreshNames() {
	source := s.nameSource.Load()
	if source == nil {
		return
	}
	defer func() {
		if recover() != nil {
			s.logger.Warn("debug capture: the names to mask could not be read")
		}
	}()
	names, err := (*source)()
	if err != nil {
		if !s.namesRead.Load() {
			s.masker.SetNames(names)
		}
		return
	}
	s.masker.SetNames(names)
	s.namesRead.Store(true)
}

// removeLeftovers deletes temporary archives of the captures whose name starts with prefix. A crash or a full disk
// leaves them behind, each as large as the archive itself.
func removeLeftovers(root, prefix string) {
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && strings.HasPrefix(name, prefix) && strings.Contains(name, ".zip.") && strings.HasSuffix(name, ".tmp") {
			_ = os.Remove(filepath.Join(root, name))
		}
	}
}
