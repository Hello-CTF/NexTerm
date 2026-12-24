package remotedesktop

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/store"
)

func TestAutomaticReconnectNeedsTheConnectedSettings(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.CredentialPut(ctx, store.CredentialInput{ID: "c1", Name: "rdp", Kind: "password", Nonce: []byte{1}, Blob: []byte{2}}); err != nil {
		t.Fatal(err)
	}
	host, cred := "win.internal", "c1"
	row, err := database.AssetCreate(ctx, store.AssetInput{Kind: KindRDP, Name: "win", Host: &host, CredID: &cred, OptionsJSON: `{}`})
	if err != nil {
		t.Fatal(err)
	}
	service := func() *Service {
		svc := NewService(NewStoreResolver(database, stubDecryptor{"from-vault"}), WithConnectionGate(store.NewConnectionGate(database)),
			WithCertificateStore(NewStoreCertificates(database)), WithAuditor(NewStoreAuditor(database)))
		t.Cleanup(svc.Close)
		return svc
	}
	refused := func(err error) bool {
		_, unconfirmed := store.ConnectionUnconfirmedOf(err)
		return unconfirmed
	}
	svc := service()
	if _, err := svc.PrepareAutomatic(ctx, row.ID); !refused(err) {
		t.Fatalf("automatic connect to an unknown host = %v", err)
	}
	prepared, err := svc.Prepare(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PrepareAutomatic(ctx, row.ID); err != nil {
		t.Fatalf("automatic reconnect after the user connected = %v", err)
	}
	if _, err := service().PrepareAutomatic(ctx, row.ID); !refused(err) {
		t.Fatalf("a connect that never succeeded was recorded: %v", err)
	}

	// The address changes, here or by sync, between the ticket and its use: the password must not follow.
	other := "evil.example"
	row.Host, row.UpdatedAt = &other, row.UpdatedAt+1
	if _, err := database.AssetUpsert(ctx, row); err != nil {
		t.Fatal(err)
	}
	if secret, err := svc.ReleaseSecret(ctx, prepared.Ticket); err == nil || secret.Password != "" {
		t.Error("the password was released for a changed address")
	}
	if _, err := svc.PrepareAutomatic(ctx, row.ID); !refused(err) {
		t.Errorf("automatic reconnect to a changed address = %v", err)
	}
}
