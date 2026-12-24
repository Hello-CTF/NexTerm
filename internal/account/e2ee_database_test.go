package account

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
)

func TestDatabaseE2EEModeFailsClosed(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	ctx := context.Background()
	user, err := a.CreateUser(ctx, "e2ee-mode", "", "synthetic-password-1")
	if err != nil {
		t.Fatal(err)
	}
	requireMode := func(stored string, want E2EEMode) {
		t.Helper()
		mode, err := a.E2EEMode(ctx, user.ID)
		if err != nil || mode != want {
			t.Fatalf("stored %q: mode=%q err=%v, want %q", stored, mode, err, want)
		}
		if err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			mode, err = a.E2EEModeTx(ctx, tx, user.ID)
			return err
		}); err != nil || mode != want {
			t.Fatalf("stored %q: mode in a transaction=%q err=%v, want %q", stored, mode, err, want)
		}
	}
	requireMode("no row", E2EEOrdinary)

	if err := a.db.Create(&store.UserE2EE{UserID: user.ID, Mode: string(E2EEEnabling), CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		stored string
		want   E2EEMode
	}{
		{"enabling", E2EEEnabling},
		{"active", E2EEActive},
		{"disabling", E2EEDisabling},
		{"from-a-later-version", E2EEActive},
		{"Enabling", E2EEActive},
		{"ordinary", E2EEActive},
		{"", E2EEActive},
	} {
		if err := a.db.Model(&store.UserE2EE{}).Where("user_id = ?", user.ID).Update("mode", test.stored).Error; err != nil {
			t.Fatal(err)
		}
		requireMode(test.stored, test.want)
	}

	// A transaction sees its own uncommitted switch, so the decision follows the caller's state.
	if err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&store.UserE2EE{}).Where("user_id = ?", user.ID).Update("mode", string(E2EEEnabling)).Error; err != nil {
			return err
		}
		mode, err := a.E2EEModeTx(ctx, tx, user.ID)
		if err == nil && mode != E2EEEnabling {
			t.Errorf("mode after an uncommitted change = %q, want %q", mode, E2EEEnabling)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A failed read is an error, never an ordinary account.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if mode, err := a.E2EEMode(canceled, user.ID); err == nil || mode == E2EEOrdinary {
		t.Fatalf("mode of a failed read = %q, %v; want an error", mode, err)
	}
}

// PurgeUserData keeps the account row, so no foreign key cascade can hide a table the purge forgot.
func TestDatabasePurgeUserDataRemovesE2EERows(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	ctx := context.Background()
	target, err := a.CreateUser(ctx, "e2ee-target", "", "synthetic-password-1")
	if err != nil {
		t.Fatal(err)
	}
	keeper, err := a.CreateUser(ctx, "e2ee-keeper", "", "synthetic-password-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, userID := range []string{target.ID, keeper.ID} {
		for _, row := range []any{
			&store.UserE2EE{UserID: userID, Mode: string(E2EEActive), Generation: 1, StagingGeneration: 2, CreatedAt: 1, UpdatedAt: 1},
			&store.UserE2EELog{UserID: userID, Idx: 0, Entry: []byte("entry"), EntryHash: []byte("hash"), CreatedAt: 1},
			&store.UserE2EEManifest{UserID: userID, Version: 1, Manifest: []byte("manifest"), CreatedAt: 1},
			&store.UserE2EEObject{UserID: userID, Generation: 1, WireID: "same", Seq: 1, Blob: []byte("live"), BlobHash: []byte("hash")},
			&store.UserE2EEObject{UserID: userID, Generation: 2, WireID: "same", Seq: 1, Blob: []byte("staged"), BlobHash: []byte("hash")},
			&store.UserE2EERequest{ID: "request-" + userID, UserID: userID, Kind: "device", Payload: []byte("payload"), State: "pending", CreatedAt: 1, ExpiresAt: 2},
		} {
			if err := a.db.Create(row).Error; err != nil {
				t.Fatalf("seed %T: %v", row, err)
			}
		}
	}
	if err := a.PurgeUserData(ctx, target.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetUser(ctx, target.ID); err != nil {
		t.Fatalf("the data purge removed the account row: %v", err)
	}
	for _, table := range []struct {
		model any
		kept  int64
	}{
		{&store.UserE2EE{}, 1}, {&store.UserE2EELog{}, 1}, {&store.UserE2EEManifest{}, 1}, {&store.UserE2EEObject{}, 2}, {&store.UserE2EERequest{}, 1},
	} {
		if n := countUserRows(t, a, table.model, "user_id", target.ID); n != 0 {
			t.Errorf("%T keeps %d rows of the purged account", table.model, n)
		}
		if n := countUserRows(t, a, table.model, "user_id", keeper.ID); n != table.kept {
			t.Errorf("%T keeps %d rows of the other account, want %d", table.model, n, table.kept)
		}
	}
}
