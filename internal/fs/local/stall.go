package local

import (
	"context"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// ReadStallTimeout is how long a directory may give no sign of life before a listing of it is given up. A read cannot
// be interrupted while the system holds it: on a dead network mount, or while macOS waits for the user to answer a
// privacy prompt.
const ReadStallTimeout = 20 * time.Second

// watchStallTimeout is shorter: a directory that cannot be watched is listed on a timer instead. It is a
// variable so tests can shorten it.
var watchStallTimeout = 10 * time.Second

// readStallTimeout is a variable so tests can shorten it.
var readStallTimeout = ReadStallTimeout

// directoryReads lets one read per directory run at a time, so retries against a directory that does not answer wait
// for the blocked read instead of each holding one more system thread.
var directoryReads = readSlots{busy: map[string]*readSlot{}}

// watchStarts does the same for starting to watch a directory. It is separate because a start can take long on a
// directory that lists at once: kqueue opens every entry.
var watchStarts = readSlots{busy: map[string]*readSlot{}}

type readSlots struct {
	mu   sync.Mutex
	busy map[string]*readSlot
}

type readSlot struct {
	done chan struct{}
	// waiting holds the progress reports of the reads waiting for this one: while it advances, the directory answers.
	waiting map[int]func()
	next    int
	// stalled is set once somebody gave up waiting for this read.
	stalled bool
}

func (s *readSlots) take(ctx context.Context, dir string, advanced func()) error {
	for {
		s.mu.Lock()
		running, taken := s.busy[dir]
		if !taken {
			s.busy[dir] = &readSlot{done: make(chan struct{}), waiting: map[int]func(){}}
			s.mu.Unlock()
			return nil
		}
		id := running.next
		running.next++
		running.waiting[id] = advanced
		s.mu.Unlock()
		select {
		case <-running.done:
			// The directory just answered, so the wait starts anew.
			advanced()
		case <-ctx.Done():
			s.mu.Lock()
			delete(running.waiting, id)
			s.mu.Unlock()
			return ctx.Err()
		}
	}
}

// markStalled notes that the read of dir that still runs was given up on.
func (s *readSlots) markStalled(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if running, ok := s.busy[dir]; ok {
		running.stalled = true
	}
}

// stalled reports whether a read of dir that was given up on still blocks.
func (s *readSlots) stalled(dir string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	running, ok := s.busy[dir]
	return ok && running.stalled
}

// advance passes the progress of the read of dir on to those waiting for it.
func (s *readSlots) advance(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, advanced := range s.busy[dir].waiting {
		advanced()
	}
}

func (s *readSlots) release(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.busy[dir].done)
	delete(s.busy, dir)
}

// readDirectory runs read, which touches dir, once no other read of dir in slots runs, and gives up with a
// *base.NoAnswerError after limit without progress. A read given up on keeps the directory taken until the system lets
// it go. progress is also called for a read this one waits for, while a lock is held, so it must not block; it can come
// once more after readDirectory returned.
func readDirectory[T any](ctx context.Context, slots *readSlots, dir string, limit time.Duration, progress func(), read func(ctx context.Context, advanced func()) (T, error)) (T, error) {
	return base.AwaitAnswer(ctx, limit, false, func(ctx context.Context, restart func()) (T, error) {
		advanced := func() {
			restart()
			if progress != nil {
				progress()
			}
		}
		if err := slots.take(ctx, dir, advanced); err != nil {
			var zero T
			return zero, err
		}
		defer slots.release(dir)
		return read(ctx, func() {
			advanced()
			slots.advance(dir)
		})
	})
}
