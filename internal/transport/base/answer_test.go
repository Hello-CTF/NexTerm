package base

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAwaitAnswerGivesUpOnACallThatIgnoresItsContext(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	_, err := AwaitAnswer(t.Context(), 20*time.Millisecond, true, func(context.Context, func()) (int, error) {
		<-release
		return 1, nil
	})
	var noAnswer *NoAnswerError
	if !errors.As(err, &noAnswer) || !noAnswer.Change || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a NoAnswerError for a change", err)
	}
}

func TestAwaitAnswerReportsTheCallersOwnEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	_, err := AwaitAnswer(ctx, time.Hour, false, func(ctx context.Context, _ func()) (int, error) {
		cancel()
		<-ctx.Done()
		return 0, ctx.Err()
	})
	var noAnswer *NoAnswerError
	if !errors.Is(err, context.Canceled) || errors.As(err, &noAnswer) {
		t.Fatalf("err = %v, want the caller's cancellation", err)
	}
}

func TestAwaitAnswerKeepsWaitingWhileTheAnswerArrives(t *testing.T) {
	const limit = 800 * time.Millisecond
	value, err := AwaitAnswer(t.Context(), limit, false, func(ctx context.Context, progress func()) (int, error) {
		for range 4 {
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(limit / 3):
				progress()
			}
		}
		return 7, nil
	})
	if err != nil || value != 7 {
		t.Fatalf("AwaitAnswer = %d, %v; want the late but steady answer", value, err)
	}
}

func TestAwaitAnswerRaisesPanicsInTheCaller(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered != "boom" {
			t.Fatalf("recovered %v, want the call's panic", recovered)
		}
	}()
	_, _ = AwaitAnswer(t.Context(), time.Hour, false, func(context.Context, func()) (int, error) { panic("boom") })
}
