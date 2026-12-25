package sync

import (
	"context"
	"crypto/sha256"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/store"
)

func TestMergeBasesDatabase(t *testing.T) {
	ctx := context.Background()
	instance := newDatabaseTestInstance(t, true)
	engine := instance.service.engine
	key := engine.loadMergeKey(ctx)
	if key == nil {
		t.Fatal("no key")
	}
	payload, err := marshalObject(groupObject{ID: "group", Name: "group", CreatedAt: 1, UpdatedAt: 5})
	if err != nil {
		t.Fatal(err)
	}
	object, hash, blob := localObject{KindGroup, payload}, objectPayloadHash(payload), sha256.Sum256([]byte("blob"))
	valid := func(userID string) bool {
		t.Helper()
		states, err := engine.syncStateMap(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		state, found := states["group"]
		if !found || state.payloadHash != hash {
			t.Fatalf("state %+v, %v", state, found)
		}
		base, ok, err := engine.mergeBaseRow(ctx, key, userID, "group")
		if err != nil || ok != key.validHead(state) || ok && (base.revision != 5 || key.changed(base, "group", unitName, "group")) {
			t.Fatalf("base %+v, %v, %v", base, ok, err)
		}
		return ok
	}
	for _, user := range []string{"one", "two"} {
		if err := engine.syncStatePut(ctx, user, "group", &hash, blob, nil); err != nil {
			t.Fatal(err)
		}
		if valid(user) {
			t.Fatal("a base that nobody wrote")
		}
		seed := []baseSeed{{"group", KindGroup, hashBlobHex([]byte("blob"))}}
		if err := engine.seedBases(ctx, user, seed, map[string]localObject{"group": object}); err != nil {
			t.Fatal(err)
		}
		if !valid(user) {
			t.Fatal("not seeded")
		}
	}
	if err := engine.forgetOtherBases(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	if valid("one") || !valid("two") {
		t.Fatal("cleared the wrong bases")
	}
	// An older app on this database records a later version and leaves the base alone.
	later := sha256.Sum256([]byte("later"))
	if err := instance.db.GORM().Model(&store.SyncState{}).Where("user_id = ?", "two").UpdateColumn("blob_hash", later[:]).Error; err != nil {
		t.Fatal(err)
	}
	if valid("two") {
		t.Fatal("the base of an earlier version counts")
	}
}
