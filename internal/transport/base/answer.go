package base

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// NoAnswerError reports a request the host did not answer in time. After a change request the host may still apply the
// change, so it must not be reported as "nothing changed".
type NoAnswerError struct {
	Wait   time.Duration
	Change bool
}

func (e *NoAnswerError) Error() string {
	if e.Wait == 0 {
		return "the host did not answer in time"
	}
	if e.Change {
		return fmt.Sprintf("the host did not answer within %s; the change may still take effect", e.Wait)
	}
	return fmt.Sprintf("the host did not answer within %s", e.Wait)
}

func (e *NoAnswerError) Unwrap() error { return context.DeadlineExceeded }

// AwaitAnswer runs call and stops waiting for it once limit passes without an answer, or when ctx ends. progress
// restarts the wait, so a long answer that keeps arriving is not cut off. The ctx given to call ends with the wait; a
// call that ignores it is abandoned and its late result discarded, so call must release what it opened itself.
func AwaitAnswer[T any](ctx context.Context, limit time.Duration, change bool, call func(ctx context.Context, progress func()) (T, error)) (T, error) {
	return AwaitPhases(ctx, limit, change, func(ctx context.Context, wait func(time.Duration)) (T, error) {
		return call(ctx, func() { wait(limit) })
	})
}

// AwaitPhases is AwaitAnswer for a call whose phases have limits of their own: wait restarts the wait with a new limit.
func AwaitPhases[T any](ctx context.Context, limit time.Duration, change bool, call func(ctx context.Context, wait func(time.Duration)) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	bounded, cancel := context.WithCancel(ctx)
	defer cancel()
	silence := silenceTimer{change: change, giveUp: cancel}
	silence.wait(limit)
	defer silence.stop()
	type outcome struct {
		value    T
		err      error
		panicked any
	}
	done := make(chan outcome, 1)
	go func() {
		var result outcome
		// A panic belongs to the caller, which may recover it; on this goroutine it would end the process.
		defer func() {
			result.panicked = recover()
			done <- result
		}()
		result.value, result.err = call(bounded, silence.wait)
	}()
	select {
	case result := <-done:
		if result.panicked != nil {
			panic(result.panicked)
		}
		if result.err != nil {
			if noAnswer := silence.ended(); noAnswer != nil {
				return zero, noAnswer
			}
		}
		return result.value, result.err
	case <-bounded.Done():
		if noAnswer := silence.ended(); noAnswer != nil {
			return zero, noAnswer
		}
		return zero, ctx.Err()
	}
}

// suspendSlack is how late a timer may fire before the process counts as having been suspended.
const suspendSlack = 2 * time.Second

// silenceTimer gives up once nothing restarted it for its limit.
type silenceTimer struct {
	change bool
	giveUp func()

	mu       sync.Mutex
	timer    *time.Timer
	limit    time.Duration
	since    time.Time
	noAnswer *NoAnswerError
}

func (s *silenceTimer) wait(limit time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start(limit)
}

func (s *silenceTimer) start(limit time.Duration) {
	s.limit, s.since = limit, time.Now()
	if s.timer == nil {
		s.timer = time.AfterFunc(limit, s.expired)
	} else {
		s.timer.Reset(limit)
	}
}

func (s *silenceTimer) expired() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noAnswer != nil {
		return
	}
	silent := time.Since(s.since)
	if silent < s.limit {
		// Restarted while this expiry was on its way.
		return
	}
	if silent > s.limit+suspendSlack {
		// A phone suspended the app meanwhile: the answer may be waiting to be read, so listen once more.
		s.start(s.limit)
		return
	}
	s.noAnswer = &NoAnswerError{Wait: s.limit, Change: s.change}
	s.giveUp()
}

func (s *silenceTimer) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.timer.Stop()
}

// ended returns the error of a wait that was given up, or nil.
func (s *silenceTimer) ended() *NoAnswerError {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.noAnswer
}
