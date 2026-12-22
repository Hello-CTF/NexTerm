package cron

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// Refused jobs neither run nor keep other due jobs from running, and run once they are allowed.
func TestRefusedJobsStayDueWithoutBlockingOthers(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	executed := make(chan string, 8)
	refuse := true
	scheduler := testScheduler(t, newMemoryStore(), executorFunc(func(_ context.Context, trigger Trigger) error {
		executed <- trigger.JobID
		return nil
	}), clock, func(options *Options) {
		options.MaxConcurrentExecutions = 2
		options.MayRun = func(_ context.Context, job Job, dueAt time.Time) bool {
			if dueAt.IsZero() || dueAt.After(clock.Now()) {
				t.Errorf("job %s asked with due time %s", job.ID, dueAt)
			}
			return !refuse || job.ID == "job-3"
		}
	})
	for index := range 4 {
		registerTestJob(t, scheduler, fmt.Sprintf("job-%d", index), "session")
	}
	now := clock.Add(time.Minute)
	drain := func() []string {
		t.Helper()
		if _, err := scheduler.runOnce(ctx, now); err != nil {
			t.Fatal(err)
		}
		waitSchedulerWithTimeout(t, scheduler)
		var ids []string
		for len(executed) > 0 {
			ids = append(ids, <-executed)
		}
		slices.Sort(ids)
		return ids
	}
	if got := drain(); !slices.Equal(got, []string{"job-3"}) {
		t.Fatalf("ran %v, want only the allowed job", got)
	}
	refuse = false
	if got := append(drain(), drain()...); len(got) != 3 {
		t.Fatalf("ran %v, want the three refused jobs", got)
	}
}
