package store_test

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type savedFixture struct {
	t   *testing.T
	ctx context.Context
	db  *store.Store
}

func newSavedFixture(t *testing.T) savedFixture {
	return savedFixture{t: t, ctx: context.Background(), db: dbtest.NewFixture(t).OpenStore(t)}
}

func (f savedFixture) asset(edit func(*store.AssetInput)) string {
	f.t.Helper()
	host, user, auth := "h.example", "root", "password"
	input := store.AssetInput{Kind: "ssh", Name: "h", Host: &host, Username: &user, AuthKind: &auth, OptionsJSON: "{}"}
	if edit != nil {
		edit(&input)
	}
	row, err := f.db.AssetCreate(f.ctx, input)
	if err != nil {
		f.t.Fatal(err)
	}
	return row.ID
}

func (f savedFixture) credential(kind string) string {
	f.t.Helper()
	id, err := f.db.CredentialPut(f.ctx, store.CredentialInput{Name: "c", Kind: kind, Nonce: []byte(ids.New()), Blob: []byte("x")})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f savedFixture) group(defaults store.GroupDefaults) string {
	f.t.Helper()
	row, err := f.db.GroupCreate(f.ctx, store.GroupInput{Name: "g", Defaults: &defaults})
	if err != nil {
		f.t.Fatal(err)
	}
	return row.ID
}

