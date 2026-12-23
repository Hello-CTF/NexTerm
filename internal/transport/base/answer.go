package base

import (
	"context"
	"fmt"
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
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	bounded, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	noAnswer := &NoAnswerError{Wait: limit, Change: change}
	timer := time.AfterFunc(limit, func() { cancel(noAnswer) })
	defer timer.Stop()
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
		result.value, result.err = call(bounded, func() { timer.Reset(limit) })
	}()
	select {
	case result := <-done:
		if result.panicked != nil {
			panic(result.panicked)
		}
		if result.err != nil && context.Cause(bounded) == error(noAnswer) {
			return zero, noAnswer
		}
		return result.value, result.err
	case <-bounded.Done():
		if context.Cause(bounded) == error(noAnswer) {
			return zero, noAnswer
		}
		return zero, ctx.Err()
	}
}
