package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// A rule deleted here while a remote edit of it waited for the rule to stop stays deleted, on every device.
func TestDeletingABusyForwardRuleWins(t *testing.T) {
	ctx := context.Background()
	server, _, a, b := newMergedPair(t)
	asset, err := a.db.AssetCreate(ctx, store.AssetInput{Kind: "ssh", Name: "web", Host: testPtr("10.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	input := store.ForwardRuleInput{AssetID: asset.ID, Name: "db", ListenPort: 5432, TargetHost: "127.0.0.1", TargetPort: 5432}
	rule, err := a.db.ForwardRuleSave(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	syncDevice(t, a, server, "alice", mergedTestPassword)
	syncDevice(t, b, server, "alice", mergedTestPassword)
	waitForClockToAdvance(t)
	input.ID, input.ListenPort = rule.ID, 6432
	if _, err := a.db.ForwardRuleSave(ctx, input); err != nil {
		t.Fatal(err)
	}
	b.engine.forwardRuleBusy = func(string) bool { return true }
	syncDevice(t, a, server, "alice", mergedTestPassword)
	syncDevice(t, b, server, "alice", mergedTestPassword)
	if err := b.db.ForwardRuleDelete(ctx, rule.ID); err != nil {
		t.Fatal(err)
	}
	b.engine.forwardRuleBusy = nil
	for _, device := range []*testDevice{b, a, b} {
		syncDevice(t, device, server, "alice", mergedTestPassword)
	}
	for name, device := range map[string]*testDevice{"a": a, "b": b} {
		if _, found := deviceRules(t, device)[rule.ID]; found {
			t.Errorf("the deleted rule is back on device %s", name)
		}
	}
	requireDeviceQuiescent(t, a, server, "alice", mergedTestPassword)
	requireDeviceQuiescent(t, b, server, "alice", mergedTestPassword)
}

// Several hundred rules exceed the limit of the other merged lists and still travel, with the removals.
func TestManyForwardRulesSync(t *testing.T) {
	ctx := context.Background()
	server, _, a, b := newMergedPair(t)
	asset, err := a.db.AssetCreate(ctx, store.AssetInput{Kind: "ssh", Name: "web", Host: testPtr("10.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	var first string
	for index := range 300 {
		rule, err := a.db.ForwardRuleSave(ctx, store.ForwardRuleInput{AssetID: asset.ID, Name: fmt.Sprintf("service %d", index), ListenPort: int32(10000 + index), TargetHost: "127.0.0.1", TargetPort: 5432})
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			first = rule.ID
		}
	}
	syncDevice(t, a, server, "alice", mergedTestPassword)
	syncDevice(t, b, server, "alice", mergedTestPassword)
	if got := len(deviceRules(t, b)); got != 300 {
		t.Fatalf("device B has %d rules, want 300", got)
	}
	if err := b.db.ForwardRuleDelete(ctx, first); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, b, server, "alice", mergedTestPassword)
	syncDevice(t, a, server, "alice", mergedTestPassword)
	if got := len(deviceRules(t, a)); got != 299 {
		t.Fatalf("device A has %d rules after the removal, want 299", got)
	}
}

func TestOversizedMergedListIsReported(t *testing.T) {
	server, _, a, _ := newMergedPair(t)
	names := make([]string, mergeset.MaxItems+1)
	for index := range names {
		names[index] = fmt.Sprintf("env-%d", index)
	}
	setProductionNames(t, a, names...)
	report := syncDevice(t, a, server, "alice", mergedTestPassword)
	if len(report.Warnings) != 1 {
		t.Fatalf("warnings = %q, want one about the list", report.Warnings)
	}
	if serverObjectIDs(t, server)[preferenceObjectPrefix+account.ProductionEnvironmentsKey] {
		t.Fatal("the oversized list was sent")
	}
}

// One unreadable list leaves the rest of the round alone and never replaces the account's copy, which restores it.
func TestDamagedMergedListIsRestoredFromTheAccount(t *testing.T) {
	const hidden = "explorer.hiddenAssets"
	ctx := context.Background()
	for _, test := range []struct {
		key    string
		damage func(t *testing.T, device *testDevice, userID string)
		check  func(t *testing.T, device *testDevice, userID string)
	}{
		{hidden, func(t *testing.T, device *testDevice, userID string) {
			putPreferenceSetting(t, device, "prefs.user."+userID+"."+hidden, `{"items":[{"id":"x"`, time.Now().UnixMilli())
			edit := json.RawMessage(mergeset.New([]mergeset.Item{{ID: "mine", At: time.Now().UnixMilli()}}).JSON())
			if _, err := account.NewPreferences(device.db).UpdateUserOverrides(ctx, userID, map[string]json.RawMessage{hidden: edit}, nil); err == nil {
				t.Fatal("an edit replaced the damaged list with a new one")
			}
		}, func(t *testing.T, device *testDevice, userID string) {
			if got := liveIDs(t, device, userID, hidden); !slices.Equal(got, []string{"one", "two"}) {
				t.Fatalf("restored list = %q", got)
			}
		}},
		{account.ProductionEnvironmentsKey, func(t *testing.T, device *testDevice, _ string) {
			putPreferenceSetting(t, device, "ai.production_environments_shared", `{"items":`, 1)
		}, func(t *testing.T, device *testDevice, _ string) { requireNames(t, device, "live") }},
		{account.ForwardRulesKey, func(t *testing.T, device *testDevice, _ string) {
			putPreferenceSetting(t, device, forwardRulesSharedSettingKey, `{"items":`, 1)
		}, func(t *testing.T, device *testDevice, _ string) {
			if got := len(deviceRules(t, device)); got != 1 {
				t.Fatalf("%d rules, want 1", got)
			}
		}},
	} {
		t.Run(test.key, func(t *testing.T) {
			server, userID, a, b := newMergedPair(t)
			asset, err := a.db.AssetCreate(ctx, store.AssetInput{Kind: "ssh", Name: "web", Host: testPtr("10.0.0.1")})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.ForwardRuleSave(ctx, store.ForwardRuleInput{AssetID: asset.ID, Name: "db", ListenPort: 5432, TargetHost: "127.0.0.1", TargetPort: 5432}); err != nil {
				t.Fatal(err)
			}
			setProductionNames(t, a, "live")
			putMergedOverride(t, a, userID, hidden, mergeset.Item{ID: "one", At: 5}, mergeset.Item{ID: "two", At: 6})
			syncDevice(t, a, server, "alice", mergedTestPassword)
			syncDevice(t, b, server, "alice", mergedTestPassword)
			blob := func() []byte {
				t.Helper()
				var row store.UserSyncObject
				if err := server.db.GORM().Where("id = ?", preferenceObjectPrefix+test.key).First(&row).Error; err != nil {
					t.Fatal(err)
				}
				return row.Blob
			}
			before := blob()

			test.damage(t, b, userID)
			group := ids.New()
			putDeviceGroup(t, b, group, nil, "Office", 5)
			if report := syncDevice(t, b, server, "alice", mergedTestPassword); len(report.Warnings) != 1 {
				t.Fatalf("warnings = %q, want one about the damaged list", report.Warnings)
			}
			if !serverObjectIDs(t, server)[group] {
				t.Fatal("the damaged list kept other content from syncing")
			}
			if !slices.Equal(blob(), before) {
				t.Fatal("the damaged list replaced the account's copy")
			}
			if report := syncDevice(t, b, server, "alice", mergedTestPassword); len(report.Warnings) != 0 {
				t.Fatalf("warnings after the restore = %q", report.Warnings)
			}
			test.check(t, b, userID)
			syncDevice(t, a, server, "alice", mergedTestPassword)
			test.check(t, a, userID)
		})
	}
}

// A browser learns what its comparison leaves out.
func TestCollectPreferencesReportsWhatItLeavesOut(t *testing.T) {
	instance := newTestInstance(t, false)
	ctx := WithUserID(context.Background(), "alice")
	if err := instance.db.SettingSet(ctx, "prefs.user.alice.explorer.hiddenAssets", `{"items":`); err != nil {
		t.Fatal(err)
	}
	result, err := instance.service.CollectPreferences(ctx)
	if err != nil || len(result) != 1 || result[0].Warning == "" {
		t.Fatalf("collected %+v, %v; want one warning", result, err)
	}
}
