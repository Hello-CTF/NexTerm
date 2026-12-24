package sync

import (
	"context"
	stdsync "sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// cronDevice is a desktop signed in to the test account with scheduled job sync on. Its rounds run only when asked.
func cronDevice(t *testing.T, server *testSyncServer, url string) *testInstance {
	t.Helper()
	ctx := context.Background()
	instance := newTestInstance(t, true)
	if _, err := instance.service.LinkSet(ctx, LinkPatch{
		URL: testPtr(url), Username: testPtr("alice"), Password: testPtr("alice-pw-123"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := instance.db.SetCronSyncOptIn(ctx, serverUserID(t, server, "alice", "alice-pw-123"), true); err != nil {
		t.Fatal(err)
	}
	return instance
}

func cronRound(t *testing.T, instance *testInstance) {
	t.Helper()
	if report, err := instance.service.Sync(context.Background()); err != nil {
		t.Fatalf("sync: %v (warnings=%v)", err, report.Warnings)
	}
	// Rounds are ordered by the millisecond in which they began.
	time.Sleep(2 * time.Millisecond)
}

func instanceCron(t *testing.T, instance *testInstance) (*cron.SQLStore, map[string]cron.Job) {
	t.Helper()
	jobs, list, err := instance.service.engine.syncableCronJobs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]cron.Job{}
	for _, job := range list {
		byID[job.ID] = job
	}
	return jobs, byID
}

func createCronJob(t *testing.T, instance *testInstance, id string) {
	t.Helper()
	ctx := context.Background()
	conversation, err := instance.db.ConvCreate(ctx, "disk report", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	jobs, _ := instanceCron(t, instance)
	now := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := jobs.Create(ctx, cron.Job{
		ID: id, SessionID: conversation.ID, Name: "disk report", Prompt: "report disk usage", Schedule: "* * * * *", Timezone: "UTC",
		Enabled: true, Timeout: time.Minute, CreatedAt: now, UpdatedAt: now, ConfigUpdatedAt: now.Add(-time.Minute), NextRunAt: now,
	}, 4); err != nil {
		t.Fatal(err)
	}
}

// mayRun reports whether the device would run the job for an occurrence due at dueAt.
func mayRun(t *testing.T, instance *testInstance, id string, dueAt time.Time) bool {
	t.Helper()
	_, list := instanceCron(t, instance)
	job, found := list[id]
	return found && !job.ForeignDevice && job.Enabled && instance.service.MayRunCronJob(context.Background(), job, dueAt)
}

func TestAdoptedCronJobRunsOnOneDevice(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	a, b := cronDevice(t, server, server.URL), cronDevice(t, server, server.URL)
	createCronJob(t, a, "job")
	if mayRun(t, a, "job", time.Now()) {
		t.Fatal("a synced job ran before the account was asked")
	}
	cronRound(t, a)
	cronRound(t, b)
	if !mayRun(t, a, "job", time.Now().Add(-time.Second)) || mayRun(t, b, "job", time.Now().Add(-time.Second)) {
		t.Fatal("the job does not belong to device A alone")
	}

	foreign, err := b.service.ForeignCronJobs(ctx)
	if err != nil || len(foreign) != 1 || !foreign[0].NeedsTarget {
		t.Fatalf("foreign jobs = %+v, %v", foreign, err)
	}
	if err := b.service.ForeignCronAdopt(ctx, ForeignCronAdoptRequest{ID: "job"}); err == nil {
		t.Fatal("a job without a conversation here was adopted without a target")
	}
	if err := b.service.ForeignCronAdopt(ctx, ForeignCronAdoptRequest{ID: "job", AssetID: "missing"}); err == nil {
		t.Fatal("a job was adopted for a host that does not exist")
	}
	if err := b.service.ForeignCronAdopt(ctx, ForeignCronAdoptRequest{ID: "job", Console: true}); err != nil {
		t.Fatal(err)
	}
	_, list := instanceCron(t, b)
	adopted := list["job"]
	if adopted.ForeignDevice || !adopted.Enabled {
		t.Fatalf("adopted job = %+v, want it bound here and enabled", adopted)
	}
	if !b.service.CronJobWaiting(ctx, adopted) {
		t.Fatal("the unconfirmed adoption is not shown as waiting")
	}
	conversation, err := b.db.ConvGet(ctx, adopted.SessionID)
	if err != nil || conversation.Title != "disk report" {
		t.Fatalf("conversation = %+v, %v", conversation, err)
	}
	// A round that begins in the millisecond of the adoption does not confirm it; the next one would.
	time.Sleep(2 * time.Millisecond)
	due := time.Now()
	if mayRun(t, b, "job", due.Add(-time.Hour)) {
		t.Fatal("the job ran here before the account confirmed the adoption")
	}
	cronRound(t, b)
	if _, list := instanceCron(t, b); !list["job"].NextRunAt.After(due) {
		t.Fatalf("next run %s is an occurrence of the previous device", list["job"].NextRunAt)
	}
	if _, list := instanceCron(t, b); b.service.CronJobWaiting(ctx, list["job"]) || !mayRun(t, b, "job", time.Time{}) {
		t.Fatal("the confirmed job still waits")
	}
	if !mayRun(t, b, "job", due) {
		t.Fatal("the job does not run here after the adoption was confirmed")
	}
	// Device A learns of the adoption with the round it asks for before the next occurrence.
	if mayRun(t, a, "job", due) {
		t.Fatal("device A ran an occurrence without asking the account")
	}
	cronRound(t, a)
	if mayRun(t, a, "job", due) {
		t.Fatal("device A still runs the job")
	}
}

func TestSimultaneousCronAdoptionsLeaveOneOwner(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	devices := []*testInstance{cronDevice(t, server, server.URL), cronDevice(t, server, server.URL), cronDevice(t, server, server.URL)}
	createCronJob(t, devices[0], "job")
	for _, device := range devices {
		cronRound(t, device)
	}
	for _, device := range devices[1:] {
		if err := device.service.ForeignCronAdopt(ctx, ForeignCronAdoptRequest{ID: "job", Console: true}); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		var wait stdsync.WaitGroup
		for _, device := range devices {
			wait.Go(func() {
				if _, err := device.service.Sync(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		wait.Wait()
		time.Sleep(2 * time.Millisecond)
	}
	due := time.Now()
	for _, device := range devices {
		cronRound(t, device)
	}
	owners := 0
	for _, device := range devices {
		if mayRun(t, device, "job", due) {
			owners++
		}
	}
	if owners != 1 {
		t.Fatalf("%d devices run the job, want 1", owners)
	}
}

func TestCronAdoptionNeedsJobSync(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	a, b := cronDevice(t, server, server.URL), cronDevice(t, server, server.URL)
	createCronJob(t, a, "job")
	cronRound(t, a)
	cronRound(t, b)
	if err := b.db.SetCronSyncOptIn(ctx, serverUserID(t, server, "alice", "alice-pw-123"), false); err != nil {
		t.Fatal(err)
	}
	if err := b.service.ForeignCronAdopt(ctx, ForeignCronAdoptRequest{ID: "job", Console: true}); err == nil {
		t.Fatal("a job was adopted although the other device could not learn of it")
	}
	if _, list := instanceCron(t, b); !list["job"].ForeignDevice {
		t.Fatal("the refused adoption changed the job")
	}
}

// Without an account, or with job sync off, a job runs without asking anyone.
func TestLocalCronJobsRunWithoutAsking(t *testing.T) {
	instance := newTestInstance(t, true)
	createCronJob(t, instance, "job")
	if !mayRun(t, instance, "job", time.Now()) {
		t.Fatal("a job of a device without an account waits for a server")
	}
}

// adoptUnconfirmed leaves device B with a job of device A whose adoption no round has confirmed.
func adoptUnconfirmed(t *testing.T) (server *testSyncServer, a, b *testInstance) {
	t.Helper()
	server = newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	a, b = cronDevice(t, server, server.URL), cronDevice(t, server, server.URL)
	createCronJob(t, a, "job")
	cronRound(t, a)
	cronRound(t, b)
	if err := b.service.ForeignCronAdopt(context.Background(), ForeignCronAdoptRequest{ID: "job", Console: true}); err != nil {
		t.Fatal(err)
	}
	return server, a, b
}

func signOut(t *testing.T, instance *testInstance) {
	t.Helper()
	if _, err := instance.service.LinkSet(context.Background(), LinkPatch{Username: testPtr(""), Password: testPtr("")}); err != nil {
		t.Fatal(err)
	}
}

// An adoption nobody can confirm any more leaves the job disabled with the reason, never enabled and held.
func TestOpenCronAdoptionEndsWithJobSync(t *testing.T) {
	ctx := context.Background()
	for name, stop := range map[string]func(*testing.T, *testSyncServer, *testInstance){
		"switch off": func(t *testing.T, _ *testSyncServer, b *testInstance) {
			if _, err := b.service.KindOptInSet(ctx, KindOptInPatch{Cron: testPtr(false)}); err != nil {
				t.Fatal(err)
			}
		},
		"sign out": func(t *testing.T, _ *testSyncServer, b *testInstance) { signOut(t, b) },
		"switch off interrupted": func(t *testing.T, server *testSyncServer, b *testInstance) {
			if err := b.db.SetCronSyncOptIn(ctx, serverUserID(t, server, "alice", "alice-pw-123"), false); err != nil {
				t.Fatal(err)
			}
			if mayRun(t, b, "job", time.Now()) {
				t.Fatal("an unconfirmed adoption ran")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, a, b := adoptUnconfirmed(t)
			stop(t, server, b)
			jobs, list := instanceCron(t, b)
			job := list["job"]
			if job.ForeignDevice || job.Enabled || job.LastError != cron.ErrAdoptionDropped.Error() {
				t.Fatalf("job = %+v, want it here, disabled, with the reason", job)
			}
			if adoptions, err := b.service.cronAdoptions(ctx); err != nil || len(adoptions) != 0 {
				t.Fatalf("open adoptions = %v, %v", adoptions, err)
			}
			scheduler, err := cron.NewScheduler(jobs, idleExecutor{}, cron.Options{})
			if err != nil {
				t.Fatal(err)
			}
			enabled, err := scheduler.SetEnabled(ctx, job.SessionID, "job", true)
			if err != nil || enabled.LastError != "" {
				t.Fatalf("enabling by hand: %+v, %v", enabled, err)
			}
			if b.service.CronJobWaiting(ctx, enabled) || !mayRun(t, b, "job", time.Now()) {
				t.Fatal("the job is held although nothing can release it")
			}
			cronRound(t, a)
			if !mayRun(t, a, "job", time.Now().Add(-time.Second)) {
				t.Fatal("the account learned of an adoption that never took place")
			}
		})
	}
}

// Turning job sync on again must leave the job to the device that kept running it.
func TestDroppedAdoptionGivesWayToTheAccount(t *testing.T) {
	ctx := context.Background()
	_, a, b := adoptUnconfirmed(t)
	for _, on := range []bool{false, true} {
		if _, err := b.service.KindOptInSet(ctx, KindOptInPatch{Cron: testPtr(on)}); err != nil {
			t.Fatal(err)
		}
	}
	cronRound(t, b)
	cronRound(t, a)
	cronRound(t, b)
	_, onA := instanceCron(t, a)
	if job := onA["job"]; job.ForeignDevice || !job.Enabled {
		t.Fatalf("on the device that ran it: %+v", job)
	}
	_, onB := instanceCron(t, b)
	if job := onB["job"]; !job.ForeignDevice || !job.Enabled || job.LastError != "" {
		t.Fatalf("on the device that gave up the adoption: %+v", job)
	}
	due := time.Now().Add(-time.Second)
	if !mayRun(t, a, "job", due) || mayRun(t, b, "job", due) {
		t.Fatal("not exactly one device runs the job")
	}
}

type idleExecutor struct{}

func (idleExecutor) Execute(context.Context, cron.Trigger) error { return nil }

// A signed-out device keeps its server address and runs its jobs without asking anyone.
func TestSignedOutDeviceRunsItsJobs(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	device := cronDevice(t, server, server.URL)
	createCronJob(t, device, "job")
	cronRound(t, device)
	if bound, err := device.service.CronBoundJobs(ctx); err != nil || bound.Count != 1 {
		t.Fatalf("bound jobs = %+v, %v; want 1", bound, err)
	}
	signOut(t, device)
	if !mayRun(t, device, "job", time.Now().Add(time.Second)) {
		t.Fatal("a job waits for an account this device is not signed in to")
	}
	if bound, err := device.service.CronBoundJobs(ctx); err != nil || bound.Count != 0 {
		t.Fatalf("bound jobs without an account = %+v, %v; want 0", bound, err)
	}
}

// A new occurrence asks at once; the same one, for example offline, only every cronAskInterval.
func TestCronAsksPerOccurrence(t *testing.T) {
	start := time.Date(2026, time.March, 1, 8, 0, 0, 0, time.UTC)
	var confirmation cronConfirmation
	for _, step := range []struct {
		id         string
		due, after time.Duration
		want       bool
	}{
		{"a", 0, 0, true},
		{"b", 0, 100 * time.Millisecond, false},
		{"b", 0, cronAskFloor, true},
		{"a", 0, 2 * cronAskFloor, false},
		{"a", time.Second, 2 * cronAskFloor, true},
		{"a", time.Second, cronAskInterval, false},
		{"a", time.Second, cronAskInterval + 2*cronAskFloor, true},
	} {
		if got := confirmation.ask(step.id, start.Add(step.due), start.Add(step.after)); got != step.want {
			t.Errorf("job %s due +%s asked at +%s = %v, want %v", step.id, step.due, step.after, got, step.want)
		}
	}
}

// Applying a past one-time task once settles it, instead of failing in every round.
func TestPastOneTimeCronJobSettles(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	a, b := cronDevice(t, server, server.URL), cronDevice(t, server, server.URL)
	createCronJob(t, a, "job")
	if err := a.db.GORM().Model(&store.CronJob{}).Where("id = ?", "job").UpdateColumn("schedule", cron.AtExpression(time.Now().Add(-time.Hour))).Error; err != nil {
		t.Fatal(err)
	}
	cronRound(t, a)
	for range 2 {
		report, err := b.service.Sync(ctx)
		if err != nil || len(report.Warnings) != 0 || report.pending() {
			t.Fatalf("round: %v, warnings=%q pending=%v", err, report.Warnings, report.pending())
		}
	}
	if _, list := instanceCron(t, b); !list["job"].ForeignDevice || !list["job"].NextRunAt.IsZero() {
		t.Fatalf("received job = %+v", list["job"])
	}
}
