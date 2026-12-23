package cron

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func TestClosedOwnerJobsAreLeftAlone(t *testing.T) {
	clock := newFakeClock(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	var closed atomic.Bool
	var ran atomic.Int32
	store := newMemoryStore()
	scheduler := testScheduler(t, store, executorFunc(func(context.Context, Trigger) error {
		ran.Add(1)
		return nil
	}), clock, func(options *Options) {
		options.OwnerClosed = func(_ context.Context, ownerID string) bool { return ownerID == "alice" && closed.Load() }
	})
	registration := testRegistration("session")
	registration.ID = "job"
	if _, err := scheduler.Register(ipc.WithUserID(t.Context(), "alice"), registration); err != nil {
		t.Fatal(err)
	}
	// A run another process abandoned long ago.
	store.mu.Lock()
	abandoned := store.jobs["job"]
	abandoned.Run = RunState{ID: "old", StartedAt: clock.Now(), Deadline: clock.Now().Add(time.Second)}
	abandoned.Lease = Lease{Owner: "gone", ExpiresAt: clock.Now().Add(time.Second)}
	store.jobs["job"] = abandoned
	store.mu.Unlock()
	closed.Store(true)
	now := clock.Add(time.Hour)
	if _, err := scheduler.runOnce(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if got := store.job(t, "job"); got.Revision != abandoned.Revision || got.Run.ID != "old" || ran.Load() != 0 {
		t.Fatalf("a closed account's job changed: %+v, ran %d times", got, ran.Load())
	}
	closed.Store(false)
	if _, err := scheduler.runOnce(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	waitSchedulerWithTimeout(t, scheduler)
	if got := store.job(t, "job"); got.Running() {
		t.Fatalf("the job stayed stuck after the account opened again: %+v", got)
	}
}

// Whatever the order of a claim and a stop, no run of the account is left when the stop returns.
func TestStopOwnerRacesWithTheClaim(t *testing.T) {
	clock := newFakeClock(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	var closed atomic.Bool
	var running atomic.Int32
	store := newMemoryStore()
	scheduler := testScheduler(t, store, executorFunc(func(ctx context.Context, _ Trigger) error {
		running.Add(1)
		defer running.Add(-1)
		<-ctx.Done()
		return ctx.Err()
	}), clock, func(options *Options) {
		options.OwnerClosed = func(context.Context, string) bool { return closed.Load() }
	})
	registration := testRegistration("session")
	registration.ID = "job"
	if _, err := scheduler.Register(ipc.WithUserID(t.Context(), "alice"), registration); err != nil {
		t.Fatal(err)
	}
	now := clock.Add(time.Hour)
	var claim sync.WaitGroup
	claim.Go(func() {
		if _, err := scheduler.runOnce(t.Context(), now); err != nil {
			t.Error(err)
		}
	})
	closed.Store(true)
	if left := scheduler.StopOwner(t.Context(), "alice"); left != 0 {
		t.Errorf("%d runs left", left)
	}
	claim.Wait()
	if left := scheduler.StopOwner(t.Context(), "alice"); left != 0 {
		t.Errorf("%d runs left", left)
	}
	waitSchedulerWithTimeout(t, scheduler)
	if got := running.Load(); got != 0 {
		t.Errorf("%d executions still running", got)
	}
	if job := store.job(t, "job"); job.Running() || !job.Enabled || job.ConsecutiveFailures != 0 {
		t.Errorf("job after the stop = %+v", job)
	}
}

func TestStopOwnerLeavesOtherOwnersRunning(t *testing.T) {
	clock := newFakeClock(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	started := make(chan string, 2)
	release := make(chan struct{})
	store := newMemoryStore()
	scheduler := testScheduler(t, store, executorFunc(func(ctx context.Context, trigger Trigger) error {
		started <- trigger.OwnerID
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}), clock)
	for _, owner := range []string{"alice", "bob"} {
		registration := testRegistration("session-" + owner)
		registration.ID = owner
		if _, err := scheduler.Register(ipc.WithUserID(t.Context(), owner), registration); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := scheduler.runOnce(t.Context(), clock.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	<-started
	<-started
	if left := scheduler.StopOwner(t.Context(), "alice"); left != 0 {
		t.Fatalf("%d runs left", left)
	}
	if job := store.job(t, "alice"); job.Running() || job.LastError != ErrOwnerStopped.Error() {
		t.Errorf("alice's job = %+v", job)
	}
	if job := store.job(t, "bob"); !job.Running() {
		t.Errorf("bob's job = %+v", job)
	}
	close(release)
	waitSchedulerWithTimeout(t, scheduler)
	if job := store.job(t, "bob"); job.LastError != "" {
		t.Errorf("bob's job = %+v", job)
	}
}
