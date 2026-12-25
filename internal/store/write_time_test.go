package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/terminal/staterule"
)

// Another device with a clock that is ahead dated what is changed here. The change and the deletion still have to come
// after it, or the sync takes them back.
func TestLocalChangesFollowTheTimeTheyReplaceDatabase(t *testing.T) {
	ctx := context.Background()
	db := dbtest.NewFixture(t).OpenStore(t)
	ahead := time.Now().Add(time.Hour).UnixMilli()
	newID := func(t *testing.T, model any, values map[string]any) string {
		t.Helper()
		id := ids.New()
		values["id"], values["created_at"], values["updated_at"] = id, int64(1), ahead
		if err := db.GORM().Model(model).Create(values).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	group := func(t *testing.T) string {
		return newID(t, &store.AssetGroupRow{}, map[string]any{"name": "group", "sort": 0})
	}
	snippet := func(t *testing.T) string {
		return newID(t, &store.SnippetRow{}, map[string]any{"name": "snippet", "body": "ls", "steps": `[{"name":"a","command":"ls"},{"name":"b","command":"id"}]`, "sort": 0})
	}
	check := func(t *testing.T, what string, at int64, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if at <= ahead {
			t.Errorf("%s is dated %d, not after %d", what, at, ahead)
		}
	}
	deleted := func(t *testing.T, id string) {
		t.Helper()
		at, err := db.SyncTombstoneTime(ctx, id)
		check(t, "the deletion of "+id, at, err)
	}
	name := "edited"
	t.Run("group", func(t *testing.T) {
		row, err := db.GroupUpdate(ctx, group(t), store.GroupPatch{Name: &name})
		check(t, "the group", row.UpdatedAt, err)
	})
	t.Run("group order", func(t *testing.T) {
		first, second := group(t), group(t)
		if _, err := db.GroupMove(ctx, second, first); err != nil {
			t.Fatal(err)
		}
		rows, err := db.GroupList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		moved := 0
		for _, row := range rows {
			if row.Sort != 0 {
				moved++
				check(t, "a moved group", row.UpdatedAt, nil)
			}
		}
		if moved == 0 {
			t.Fatal("no group moved")
		}
	})
	t.Run("snippet", func(t *testing.T) {
		id := snippet(t)
		if err := db.SnippetUpdate(ctx, id, name, "id"); err != nil {
			t.Fatal(err)
		}
		row, err := db.SnippetGet(ctx, id)
		check(t, "the snippet", row.UpdatedAt, err)
		deleted(t, store.SnippetStepsObjectID(id))
	})
	t.Run("snippet fields", func(t *testing.T) {
		id := snippet(t)
		if err := db.SnippetUpdateFields(ctx, id, store.SnippetPatch{Name: name, Body: "id"}); err != nil {
			t.Fatal(err)
		}
		row, err := db.SnippetGet(ctx, id)
		check(t, "the snippet", row.UpdatedAt, err)
		deleted(t, store.SnippetStepsObjectID(id))
	})
	t.Run("deleted snippet", func(t *testing.T) {
		id := snippet(t)
		// A marker of an earlier deletion is still there.
		if err := db.SyncTombstoneRecord(ctx, id, "snippet", 5); err != nil {
			t.Fatal(err)
		}
		if err := db.SnippetDelete(ctx, id); err != nil {
			t.Fatal(err)
		}
		deleted(t, id)
	})
	t.Run("deleted credential", func(t *testing.T) {
		id := newID(t, &store.CredentialRow{}, map[string]any{"name": "key", "kind": "password", "cipher": store.CipherAES256GCM, "nonce": []byte("n"), "blob": []byte("b"), "kek_hint": "h"})
		if err := db.CredentialDelete(ctx, id); err != nil {
			t.Fatal(err)
		}
		row, err := db.CredentialTombstoneGet(ctx, id)
		check(t, "the deletion of the credential", row.DeletedAt, err)
	})
	t.Run("deleted status rule", func(t *testing.T) {
		row, err := db.StateRuleSyncPut(ctx, store.StateRuleInput{ID: ids.New(), Name: "rule", Scope: store.StateRuleScopeGlobal, Region: staterule.RegionBottom, Pattern: "x", State: "needs_me", Enabled: true, UpdatedAt: ahead}, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.StateRuleDelete(ctx, row.ID); err != nil {
			t.Fatal(err)
		}
		deleted(t, row.ID)
	})
	settings := map[string]func(key string) error{
		"set":      func(key string) error { return db.SettingSet(ctx, key, "new") },
		"set many": func(key string) error { return db.SettingSetMany(ctx, map[string]string{key: "new"}) },
		"set and delete": func(key string) error {
			return db.SettingSetManyDelete(ctx, map[string]string{key: "new"}, "other")
		},
		"set if": func(key string) error {
			_, err := db.SettingSetManyIf(ctx, "guard", "", map[string]string{key: "new"})
			return err
		},
		"update marked": func(key string) error {
			return db.SettingUpdateMarked(ctx, key, "mark", func(string, string, bool) (string, string, error) { return "new", "", nil })
		},
	}
	for what, write := range settings {
		t.Run("setting "+what, func(t *testing.T) {
			key := "test." + what
			if _, err := db.SettingInsertAt(ctx, key, "old", ahead); err != nil {
				t.Fatal(err)
			}
			if err := write(key); err != nil {
				t.Fatal(err)
			}
			at, _, err := db.SettingUpdatedAt(ctx, key)
			check(t, "the setting", at, err)
		})
	}
}
