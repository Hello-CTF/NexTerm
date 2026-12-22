package sync

import (
	"context"
	stdsync "sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/memory"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

// kindMutations changes the local copy of each kind the way the product does. A new kind needs an entry, so that a
// kind whose change reaches other devices only with the next period cannot be added unnoticed.
var kindMutations = map[string]func(*testing.T, *testDevice){
	KindGroup:        func(t *testing.T, d *testDevice) { putDeviceGroup(t, d, ids.New(), nil, "Office", 5) },
	KindCredential:   func(t *testing.T, d *testDevice) { putDeviceCredential(t, d, ids.New(), "root", "secret", 5) },
	KindSnippet:      func(t *testing.T, d *testDevice) { putDeviceSnippet(t, d, ids.New(), "disk", "df -h", 5) },
	KindSnippetSteps: func(t *testing.T, d *testDevice) { putDeviceSnippet(t, d, ids.New(), "disk", "df -h", 5) },
	KindAsset: func(t *testing.T, d *testDevice) {
		if _, err := d.db.AssetCreate(context.Background(), store.AssetInput{Kind: "ssh", Name: "web", Host: testPtr("10.0.0.1")}); err != nil {
			t.Fatal(err)
		}
	},
	KindTranscript: func(t *testing.T, d *testDevice) {
		putDeviceTranscript(t, d, ids.New(), 1, testPtr(int64(2)), []byte("x"), true)
	},
	KindKnownHost: func(t *testing.T, d *testDevice) {
		if err := d.db.KnownHostAccept(context.Background(), "a.example.com", 22, "ssh-ed25519", "SHA256:a"); err != nil {
			t.Fatal(err)
		}
	},
	KindAIProfile:    settingMutation(store.AIProfilesSettingKey),
	KindAIPermission: settingMutation(guard.PermissionSettingKey),
	KindAIGrant:      settingMutation(guard.GrantRulesSettingKey),
	KindPreference:   settingMutation("prefs.user.u1.appearance.themeMode"),
	KindStateRule: func(t *testing.T, d *testDevice) {
		if _, err := d.db.StateRuleSave(context.Background(), syncedStateRuleInput(`Continue\?`)); err != nil {
			t.Fatal(err)
		}
	},
	KindSkill: func(t *testing.T, d *testDevice) {
		if _, err := deviceSkills(t, d).SaveOverride(context.Background(), skills.OverrideInput{
			Name: "disk-check", Description: testPtr("Check disks"), Body: testPtr("Run df -h"),
		}); err != nil {
			t.Fatal(err)
		}
	},
	KindMemory: func(t *testing.T, d *testDevice) {
		if _, err := deviceMemory(t, d).Create(context.Background(), localMemoryScope, memory.CreateInput{Topic: "deploy", Content: "port 8080"}); err != nil {
			t.Fatal(err)
		}
	},
	KindCron: func(t *testing.T, d *testDevice) {
		now := time.Now().UTC()
		if _, err := deviceCron(t, d).Create(context.Background(), cron.Job{
			ID: ids.New(), SessionID: "s", Name: "n", Prompt: "p", Schedule: "0 9 * * *", Timezone: "UTC", Enabled: true,
			Timeout: time.Minute, CreatedAt: now, UpdatedAt: now, ConfigUpdatedAt: now, NextRunAt: now.Add(time.Hour),
		}, 4); err != nil {
			t.Fatal(err)
		}
	},
	KindVoiceProfile: func(t *testing.T, d *testDevice) { configureVoice(t, d) },
	KindVoicePreferences: func(t *testing.T, d *testDevice) {
		settings := voiceStore(d)
		prefs := voiceConfig(t, d).Preferences
		prefs.Hotwords = []string{"kubectl"}
		if _, err := settings.SaveOptions(context.Background(), "", prefs, voice.Device{}); err != nil {
			t.Fatal(err)
		}
	},
	KindTombstone: func(t *testing.T, d *testDevice) {
		if err := d.db.SyncTombstoneRecord(context.Background(), ids.New(), KindStateRule, 9); err != nil {
			t.Fatal(err)
		}
	},
}

func settingMutation(key string) func(*testing.T, *testDevice) {
	return func(t *testing.T, d *testDevice) {
		if err := d.db.SettingSet(context.Background(), key, `{}`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEverySyncedKindNoticesALocalChange(t *testing.T) {
	for index := range syncKinds {
		spec := &syncKinds[index]
		t.Run(spec.kind, func(t *testing.T) {
			mutate := kindMutations[spec.kind]
			if mutate == nil {
				t.Fatalf("no local change is known for kind %s", spec.kind)
			}
			device := newTestDevice(t)
			noticed := 0
			defer device.db.WatchWrites(func(write store.Write) {
				for _, source := range spec.sources {
					if source.matches(write) {
						noticed++
						return
					}
				}
			})()
			mutate(t, device)
			if noticed == 0 {
				t.Fatalf("a local change of kind %s goes unnoticed", spec.kind)
			}
		})
	}
}

// Recording a terminal and unrelated settings write often and change nothing that syncs.
func TestUnsyncedWritesWakeNothing(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	id := ids.New()
	putDeviceTranscript(t, device, id, 1, nil, []byte("first"), false)
	noticed := 0
	defer device.db.WatchWrites(func(write store.Write) {
		if syncedWrite(write) {
			noticed++
		}
	})()
	if err := device.db.TranscriptAppendChunks(ctx, id, []store.TranscriptChunkRow{{Seq: 1, TabID: "tab-1", TS: 2, Data: []byte("more")}}); err != nil {
		t.Fatal(err)
	}
	if err := device.db.SettingSet(ctx, "layout.main", `{}`); err != nil {
		t.Fatal(err)
	}
	if noticed != 0 {
		t.Fatalf("%d writes counted as synced changes", noticed)
	}
}

type ownerEvents struct {
	mu     stdsync.Mutex
	owners []string
}

func (o *ownerEvents) emit(_ context.Context, event ipc.Event) error {
	if payload, ok := event.Payload.(ipc.SyncStatusEvent); ok && event.Event == ipc.TopicSyncStatus {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.owners = append(o.owners, payload.OwnerID)
	}
	return nil
}

func (o *ownerEvents) list() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.owners...)
}

// A burst of writes is one notice, sent to the owner who wrote, also when no command made the write.
func TestLocalChangesNotifyTheOwnerOnce(t *testing.T) {
	events := &ownerEvents{}
	instance := newTestInstance(t, true, WithMetadata("test", false), WithEvents(ipc.EmitterFunc(events.emit)))
	defer func() { _ = instance.service.Shutdown(context.Background()) }()
	alice := ipc.WithUserID(context.Background(), "alice")
	for range 5 {
		if _, err := instance.db.SnippetCreate(alice, "disk", "df -h", nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	if got := events.list(); len(got) != 0 {
		t.Fatalf("notices before the delay: %v", got)
	}
	instance.service.flushLocalChanges()
	if got := events.list(); len(got) != 1 || got[0] != "alice" {
		t.Fatalf("notices = %v, want one for alice", got)
	}
	// Data that arrived by sync is no local change.
	if _, err := instance.service.ApplyObjects(alice, ApplyObjectsRequest{Objects: []ApplyObject{applyGroupObject(t, ids.New(), "Office", 7)}}); err != nil {
		t.Fatal(err)
	}
	instance.service.changes.mu.Lock()
	pending := len(instance.service.changes.pending)
	instance.service.changes.mu.Unlock()
	if pending != 0 {
		t.Fatal("applying remote objects counted as a local change")
	}
}

func roundSucceeded(service *Service) bool {
	service.roundMu.Lock()
	defer service.roundMu.Unlock()
	return !service.roundStatus.LastSuccessAt.IsZero()
}

// On the desktop an edit made by any code path reaches the server without waiting for the period.
func TestLocalChangeStartsADesktopRound(t *testing.T) {
	db := openLinkStore(t)
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-password")
	seedSavedLink(t, db, "", server.URL, "alice", "alice-password")
	service, _ := restartService(t, db, &probeEventRecorder{})
	service.changes.delay = 10 * time.Millisecond
	startProbeService(t, service)
	waitForCondition(t, "first round", func() bool { return roundSucceeded(service) })
	group, err := db.GroupCreate(context.Background(), store.GroupInput{Name: "Office"})
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, "the new group reached the server", func() bool { return serverObjectIDs(t, server)[group.ID] })
}

// Running a scheduled job claims, renews and finishes it, which is this device's own record; its configuration is not.
func TestRunningACronJobIsNoLocalChange(t *testing.T) {
	ctx := context.Background()
	instance := newTestInstance(t, true)
	defer func() { _ = instance.service.Shutdown(ctx) }()
	createCronJob(t, instance, "job")
	jobs, list := instanceCron(t, instance)
	job := list["job"]
	pending := func() bool {
		instance.service.changes.mu.Lock()
		defer instance.service.changes.mu.Unlock()
		return len(instance.service.changes.pending) > 0
	}
	instance.service.flushLocalChanges()
	for _, step := range []func(){
		func() { job.Run.ID, job.Lease = "run", cron.Lease{Owner: "me", ExpiresAt: time.Now().Add(time.Minute)} },
		func() { job.Lease.ExpiresAt = time.Now().Add(2 * time.Minute) },
		func() { job.Run, job.Lease, job.LastRunAt = cron.RunState{}, cron.Lease{}, time.Now() },
	} {
		step()
		stored, err := jobs.CompareAndSwap(ctx, job, job.Revision)
		if err != nil {
			t.Fatal(err)
		}
		job = stored
	}
	if err := jobs.StartAdopted(ctx, "job", time.Now()); err != nil {
		t.Fatal(err)
	}
	if pending() {
		t.Fatal("running a job counted as a change of its configuration")
	}
	scheduler, err := cron.NewScheduler(jobs, idleExecutor{}, cron.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scheduler.SetEnabled(ctx, job.SessionID, "job", false); err != nil {
		t.Fatal(err)
	}
	if !pending() {
		t.Fatal("disabling a job went unnoticed")
	}
}

// What a cancelled round stored is reloaded all the same.
func TestReloadHooksOutliveTheRound(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	source, target := cronDevice(t, server, server.URL), cronDevice(t, server, server.URL)
	if _, err := source.db.GroupCreate(context.Background(), store.GroupInput{Name: "Office"}); err != nil {
		t.Fatal(err)
	}
	cronRound(t, source)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reloaded := false
	target.service.profilesReload = func(ctx context.Context) error {
		cancel()
		reloaded = ctx.Err() == nil
		return ctx.Err()
	}
	if _, err := target.service.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if !reloaded {
		t.Fatal("the reload ran with the cancelled context of the round")
	}
}
