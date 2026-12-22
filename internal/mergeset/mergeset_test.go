package mergeset

import (
	"encoding/json"
	"fmt"
	"testing"
)

func anyValue(_ string, raw json.RawMessage) (json.RawMessage, bool) { return raw, true }

func TestMergeConvergesInAnyOrder(t *testing.T) {
	a := New([]Item{{ID: "a", At: 5}, {ID: "b", At: 9, Removed: true}, {ID: "c", At: 3, Value: json.RawMessage(`1`)}})
	b := New([]Item{{ID: "b", At: 7}, {ID: "c", At: 3, Value: json.RawMessage(`2`)}, {ID: "d", At: 4}})
	c := New([]Item{{ID: "a", At: 5, Removed: true}, {ID: "d", At: 6, Removed: true}})
	want := Merge(Merge(a, b), c)
	for name, got := range map[string]Set{"a(bc)": Merge(a, Merge(b, c)), "cba": Merge(Merge(c, b), a), "again": Merge(want, a)} {
		if !got.Equal(want) {
			t.Fatalf("%s = %s, want %s", name, got.JSON(), want.JSON())
		}
	}
	// On a tie the entry stays; a later removal wins; an addition of the other copy is kept.
	if live := want.Live(); len(live) != 2 || live[0].ID != "a" || live[1].ID != "c" || string(live[1].Value) != "2" {
		t.Fatalf("live entries = %+v", live)
	}
}

func TestReconcileSendsOnlyWhatTheRemoteLacks(t *testing.T) {
	local, remote := New([]Item{{ID: "a", At: 1}}), New([]Item{{ID: "b", At: 1}})
	both := Reconcile(local, 10, remote, 20)
	if !both.Write || !both.Changed || both.Same || both.Revision != 21 {
		t.Fatalf("merged outcome = %+v", both)
	}
	other := Reconcile(remote, 20, both.Set, both.Revision)
	if !other.Write || !other.Changed || !other.Same || other.Revision != 21 {
		t.Fatalf("the other device = %+v", other)
	}
	if settled := Reconcile(other.Set, other.Revision, both.Set, both.Revision); settled.Write || !settled.Same {
		t.Fatalf("settled outcome = %+v", settled)
	}
	if ahead := Reconcile(both.Set, 30, remote, 20); ahead.Write || ahead.Same || ahead.Revision != 30 {
		t.Fatalf("a newer local superset = %+v", ahead)
	}
}

func TestTrimForgetsOldRemovalsOnly(t *testing.T) {
	var items []Item
	for index := range MaxRemoved + 50 {
		items = append(items, Item{ID: fmt.Sprintf("gone-%03d", index), At: int64(index + 1), Removed: true})
	}
	for index := range 20 {
		items = append(items, Item{ID: fmt.Sprintf("kept-%03d", index), At: 1})
	}
	set := New(items)
	if len(set.Live()) != 20 || len(set.Items) != 20+MaxRemoved {
		t.Fatalf("live %d, all %d", len(set.Live()), len(set.Items))
	}
	if _, found := set.Get("gone-000"); found {
		t.Fatal("the oldest removal must be forgotten first")
	}
}

func TestParseRejectsUnusableSets(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{}`, `{"items":[{"id":"","at":1}]}`, `{"items":[{"id":"a","at":0}]}`, `{"items":[],"x":1}`} {
		if _, ok := Parse(json.RawMessage(raw), 0, anyValue); ok {
			t.Errorf("%s was accepted", raw)
		}
	}
	set, ok := Parse(json.RawMessage(`{"items":[{"id":"b","at":2},{"id":"a","at":1,"removed":true,"value":1}]}`), 0, anyValue)
	if !ok || set.JSON() != `{"items":[{"id":"a","at":1,"removed":true},{"id":"b","at":2}]}` {
		t.Fatalf("canonical = %s, %v", set.JSON(), ok)
	}
}
