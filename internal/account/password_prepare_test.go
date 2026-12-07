package account

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// The key derivation of a password change runs before RevocationMu, so a
// held mutex does not stall it and a wrong old password fails there.
func TestPreparePasswordChangeRunsWithoutRevocationMutex(t *testing.T) {
	a, _ := testAccounts(t)
	ctx := context.Background()
	user, err := a.CreateUser(ctx, "prep-user", "", "old-password-1")
	if err != nil {
		t.Fatal(err)
	}
	_, envelopes, _, err := vault.GenerateUserDEKEnvelopes("old-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetUserDEKEnvelopes(ctx, user.ID, envelopes); err != nil {
		t.Fatal(err)
	}
	updated := rewrapForTest(t, "old-password-1", "new-password-2", envelopes)

	type prepared struct {
		change *PasswordChange
		err    error
	}
	a.RevocationMu().Lock()
	done := make(chan prepared, 1)
	go func() {
		change, err := a.PreparePasswordChange(ctx, user.ID, "old-password-1", "new-password-2", updated)
		done <- prepared{change, err}
	}()
	var result prepared
	select {
	case result = <-done:
	case <-time.After(30 * time.Second):
		a.RevocationMu().Unlock()
		t.Fatal("PreparePasswordChange waited on RevocationMu")
	}
	a.RevocationMu().Unlock()
	if result.err != nil {
		t.Fatal(result.err)
	}
	if _, err := a.PreparePasswordChange(ctx, user.ID, "wrong-old", "new-password-2", updated); err == nil {
		t.Fatal("wrong old password prepared")
	} else {
		requireCode(t, err, ipc.CodeForbidden)
	}
	if err := a.CommitPasswordChange(ctx, result.change, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(ctx, "prep-user", "new-password-2"); err != nil {
		t.Fatalf("new password rejected: %v", err)
	}
}

// A prepared change verified against a hash that another change replaced
// fails as a wrong current password and leaves the other change in place.
func TestCommitPasswordChangeRejectsConcurrentChange(t *testing.T) {
	a, _ := testAccounts(t)
	ctx := context.Background()
	user, err := a.CreateUser(ctx, "cas-user", "", "old-password-1")
	if err != nil {
		t.Fatal(err)
	}
	_, envelopes, _, err := vault.GenerateUserDEKEnvelopes("old-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetUserDEKEnvelopes(ctx, user.ID, envelopes); err != nil {
		t.Fatal(err)
	}
	stale, err := a.PreparePasswordChange(ctx, user.ID, "old-password-1", "stale-password-2", rewrapForTest(t, "old-password-1", "stale-password-2", envelopes))
	if err != nil {
		t.Fatal(err)
	}
	winner := rewrapForTest(t, "old-password-1", "winner-password-3", envelopes)
	if err := a.ChangePassword(ctx, user.ID, "old-password-1", "winner-password-3", winner, ""); err != nil {
		t.Fatal(err)
	}
	requireCode(t, a.CommitPasswordChange(ctx, stale, ""), ipc.CodeForbidden)
	if _, err := a.Authenticate(ctx, "cas-user", "winner-password-3"); err != nil {
		t.Fatalf("winning password rejected: %v", err)
	}
	requireCode(t, authErr(a, ctx, "cas-user", "stale-password-2"), ipc.CodeForbidden)
}

// A prepared recovery reset whose key another reset already rotated fails.
func TestCommitRecoveryResetRejectsRotatedKey(t *testing.T) {
	a, _ := testAccounts(t)
	ctx := context.Background()
	user, err := a.CreateUser(ctx, "reset-user", "", "old-password-1")
	if err != nil {
		t.Fatal(err)
	}
	dek, envelopes, recoveryKey, err := vault.GenerateUserDEKEnvelopes("old-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetUserDEKEnvelopes(ctx, user.ID, envelopes); err != nil {
		t.Fatal(err)
	}
	key := vault.FormatRecoveryKey(recoveryKey)
	if _, err := a.PrepareRecoveryReset(ctx, "reset-user", "AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA", "stale-password-2", rotatedRecoveryForTest(t, dek, "stale-password-2")); err == nil {
		t.Fatal("wrong recovery key prepared")
	} else {
		requireCode(t, err, ipc.CodeForbidden)
	}
	stale, err := a.PrepareRecoveryReset(ctx, "reset-user", key, "stale-password-2", rotatedRecoveryForTest(t, dek, "stale-password-2"))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ResetPasswordWithRecovery(ctx, "reset-user", key, "winner-password-3", rotatedRecoveryForTest(t, dek, "winner-password-3")); err != nil {
		t.Fatal(err)
	}
	requireCode(t, a.CommitRecoveryReset(ctx, stale), ipc.CodeForbidden)
	if _, err := a.Authenticate(ctx, "reset-user", "winner-password-3"); err != nil {
		t.Fatalf("winning password rejected: %v", err)
	}
	requireCode(t, authErr(a, ctx, "reset-user", "stale-password-2"), ipc.CodeForbidden)
}

func rotatedRecoveryForTest(t *testing.T, dek []byte, password string) *vault.UserDEKEnvelopes {
	t.Helper()
	envelope, salt, params, err := vault.WrapUserDEK(password, dek)
	if err != nil {
		t.Fatal(err)
	}
	recoveryKey, err := vault.GenerateRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	recoveryEnvelope, err := vault.WrapUserDEKWithRecovery(recoveryKey, dek)
	if err != nil {
		t.Fatal(err)
	}
	return &vault.UserDEKEnvelopes{
		DEKEnvelope: envelope, KDFSalt: salt, KDFParams: params,
		RecoveryEnvelope: recoveryEnvelope, RecoveryHash: vault.RecoveryKeyHash(recoveryKey),
	}
}
