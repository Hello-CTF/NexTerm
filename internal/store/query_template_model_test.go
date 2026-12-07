package store

import (
	"context"
	"sort"
	"testing"
)

// A map update through a cached template must not write into the template's
// shared Statement.Model: gorm copies map values into the update's Model, and a
// primary key left there would filter every later query of that table.
func TestStoreQueryTemplateMapUpdateDoesNotLeakIntoLaterQueries(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	for _, key := range []string{"leak.a", "leak.b", "leak.c"} {
		if err := db.SettingSet(ctx, key, "v"); err != nil {
			t.Fatal(err)
		}
	}
	setting := db.q.Setting
	if _, err := setting.WithContext(ctx).Where(setting.Key.Eq("leak.a")).UpdateColumns(map[string]any{"key": "leak.renamed", "value": "w"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"leak.b", "leak.c", "leak.renamed"} {
		if _, found, err := db.SettingGet(ctx, key); err != nil || !found {
			t.Fatalf("SettingGet(%q) found=%v err=%v after a map update", key, found, err)
		}
	}
	var keys []string
	if err := setting.WithContext(ctx).Where(setting.Key.Like("leak.%")).Pluck(setting.Key, &keys); err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	if len(keys) != 3 || keys[0] != "leak.b" || keys[1] != "leak.c" || keys[2] != "leak.renamed" {
		t.Fatalf("keys after map update = %v", keys)
	}
	var rows []Setting
	if err := setting.WithContext(ctx).Where(setting.Key.Like("leak.%")).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("Scan after map update returned %d rows, want 3", len(rows))
	}
	if _, err := setting.WithContext(ctx).Where(setting.Key.Eq("leak.b")).Delete(); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := db.SettingGet(ctx, "leak.renamed"); !found {
		t.Fatal("Delete of another key removed the renamed row")
	}
}

func TestNewQueryTemplateModelsStayZero(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	q := NewQuery(db.GORM())
	if err := db.SettingSet(ctx, "zero.a", "v"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Setting.WithContext(ctx).Where(q.Setting.Key.Eq("zero.a")).UpdateColumns(map[string]any{"value": "w"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Setting.WithContext(ctx).Where(q.Setting.Key.Eq("zero.a")).Update(q.Setting.Value, "x"); err != nil {
		t.Fatal(err)
	}
	model, _ := q.Setting.WithContext(ctx).UnderlyingDB().Statement.Model.(*Setting)
	if model == nil || *model != (Setting{}) {
		t.Fatalf("template model mutated: %+v", model)
	}
}
