package diagcapture

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/logmask"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

const (
	packedFile = "packed.txt"
	// secondPassID starts the numbers of placeholders made while packing an older recording.
	secondPassID = 100001
	maxLineBytes = 4 << 20
)

// Packed describes a finished archive.
type Packed struct {
	Path      string
	Recording bool      // the capture is still running; the archive ends at At
	At        time.Time // everything up to this moment is included
}

type packRun struct {
	done   chan struct{}
	result Packed
	err    error
}

// Pack writes <root>/<name>.zip. Text files are masked on the way, so a recording made before masking existed can be
// packed safely as well. The capture that is still running keeps running: the archive holds everything up to the
// moment of the call. An earlier archive is replaced only when the new one is complete.
func Pack(ctx context.Context, paths platform.Paths, dir string, names []logmask.Name) (Packed, error) {
	src, err := ResolveCapture(paths, dir)
	if err != nil {
		return Packed{}, err
	}
	if session := Active(); session != nil && filepath.Clean(session.Dir()) == src {
		return session.packRunning(ctx, names)
	}
	masker := logmask.New(logmask.Options{Home: userHome(), FirstID: secondPassID})
	masker.SetNames(names)
	p := &packer{ctx: ctx, src: src, masker: masker}
	return p.write()
}

// packRunning lets a second request wait for the one in progress and share its result.
func (s *Session) packRunning(ctx context.Context, names []logmask.Name) (Packed, error) {
	for {
		s.packMu.Lock()
		run := s.pack
		if run == nil {
			run = &packRun{done: make(chan struct{})}
			s.pack = run
			s.packMu.Unlock()
			if names != nil {
				s.masker.SetNames(names)
			}
			run.err = errors.New("packing ended unexpectedly")
			defer func() {
				s.packMu.Lock()
				s.pack = nil
				s.packMu.Unlock()
				close(run.done)
			}()
			run.result, run.err = (&packer{ctx: ctx, src: s.dir, masker: s.masker, live: s}).write()
			return run.result, run.err
		}
		s.packMu.Unlock()
		select {
		case <-ctx.Done():
			return Packed{}, ctx.Err()
		case <-run.done:
		}
		// The other request was given up, not this one.
		if errors.Is(run.err, context.Canceled) && ctx.Err() == nil {
			continue
		}
		return run.result, run.err
	}
}

type packer struct {
	ctx    context.Context
	src    string
	masker *logmask.Masker
	live   *Session // nil for a capture that ended

	zip        *zip.Writer
	at         time.Time
	files      []packedEntry
	unfinished []string // still being written, or cut off by a crash
	skipped    int      // files the recording did not make
	failed     []string // extra snapshots that could not be taken
}

type packedEntry struct {
	name string // relative, with slashes
	size int64
	mod  time.Time
}

func (p *packer) write() (Packed, error) {
	target := p.src + ".zip"
	// A unique temp name keeps concurrent packs of the same capture from corrupting each other.
	out, err := os.CreateTemp(filepath.Dir(target), filepath.Base(target)+".*.tmp")
	if err != nil {
		return Packed{}, err
	}
	tmp := out.Name()
	p.zip = zip.NewWriter(out)
	err = p.fill()
	if closeErr := p.zip.Close(); err == nil {
		err = closeErr
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = p.ctx.Err()
	}
	if err == nil {
		err = os.Rename(tmp, target)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return Packed{}, err
	}
	return Packed{Path: target, Recording: p.live != nil, At: p.at}, nil
}

func (p *packer) fill() error {
	if p.live != nil {
		p.live.events.flush()
	}
	p.at = time.Now()
	if err := p.list(); err != nil {
		return err
	}
	for _, file := range p.files {
		if err := p.copyFile(file); err != nil {
			return fmt.Errorf("%s: %w", file.name, err)
		}
	}
	if p.live != nil {
		if err := p.addLiveState(); err != nil {
			return err
		}
	}
	return p.add(packedFile, []byte(p.summary()))
}

