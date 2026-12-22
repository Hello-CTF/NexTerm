package sync

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

const mergedTestPassword = "alice-pw-123"

func newMergedPair(t *testing.T) (server *testSyncServer, userID string, a, b *testDevice) {
	t.Helper()
	server = newTestSyncServer(t)
	server.createUser(t, "alice", mergedTestPassword)
	userID = serverUserID(t, server, "alice", mergedTestPassword)
	a, b = newTestDevice(t), newTestDevice(t)
	for _, device := range []*testDevice{a, b} {
		enableDeviceKindOptIn(t, device, userID)
	}
	return server, userID, a, b
}

func productionNames(t *testing.T, device *testDevice) []string {
	t.Helper()
	names, err := guard.ConfiguredProductionEnvironments(context.Background(), device.db)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

func setProductionNames(t *testing.T, device *testDevice, names ...string) {
	t.Helper()
	if err := guard.SetProductionEnvironments(context.Background(), device.db, names); err != nil {
		t.Fatal(err)
	}
}

func requireNames(t *testing.T, device *testDevice, want ...string) {
	t.Helper()
	if got := productionNames(t, device); !slices.Equal(got, want) {
		t.Fatalf("production names = %q, want %q", got, want)
	}
}

// Every device gets the names of all of them; only a removal by a person takes one away.
func TestProductionNamesMergeAcrossDevices(t *testing.T) {
	server, _, a, b := newMergedPair(t)
	sync := func(devices ...*testDevice) {
		t.Helper()
		for _, device := range devices {
			syncDevice(t, device, server, "alice", mergedTestPassword)
		}
	}
	// A removal made before this device joined the account says nothing about the names of the others.
	setProductionNames(t, a, "live", "staging")
	setProductionNames(t, a, "live")
	setProductionNames(t, b, "staging", "eu")
	sync(a, b, a)
	requireNames(t, a, "eu", "live", "staging")
	requireNames(t, b, "eu", "live", "staging")

	// Edits on both sides at once: one adds, one removes.
	setProductionNames(t, a, "eu", "live")
	setProductionNames(t, b, "eu", "live", "staging", "us")
	sync(a, b, a)
	requireNames(t, a, "eu", "live", "us")
	requireNames(t, b, "eu", "live", "us")
	requireDeviceQuiescent(t, a, server, "alice", mergedTestPassword)
	requireDeviceQuiescent(t, b, server, "alice", mergedTestPassword)

	// The names stay out of what the server can read.
	for id := range serverObjectIDs(t, server) {
		if strings.Contains(id, "staging") || strings.Contains(id, "live") {
			t.Fatalf("the server sees a name in the object id %q", id)
		}
	}
}

// An earlier version writes only the plain list. Losing a name there does not weaken this device.
func TestProductionNamesSurviveADowngrade(t *testing.T) {
	server, _, a, b := newMergedPair(t)
	setProductionNames(t, a, "live")
	syncDevice(t, a, server, "alice", mergedTestPassword)
	if err := a.db.SettingSet(context.Background(), guard.ProductionEnvironmentsSettingKey, `["eu"]`); err != nil {
		t.Fatal(err)
	}
	requireNames(t, a, "eu", "live")
	syncDevice(t, a, server, "alice", mergedTestPassword)
	syncDevice(t, b, server, "alice", mergedTestPassword)
	requireNames(t, b, "eu", "live")
}

func putMergedOverride(t *testing.T, device *testDevice, userID, key string, items ...mergeset.Item) {
	t.Helper()
	raw := json.RawMessage(mergeset.New(items).JSON())
	if _, err := account.NewPreferences(device.db).UpdateUserOverrides(context.Background(), userID, map[string]json.RawMessage{key: raw}, nil); err != nil {
		t.Fatal(err)
	}
}

func liveIDs(t *testing.T, device *testDevice, userID, key string) []string {
	t.Helper()
	overrides, err := account.NewPreferences(device.db).UserOverrides(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	set, ok := account.ParseMergedPreference(key, overrides[key])
	if !ok {
		t.Fatalf("stored %s = %s", key, overrides[key])
	}
	names := []string{}
	for _, item := range set.Live() {
		names = append(names, item.ID)
	}
	return names
}

func TestHiddenAssetsMergeAcrossDevices(t *testing.T) {
	const key = "explorer.hiddenAssets"
	server, userID, a, b := newMergedPair(t)
	putMergedOverride(t, a, userID, key, mergeset.Item{ID: "one", At: 10}, mergeset.Item{ID: "two", At: 10})
	putMergedOverride(t, b, userID, key, mergeset.Item{ID: "three", At: 5})
	syncDevice(t, a, server, "alice", mergedTestPassword)
	syncDevice(t, b, server, "alice", mergedTestPassword)
	// This device edits an older view of the list: only its own change counts.
	putMergedOverride(t, a, userID, key, mergeset.Item{ID: "one", At: 20, Removed: true})
	syncDevice(t, a, server, "alice", mergedTestPassword)
	syncDevice(t, b, server, "alice", mergedTestPassword)
	for _, device := range []*testDevice{a, b} {
		if got := liveIDs(t, device, userID, key); !slices.Equal(got, []string{"three", "two"}) {
			t.Fatalf("hidden assets = %q", got)
		}
	}
	requireDeviceQuiescent(t, a, server, "alice", mergedTestPassword)
	requireDeviceQuiescent(t, b, server, "alice", mergedTestPassword)
}

// The browser applies the account's copy to the server workspace, collects the merged list and sends that.
func TestBrowserApplyMergesTheList(t *testing.T) {
	const key = "explorer.hiddenAssets"
	instance := newTestInstance(t, true, WithMetadata("test", false))
	ctx := WithUserID(context.Background(), "user-1")
	if _, err := account.NewPreferences(instance.db).UpdateUserOverrides(ctx, "user-1", map[string]json.RawMessage{
		key: json.RawMessage(`{"items":[{"id":"here","at":5}]}`),
	}, nil); err != nil {
		t.Fatal(err)
	}
	remote := applyPreference(t, key, json.RawMessage(`{"items":[{"id":"there","at":5}]}`), 7)
	result, err := instance.service.ApplyObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{remote}})
	if err != nil || result.Applied != 1 {
		t.Fatalf("apply = %+v, %v", result, err)
	}
	collected, err := instance.service.CollectPreferences(ctx)
	if err != nil || len(collected) != 1 || collected[0].UpdatedAt <= 7 {
		t.Fatalf("collected = %+v, %v", collected, err)
	}
	set, ok := account.ParseMergedPreference(key, collected[0].Value)
	if !ok || len(set.Live()) != 2 {
		t.Fatalf("merged value = %s", collected[0].Value)
	}
}

