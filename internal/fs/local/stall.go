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

// watchStallTimeout is shorter: a directory that cannot be watched is listed on a timer instead.
const watchStallTimeout = 10 * time.Second

// directoryReads lets one read per directory run at a time, so retries against a directory that does not answer wait
// for the blocked read instead of each holding one more system thread.
var directoryReads = readSlots{busy: map[string]chan struct{}{}}

type readSlots struct {
	mu   sync.Mutex
	busy map[string]chan struct{}
}

func (s *readSlots) take(ctx context.Context, dir string) error {
	for {
		s.mu.Lock()
		running, taken := s.busy[dir]
		if !taken {
			s.busy[dir] = make(chan struct{})
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *readSlots) release(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.busy[dir])
	delete(s.busy, dir)
}

// readDirectory runs read, which touches dir, once no other read of dir runs, and gives up with a *base.NoAnswerError
// after limit without progress. A read given up on keeps the directory taken until the system lets it go.
func readDirectory[T any](ctx context.Context, dir string, limit time.Duration, read func(ctx context.Context, advanced func()) (T, error)) (T, error) {
	return base.AwaitAnswer(ctx, limit, false, func(ctx context.Context, advanced func()) (T, error) {
		if err := directoryReads.take(ctx, dir); err != nil {
			var zero T
			return zero, err
		}
		defer directoryReads.release(dir)
		return read(ctx, advanced)
	})
}
