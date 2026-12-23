package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func TestBlockedDirectoryHoldsOneReadAndRecovers(t *testing.T) {
	dir := t.TempDir()
	release := make(chan struct{})
	reads := make(chan struct{}, 8)
	blocked := func(context.Context, func()) (int, error) {
		reads <- struct{}{}
		<-release
		return 1, nil
	}
	for range 4 {
		_, err := readDirectory(t.Context(), &directoryReads, dir, 30*time.Millisecond, nil, blocked)
		var noAnswer *base.NoAnswerError
		if !errors.As(err, &noAnswer) {
			t.Fatalf("read = %v, want a NoAnswerError", err)
		}
	}
	if len(reads) != 1 {
		t.Fatalf("%d reads are blocked on one directory, want 1", len(reads))
	}
	close(release)
	if entries, err := New().List(t.Context(), dir); err != nil || len(entries) != 0 {
		t.Fatalf("List after the directory answered = %v, %v", entries, err)
	}
}

func TestWaitingReadLastsWhileTheRunningOneAdvances(t *testing.T) {
	const limit = 600 * time.Millisecond
	dir := t.TempDir()
	started := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := readDirectory(t.Context(), &directoryReads, dir, limit, nil, func(_ context.Context, advanced func()) (int, error) {
			close(started)
			for range 8 {
				time.Sleep(limit / 4)
				advanced()
			}
			return 0, nil
		})
		first <- err
	}()
	<-started
	if _, err := readDirectory(t.Context(), &directoryReads, dir, limit, nil, func(context.Context, func()) (int, error) { return 0, nil }); err != nil {
		t.Fatalf("a read waiting for one that advances = %v", err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

func TestListReadsEveryBatch(t *testing.T) {
	dir := t.TempDir()
	for index := range readBatch + 5 {
		if err := os.WriteFile(filepath.Join(dir, time.Duration(index).String()), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	steps := 0
	entries, err := New().ListProgress(t.Context(), dir, func() { steps++ })
	if err != nil || len(entries) != readBatch+5 || steps < len(entries) {
		t.Fatalf("listed %d entries in %d steps, %v", len(entries), steps, err)
	}
}

// stuckWatch is a watch for which looking at the directory stuck blocks until release is closed.
func stuckWatch(t *testing.T, stuck string, blocked, release chan struct{}) (*dirWatch, chan base.WatchEvent) {
	t.Helper()
	notify, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	events := make(chan base.WatchEvent, 16)
	return &dirWatch{
		notify: notify, sink: func(event base.WatchEvent) { events <- event }, ctx: ctx, cancel: cancel,
		stat: func(dir string) (os.FileInfo, error) {
			if dir == filepath.Clean(stuck) {
				close(blocked)
				<-release
			}
			return os.Stat(dir)
		},
		dirs: map[string][]string{}, pending: map[string]map[string]struct{}{}, finished: make(chan struct{}),
	}, events
}

func TestWatchGivesUpOnABlockedDirectory(t *testing.T) {
	limit := watchStallTimeout
	watchStallTimeout = 30 * time.Millisecond
	t.Cleanup(func() { watchStallTimeout = limit })
	stuck := t.TempDir()
	blocked, release := make(chan struct{}), make(chan struct{})
	w, events := stuckWatch(t, stuck, blocked, release)
	go w.run(w.ctx, nil)
	defer w.Close()
	set := make(chan error, 1)
	go func() { set <- w.Set([]string{stuck}) }()
	select {
	case err := <-set:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("Set waits for a blocked directory")
	}
	if event := <-events; !event.Unwatchable || event.Dir != stuck || event.Reason == "" {
		t.Fatalf("event = %+v, want the directory refused with a reason", event)
	}
	// Asked again while the start still blocks, it is refused without waiting: the stuck stat would panic if repeated.
	watchStallTimeout = time.Hour
	if err := w.Set(nil); err != nil {
		t.Fatal(err)
	}
	go func() { _ = w.Set([]string{stuck}) }()
	select {
	case event := <-events:
		if !event.Unwatchable {
			t.Fatalf("event = %+v, want the directory refused again", event)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("Set waits again for a directory known to block")
	}
	// The read given up on must not leave a watch behind once the directory answers.
	close(release)
	_, _ = readDirectory(t.Context(), &watchStarts, filepath.Clean(stuck), 5*time.Second, nil, func(context.Context, func()) (int, error) { return 0, nil })
	if left := w.notify.WatchList(); len(left) != 0 {
		t.Fatalf("still watching %v", left)
	}
}

func TestWatchOfABlockedDirectoryHoldsUpNeitherTheOthersNorClose(t *testing.T) {
	open, stuck := t.TempDir(), t.TempDir()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	blocked := make(chan struct{})
	w, events := stuckWatch(t, stuck, blocked, release)
	go w.run(w.ctx, nil)
	set := make(chan error, 1)
	go func() { set <- w.Set([]string{stuck, open}) }()
	<-blocked
	// Written again until seen: the watch of the open directory starts at its own time.
	deadline := time.After(5 * time.Second)
	for seen := false; !seen; {
		if err := os.WriteFile(filepath.Join(open, "a"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case event := <-events:
			seen = event.Dir == open
		case <-time.After(300 * time.Millisecond):
		case <-deadline:
			t.Fatal("a blocked directory holds up the changes of another")
		}
	}
	closed := make(chan struct{})
	go func() {
		_ = w.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waits for a blocked directory")
	}
	if err := <-set; err == nil {
		t.Fatal("Set on a closed watch reported success")
	}
}

// kqueue opens every entry to watch a directory, which can take long where listing it does not.
func TestListingDoesNotWaitForAWatchToStart(t *testing.T) {
	limit := readStallTimeout
	readStallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { readStallTimeout = limit })
	dir := t.TempDir()
	blocked, release := make(chan struct{}), make(chan struct{})
	w, _ := stuckWatch(t, dir, blocked, release)
	go w.run(w.ctx, nil)
	defer w.Close()
	set := make(chan error, 1)
	go func() { set <- w.Set([]string{dir}) }()
	<-blocked
	_, err := New().List(t.Context(), dir)
	close(release)
	if err != nil {
		t.Fatalf("List while the watch starts = %v", err)
	}
	if err := <-set; err != nil {
		t.Fatal(err)
	}
}

func TestWatchClosedDuringItsStartDoesNotMarkTheDirectory(t *testing.T) {
	dir := t.TempDir()
	blocked, release := make(chan struct{}), make(chan struct{})
	closed, _ := stuckWatch(t, dir, blocked, release)
	go closed.run(closed.ctx, nil)
	set := make(chan struct{})
	go func() {
		_ = closed.Set([]string{dir})
		close(set)
	}()
	<-blocked
	_ = closed.Close()
	<-set
	if watchStarts.stalled(dir) {
		t.Error("a watch closed during its start marked the directory as not answering")
	}
	close(release)
}