func deviceRules(t *testing.T, device *testDevice) map[string]store.ForwardRuleRow {
	t.Helper()
	rows, err := device.db.ForwardRuleList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]store.ForwardRuleRow{}
	for _, row := range rows {
		byID[row.ID] = row
	}
	return byID
}

func TestForwardRulesSync(t *testing.T) {
	ctx := context.Background()
	server, _, a, b := newMergedPair(t)
	sync := func(devices ...*testDevice) {
		t.Helper()
		for _, device := range devices {
			syncDevice(t, device, server, "alice", mergedTestPassword)
		}
	}
	asset, err := a.db.AssetCreate(ctx, store.AssetInput{Kind: "ssh", Name: "web", Host: testPtr("10.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	rule, err := a.db.ForwardRuleSave(ctx, store.ForwardRuleInput{AssetID: asset.ID, Name: "db", ListenPort: 5432, TargetHost: "127.0.0.1", TargetPort: 5432, AutoStart: true})
	if err != nil {
		t.Fatal(err)
	}
	sync(a, b)
	received, found := deviceRules(t, b)[rule.ID]
	if !found || received.ListenPort != 5432 || received.AssetID != asset.ID || received.AutoStart {
		t.Fatalf("received rule = %+v found=%v, want it without auto-start", received, found)
	}

	// Auto-start belongs to the device: switching it sends nothing and an edit elsewhere keeps it.
	if _, err := b.db.ForwardRuleSetAutoStart(ctx, rule.ID, true); err != nil {
		t.Fatal(err)
	}
	requireDeviceQuiescent(t, b, server, "alice", mergedTestPassword)
	waitForClockToAdvance(t)
	if _, err := a.db.ForwardRuleSave(ctx, store.ForwardRuleInput{ID: rule.ID, AssetID: asset.ID, Name: "db", ListenPort: 6432, TargetHost: "127.0.0.1", TargetPort: 5432}); err != nil {
		t.Fatal(err)
	}

	// A running rule keeps its definition until it stops.
	running := true
	b.engine.forwardRuleBusy = func(string) bool { return running }
	sync(a, b)
	if got := deviceRules(t, b)[rule.ID]; got.ListenPort != 5432 {
		t.Fatalf("a running rule was changed: %+v", got)
	}
	running = false
	sync(b)
	if got := deviceRules(t, b)[rule.ID]; got.ListenPort != 6432 || !got.AutoStart {
		t.Fatalf("rule after it stopped = %+v", got)
	}

	if err := b.db.ForwardRuleDelete(ctx, rule.ID); err != nil {
		t.Fatal(err)
	}
	sync(b, a)
	if _, found := deviceRules(t, a)[rule.ID]; found {
		t.Fatal("the deleted rule is still on the other device")
	}
	requireDeviceQuiescent(t, a, server, "alice", mergedTestPassword)
	requireDeviceQuiescent(t, b, server, "alice", mergedTestPassword)
}

// A rule whose host has not arrived waits for it and is not taken for a rule deleted here.
func TestForwardRuleWaitsForItsHost(t *testing.T) {
	ctx := context.Background()
	device := newTestDevice(t)
	id, assetID := ids.New(), ids.New()
	value, err := json.Marshal(account.SyncedForwardRule{AssetID: assetID, Name: "db", ListenPort: 5432, TargetHost: "127.0.0.1", TargetPort: 5432, CreatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	remote := mergeset.New([]mergeset.Item{{ID: id, At: 10, Value: value}})
	if _, err := device.engine.applySharedForwardRules(ctx, "user-1", remote, 10, &SyncReport{}); err != nil {
		t.Fatal(err)
	}
	set, _, found, err := device.engine.sharedForwardRules(ctx, "user-1")
	if err != nil || !found || !set.Equal(remote) || len(deviceRules(t, device)) != 0 {
		t.Fatalf("waiting rule: set=%s found=%v err=%v", set.JSON(), found, err)
	}
	putDeviceAsset(t, device, store.AssetRow{ID: assetID, Kind: "ssh", Name: "web", Host: testPtr("10.0.0.1"), OptionsJSON: "{}", Tags: "[]", CreatedAt: 1, UpdatedAt: 1})
	if set, _, _, err = device.engine.sharedForwardRules(ctx, "user-1"); err != nil || !set.Equal(remote) {
		t.Fatalf("set after the host arrived = %s, %v", set.JSON(), err)
	}
	if _, found := deviceRules(t, device)[id]; !found {
		t.Fatal("the rule was not stored once its host arrived")
	}
}

// GPU acceleration stays on the device, whatever an earlier version left in the account.
func TestGPUAccelerationDoesNotSync(t *testing.T) {
	server, userID, a, b := newMergedPair(t)
	key := "prefs.user." + userID + ".terminal.gpuAcceleration"
	putPreferenceSetting(t, a, key, `"off"`, time.Now().UnixMilli())
	syncDevice(t, a, server, "alice", mergedTestPassword)
	syncDevice(t, b, server, "alice", mergedTestPassword)
	if _, _, found := readPreferenceSetting(t, b, key); found || serverObjectIDs(t, server)["preference:terminal.gpuAcceleration"] {
		t.Fatal("GPU acceleration was sent")
	}
	var report SyncReport
	old, err := marshalObject(preferenceObject{ID: "preference:terminal.gpuAcceleration", Key: "terminal.gpuAcceleration", Value: json.RawMessage(`"on"`), UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if applied, _ := b.engine.applyPreferenceObject(context.Background(), old, &report, userID); applied || len(report.Warnings) != 0 {
		t.Fatalf("an object from an earlier version was applied: %+v", report)
	}
}

// A list written by a newer version is neither applied nor replaced by the smaller list of this one.
func TestUnreadableMergedListIsLeftAlone(t *testing.T) {
	const key = "explorer.hiddenAssets"
	server := newTestSyncServer(t)
	dek := server.createUser(t, "alice", mergedTestPassword)
	userID := serverUserID(t, server, "alice", mergedTestPassword)
	device := newTestDevice(t)
	enableDeviceKindOptIn(t, device, userID)
	id := preferenceObjectPrefix + key
	pushGroupDependencyObject(t, server, userID, dek, id, KindPreference, preferenceObject{
		ID: id, Key: key, Value: json.RawMessage(`{"items":[{"id":"there","at":5,"pinned":true}]}`), UpdatedAt: 5,
	})
	blob := func() []byte {
		t.Helper()
		var row store.UserSyncObject
		if err := server.db.GORM().Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row.Blob
	}
	before := blob()
	putMergedOverride(t, device, userID, key, mergeset.Item{ID: "here", At: 10})
	for range 2 {
		if report := syncDevice(t, device, server, "alice", mergedTestPassword); len(report.Warnings) == 0 {
			t.Fatal("the skipped list was not reported")
		}
	}
	if !slices.Equal(blob(), before) {
		t.Fatal("the newer list was replaced")
	}
	if got := liveIDs(t, device, userID, key); !slices.Equal(got, []string{"here"}) {
		t.Fatalf("local list = %q", got)
	}
}

// The browser re-encodes the payload; src/test/auth-sync-payload.test.ts reads the same file.
func TestMergedPreferencePayloadEncoding(t *testing.T) {
	want, err := os.ReadFile("testdata/merged_preference_payload.json")
	if err != nil {
		t.Fatal(err)
	}
	const key = "explorer.connectTemplates"
	set := mergeset.New([]mergeset.Item{
		{ID: "tpl-1", At: 1700000000000, Value: json.RawMessage(`{"name":"a <b> & c","draft":{"host":"x\u2028y"}}`)},
		{ID: "tpl-2", At: 1700000000001, Removed: true},
	})
	got, err := marshalObject(preferenceObject{ID: preferenceObjectPrefix + key, Key: key, Value: json.RawMessage(set.JSON()), UpdatedAt: 1700000000001})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != strings.TrimSpace(string(want)) {
		t.Fatalf("payload = %s", got)
	}
}
