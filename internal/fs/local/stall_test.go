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
		_, err := readDirectory(t.Context(), dir, 30*time.Millisecond, blocked)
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

func TestWatchOfABlockedDirectoryHoldsUpNeitherTheOthersNorClose(t *testing.T) {
	open, stuck := t.TempDir(), t.TempDir()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	notify, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	events := make(chan base.WatchEvent, 16)
	blocked := make(chan struct{})
	w := &dirWatch{
		notify: notify, sink: func(event base.WatchEvent) { events <- event }, ctx: ctx, cancel: cancel,
		stat: func(dir string) (os.FileInfo, error) {
			if dir == filepath.Clean(stuck) {
				close(blocked)
				<-release
			}
			return os.Stat(dir)
		},
		dirs: map[string][]string{}, pending: map[string]map[string]struct{}{}, finished: make(chan struct{}),
	}
	go w.run(ctx, nil)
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
