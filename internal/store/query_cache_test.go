package store

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"gorm.io/gorm"
)

func TestStoreQueryTemplateConcurrentReuse(t *testing.T) {
	ctx := context.Background()
	db, _ := fileStore(t)
	if _, err := db.AssetEnsureBuiltinLocal(ctx); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			key := fmt.Sprintf("worker.%d", worker)
			for round := 0; round < 15; round++ {
				want := fmt.Sprintf("value-%d-%d", worker, round)
				if err := db.SettingSet(ctx, key, want); err != nil {
					t.Errorf("worker %d SettingSet: %v", worker, err)
					return
				}
				got, found, err := db.SettingGet(ctx, key)
				if err != nil || !found || got != want {
					t.Errorf("worker %d SettingGet = %q, %v, %v; want %q", worker, got, found, err, want)
					return
				}
				if _, err := db.TranscriptHosts(ctx); err != nil {
					t.Errorf("worker %d TranscriptHosts (aliased template): %v", worker, err)
					return
				}
				if _, err := db.TranscriptListByAsset(ctx, BuiltinLocalAssetID, 10); err != nil {
					t.Errorf("worker %d TranscriptListByAsset after alias: %v", worker, err)
					return
				}
				row, err := db.AssetGet(ctx, BuiltinLocalAssetID)
				if err != nil || row.ID != BuiltinLocalAssetID {
					t.Errorf("worker %d AssetGet = %+v, %v", worker, row, err)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
}

func TestStoreQueryOnBindsTransactionsAndPreservesSchema(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	rollback := errors.New("rollback")
	err := db.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row := TranscriptRow{ID: ids.New(), SessionID: "s1", TabID: "tab-1", AssetID: "asset-1"}
		if err := db.queryOn(tx, db.q.TranscriptRow.WithContext(ctx)).Create(&row); err != nil {
			return err
		}
		transcript := db.q.TranscriptRow
		if _, err := db.queryOn(tx, transcript.WithContext(ctx)).
			Where(transcript.ID.Eq(row.ID)).
			UpdateColumns(map[string]any{"bytes": 42}); err != nil {
			return err
		}
		loaded, err := db.queryOn(tx, transcript.WithContext(ctx)).Where(transcript.ID.Eq(row.ID)).First()
		if err != nil || loaded.Bytes != 42 {
			return fmt.Errorf("loaded = %+v, err = %v", loaded, err)
		}
		count, err := db.queryOn(tx, transcript.WithContext(ctx)).Where(transcript.ID.Eq(row.ID)).Count()
		if err != nil || count != 1 {
			return fmt.Errorf("count = %d, err = %v", count, err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("transaction error = %v, want rollback", err)
	}
	transcript := db.q.TranscriptRow
	count, err := transcript.WithContext(ctx).Count()
	if err != nil || count != 0 {
		t.Fatalf("rolled-back write leaked outside transaction: count=%d err=%v", count, err)
	}

	committedID := ids.New()
	if err := db.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return db.queryOn(tx, db.q.TranscriptRow.WithContext(ctx)).Create(&TranscriptRow{
			ID: committedID, SessionID: "s2", TabID: "tab-1", AssetID: "asset-1",
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TranscriptGet(ctx, committedID); err != nil {
		t.Fatalf("committed write missing: %v", err)
	}
}

func TestStoreQueryTemplateIsolatedPerDatabase(t *testing.T) {
	ctx := context.Background()
	db1, _ := fileStore(t)
	db2, _ := fileStore(t)
	if db1.q == db2.q {
		t.Fatal("separate Store instances must not share a query template")
	}
	if err := db1.SettingSet(ctx, "shared.key", "one"); err != nil {
		t.Fatal(err)
	}
	if err := db2.SettingSet(ctx, "shared.key", "two"); err != nil {
		t.Fatal(err)
	}
	if got, _, err := db1.SettingGet(ctx, "shared.key"); err != nil || got != "one" {
		t.Fatalf("db1 setting = %q, %v", got, err)
	}
	if got, _, err := db2.SettingGet(ctx, "shared.key"); err != nil || got != "two" {
		t.Fatalf("db2 setting = %q, %v", got, err)
	}
}

func TestTranscriptAppendChunksExistencePrecheckKeepsOwnerScope(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	chunk := []TranscriptChunkRow{{Seq: 0, TabID: "tab-1", TS: 1001, Data: []byte("output")}}
	requireCode(t, db.TranscriptAppendChunks(ctx, ids.New(), chunk), ipc.CodeNotFound)

	ownerCtx := ipc.WithUserID(ctx, "user-a")
	id := ids.New()
	if err := db.TranscriptStart(ownerCtx, TranscriptRow{
		ID: id, SessionID: "s1", TabID: "tab-1", AssetID: "asset-1", StartedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	otherCtx := ipc.WithUserID(ctx, "user-b")
	requireCode(t, db.TranscriptAppendChunks(otherCtx, id, chunk), ipc.CodeNotFound)

	if err := db.TranscriptAppendChunks(ownerCtx, id, chunk); err != nil {
		t.Fatalf("owner append failed: %v", err)
	}
	row, err := db.TranscriptGet(ownerCtx, id)
	if err != nil || row.Chunks != 1 || row.Bytes != int64(len("output")) {
		t.Fatalf("transcript after owner-only append = %+v, err=%v", row, err)
	}
}

func TestStoreQueryTemplateAvoidsFullDAORebuild(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	if err := db.SettingSet(ctx, "alloc.key", "v"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SettingGet(ctx, "alloc.key"); err != nil {
		t.Fatal(err)
	}
	if err := db.db.Transaction(func(tx *gorm.DB) error {
		allocs := testing.AllocsPerRun(50, func() {
			transcript := db.q.TranscriptRow
			do := db.queryOn(tx, transcript.WithContext(ctx)).Where(transcript.ID.Eq("missing"))
			if do == nil {
				t.Fatal("nil DAO")
			}
		})
		if allocs > 32 {
			t.Fatalf("binding one transaction DAO allocated %.0f objects, want <= 32", allocs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var before, after runtime.MemStats
	const rounds = 50
	runtime.ReadMemStats(&before)
	for i := 0; i < rounds; i++ {
		if _, _, err := db.SettingGet(ctx, "alloc.key"); err != nil {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&after)
	if perCall := (after.TotalAlloc - before.TotalAlloc) / rounds; perCall > 64<<10 {
		t.Fatalf("SettingGet allocated %d bytes per call; cached template must avoid the ~300KB query.Use rebuild", perCall)
	}
}

func TestStoreSettingPrefixAvoidsFullDAORebuild(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	if err := db.SettingSet(ctx, "alloc.prefix.key", "v"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SettingRowsWithPrefix(ctx, "alloc.prefix."); err != nil {
		t.Fatal(err)
	}

	var before, after runtime.MemStats
	const rounds = 50
	runtime.ReadMemStats(&before)
	for range rounds {
		rows, err := db.SettingRowsWithPrefix(ctx, "alloc.prefix.")
		if err != nil || len(rows) != 1 {
			t.Fatalf("SettingRowsWithPrefix returned %d rows, err=%v", len(rows), err)
		}
	}
	runtime.ReadMemStats(&after)
	if perCall := (after.TotalAlloc - before.TotalAlloc) / rounds; perCall > 64<<10 {
		t.Fatalf("SettingRowsWithPrefix allocated %d bytes per call; cached template must avoid the ~300KB query.Use rebuild", perCall)
	}
}
