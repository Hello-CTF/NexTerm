package sync

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// The references of one account wait and arrive on every database; the same rows of another account stay as they are.
func TestPendingReferencesDatabase(t *testing.T) {
	db := dbtest.NewFixture(t).OpenStore(t)
	device := &testDevice{db: db, vault: newSyncTestVault(t, db, "")}
	device.engine = NewEngine(db, device.vault, nil)
	alice, bob := ipc.WithUserID(context.Background(), ids.New()), ipc.WithUserID(context.Background(), ids.New())
	group, credential := ids.New(), ids.New()
	hosts, snippets := map[context.Context]string{alice: ids.New(), bob: ids.New()}, map[context.Context]string{alice: ids.New(), bob: ids.New()}
	apply := func(ctx context.Context, kind, id string, object any) {
		t.Helper()
		payload, err := marshalObject(object)
		if err != nil {
			t.Fatal(err)
		}
		result, err := device.engine.applyPlainObjects(ctx, ApplyObjectsRequest{Objects: []ApplyObject{{ID: id, Kind: kind, Payload: payload}}})
		if err != nil || result.Applied != 1 {
			t.Fatalf("%+v, %v", result, err)
		}
	}
	for _, ctx := range []context.Context{alice, bob} {
		apply(ctx, KindAsset, hosts[ctx], assetObject{ID: hosts[ctx], GroupID: &group, CredID: &credential, Kind: "ssh", Name: "web", OptionsJSON: "{}", CreatedAt: 1, UpdatedAt: 100})
		apply(ctx, KindSnippet, snippets[ctx], snippetObject{ID: snippets[ctx], GroupID: &group, Name: "s", Body: "ls", CreatedAt: 1, UpdatedAt: 100})
	}
	check := func(ctx context.Context, wantGroup, wantCredential, pendingGroup, pendingCredential *string, updatedAt int64) {
		t.Helper()
		row, err := db.AssetGet(ctx, hosts[ctx])
		if err != nil || !sameReference(row.GroupID, wantGroup) || !sameReference(row.CredID, wantCredential) ||
			!sameReference(row.PendingGroupID, pendingGroup) || !sameReference(row.PendingCredID, pendingCredential) || row.UpdatedAt != updatedAt {
			t.Fatalf("host = %+v, %v", row, err)
		}
		snippet, err := db.SnippetGet(ctx, snippets[ctx])
		if err != nil || !sameReference(snippet.GroupID, wantGroup) || !sameReference(snippet.PendingGroupID, pendingGroup) {
			t.Fatalf("snippet = %+v, %v", snippet, err)
		}
	}
	check(alice, nil, nil, &group, &credential, 100)
	apply(alice, KindGroup, group, groupObject{ID: group, Name: "servers", CreatedAt: 1, UpdatedAt: 300})
	apply(alice, KindCredential, credential, credentialObject{ID: credential, Name: "root", Kind: "password", Secret: "s3cret", UpdatedAt: 300})
	check(alice, &group, &credential, nil, nil, 100)
	check(bob, nil, nil, &group, &credential, 100)

	name := "edited"
	if row, err := db.AssetUpdate(bob, hosts[bob], store.AssetPatch{Name: &name, GroupID: store.Null[string]()}); err != nil || !sameReference(row.PendingGroupID, &group) {
		t.Fatalf("%+v, %v", row, err)
	}
	if err := db.CredentialDeleteRow(alice, credential, 400); err != nil {
		t.Fatal(err)
	}
	check(alice, &group, nil, nil, nil, 400)
}
