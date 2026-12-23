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

func TestAwaitPhasesGivesEachPhaseItsOwnLimit(t *testing.T) {
	const short = 200 * time.Millisecond
	begin := time.Now()
	_, err := AwaitPhases(t.Context(), time.Hour, false, func(ctx context.Context, wait func(time.Duration)) (int, error) {
		time.Sleep(2 * short)
		wait(short)
		<-ctx.Done()
		return 0, ctx.Err()
	})
	var noAnswer *NoAnswerError
	if !errors.As(err, &noAnswer) || noAnswer.Wait != short || time.Since(begin) < 3*short {
		t.Fatalf("err = %v after %v, want the second phase to end by its own limit", err, time.Since(begin))
	}
}

func TestSilenceTimerListensOnceMoreAfterASuspension(t *testing.T) {
	gaveUp := make(chan struct{}, 1)
	silence := silenceTimer{giveUp: func() { gaveUp <- struct{}{} }}
	silence.wait(time.Hour)
	defer silence.stop()
	// The process was suspended past the limit; its timer fires on resume.
	silence.mu.Lock()
	silence.since = time.Now().Add(-2 * time.Hour)
	silence.mu.Unlock()
	silence.expired()
	if silence.ended() != nil || len(gaveUp) != 0 {
		t.Fatal("gave up on resume, before an answer could be read")
	}
	// Still silent after listening again.
	silence.mu.Lock()
	silence.since = time.Now().Add(-time.Hour)
	silence.mu.Unlock()
	silence.expired()
	if silence.ended() == nil || len(gaveUp) != 1 {
		t.Fatal("a host that stays silent is waited for without end")
	}
}