// list fixes what goes into the archive and how much of it: writers go on appending meanwhile.
func (p *packer) list() error {
	return filepath.WalkDir(p.src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && path != p.src {
				return nil // a partial file that was just completed under its real name
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(p.src, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		switch {
		case strings.HasSuffix(name, partialSuffix):
			p.unfinished = append(p.unfinished, strings.TrimSuffix(name, partialSuffix))
			return nil
		case strings.HasPrefix(d.Name(), "."):
			return nil // the temporary file of a status update
		case !d.Type().IsRegular() || !ownFile.MatchString(name):
			p.skipped++
			return nil
		case p.live != nil && (name == statusFile || name == IPCSummaryFile):
			return nil // written from the current state below
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		p.files = append(p.files, packedEntry{name: name, size: info.Size(), mod: info.ModTime()})
		return nil
	})
}

// ownFile matches what a recording writes. Nothing else that lies in the folder is packed.
var ownFile = regexp.MustCompile(`^(?:(?:meta|capture-status)\.txt|app\.debug\.log|(?:runtime-stats|event-stats|frontend-perf)\.jsonl|ipc-summary\.json|[\w-]+\.(?:pprof|out)|goroutines/[\w-]+\.txt|profiles/[\w-]+\.pprof)$`)

func (p *packer) create(name string, mod time.Time) (io.Writer, error) {
	return p.zip.CreateHeader(&zip.FileHeader{Name: filepath.Base(p.src) + "/" + name, Method: zip.Deflate, Modified: mod})
}

func (p *packer) add(name string, data []byte) error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	w, err := p.create(name, p.at)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func (p *packer) copyFile(file packedEntry) error {
	f, err := os.Open(filepath.Join(p.src, filepath.FromSlash(file.name)))
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := p.create(file.name, file.mod)
	if err != nil {
		return err
	}
	in := &contextReader{ctx: p.ctx, r: io.LimitReader(f, file.size)}
	mask := p.maskFor(file.name)
	if mask == nil {
		_, err = io.Copy(w, in)
		return err
	}
	return p.copyLines(w, in, mask)
}

func (p *packer) copyLines(w io.Writer, in io.Reader, mask func(string) string) error {
	reader := bufio.NewReaderSize(in, 64<<10)
	for {
		line, err := readLine(reader)
		if err != nil && err != io.EOF {
			return err
		}
		ended := strings.HasSuffix(line, "\n")
		// The last line of a running capture may be half written.
		if line != "" && (ended || p.live == nil) {
			masked := mask(strings.TrimSuffix(line, "\n"))
			if ended {
				masked += "\n"
			}
			if _, err := io.WriteString(w, masked); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
	}
}

// readLine returns a line with its newline. The rest of a line beyond maxLineBytes is left out.
func readLine(reader *bufio.Reader) (string, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		if len(line)+len(part) <= maxLineBytes {
			line = append(line, part...)
		} else if err == nil {
			line = append(line, '\n')
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return string(line), err
	}
}

func (p *packer) maskFor(name string) func(string) string {
	switch {
	case name == "app.debug.log":
		return p.masker.LogLine
	case name == "meta.txt":
		return func(line string) string {
			args, ok := strings.CutPrefix(line, "args: ")
			if !ok {
				return line
			}
			return "args: " + strings.Join(sanitizeArgs(p.masker, strings.Fields(args)), " ")
		}
	case strings.HasPrefix(name, "goroutines/"):
		return p.masker.Code
	case strings.HasSuffix(name, ".jsonl"):
		return cleanJSONLine
	}
	return nil // numbers, command names and Go profiles
}

// cleanJSONLine drops every name in a statistics line that is not one of the app's own labels. Earlier versions
// accepted any printable text from the web view.
func cleanJSONLine(line string) string {
	if strings.TrimSpace(line) == "" {
		return line
	}
	var value any
	decoder := json.NewDecoder(strings.NewReader(line))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return "{}"
	}
	changed := false
	value = cleanJSON(value, &changed)
	if !changed {
		return line
	}
	out, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(out)
}

func cleanJSON(value any, changed *bool) any {
	switch v := value.(type) {
	case string:
		if !knownLabel(v) {
			*changed = true
			return otherName
		}
	case []any:
		for i := range v {
			v[i] = cleanJSON(v[i], changed)
		}
	case map[string]any:
		for key, item := range v {
			item = cleanJSON(item, changed)
			if !knownLabel(key) {
				*changed = true
				delete(v, key)
				key = otherName
			}
			v[key] = item
		}
	}
	return value
}

var (
	ownLabel = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9-]*://[A-Za-z0-9_:/-]+|#?[A-Za-z_][A-Za-z0-9_:-]*|[a-z0-9]+\.(?:nx-|xterm)[A-Za-z0-9_-]*|\d{4}-\d\d-\d\dT[\d:.]+Z?)$`)
	engine   = regexp.MustCompile(`^(?:[A-Za-z]+/[\d.]+(?: |$))+$`)
)

const maxLabelLen = 96

func knownLabel(value string) bool {
	return value == "" || len(value) <= maxLabelLen && (ownLabel.MatchString(value) || engine.MatchString(value))
}

// CleanLabel returns value when it is a label of the app (a command, an event topic, a store key, an element of the
// page or a browser engine), and a neutral word otherwise: a label is the only text the web view can send.
func CleanLabel(value string) string {
	if knownLabel(value) {
		return value
	}
	return otherName
}

// addLiveState adds what a capture writes only when it ends, taken now.
func (p *packer) addLiveState() error {
	s := p.live
	summary, err := json.MarshalIndent(s.ipc.summary(), "", "  ")
	if err != nil {
		return err
	}
	if err := p.add(IPCSummaryFile, summary); err != nil {
		return err
	}
	for _, snapshot := range []struct {
		name, profile string
		debug         int
	}{
		{"goroutines/goroutine-packed.txt", "goroutine", 2},
		{"profiles/heap-packed.pprof", "heap", 0},
		{"profiles/allocs-packed.pprof", "allocs", 0},
		{"profiles/mutex-packed.pprof", "mutex", 0},
		{"profiles/block-packed.pprof", "block", 0},
	} {
		// Into memory first: a snapshot that fails is noted, a write that fails ends the packing.
		var data bytes.Buffer
		profile := pprof.Lookup(snapshot.profile)
		if profile == nil || profile.WriteTo(&data, snapshot.debug) != nil {
			p.failed = append(p.failed, snapshot.profile)
			continue
		}
		content := data.Bytes()
		if snapshot.debug > 0 {
			content = []byte(p.masker.Code(data.String()))
		}
		if err := p.add(snapshot.name, content); err != nil {
			return err
		}
	}
	return p.add(statusFile, []byte(s.statusText("recording", "", "packed_utc")))
}

func (p *packer) summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "packed_utc: %s\n", p.at.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "utc_offset: %s\n", p.at.Format("-07:00"))
	fmt.Fprintf(&b, "recording_continues: %t\n", p.live != nil)
	b.WriteString("masked: yes; <host-1> and the like stand for private values, the same one always for the same value\n")
	if len(p.unfinished) > 0 {
		fmt.Fprintf(&b, "left_out_unfinished: %s\n", strings.Join(p.unfinished, ", "))
	}
	if len(p.failed) > 0 {
		fmt.Fprintf(&b, "snapshots_failed: %s\n", strings.Join(p.failed, ", "))
	}
	if p.skipped > 0 {
		fmt.Fprintf(&b, "left_out_unknown_files: %d\n", p.skipped)
	}
	return b.String()
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
