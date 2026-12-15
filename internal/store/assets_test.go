package store

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func TestBuiltinAssetLifecycle(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	first, err := db.AssetEnsureBuiltinLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.AssetEnsureBuiltinLocal(ctx)
	if err != nil || second.CreatedAt != first.CreatedAt {
		t.Fatalf("seed not idempotent: %+v err=%v", second, err)
	}
	if !first.Builtin || first.Kind != "local" || first.Sort != -1 {
		t.Fatalf("unexpected built-in asset: %+v", first)
	}
	_, err = db.AssetCreate(ctx, AssetInput{Kind: "ssh", Name: " web-01 ", Host: ptr("10.0.0.1"), OptionsJSON: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	assets, err := db.AssetList(ctx, false)
	if err != nil || len(assets) != 2 || assets[0].ID != BuiltinLocalAssetID {
		t.Fatalf("built-in not first: %+v err=%v", assets, err)
	}
	requireCode(t, db.AssetDelete(ctx, BuiltinLocalAssetID), ipc.CodeBadParam)
	if _, err := db.DB().Exec("UPDATE asset SET deleted_at=1 WHERE id=?", BuiltinLocalAssetID); err != nil {
		t.Fatal(err)
	}
	revived, err := db.AssetEnsureBuiltinLocal(ctx)
	if err != nil || revived.DeletedAt != nil {
		t.Fatalf("revive failed: %+v err=%v", revived, err)
	}
}

func TestGroupCycleAndAssetSoftDeleteSearch(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	parent, err := db.GroupCreate(ctx, GroupInput{Name: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := db.GroupCreate(ctx, GroupInput{Name: "child", ParentID: &parent.ID})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.GroupUpdate(ctx, parent.ID, GroupPatch{ParentID: Value(child.ID)})
	requireCode(t, err, ipc.CodeBadParam)

	asset, err := db.AssetCreate(ctx, AssetInput{GroupID: &child.ID, Kind: "ssh", Name: "Web", Host: ptr("Example.ORG"), Username: ptr("root"), OptionsJSON: "{}", Tags: "production"})
	if err != nil {
		t.Fatal(err)
	}
	matches, err := db.AssetSearch(ctx, "example.org")
	if err != nil || len(matches) != 1 {
		t.Fatalf("search results=%v err=%v", matches, err)
	}
	updated, err := db.AssetUpdate(ctx, asset.ID, AssetPatch{Host: Null[string](), Name: ptr(" renamed ")})
	if err != nil || updated.Host != nil || updated.Name != "renamed" {
		t.Fatalf("patch result=%+v err=%v", updated, err)
	}
	if err := db.AssetDelete(ctx, asset.ID); err != nil {
		t.Fatal(err)
	}
	active, _ := db.AssetList(ctx, false)
	all, _ := db.AssetList(ctx, true)
	if len(active) != 0 || len(all) != 1 || all[0].DeletedAt == nil {
		t.Fatalf("soft delete active=%d all=%+v", len(active), all)
	}
}

func TestSyncUpsertsPreserveLocalFacts(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	row := AssetRow{ID: ids.New(), Kind: "ssh", Name: "origin", OptionsJSON: "{}", CreatedAt: 123, UpdatedAt: 456}
	created, err := db.AssetUpsert(ctx, row)
	if err != nil || !created {
		t.Fatalf("insert created=%v err=%v", created, err)
	}
	row.Name = "updated"
	row.CreatedAt = 999
	row.DeletedAt = ptr(int64(777))
	created, err = db.AssetUpsert(ctx, row)
	if err != nil || created {
		t.Fatalf("update created=%v err=%v", created, err)
	}
	got, err := db.AssetGet(ctx, row.ID)
	if err != nil || got.CreatedAt != 123 || got.Name != "updated" || got.DeletedAt == nil {
		t.Fatalf("upsert result=%+v err=%v", got, err)
	}
	row.ID = BuiltinLocalAssetID
	_, err = db.AssetUpsert(ctx, row)
	requireCode(t, err, ipc.CodeBadParam)

	groupCreated, err := db.GroupUpsert(ctx, ids.New(), nil, " group ", 1, 100, 200)
	if err != nil || !groupCreated {
		t.Fatalf("group upsert created=%v err=%v", groupCreated, err)
	}
}

func TestCredentialUsageAndForeignKeyCleanup(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	credentialID, err := db.CredentialPut(ctx, CredentialInput{Name: "login", Kind: "password", Nonce: make([]byte, 12), Blob: []byte{1, 2, 3}, KEKHint: "master:0"})
	if err != nil {
		t.Fatal(err)
	}
	asset, err := db.AssetCreate(ctx, AssetInput{Kind: "ssh", Name: "web", CredID: &credentialID, OptionsJSON: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	usage, err := db.CredentialUsage(ctx, credentialID)
	if err != nil || len(usage) != 1 || usage[0].ID != asset.ID {
		t.Fatalf("usage=%+v err=%v", usage, err)
	}
	if err := db.CredentialDelete(ctx, credentialID); err != nil {
		t.Fatal(err)
	}
	asset, err = db.AssetGet(ctx, asset.ID)
	if err != nil || asset.CredID != nil {
		t.Fatalf("credential reference not cleared: %+v err=%v", asset, err)
	}
}

func TestAssetUpdateAppliesConcurrentDisjointPatches(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	asset, err := db.AssetCreate(ctx, AssetInput{Kind: "ssh", Name: "web", Host: ptr("10.0.0.1"), Username: ptr("old"), OptionsJSON: "{}", Tags: "a", Note: "n"})
	if err != nil {
		t.Fatal(err)
	}
	patches := []AssetPatch{
		{Name: ptr("web-2")},
		{Tags: ptr("b")},
		{Note: ptr("n2")},
		{Host: Value("10.0.0.2")},
		{Sort: ptr(int64(5))},
		{Username: Value("root")},
		{Port: Value(int32(2222))},
	}
	var wg sync.WaitGroup
	for _, patch := range patches {
		wg.Add(1)
		go func(patch AssetPatch) {
			defer wg.Done()
			if _, err := db.AssetUpdate(ctx, asset.ID, patch); err != nil {
				t.Error(err)
			}
		}(patch)
	}
	wg.Wait()
	got, err := db.AssetGet(ctx, asset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "web-2" || got.Tags != "b" || got.Note != "n2" || got.Host == nil || *got.Host != "10.0.0.2" ||
		got.Sort != 5 || got.Username == nil || *got.Username != "root" || got.Port == nil || *got.Port != 2222 {
		t.Fatalf("concurrent patches lost fields: %+v", got)
	}
}

func TestAssetUpdateEmptyPatchAndMissingAsset(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	asset, err := db.AssetCreate(ctx, AssetInput{Kind: "ssh", Name: "web", Host: ptr("10.0.0.1"), OptionsJSON: "{}", Tags: "a"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.AssetUpdate(ctx, asset.ID, AssetPatch{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "web" || got.Host == nil || *got.Host != "10.0.0.1" || got.Tags != "a" {
		t.Fatalf("empty patch must keep row: %+v", got)
	}
	_, err = db.AssetUpdate(ctx, ids.New(), AssetPatch{Name: ptr("x")})
	requireCode(t, err, ipc.CodeNotFound)
}

func TestBuiltinAssetChineseCompatibility(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	row, err := db.AssetEnsureBuiltinLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if row.Name != "This device" {
		t.Fatalf("built-in asset name = %q", row.Name)
	}
	if err := db.AssetDelete(ctx, BuiltinLocalAssetID); err == nil || !strings.Contains(err.Error(), "\"This device\" is a built-in asset and cannot be deleted") {
		t.Fatalf("built-in delete error = %v", err)
	}
	_, err = db.AssetUpsert(ctx, AssetRow{ID: BuiltinLocalAssetID})
	if err == nil || !strings.Contains(err.Error(), "The built-in asset \"This device\" does not accept sync writes (each device has an independent identity)") {
		t.Fatalf("built-in sync error = %v", err)
	}
}
