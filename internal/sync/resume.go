package sync

import (
	"context"
	"errors"
	stdsync "sync"
	"sync/atomic"
	"time"
)

const (
	// suspendedAfter is how long the app may be in the background before its connections are taken for dead.
	suspendedAfter = 10 * time.Second
	// defaultResumeGrace lets a round that is still moving data finish after a resume.
	defaultResumeGrace = 3 * time.Second
)

// errInterrupted ends requests that a suspend or a network change left waiting on a dead connection. It is not a
// failed round: the next one starts at once.
var errInterrupted = errors.New("sync interrupted by a resume")

func interrupted(ctx context.Context) bool { return errors.Is(context.Cause(ctx), errInterrupted) }

type progressKey struct{}

// noteProgress counts data moved by the requests of the operation ctx belongs to, so a resume can tell a live round
// from a stuck one.
func noteProgress(ctx context.Context) {
	if progress, ok := ctx.Value(progressKey{}).(*atomic.Int64); ok {
		progress.Add(1)
	}
}

// interruptible hands out the context of one running operation that Resume can end.
type interruptible struct {
	mu       stdsync.Mutex
	run      int64
	cancel   context.CancelCauseFunc
	progress *atomic.Int64
}

func (i *interruptible) begin(ctx context.Context) (context.Context, func()) {
	progress := new(atomic.Int64)
	runCtx, cancel := context.WithCancelCause(context.WithValue(ctx, progressKey{}, progress))
	i.mu.Lock()
	i.run++
	run := i.run
	i.cancel, i.progress = cancel, progress
	i.mu.Unlock()
	return runCtx, func() {
		i.mu.Lock()
		if i.run == run {
			i.cancel = nil
		}
		i.mu.Unlock()
		cancel(nil)
	}
}

// running names the operation in progress, or 0, and tells how much it has moved so far.
func (i *interruptible) running() (run, moved int64) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.cancel == nil {
		return 0, 0
	}
	return i.run, i.progress.Load()
}

// interrupt ends the operation named run, or the current one when run is 0.
func (i *interruptible) interrupt(run int64) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.cancel == nil || run != 0 && run != i.run {
		return false
	}
	i.cancel(errInterrupted)
	i.cancel = nil
	return true
}

// WakeRequest starts a round. User is set when the user asked for it, not when the app came back.
type WakeRequest struct {
	User bool `json:"user,omitempty"`
}

type userRoundKey struct{}

// askedByUser reports whether the user started the round of ctx.
func askedByUser(ctx context.Context) bool { return ctx.Value(userRoundKey{}) != nil }

type backgroundState struct {
	mu    stdsync.Mutex
	since time.Time
}

// SetBackground follows a mobile app between background and foreground. Leaving sends edits still waiting for their
// round; the system may suspend the app moments later. Returning starts a round at once.
func (s *Service) SetBackground(background bool) {
	s.background.mu.Lock()
	since := s.background.since
	switch {
	case !background:
		s.background.since = time.Time{}
	case since.IsZero():
		s.background.since = time.Now()
	}
	s.background.mu.Unlock()
	if background {
		if since.IsZero() {
			s.flushLocalChanges()
		}
		return
	}
	if since.IsZero() {
		return
	}
	// The wall clock counts the time a device sleeps; the monotonic clock stops on some systems.
	s.resume(time.Now().Round(0).Sub(since.Round(0)) >= suspendedAfter)
}

// resume starts a round. After a suspend, a wake from sleep or a network change the open connections may be dead while
// their requests still wait for up to the client timeout: later requests then use new connections, the long poll is
// restarted, and a round that moves no data is ended.
func (s *Service) resume(connectionsLost bool) {
	if !s.desktop {
		return
	}
	// Even a brief mobile background trip or network handoff can leave pooled
	// HTTP/2 connections dead; renewing idle clients is safe for in-flight
	// requests and ensures device bridges and sync dial fresh connections.
	renewSyncHTTPClients()
	if connectionsLost {
		if run, before := s.round.running(); run != 0 {
			time.AfterFunc(s.resumeGrace, func() {
				if current, moved := s.round.running(); current == run && moved == before && s.round.interrupt(run) {
					s.wake()
				}
			})
		}
		s.remoteWait.interrupt(0)
	}
	s.wake()
}
