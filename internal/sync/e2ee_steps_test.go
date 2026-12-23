package sync

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
)

func reasonOfTest(problem *E2EEProblem) E2EEReason {
	if problem == nil {
		return ""
	}
	return problem.Reason
}

// within fails when fn does not return: a step waits for a lock without a limit then.
func within[T any](t *testing.T, what string, fn func() T) T {
	t.Helper()
	done := make(chan T, 1)
	go func() { done <- fn() }()
	select {
	case value := <-done:
		return value
	case <-time.After(5 * time.Second):
		t.Fatalf("%s does not return", what)
		panic("unreachable")
	}
}

// A long sync round must not hold a device step past its time, and a step that waits must not hold up the others.
func TestDeviceStepsDoNotWaitForASyncRound(t *testing.T) {
	instance := newTestInstance(t, true)
	service, ctx := instance.service, context.Background()
	service.engine.opMu.Lock()
	defer service.engine.opMu.Unlock()

	waiting, stop := context.WithCancel(ctx)
	defer stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_, _ = service.E2EENewAccountKey(waiting)
	}()
	time.Sleep(20 * time.Millisecond) // lets the other step reach the lock; the right code passes without it
	if problem := within(t, "cancelling while another step waits", func() *E2EEProblem { return must(service.E2EEKeyJoinCancel(ctx)) }); problem != nil {
		t.Fatalf("cancel = %+v", problem)
	}
	if result := within(t, "poll", func() E2EEPairResult { return must(service.E2EEPairPoll(ctx)) }); result.Pairing != nil || result.Problem != nil {
		t.Fatalf("poll = %+v", result)
	}
	stop()
	within(t, "a step whose caller gave up", func() struct{} { <-stopped; return struct{}{} })

	shortSteps(t)
	for name, step := range map[string]func() *E2EEProblem{
		"show":          func() *E2EEProblem { return must(service.E2EEPairShow(ctx, "")).Problem },
		"new key":       func() *E2EEProblem { return must(service.E2EENewAccountKey(ctx)).Problem },
		"replace key":   func() *E2EEProblem { return must(service.E2EEReplaceKey(ctx, "x")) },
		"remove":        func() *E2EEProblem { return must(service.E2EERemoveDevice(ctx, "x", "", true)) },
		"devices":       func() *E2EEProblem { return must(service.E2EEDevices(ctx)).Problem },
		"typed key":     func() *E2EEProblem { return must(service.E2EEKeyJoinCheck(ctx, e2ee.NewAccountKey().Text())).Problem },
		"confirm typed": func() *E2EEProblem { return must(service.E2EEKeyJoinConfirm(ctx, "x", "")).Problem },
	} {
		if got := reasonOfTest(within(t, name, step)); got != E2EEReasonSyncing {
			t.Errorf("%s = %q, want %q", name, got, E2EEReasonSyncing)
		}
	}
}

func shortSteps(t *testing.T) {
	t.Helper()
	pair, change := e2eePairStepTimeout, e2eeChangeTimeout
	e2eePairStepTimeout, e2eeChangeTimeout = 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { e2eePairStepTimeout, e2eeChangeTimeout = pair, change })
}