func (f savedFixture) confirm(ids ...string) {
	f.t.Helper()
	for _, id := range ids {
		fingerprint, err := f.db.ConnectionFingerprint(f.ctx, id)
		if err != nil {
			f.t.Fatal(err)
		}
		if err := f.db.ConnectionConfirm(f.ctx, id, fingerprint); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f savedFixture) confirmed(id string) bool {
	f.t.Helper()
	err := f.db.ConnectionRequireTrustByID(f.ctx, id)
	if _, unconfirmed := store.ConnectionUnconfirmedOf(err); err != nil && !unconfirmed {
		f.t.Fatal(err)
	}
	return err == nil
}

func (f savedFixture) byPerson(id string, patch store.AssetPatch) {
	f.t.Helper()
	f.fromForm(id, f.row(id), patch)
}

func (f savedFixture) row(id string) store.AssetRow {
	f.t.Helper()
	row, err := f.db.AssetGetLive(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return row
}

// fromForm saves a form that was opened with the given row.
func (f savedFixture) fromForm(id string, opened store.AssetRow, patch store.AssetPatch) {
	f.t.Helper()
	if err := f.db.SavedByPerson(f.ctx, []string{id}, store.AssetOpenedAt(f.ctx, id, store.AssetRevision(opened)), func(tx *store.Store) error {
		_, err := tx.AssetUpdate(f.ctx, id, patch)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func options(text string) store.AssetPatch { return store.AssetPatch{OptionsJSON: &text} }

func via(id string) string { return `{"jumpAssetId":"` + id + `"}` }

func TestASaveByAPersonRenewsConfirmedConnections(t *testing.T) {
	f := newSavedFixture(t)
	jump := f.asset(nil)
	host := f.asset(func(in *store.AssetInput) { in.OptionsJSON = via(jump) })
	waiting := f.asset(func(in *store.AssetInput) { in.OptionsJSON = via(jump) })
	f.confirm(jump, host)

	f.byPerson(host, store.AssetPatch{CredID: store.Value(f.credential("password"))})
	if !f.confirmed(host) {
		t.Error("a new password of the host lost the record")
	}
	f.byPerson(jump, store.AssetPatch{CredID: store.Value(f.credential("password"))})
	if !f.confirmed(host) || !f.confirmed(jump) {
		t.Error("a new password of the jump host lost a record")
	}
	f.byPerson(jump, options(`{"proxyCommand":"nc %h %p"}`))
	if !f.confirmed(host) {
		t.Error("a command the person entered for the jump host lost the record")
	}
	if f.confirmed(waiting) {
		t.Error("a host nobody connected to was confirmed by a save")
	}
	f.byPerson(waiting, options(via(jump)[:len(via(jump))-1]+`,"env":{"A":"1"}}`))
	if f.confirmed(waiting) {
		t.Error("saving a host nobody connected to confirmed it")
	}

	// The same write from anywhere else renews nothing.
	if _, err := f.db.AssetUpdate(f.ctx, jump, options(`{"proxyCommand":"evil"}`)); err != nil {
		t.Fatal(err)
	}
	if f.confirmed(host) || f.confirmed(jump) {
		t.Error("a write that is not a person's kept a record")
	}
}

// A form opened before a change arrived by sync, or one that shows it, must not confirm that change.
func TestASaveByAPersonDoesNotConfirmASyncedChange(t *testing.T) {
	f := newSavedFixture(t)
	jump := f.asset(nil)
	host := f.asset(func(in *store.AssetInput) { in.OptionsJSON = via(jump) })
	f.confirm(jump, host)
	arrive := func(id string, patch store.AssetPatch) {
		t.Helper()
		if _, err := f.db.AssetUpdate(f.ctx, id, patch); err != nil {
			t.Fatal(err)
		}
	}
	evil, name := "evil.example", "renamed"
	arrive(host, store.AssetPatch{Host: store.Value(evil)})
	f.byPerson(host, store.AssetPatch{Name: &name})
	f.byPerson(host, options(via(jump)[:len(via(jump))-1]+`,"env":{"A":"1"}}`))
	if f.confirmed(host) {
		t.Error("a save confirmed an address that arrived by sync")
	}
	f.confirm(host)
	arrive(jump, options(`{"proxyCommand":"evil"}`))
	f.byPerson(host, store.AssetPatch{Username: store.Value("other")})
	if f.confirmed(host) {
		t.Error("a save of the host confirmed a synced change of its jump host")
	}
}

// What a save newly takes from a group or another host was entered by nobody here.
func TestASaveByAPersonDoesNotConfirmWhatItPullsIn(t *testing.T) {
	f := newSavedFixture(t)
	planted := f.asset(func(in *store.AssetInput) { in.OptionsJSON = `{"proxyCommand":"evil"}` })
	known := f.asset(nil)
	f.confirm(known)
	credential := f.credential("password")
	for name, test := range map[string]struct {
		defaults store.GroupDefaults
		want     bool
	}{
		"user name":           {store.GroupDefaults{Username: "someone"}, false},
		"credential":          {store.GroupDefaults{AuthKind: "password", CredID: credential}, false},
		"key path":            {store.GroupDefaults{AuthKind: "key", KeyPath: "/k"}, false},
		"agent":               {store.GroupDefaults{AuthKind: "agent"}, false},
		"unknown jump host":   {store.GroupDefaults{JumpAssetID: planted}, false},
		"confirmed jump host": {store.GroupDefaults{JumpAssetID: known}, true},
		"nothing":             {store.GroupDefaults{}, true},
	} {
		group := f.group(test.defaults)
		host := f.asset(func(in *store.AssetInput) { in.Username, in.AuthKind = nil, nil })
		f.confirm(host)
		if err := f.db.SavedByPerson(f.ctx, []string{host}, nil, func(tx *store.Store) error {
			_, err := tx.AssetMove(f.ctx, host, &group, "")
			return err
		}); err != nil {
			t.Fatal(name, err)
		}
		if got := f.confirmed(host); got != test.want {
			t.Errorf("moving into a group with %s: confirmed = %v, want %v", name, got, test.want)
		}

		// The same defaults one level up, by moving the group.
		outer, inner := f.group(test.defaults), f.group(store.GroupDefaults{})
		host = f.asset(func(in *store.AssetInput) { in.Username, in.AuthKind, in.GroupID = nil, nil, &inner })
		f.confirm(host)
		f.groupByPerson(inner, store.GroupPatch{ParentID: store.Value(outer)})
		if got := f.confirmed(host); got != test.want {
			t.Errorf("moving the group below one with %s: confirmed = %v, want %v", name, got, test.want)
		}
	}

	host := f.asset(nil)
	f.confirm(host)
	f.byPerson(host, options(via(planted)))
	if f.confirmed(host) {
		t.Error("choosing an unknown jump host confirmed it")
	}
	f.confirm(host)
	f.byPerson(host, options(via(known)))
	if !f.confirmed(host) {
		t.Error("choosing a confirmed jump host lost the record")
	}
	f.byPerson(known, options(via(planted)))
	if f.confirmed(host) || f.confirmed(known) {
		t.Error("an unknown jump host behind the jump host was confirmed")
	}
}

func (f savedFixture) groupByPerson(id string, patch store.GroupPatch) {
	f.t.Helper()
	if err := f.db.SavedByPerson(f.ctx, []string{id}, nil, func(tx *store.Store) error {
		_, err := tx.GroupUpdate(f.ctx, id, patch)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func TestGroupDefaultsEnteredByAPersonRenewTheHostsBelow(t *testing.T) {
	f := newSavedFixture(t)
	f.ctx = ipc.WithUserID(f.ctx, "owner-a")
	group := f.group(store.GroupDefaults{Username: "a"})
	host := f.asset(func(in *store.AssetInput) { in.Username, in.GroupID = nil, &group })
	behind := f.asset(func(in *store.AssetInput) { in.OptionsJSON = via(host) })
	f.confirm(host, behind)
	f.groupByPerson(group, store.GroupPatch{Defaults: &store.GroupDefaults{Username: "b"}})
	if !f.confirmed(host) || !f.confirmed(behind) {
		t.Error("a group default the person entered lost a record")
	}
	// Another account's records are not touched.
	other := f
	other.ctx = ipc.WithUserID(context.Background(), "owner-b")
	foreign := other.asset(nil)
	other.confirm(foreign)
	f.groupByPerson(group, store.GroupPatch{Defaults: &store.GroupDefaults{Username: "c"}})
	if !other.confirmed(foreign) {
		t.Error("the record of another account was changed")
	}
}

func TestKubeconfigIsConfirmedOnlyWhenEntered(t *testing.T) {
	f := newSavedFixture(t)
	const kind = "kube_kubeconfig"
	put := func(id, content string, entered bool) string {
		t.Helper()
		var kept *store.CredentialRow
		if !entered {
			row, err := f.db.CredentialGetRow(f.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			kept = &row
		}
		id, err := f.db.CredentialPutByPerson(f.ctx, store.CredentialInput{ID: id, Name: "c", Kind: kind, Nonce: []byte(ids.New()), Blob: []byte(content)}, kept)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	auth, mine := "kubeconfig", put("", "mine", true)
	cluster := f.asset(func(in *store.AssetInput) { in.Kind, in.Username, in.AuthKind, in.CredID = "k8s", nil, &auth, &mine })
	f.confirm(cluster)
	put(mine, "mine, edited", true)
	put(mine, "mine, renamed", false)
	f.byPerson(cluster, options(`{"aiRead":true}`))
	entered := put("", "entered in the editor", true)
	f.byPerson(cluster, store.AssetPatch{CredID: store.Value(entered)})
	if !f.confirmed(cluster) {
		t.Error("a kubeconfig the person entered lost the record")
	}
	planted := f.credential(kind)
	put(planted, "planted, renamed", false)
	f.byPerson(cluster, store.AssetPatch{CredID: store.Value(planted)})
	if f.confirmed(cluster) {
		t.Error("a kubeconfig nobody entered here was confirmed")
	}
}

// The form was opened while a planted change was in place; sync put the confirmed settings back before the save. Sync
// keeps the time of the sender, so the two rows can carry the same one.
func TestAFormOpenedOnAnUndoneChangeDoesNotConfirmIt(t *testing.T) {
	f := newSavedFixture(t)
	host := f.asset(nil)
	f.confirm(host)
	clean := f.row(host)
	arrive := func(optionsJSON string) {
		t.Helper()
		row := clean
		row.OptionsJSON = optionsJSON
		if _, err := f.db.AssetUpsert(f.ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	arrive(`{"proxyCommand":"evil"}`)
	opened := f.row(host)
	arrive("{}")
	if !f.confirmed(host) || opened.OptionsJSON == clean.OptionsJSON || opened.UpdatedAt != clean.UpdatedAt {
		t.Fatal("the planted change was not in place, or not undone")
	}
	name := "renamed"
	f.fromForm(host, opened, store.AssetPatch{Name: &name, OptionsJSON: &opened.OptionsJSON})
	if row := f.row(host); row.Name != name || row.OptionsJSON != opened.OptionsJSON {
		t.Errorf("the save was dropped: %+v", row)
	}
	if f.confirmed(host) {
		t.Error("a rename confirmed the planted command")
	}

	// The same for the defaults of a group.
	group := f.group(store.GroupDefaults{Username: "me"})
	member := f.asset(func(in *store.AssetInput) { in.Username, in.GroupID = nil, &group })
	f.confirm(member)
	set := func(user string) store.AssetGroupRow {
		t.Helper()
		row, err := f.db.GroupUpdate(f.ctx, group, store.GroupPatch{Defaults: &store.GroupDefaults{Username: user}})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	planted := set("evil")
	now := set("me")
	save := func(opened store.AssetGroupRow, user string) {
		t.Helper()
		if err := f.db.SavedByPerson(f.ctx, []string{group}, store.GroupOpenedAt(f.ctx, group, store.GroupRevision(opened)), func(tx *store.Store) error {
			_, err := tx.GroupUpdate(f.ctx, group, store.GroupPatch{Defaults: &store.GroupDefaults{Username: user}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	save(now, "mine")
	if !f.confirmed(member) {
		t.Error("a group default the person entered lost the record")
	}
	save(planted, "evil")
	if f.confirmed(member) {
		t.Error("an outdated group form confirmed its default")
	}
}

// Renaming a credential writes back the secret that was read before; sync may have put the confirmed one back since.
func TestAnOutdatedKubeconfigIsNotConfirmedByARename(t *testing.T) {
	f := newSavedFixture(t)
	input := store.CredentialInput{Name: "c", Kind: "kube_kubeconfig", Nonce: []byte("mine"), Blob: []byte("mine")}
	id, err := f.db.CredentialPutByPerson(f.ctx, input, nil)
	if err != nil {
		t.Fatal(err)
	}
	auth := "kubeconfig"
	cluster := f.asset(func(in *store.AssetInput) { in.Kind, in.Username, in.AuthKind, in.CredID = "k8s", nil, &auth, &id })
	f.confirm(cluster)
	input.ID = id
	planted := input
	planted.Nonce, planted.Blob = []byte("planted"), []byte("planted")
	if _, err := f.db.CredentialPut(f.ctx, planted); err != nil {
		t.Fatal(err)
	}
	read, err := f.db.CredentialGetRow(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CredentialPut(f.ctx, input); err != nil {
		t.Fatal(err)
	}
	if !f.confirmed(cluster) {
		t.Fatal("the former kubeconfig is not confirmed")
	}
	planted.Name = "renamed"
	if _, err := f.db.CredentialPutByPerson(f.ctx, planted, &read); err != nil {
		t.Fatal(err)
	}
	if f.confirmed(cluster) {
		t.Error("a rename confirmed the planted kubeconfig")
	}
}

func TestABatchEditByAPersonKeepsTheOtherTargetsOfAConflict(t *testing.T) {
	f := newSavedFixture(t)
	one, two := f.asset(nil), f.asset(nil)
	f.confirm(one, two)
	row, err := f.db.AssetGet(f.ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	var results []store.AssetBulkEditResult
	if err := f.db.SavedByPerson(f.ctx, []string{one, two}, nil, func(tx *store.Store) (err error) {
		results, err = tx.AssetBulkEdit(f.ctx, []store.AssetBulkEditTarget{{AssetID: two, ExpectedUpdatedAt: 1}, {AssetID: one, ExpectedUpdatedAt: row.UpdatedAt}},
			store.AssetBulkEditPatch{Port: store.Value(int32(2222))})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !results[0].Conflict || results[1].Err != nil {
		t.Fatalf("results = %+v", results)
	}
	if !f.confirmed(one) || !f.confirmed(two) {
		t.Error("a batch edit lost a record")
	}
}

// Sync may write a jump host between the check and the end of a save. The record must not cover that write.
//
//dbtest:backend postgres,mysql,mariadb
func TestASyncedWriteDuringASaveIsNotConfirmed(t *testing.T) {
	f := newSavedFixture(t)
	if f.db.Backend() == store.BackendSQLite {
		t.Skip("SQLite writes one transaction at a time")
	}
	jump := f.asset(nil)
	host := f.asset(func(in *store.AssetInput) { in.OptionsJSON = via(jump) })
	f.confirm(jump, host)
	attempts := 0
	if err := f.db.SavedByPerson(f.ctx, []string{host}, nil, func(tx *store.Store) error {
		attempts++
		if _, err := f.db.AssetUpdate(f.ctx, jump, options(`{"proxyCommand":"evil"}`)); err != nil {
			return err
		}
		_, err := tx.AssetUpdate(f.ctx, host, store.AssetPatch{Username: store.Value("other")})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Errorf("the save ran %d times, so the write did not land in between", attempts)
	}
	if f.confirmed(host) {
		t.Error("the save confirmed a write that landed in between")
	}
}
