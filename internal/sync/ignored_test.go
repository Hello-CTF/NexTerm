package sync

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
)

// A device whose switch is off says how much the account holds, also after a round answered with "unchanged", and
// takes it once the switch is on.
func TestStatusCountsIgnoredObjects(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	a, b := cronDevice(t, server, server.URL), cronDevice(t, server, server.URL)
	userID := serverUserID(t, server, "alice", "alice-pw-123")
	if err := b.db.SetCronSyncOptIn(ctx, userID, false); err != nil {
		t.Fatal(err)
	}
	createCronJob(t, a, "job-1")
	cronRound(t, a)
	ignored := func(want int) {
		t.Helper()
		status, err := b.service.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if status.Ignored["cron"] != want {
			t.Fatalf("ignored = %v, want %d scheduled jobs", status.Ignored, want)
		}
	}
	for range 3 {
		cronRound(t, b)
		ignored(1)
	}
	createCronJob(t, a, "job-2")
	cronRound(t, a)
	cronRound(t, b)
	cronRound(t, b)
	ignored(2)
	jobs, _ := instanceCron(t, a)
	if err := jobs.Delete(ctx, jobSession(t, a, "job-1"), "job-1", 1); err != nil {
		t.Fatal(err)
	}
	cronRound(t, a)
	cronRound(t, b)
	ignored(1)
	if err := b.db.SetCronSyncOptIn(ctx, userID, true); err != nil {
		t.Fatal(err)
	}
	cronRound(t, b)
	ignored(0)
	if _, list := instanceCron(t, b); len(list) != 1 || !list["job-2"].ForeignDevice {
		t.Fatalf("jobs after turning the switch on = %+v", list)
	}
}

func jobSession(t *testing.T, instance *testInstance, id string) string {
	t.Helper()
	_, list := instanceCron(t, instance)
	job, found := list[id]
	if !found {
		t.Fatalf("no job %s: %v", id, cron.ErrNotFound)
	}
	return job.SessionID
}
