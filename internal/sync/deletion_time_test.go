package sync

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/ai/memory"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
)

// Another device with a clock that is ahead dated what is deleted here. The deletion has to come after it, or the sync
// brings the object back.
func TestDeletionsFollowTheTimeTheyReplace(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	userID, _ := seedTestSyncUser(t, server.db, "alice", "alice-pw-123")
	a, b := newTestDevice(t), newTestDevice(t)
	for _, device := range []*testDevice{a, b} {
		for _, spec := range optInSpecs {
			if err := spec.set(device.db, ctx, userID, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	body := "Run df -h and report."
	if _, err := deviceSkills(t, a).SaveOverride(ctx, skills.OverrideInput{Name: "disk-check", Description: &body, Body: &body}); err != nil {
		t.Fatal(err)
	}
	entry, err := deviceMemory(t, a).Create(ctx, localMemoryScope, memory.CreateInput{Topic: "deploy", Content: "api runs on port 8080"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	ahead := now.Add(time.Hour)
	if _, err := deviceCron(t, a).Create(ctx, cron.Job{ID: "job-1", SessionID: "session-a", Name: "disk report", Prompt: "report", Schedule: "0 9 * * *",
		Timezone: "UTC", Enabled: true, Timeout: time.Minute, CreatedAt: now, UpdatedAt: now, ConfigUpdatedAt: ahead, NextRunAt: now.Add(time.Hour)}, 4); err != nil {
		t.Fatal(err)
	}
	const key = "keybinding.newTerminal"
	putPreferenceSetting(t, a, account.PreferenceUserKeyPrefix(userID)+key, `"Mod+Shift+t"`, ahead.UnixMilli())

	wanted := []string{skills.SyncObjectID("disk-check"), entry.ID, "job-1", account.PreferenceObjectID(key)}
	collect := func(device *testDevice) map[string]localObject {
		objects, err := device.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), userID)
		if err != nil {
			t.Fatal(err)
		}
		return objects
	}
	overrides, err := deviceSkills(t, a).Overrides(ctx)
	if err != nil || len(overrides) != 1 {
		t.Fatalf("overrides %v, %v", overrides, err)
	}
	skill := overrides[0]
	skill.UpdatedAt = ahead.UnixMilli()
	if err := deviceSkills(t, a).ApplySynced(ctx, skill, &overrides[0]); err != nil {
		t.Fatal(err)
	}
	if err := a.db.GORM().Exec("UPDATE memory_entry SET updated_at = ? WHERE id = ?", ahead.UnixMilli(), entry.ID).Error; err != nil {
		t.Fatal(err)
	}
	syncDevice(t, a, server, "alice", "alice-pw-123")
	syncDevice(t, b, server, "alice", "alice-pw-123")

	if err := deviceSkills(t, b).DeleteOverride(ctx, "disk-check"); err != nil {
		t.Fatal(err)
	}
	if err := deviceMemory(t, b).Delete(ctx, localMemoryScope, entry.ID, 1); err != nil {
		t.Fatal(err)
	}
	job, found := deviceCronJob(t, b, "job-1")
	if !found {
		t.Fatal("the task did not arrive")
	}
	if err := deviceCron(t, b).Delete(ctx, job.SessionID, job.ID, job.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := account.NewPreferences(b.db).UpdateUserOverrides(ctx, userID, nil, []string{key}); err != nil {
		t.Fatal(err)
	}
	for _, device := range []*testDevice{b, a, b} {
		syncDevice(t, device, server, "alice", "alice-pw-123")
	}
	for index, device := range []*testDevice{a, b} {
		objects := collect(device)
		for _, id := range wanted {
			if objects[id].kind != KindTombstone {
				t.Errorf("device %d: %s is %q again", index, id, objects[id].kind)
			}
		}
	}
}
