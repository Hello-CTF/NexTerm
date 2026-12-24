package account

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"gorm.io/gorm"
)

const e2eeTestPassword = "synthetic-password-1"

var encryptedStoredModes = []string{string(E2EEActive), string(E2EEDisabling), "from-a-later-version"}

func setStoredE2EEMode(t *testing.T, db *gorm.DB, userID, mode string) {
	t.Helper()
	if err := db.Save(&store.UserE2EE{UserID: userID, Mode: mode, ResetTokenHash: e2ee.ResetTokenHash("reset-token-" + userID), CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
}

func createE2EETestUser(t *testing.T, a *Accounts, name string) (userID, recoveryKey string) {
	t.Helper()
	ctx := context.Background()
	user, err := a.CreateUser(ctx, name, "", e2eeTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	_, envelopes, recoveryKey, err := vault.GenerateUserDEKEnvelopes(e2eeTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetUserDEKEnvelopes(ctx, user.ID, envelopes); err != nil {
		t.Fatal(err)
	}
	return user.ID, recoveryKey
}

// accountSnapshot returns the stored rows of everything a refused request must leave alone.
func accountSnapshot(t *testing.T, a *Accounts, userID string) map[string]any {
	t.Helper()
	out := map[string]any{}
	read := func(name string, rows any, column string) {
		t.Helper()
		if err := a.db.Where(column+" = ?", userID).Find(rows).Error; err != nil {
			t.Fatal(err)
		}
		out[name] = reflect.ValueOf(rows).Elem().Interface()
	}
	read("app_user", &[]store.AppUser{}, "id")
	read("user_dek", &[]store.UserDEK{}, "user_id")
	read("user_session", &[]store.UserSession{}, "user_id")
	read("user_e2ee", &[]store.UserE2EE{}, "user_id")
	read("user_e2ee_log", &[]store.UserE2EELog{}, "user_id")
	read("user_e2ee_object", &[]store.UserE2EEObject{}, "user_id")
	read("user_e2ee_request", &[]store.UserE2EERequest{}, "user_id")
	read("user_sync_object", &[]store.UserSyncObject{}, "user_id")
	read("user_sync_head", &[]store.UserSyncHead{}, "user_id")
	read("user_totp", &[]store.UserTOTP{}, "user_id")
	return out
}

func requireSameRows(t *testing.T, before, after map[string]any, except ...string) {
	t.Helper()
	skip := map[string]bool{}
	for _, name := range except {
		skip[name] = true
	}
	for name := range before {
		if !skip[name] && !reflect.DeepEqual(before[name], after[name]) {
			t.Errorf("%s changed:\n before %+v\n after  %+v", name, before[name], after[name])
		}
	}
}

func requireE2EERefusal(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrE2EEAccount) {
		t.Fatalf("error = %v, want the refusal for an encrypted account", err)
	}
	requireCode(t, err, ipc.CodeForbidden)
}

func TestDatabaseE2EERefusesTheDataKey(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	ctx := context.Background()
	withKey, _ := createE2EETestUser(t, a, "with-key")
	bare, err := a.CreateUser(ctx, "without-key", "", e2eeTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range encryptedStoredModes {
		for _, userID := range []string{withKey, bare.ID} {
			setStoredE2EEMode(t, a.db, userID, mode)
			before := accountSnapshot(t, a, userID)
			_, err := a.GetUserDEKEnvelopes(ctx, userID)
			requireE2EERefusal(t, err)
			requireE2EERefusal(t, a.InsertUserDEKEnvelopes(ctx, userID, testEnvelopes(t)))
			requireSameRows(t, before, accountSnapshot(t, a, userID))
		}
	}
	setStoredE2EEMode(t, a.db, withKey, string(E2EEEnabling))
	setStoredE2EEMode(t, a.db, bare.ID, string(E2EEEnabling))
	if _, err := a.GetUserDEKEnvelopes(ctx, withKey); err != nil {
		t.Fatalf("data key while enabling: %v", err)
	}
	requireCode(t, getEnvErr(a, ctx, bare.ID), ipc.CodeNotFound)
	if err := a.InsertUserDEKEnvelopes(ctx, bare.ID, testEnvelopes(t)); err != nil {
		t.Fatalf("upload while enabling: %v", err)
	}
}

func TestDatabaseE2EEPasswordChangeCarriesNoEnvelopes(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	ctx := context.Background()
	for i, mode := range encryptedStoredModes {
		userID, _ := createE2EETestUser(t, a, fmt.Sprintf("password-%d", i))
		setStoredE2EEMode(t, a.db, userID, mode)
		if _, err := a.AdminResetUserKeeping(ctx, userID); err != nil {
			t.Fatal(err)
		}
		before := accountSnapshot(t, a, userID)
		requireE2EERefusal(t, a.ChangePassword(ctx, userID, e2eeTestPassword, "synthetic-password-2", testEnvelopes(t), ""))
		for _, partial := range []*vault.UserDEKEnvelopes{
			{DEKEnvelope: []byte{1}}, {KDFSalt: []byte{1}}, {KDFParams: "x"}, {RecoveryEnvelope: []byte{1}}, {RecoveryHash: "x"},
		} {
			requireE2EERefusal(t, a.ChangePassword(ctx, userID, e2eeTestPassword, "synthetic-password-2", partial, ""))
		}
		requireCode(t, a.ChangePassword(ctx, userID, "wrong-password", "synthetic-password-2", &vault.UserDEKEnvelopes{}, ""), ipc.CodeForbidden)
		requireSameRows(t, before, accountSnapshot(t, a, userID))

		if err := a.ChangePassword(ctx, userID, e2eeTestPassword, "synthetic-password-2", &vault.UserDEKEnvelopes{}, ""); err != nil {
			t.Fatalf("envelope-free change in mode %q: %v", mode, err)
		}
		requireSameRows(t, before, accountSnapshot(t, a, userID), "app_user")
		user, err := a.GetUser(ctx, userID)
		if err != nil || user.State != StateActive || user.MustChangePassword || !verifyPassword(user.PasswordHash(), "synthetic-password-2") {
			t.Fatalf("user after the change = %+v, %v", user, err)
		}
	}
}

// The commit decides by the mode it finds, not by the one the request was prepared under.
func TestDatabaseE2EEPasswordChangeDecidesAtCommit(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	ctx := context.Background()
	userID, _ := createE2EETestUser(t, a, "commit-mode")
	withEnvelopes, err := a.PreparePasswordChange(ctx, userID, e2eeTestPassword, "synthetic-password-2", testEnvelopes(t))
	if err != nil {
		t.Fatal(err)
	}
	setStoredE2EEMode(t, a.db, userID, string(E2EEActive))
	without, err := a.PreparePasswordChange(ctx, userID, e2eeTestPassword, "synthetic-password-2", &vault.UserDEKEnvelopes{})
	if err != nil {
		t.Fatal(err)
	}
	before := accountSnapshot(t, a, userID)
	requireE2EERefusal(t, a.CommitPasswordChange(ctx, withEnvelopes, ""))
	requireSameRows(t, before, accountSnapshot(t, a, userID))

	if err := a.db.Where("user_id = ?", userID).Delete(&store.UserE2EE{}).Error; err != nil {
		t.Fatal(err)
	}
	before = accountSnapshot(t, a, userID)
	requireCode(t, a.CommitPasswordChange(ctx, without, ""), ipc.CodeBadParam)
	requireSameRows(t, before, accountSnapshot(t, a, userID))
}

func TestDatabaseE2EERefusesTheOldRecoveryKey(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	ctx := context.Background()
	userID, recoveryKey := createE2EETestUser(t, a, "old-recovery")
	prepared, err := a.PrepareRecoveryReset(ctx, "old-recovery", recoveryKey, "synthetic-password-2", testEnvelopes(t))
	if err != nil {
		t.Fatal(err)
	}
	ordinaryErr := a.ResetPasswordWithRecovery(ctx, "old-recovery", "wrong-key", "synthetic-password-2", testEnvelopes(t))
	for _, mode := range encryptedStoredModes {
		setStoredE2EEMode(t, a.db, userID, mode)
		before := accountSnapshot(t, a, userID)
		requireE2EERefusal(t, a.CommitRecoveryReset(ctx, prepared))
		requireE2EERefusal(t, a.ResetPasswordWithRecovery(ctx, "old-recovery", recoveryKey, "synthetic-password-2", testEnvelopes(t)))
		if err := a.ResetPasswordWithRecovery(ctx, "old-recovery", "wrong-key", "synthetic-password-2", testEnvelopes(t)); err == nil || err.Error() != ordinaryErr.Error() {
			t.Fatalf("a wrong key reveals the mode: %v, want %v", err, ordinaryErr)
		}
		requireSameRows(t, before, accountSnapshot(t, a, userID))
	}
}

func TestDatabaseE2EEReset(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	ctx := context.Background()
	userID, _ := createE2EETestUser(t, a, "token-user")
	token := "reset-token-" + userID
	if _, _, err := a.IssueSession(ctx, userID, ""); err != nil {
		t.Fatal(err)
	}
	refused := func(username, token string) {
		t.Helper()
		before := accountSnapshot(t, a, userID)
		_, err := a.PrepareE2EEReset(ctx, username, token, "synthetic-password-2")
		requireCode(t, err, ipc.CodeForbidden)
		if err.Error() != "Incorrect username or recovery key" {
			t.Fatalf("refusal = %q, want the generic one", err)
		}
		requireSameRows(t, before, accountSnapshot(t, a, userID))
	}
	refused("token-user", token)
	setStoredE2EEMode(t, a.db, userID, string(E2EEEnabling))
	refused("token-user", token)
	setStoredE2EEMode(t, a.db, userID, string(E2EEActive))
	refused("token-user", "wrong")
	refused("token-user", "")
	refused("token-user", e2ee.ResetTokenHash(token))
	refused("nobody", token)
	// An account without a stored hash has no token, not the empty one.
	if err := a.db.Model(&store.UserE2EE{}).Where("user_id = ?", userID).Update("reset_token_hash", "").Error; err != nil {
		t.Fatal(err)
	}
	refused("token-user", "")
	refused("token-user", token)

	for i, mode := range encryptedStoredModes {
		setStoredE2EEMode(t, a.db, userID, mode)
		if err := a.db.Save(&store.UserTOTP{UserID: userID, SecretEnvelope: []byte("sealed"), CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
			t.Fatal(err)
		}
		if err := a.db.Model(&store.AppUser{}).Where("id = ?", userID).Updates(map[string]any{"state": string(StateResetRequired), "must_change_password": true}).Error; err != nil {
			t.Fatal(err)
		}
		if _, _, err := a.IssueSession(ctx, userID, ""); err != nil {
			t.Fatal(err)
		}
		before, epoch := accountSnapshot(t, a, userID), a.Epoch(userID)
		password := fmt.Sprintf("synthetic-password-new-%d", i)
		reset, err := a.PrepareE2EEReset(ctx, "TOKEN-user", token, password)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.CommitE2EEReset(ctx, reset); err != nil {
			t.Fatal(err)
		}
		requireSameRows(t, before, accountSnapshot(t, a, userID), "app_user", "user_session")
		user, err := a.GetUser(ctx, userID)
		if err != nil || user.State != StateActive || user.MustChangePassword || !verifyPassword(user.PasswordHash(), password) {
			t.Fatalf("user after the reset = %+v, %v", user, err)
		}
		if sessions, err := a.ListUserSessions(ctx, userID); err != nil || len(sessions) != 0 {
			t.Fatalf("sessions after the reset = %+v, %v", sessions, err)
		}
		if a.CheckEpoch(userID, epoch) {
			t.Fatal("the reset did not advance the epoch")
		}
	}

	// The token is checked again at commit, and a disabled account stays disabled.
	stale, err := a.PrepareE2EEReset(ctx, "token-user", token, "synthetic-password-3")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.db.Model(&store.UserE2EE{}).Where("user_id = ?", userID).Update("reset_token_hash", e2ee.ResetTokenHash("replaced")).Error; err != nil {
		t.Fatal(err)
	}
	requireCode(t, a.CommitE2EEReset(ctx, stale), ipc.CodeForbidden)
	if err := a.SetUserDisabled(ctx, userID, true); err != nil {
		t.Fatal(err)
	}
	refused("token-user", token)
	_, err = a.PrepareE2EEReset(ctx, "token-user", "replaced", "synthetic-password-3")
	requireCode(t, err, ipc.CodeForbidden)
}

func TestE2EEResetTokenHash(t *testing.T) {
	// SHA-256 of "nexterm/e2ee/reset-token-hash/v1", a zero byte and "token", computed with another tool.
	if got, want := e2ee.ResetTokenHash("token"), "cd7cf0f77f0e2a67daa36604d9d1d2593af7b7f6388fae554834ed116c407852"; got != want {
		t.Fatalf("hash = %s, want %s", got, want)
	}
}

func TestDatabaseAdminResetKeepsEncryptedData(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	ctx := context.Background()
	for i, mode := range append([]string{"", string(E2EEEnabling)}, encryptedStoredModes...) {
		encrypted := i >= 2
		userID, _ := createE2EETestUser(t, a, fmt.Sprintf("admin-reset-%d", i))
		if mode != "" {
			setStoredE2EEMode(t, a.db, userID, mode)
		}
		if mode == string(E2EEEnabling) {
			if err := a.db.Model(&store.UserE2EE{}).Where("user_id = ?", userID).Updates(map[string]any{"operation_id": "op", "staging_generation": 1}).Error; err != nil {
				t.Fatal(err)
			}
		}
		for _, row := range []any{
			&store.UserE2EELog{UserID: userID, Idx: 0, Entry: []byte("entry"), EntryHash: []byte("hash"), CreatedAt: 1},
			&store.UserE2EEObject{UserID: userID, Generation: 1, WireID: "wire", Seq: 1, Blob: []byte("live"), BlobHash: []byte("hash")},
			&store.UserE2EERequest{ID: "request-" + userID, UserID: userID, Kind: "device", Payload: []byte("payload"), State: "pending", CreatedAt: 1, ExpiresAt: 2},
			&store.UserSyncObject{UserID: userID, ID: "stray", Seq: 1, Blob: []byte("blob"), BlobHash: []byte("hash")},
			&store.UserSyncHead{UserID: userID, HeadHash: "head", Sealed: encrypted},
			&store.UserTOTP{UserID: userID, SecretEnvelope: []byte("sealed"), CreatedAt: 1, UpdatedAt: 1},
			&store.UserTOTPRecoveryCode{UserID: userID, CodeHash: "code-" + userID},
		} {
			if err := a.db.Create(row).Error; err != nil {
				t.Fatalf("seed %T: %v", row, err)
			}
		}
		if _, _, err := a.IssueSession(ctx, userID, ""); err != nil {
			t.Fatal(err)
		}
		before := accountSnapshot(t, a, userID)
		kept, err := a.AdminResetUserKeeping(ctx, userID)
		if err != nil || kept != encrypted {
			t.Fatalf("mode %q: kept=%v err=%v, want %v", mode, kept, err, encrypted)
		}
		after := accountSnapshot(t, a, userID)
		user, err := a.GetUser(ctx, userID)
		if err != nil || user.State != StateResetRequired || !user.MustChangePassword {
			t.Fatalf("mode %q: user = %+v, %v", mode, user, err)
		}
		if sessions, err := a.ListUserSessions(ctx, userID); err != nil || len(sessions) != 0 {
			t.Fatalf("mode %q: sessions = %+v, %v", mode, sessions, err)
		}
		if n := countUserRows(t, a, &store.UserTOTP{}, "user_id", userID) + countUserRows(t, a, &store.UserTOTPRecoveryCode{}, "user_id", userID); n != 0 {
			t.Fatalf("mode %q: %d second-factor rows remain", mode, n)
		}
		if encrypted {
			requireSameRows(t, before, after, "app_user", "user_session", "user_totp")
			continue
		}
		if mode == string(E2EEEnabling) {
			// A device that comes back with its old operation finds nothing to go on with.
			var row store.UserE2EE
			if err := a.db.Where("user_id = ?", userID).First(&row).Error; err != nil || row.Mode != StoredE2EEOff || row.OperationID != "" || row.StagingGeneration != 0 {
				t.Fatalf("the attempt goes on: %+v, %v", row, err)
			}
		}
		for _, model := range []any{&store.UserDEK{}, &store.UserSyncObject{}, &store.UserSyncHead{}} {
			if n := countUserRows(t, a, model, "user_id", userID); n != 0 {
				t.Fatalf("mode %q: %T keeps %d rows of an ordinary account", mode, model, n)
			}
		}
	}
}

// A data key upload racing the switch lands before it or is refused; the switch holds the user_e2ee row.
func TestDatabaseDEKUploadRacingTheSwitch(t *testing.T) {
	a, _ := testDatabaseAccounts(t)
	ctx := context.Background()
	user, err := a.CreateUser(ctx, "dek-race", "", e2eeTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	setStoredE2EEMode(t, a.db, user.ID, string(E2EEEnabling))
	envelopes := testEnvelopes(t)
	result := make(chan error, 1)
	if err := a.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&store.UserE2EE{}).Where("user_id = ?", user.ID).Update("mode", string(E2EEActive)).Error; err != nil {
			return err
		}
		go func() { result <- a.InsertUserDEKEnvelopes(ctx, user.ID, envelopes) }()
		select {
		case err := <-result:
			t.Errorf("the upload did not wait for the open switch: %v", err)
			result <- err
		case <-time.After(100 * time.Millisecond):
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireE2EERefusal(t, <-result)
	if n := countUserRows(t, a, &store.UserDEK{}, "user_id", user.ID); n != 0 {
		t.Fatalf("%d data key rows after a refused upload", n)
	}

	setStoredE2EEMode(t, a.db, user.ID, string(E2EEEnabling))
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	gateBeforeCreate(t, a.db, arrived, release)
	go func() { result <- a.InsertUserDEKEnvelopes(ctx, user.ID, envelopes) }()
	<-arrived
	switched := make(chan error, 1)
	go func() {
		switched <- a.db.Model(&store.UserE2EE{}).Where("user_id = ?", user.ID).Update("mode", string(E2EEActive)).Error
	}()
	select {
	case err := <-switched:
		t.Fatalf("the switch did not wait for the open upload: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatalf("an upload that locked the mode first failed: %v", err)
	}
	if err := <-switched; err != nil {
		t.Fatal(err)
	}
	var row store.UserDEK
	if err := a.db.Where("user_id = ?", user.ID).First(&row).Error; err != nil || !bytes.Equal(row.DEKEnvelope, envelopes.DEKEnvelope) {
		t.Fatalf("stored data key = %+v, %v", row, err)
	}
}
