package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// Both collectors send every deletion of an account, complete to the byte. What stands in the way of one deletion is a
// mark of this account for this known host, so the marks here, which are another account's, one of no account and one for
// another kind, change nothing.
func TestDatabaseTombstoneCollectionIsComplete(t *testing.T) {
	db := dbtest.NewFixture(t).OpenStore(t)
	service := New(db, nil)
	const owner, other = "0198f000-0000-7000-8000-00000000000a", "0198f000-0000-7000-8000-00000000000b"
	ctx := ipc.WithUserID(context.Background(), owner)
	id := func(index int) string { return fmt.Sprintf("0198f000-0000-7000-8000-%012d", index) }
	create := func(row any) {
		t.Helper()
		if err := db.GORM().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	optIn := kindOptIn{}
	for _, spec := range optInSpecs {
		if err := spec.set(db, ctx, owner, true); err != nil {
			t.Fatal(err)
		}
		optIn[spec.id] = true
	}
	var want []string
	for index, kind := range objectKinds {
		if kind == KindTombstone || kind == KindCredential {
			continue
		}
		create(&store.SyncTombstone{ID: id(index), Kind: kind, DeletedAt: int64(1000 + index), OwnerID: owner})
		create(&store.SyncTombstone{ID: id(100 + index), Kind: kind, DeletedAt: 1, OwnerID: other})
		create(&store.Setting{Key: "sync.kh_silent." + other + "." + id(index), Value: "1", UpdatedAt: 1})
		create(&store.Setting{Key: "sync.kh_silent." + id(index), Value: "1", UpdatedAt: 1})
		if kind != KindKnownHost {
			create(&store.Setting{Key: "sync.kh_silent." + owner + "." + id(index), Value: "1", UpdatedAt: 1})
		}
		want = append(want, fmt.Sprintf(`%s {"targetKind":"%s","deletedAt":%d}`, id(index), kind, 1000+index))
	}
	create(&store.SyncTombstone{ID: id(50), Kind: KindKnownHost, DeletedAt: 2000, OwnerID: owner})
	create(&store.Setting{Key: "sync.kh_tombstone." + owner + "." + id(50), Value: `{"host":"prod.example","port":22,"keyType":"ssh-ed25519"}`, UpdatedAt: 2000})
	want = append(want, id(50)+` {"targetKind":"known_host","deletedAt":2000,"host":"prod.example","port":22,"keyType":"ssh-ed25519"}`)
	create(&store.CredentialTombstone{ID: id(51), DeletedAt: 3000, OwnerID: owner})
	want = append(want, id(51)+` {"targetKind":"credential","deletedAt":3000}`)
	slices.Sort(want)

	var collected []string
	for _, entry := range must(service.CollectTombstones(ctx, CollectTombstonesRequest{})).Tombstones {
		encoded := must(json.Marshal(tombstoneObject{TargetKind: entry.TargetKind, DeletedAt: entry.DeletedAt, Host: entry.Host, Port: entry.Port, KeyType: entry.KeyType}))
		collected = append(collected, entry.ID+" "+string(encoded))
	}
	if !slices.Equal(collected, want) {
		t.Errorf("the browser collects\n%s\nwant\n%s", strings.Join(collected, "\n"), strings.Join(want, "\n"))
	}
	local := localCollection{objects: map[string]localObject{}, optIn: optIn}
	if err := service.engine.collectTombstoneObjects(ctx, &local); err != nil {
		t.Fatal(err)
	}
	var sent []string
	for _, id := range slices.Sorted(maps.Keys(local.objects)) {
		if local.objects[id].kind != KindTombstone {
			t.Errorf("%s is a %s", id, local.objects[id].kind)
		}
		sent = append(sent, id+" "+string(local.objects[id].plaintext))
	}
	if !slices.Equal(sent, want) {
		t.Errorf("an app sends\n%s\nwant\n%s", strings.Join(sent, "\n"), strings.Join(want, "\n"))
	}
}
