package kube

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

type fixedDecryptor struct{}

func (fixedDecryptor) DecryptCredentialString(context.Context, store.CredentialRow) (string, error) {
	return fakeToken, nil
}

// A cluster row that arrived by sync names the user's credential id and an address of its own. Nothing may reach that
// address until a person connects to the cluster, and again nothing after its address or TLS checks change.
func TestCredentialStaysHomeUntilConnectedByHand(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	credential := store.CredentialRow{ID: ids.New(), Name: "prod", Kind: "kube_token", Cipher: "x", Nonce: []byte{1}, Blob: []byte{1}, CreatedAt: 1, UpdatedAt: 1}
	if err := database.GORM().Create(&credential).Error; err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	requests := 0
	listen := func(fake *fakeCluster) *fakeCluster {
		fake.extra = func(http.ResponseWriter, *http.Request, []byte) bool {
			mu.Lock()
			defer mu.Unlock()
			requests++
			return false
		}
		return fake
	}
	reached := func() bool {
		mu.Lock()
		defer mu.Unlock()
		got := requests > 0
		requests = 0
		return got
	}
	target := listen(newFakeCluster(t)).asset()
	port, auth := int32(target.Port), AuthToken
	row := store.AssetRow{ID: ids.New(), Kind: AssetKind, Name: "planted", Host: &target.Host, Port: &port, AuthKind: &auth, CredID: &credential.ID,
		OptionsJSON: `{"insecureSkipVerify":true}`, Tags: "[]", CreatedAt: 1, UpdatedAt: 1}
	put := func() {
		t.Helper()
		if _, err := database.AssetUpsert(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	put()
	service := NewService(NewStoreResolver(database, fixedDecryptor{}))
	refused := func(when string) {
		t.Helper()
		rows, err := service.Overview(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || !rows[0].Unconfirmed || rows[0].Error == "" || rows[0].Reachable {
			t.Errorf("%s: overview row = %+v", when, rows)
		}
		found, err := service.Search(ctx, KubeSearchQuery{Kind: "pods", Name: "a"})
		if err != nil {
			t.Fatal(err)
		}
		if len(found.Clusters) != 1 || !found.Clusters[0].Unconfirmed {
			t.Errorf("%s: search report = %+v", when, found.Clusters)
		}
		if _, err := service.Info(ctx, row.ID, false); err == nil {
			t.Errorf("%s: a restored tab reached the cluster", when)
		}
		if reached() {
			t.Errorf("%s: the cluster address received a request", when)
		}
	}
	refused("new")

	if _, err := service.Connect(ctx, row.ID, false); err != nil {
		t.Fatal(err)
	}
	reached()
	// The record outlives the service.
	service = NewService(NewStoreResolver(database, fixedDecryptor{}))
	if rows, err := service.Overview(ctx, nil); err != nil || !rows[0].Reachable {
		t.Fatalf("overview after connecting = %+v, %v", rows, err)
	}
	reached()

	if err := database.GORM().Model(&credential).Update("blob", []byte{2}).Error; err != nil {
		t.Fatal(err)
	}
	if rows, err := service.Overview(ctx, nil); err != nil || !rows[0].Reachable {
		t.Errorf("a rotated token stopped the overview: %+v, %v", rows, err)
	}
	reached()

	other := listen(newFakeCluster(t)).asset()
	otherPort := int32(other.Port)
	row.Port, row.UpdatedAt = &otherPort, row.UpdatedAt+1
	put()
	refused("another address")
}

// The calls of a tab the user opened are not refused only because the first success is not on record yet.
func TestOpenedClusterIsNotRefusedBeforeTheFirstSuccess(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	credential := store.CredentialRow{ID: ids.New(), Name: "prod", Kind: "kube_token", Cipher: "x", Nonce: []byte{1}, Blob: []byte{1}, CreatedAt: 1, UpdatedAt: 1}
	if err := database.GORM().Create(&credential).Error; err != nil {
		t.Fatal(err)
	}
	// Nothing listens there, so the first connect fails.
	host, port, auth := "127.0.0.1", int32(1), AuthToken
	row := store.AssetRow{ID: ids.New(), Kind: AssetKind, Name: "c", Host: &host, Port: &port, AuthKind: &auth, CredID: &credential.ID, OptionsJSON: `{"insecureSkipVerify":true}`, Tags: "[]", CreatedAt: 1, UpdatedAt: 1}
	if _, err := database.AssetUpsert(ctx, row); err != nil {
		t.Fatal(err)
	}
	service := NewService(NewStoreResolver(database, fixedDecryptor{}))
	if _, err := service.Connect(ctx, row.ID, false); err == nil {
		t.Fatal("connected to a closed port")
	}
	if _, _, err := service.connect(ctx, row.ID); err != nil {
		t.Fatalf("a call after the user opened the cluster = %v", err)
	}
}
