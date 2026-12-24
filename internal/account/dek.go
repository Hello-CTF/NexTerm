package account

import (
	"context"
	"errors"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func validateEnvelopes(envelopes *vault.UserDEKEnvelopes) error {
	if envelopes == nil ||
		len(envelopes.DEKEnvelope) == 0 || len(envelopes.KDFSalt) == 0 || envelopes.KDFParams == "" ||
		len(envelopes.RecoveryEnvelope) == 0 || envelopes.RecoveryHash == "" {
		return ipc.BadParam(msg.Errorf("The data key wrapping fields are incomplete"))
	}
	return nil
}

func (a *Accounts) SetUserDEKEnvelopes(ctx context.Context, userID string, envelopes *vault.UserDEKEnvelopes) error {
	if err := validateEnvelopes(envelopes); err != nil {
		return err
	}
	now := a.now()
	if err := a.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"dek_envelope", "kdf_salt", "kdf_params", "recovery_envelope", "recovery_hash", "updated_at"}),
	}).Create(&store.UserDEK{
		UserID: userID, DEKEnvelope: envelopes.DEKEnvelope, KDFSalt: envelopes.KDFSalt, KDFParams: envelopes.KDFParams,
		RecoveryEnvelope: envelopes.RecoveryEnvelope, RecoveryHash: envelopes.RecoveryHash, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		return dbError(err)
	}
	return nil
}

var ErrDEKEnvelopesExist = msg.New("The data key already exists")

func (a *Accounts) InsertUserDEKEnvelopes(ctx context.Context, userID string, envelopes *vault.UserDEKEnvelopes) error {
	if err := validateEnvelopes(envelopes); err != nil {
		return err
	}
	now := a.now()
	row := &store.UserDEK{
		UserID: userID, DEKEnvelope: envelopes.DEKEnvelope, KDFSalt: envelopes.KDFSalt, KDFParams: envelopes.KDFParams,
		RecoveryEnvelope: envelopes.RecoveryEnvelope, RecoveryHash: envelopes.RecoveryHash, CreatedAt: now, UpdatedAt: now,
	}
	// A plain INSERT: the unique constraint on user_id decides the winner and
	// the unique-conflict error is the deterministic conflict signal — never
	// RowsAffected or clientFoundRows semantics. The busy retry also covers
	// SQLite's single-writer contention so a concurrent loser reaches the
	// unique error instead of a transient lock error. The mode is locked first,
	// so an encrypted account never gets a data key the server can read.
	err := a.withBusyRetry(ctx, func() error {
		return a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			mode, err := a.E2EEModeTx(ctx, tx, userID)
			if err != nil {
				return err
			}
			if mode.Encrypted() {
				return ErrE2EEAccount
			}
			err = tx.Create(row).Error
			if store.IsUniqueErr(err) {
				return ipc.WrapError(ipc.CodeBadParam, ErrDEKEnvelopesExist.Error(), ErrDEKEnvelopesExist)
			}
			return err
		})
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

func (a *Accounts) GetUserDEKEnvelopes(ctx context.Context, userID string) (*vault.UserDEKEnvelopes, error) {
	userDEK := a.q.UserDEK
	row, err := userDEK.WithContext(ctx).Where(userDEK.UserID.Eq(userID)).First()
	// Read the mode after the row, whether or not there is one: an answer given for an ordinary account then
	// describes it as it was before any switch, and an encrypted account is never reported as having no key.
	mode, modeErr := a.E2EEMode(ctx, userID)
	if modeErr != nil {
		return nil, modeErr
	}
	if mode.Encrypted() {
		return nil, ErrE2EEAccount
	}
	if err == gorm.ErrRecordNotFound {
		return nil, ipc.NewError(ipc.CodeNotFound, msg.T("The data key does not exist"))
	}
	if err != nil {
		return nil, dbError(err)
	}
	return &vault.UserDEKEnvelopes{
		DEKEnvelope: row.DEKEnvelope, KDFSalt: row.KDFSalt, KDFParams: row.KDFParams,
		RecoveryEnvelope: row.RecoveryEnvelope, RecoveryHash: row.RecoveryHash,
	}, nil
}

// validatePasswordChangeEnvelopes checks the envelopes of a password change: an ordinary account must replace its
// data key wrapping, an encrypted one has none and accepts no wrapping field.
func validatePasswordChangeEnvelopes(mode E2EEMode, envelopes *vault.UserDEKEnvelopes) error {
	if !mode.Encrypted() {
		return validateEnvelopes(envelopes)
	}
	if envelopes != nil && (len(envelopes.DEKEnvelope) > 0 || len(envelopes.KDFSalt) > 0 || envelopes.KDFParams != "" ||
		len(envelopes.RecoveryEnvelope) > 0 || envelopes.RecoveryHash != "") {
		return ErrE2EEAccount
	}
	return nil
}

// PasswordChange is a password change whose key derivation already ran:
// PreparePasswordChange verifies the old password and hashes the new one so
// the caller can do that slow work before taking RevocationMu, and
// CommitPasswordChange applies it.
type PasswordChange struct {
	userID       string
	verifiedHash string
	newHash      string
	envelopes    *vault.UserDEKEnvelopes
}

func (a *Accounts) ChangePassword(ctx context.Context, userID, oldPassword, newPassword string, envelopes *vault.UserDEKEnvelopes, keepSessionID string) error {
	change, err := a.PreparePasswordChange(ctx, userID, oldPassword, newPassword, envelopes)
	if err != nil {
		return err
	}
	return a.CommitPasswordChange(ctx, change, keepSessionID)
}

func (a *Accounts) PreparePasswordChange(ctx context.Context, userID, oldPassword, newPassword string, envelopes *vault.UserDEKEnvelopes) (*PasswordChange, error) {
	if err := validatePassword(newPassword); err != nil {
		return nil, err
	}
	mode, err := a.E2EEMode(ctx, userID)
	if err != nil {
		return nil, err
	}
	if err := validatePasswordChangeEnvelopes(mode, envelopes); err != nil {
		return nil, err
	}
	appUser := a.q.AppUser
	user, err := appUser.WithContext(ctx).Where(appUser.ID.Eq(userID)).First()
	if err == gorm.ErrRecordNotFound {
		return nil, ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
	}
	if err != nil {
		return nil, dbError(err)
	}
	if !verifyPassword(user.PasswordHash, oldPassword) {
		return nil, ipc.NewError(ipc.CodeForbidden, msg.T("Incorrect current password"))
	}
	newHash, err := hashPassword(newPassword)
	if err != nil {
		return nil, err
	}
	return &PasswordChange{userID: userID, verifiedHash: user.PasswordHash, newHash: newHash, envelopes: envelopes}, nil
}

// CommitPasswordChange applies a prepared change only while the stored hash is
// still the one the old password was verified against, so a change that
// landed in between fails as a wrong current password. The mode decides again
// here whether the envelopes are replaced or left alone.
func (a *Accounts) CommitPasswordChange(ctx context.Context, change *PasswordChange, keepSessionID string) error {
	if change == nil {
		return ipc.BadParam(msg.New("Password change is not prepared"))
	}
	userID, newHash, envelopes := change.userID, change.newHash, change.envelopes
	var activated *User
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		appUser := a.q.AppUser
		user, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).Where(appUser.ID.Eq(userID)).First()
		if err == gorm.ErrRecordNotFound {
			return ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
		}
		if err != nil {
			return dbError(err)
		}
		if user.PasswordHash != change.verifiedHash {
			return ipc.NewError(ipc.CodeForbidden, msg.T("Incorrect current password"))
		}
		mode, err := a.E2EEModeTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if err := validatePasswordChangeEnvelopes(mode, envelopes); err != nil {
			return err
		}
		now := a.now()
		state := user.State
		if state == string(StateResetRequired) {
			state = string(StateActive)
		}
		if user.Role == string(RoleSuperadmin) && user.State == string(StateResetRequired) {
			activated = &User{Role: RoleSuperadmin, State: State(state)}
		}
		info, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).
			Where(appUser.ID.Eq(userID), appUser.PasswordHash.Eq(user.PasswordHash)).
			UpdateColumns(map[string]any{"password_hash": newHash, "must_change_password": false, "state": state, "updated_at": now})
		if err != nil {
			return dbError(err)
		}
		if info.RowsAffected == 0 {
			return ipc.NewError(ipc.CodeForbidden, msg.T("Incorrect current password"))
		}
		if !mode.Encrypted() {
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "user_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"dek_envelope", "kdf_salt", "kdf_params", "recovery_envelope", "recovery_hash", "updated_at"}),
			}).Create(&store.UserDEK{
				UserID: userID, DEKEnvelope: envelopes.DEKEnvelope, KDFSalt: envelopes.KDFSalt, KDFParams: envelopes.KDFParams,
				RecoveryEnvelope: envelopes.RecoveryEnvelope, RecoveryHash: envelopes.RecoveryHash, CreatedAt: now, UpdatedAt: now,
			}).Error; err != nil {
				return dbError(err)
			}
		}
		userSession := a.q.UserSession
		q := store.QueryOn(a.db, tx, userSession.WithContext(ctx)).Where(userSession.UserID.Eq(userID), userSession.RevokedAt.IsNull())
		if keepSessionID != "" {
			q = q.Where(userSession.ID.Neq(keepSessionID))
		}
		if _, err := q.UpdateColumns(map[string]any{"revoked_at": now}); err != nil {
			return dbError(err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	a.epochs.bump(userID)
	a.notifyActiveSuperadmin(ctx, activated)
	return nil
}

// RecoveryReset is a recovery-key password reset whose new password hash was
// derived by PrepareRecoveryReset, outside RevocationMu.
type RecoveryReset struct {
	username    string
	recoveryKey string
	newHash     string
	envelopes   *vault.UserDEKEnvelopes
}

func (a *Accounts) ResetPasswordWithRecovery(ctx context.Context, username, recoveryKey, newPassword string, envelopes *vault.UserDEKEnvelopes) error {
	reset, err := a.PrepareRecoveryReset(ctx, username, recoveryKey, newPassword, envelopes)
	if err != nil {
		return err
	}
	return a.CommitRecoveryReset(ctx, reset)
}

// PrepareRecoveryReset checks the recovery key before it derives the new
// password hash, so a wrong key costs no key derivation.
func (a *Accounts) PrepareRecoveryReset(ctx context.Context, username, recoveryKey, newPassword string, envelopes *vault.UserDEKEnvelopes) (*RecoveryReset, error) {
	if err := validatePassword(newPassword); err != nil {
		return nil, err
	}
	if err := validateEnvelopes(envelopes); err != nil {
		return nil, err
	}
	user, _, err := a.recoveryTarget(ctx, a.db, username, recoveryKey)
	if err != nil {
		return nil, err
	}
	// Only the holder of a valid recovery key learns that the account is encrypted.
	mode, err := a.E2EEMode(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	if mode.Encrypted() {
		return nil, ErrE2EEAccount
	}
	newHash, err := hashPassword(newPassword)
	if err != nil {
		return nil, err
	}
	return &RecoveryReset{username: username, recoveryKey: recoveryKey, newHash: newHash, envelopes: envelopes}, nil
}

// recoveryTarget resolves the account a recovery key resets and verifies the key.
func (a *Accounts) recoveryTarget(ctx context.Context, db *gorm.DB, username, recoveryKey string) (*store.AppUser, *store.UserDEK, error) {
	appUser := a.q.AppUser
	user, err := store.QueryOn(a.db, db, appUser.WithContext(ctx)).Where(appUser.Username.Lower().Eq(strings.ToLower(username))).First()
	if err == gorm.ErrRecordNotFound {
		return nil, nil, ipc.NewError(ipc.CodeForbidden, msg.T("Incorrect username or recovery key"))
	}
	if err != nil {
		return nil, nil, dbError(err)
	}
	if user.State == string(StateDisabled) {
		return nil, nil, ipc.NewError(ipc.CodeForbidden, msg.T("The account is disabled"))
	}
	userDEK := a.q.UserDEK
	dek, err := store.QueryOn(a.db, db, userDEK.WithContext(ctx)).Where(userDEK.UserID.Eq(user.ID)).First()
	if err == gorm.ErrRecordNotFound {
		return nil, nil, ipc.NewError(ipc.CodeForbidden, msg.T("The account has no data key, so the recovery key cannot be used"))
	}
	if err != nil {
		return nil, nil, dbError(err)
	}
	if !vault.VerifyRecoveryKey(recoveryKey, dek.RecoveryHash) {
		return nil, nil, ipc.NewError(ipc.CodeForbidden, msg.T("Incorrect username or recovery key"))
	}
	return user, dek, nil
}

// CommitRecoveryReset re-verifies the recovery key inside the transaction and
// applies the prepared reset.
func (a *Accounts) CommitRecoveryReset(ctx context.Context, reset *RecoveryReset) error {
	if reset == nil {
		return ipc.BadParam(msg.New("Password reset is not prepared"))
	}
	newHash, envelopes := reset.newHash, reset.envelopes
	var resetUserID string
	var activated *User
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user, dek, err := a.recoveryTarget(ctx, tx, reset.username, reset.recoveryKey)
		if err != nil {
			return err
		}
		mode, err := a.E2EEModeTx(ctx, tx, user.ID)
		if err != nil {
			return err
		}
		if mode.Encrypted() {
			return ErrE2EEAccount
		}
		resetUserID = user.ID
		if activated, err = a.applyPasswordReset(ctx, tx, user, newHash); err != nil {
			return err
		}
		userDEK := a.q.UserDEK
		info, err := store.QueryOn(a.db, tx, userDEK.WithContext(ctx)).
			Where(userDEK.UserID.Eq(user.ID), userDEK.RecoveryHash.Eq(dek.RecoveryHash)).
			UpdateColumns(map[string]any{
				"dek_envelope": envelopes.DEKEnvelope, "kdf_salt": envelopes.KDFSalt, "kdf_params": envelopes.KDFParams,
				"recovery_envelope": envelopes.RecoveryEnvelope, "recovery_hash": envelopes.RecoveryHash, "updated_at": a.now(),
			})
		if err != nil {
			return dbError(err)
		}
		if info.RowsAffected == 0 {
			return ipc.NewError(ipc.CodeForbidden, msg.T("Incorrect username or recovery key"))
		}
		return a.revokeSessionsTx(ctx, tx, user.ID)
	})
	if err != nil {
		return err
	}
	a.epochs.bump(resetUserID)
	a.notifyActiveSuperadmin(ctx, activated)
	return nil
}

func (a *Accounts) AdminResetUser(ctx context.Context, userID string) error {
	_, err := a.AdminResetUserKeeping(ctx, userID)
	return err
}

// AdminResetUserKeeping resets an account's state, second factor and sessions. An ordinary account also loses its
// data key and synced objects, which nobody could open after the reset. The devices of an encrypted account still
// hold its keys and the server has the only cloud copy, so everything else is kept and keptEncrypted is true.
func (a *Accounts) AdminResetUserKeeping(ctx context.Context, userID string) (keptEncrypted bool, returnErr error) {
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		appUser := a.q.AppUser
		current, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).Where(appUser.ID.Eq(userID)).First()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
		}
		if err != nil {
			return dbError(err)
		}
		if current.DeletingAt != nil {
			return errUserDeleting
		}
		mode, err := a.E2EEModeTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		keptEncrypted = mode.Encrypted()
		info, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).
			Where(appUser.ID.Eq(userID)).
			UpdateColumns(map[string]any{"state": string(StateResetRequired), "must_change_password": true, "updated_at": a.now()})
		if err != nil {
			return dbError(err)
		}
		if info.RowsAffected == 0 {
			return ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
		}
		if _, err := store.QueryOn(a.db, tx, a.q.UserTOTP.WithContext(ctx)).Where(a.q.UserTOTP.UserID.Eq(userID)).Delete(); err != nil {
			return dbError(err)
		}
		if _, err := store.QueryOn(a.db, tx, a.q.UserTOTPRecoveryCode.WithContext(ctx)).Where(a.q.UserTOTPRecoveryCode.UserID.Eq(userID)).Delete(); err != nil {
			return dbError(err)
		}
		if err := a.revokeSessionsTx(ctx, tx, userID); err != nil {
			return err
		}
		if keptEncrypted {
			// Whoever gets the account next has to confirm the deletion of its readable data again.
			if err := store.HaltE2EEWorkspaceDeletion(ctx, a.db, tx, a.q, userID); err != nil {
				return dbError(err)
			}
			return nil
		}
		// An attempt to turn encryption on ends here: what it sealed came from the objects deleted below, and its password
		// check no longer counts. Housekeeping deletes the sealed copy.
		state := a.q.UserE2EE
		if _, err := store.QueryOn(a.db, tx, state.WithContext(ctx)).Where(state.UserID.Eq(userID), state.Mode.Eq(string(E2EEEnabling))).
			UpdateColumns(map[string]any{"mode": StoredE2EEOff, "operation_id": "", "staging_generation": 0, "updated_at": a.now()}); err != nil {
			return dbError(err)
		}
		if _, err := store.QueryOn(a.db, tx, a.q.UserDEK.WithContext(ctx)).Where(a.q.UserDEK.UserID.Eq(userID)).Delete(); err != nil {
			return dbError(err)
		}
		if _, err := store.QueryOn(a.db, tx, a.q.UserSyncObject.WithContext(ctx)).Where(a.q.UserSyncObject.UserID.Eq(userID)).Delete(); err != nil {
			return dbError(err)
		}
		if _, err := store.QueryOn(a.db, tx, a.q.UserSyncHead.WithContext(ctx)).Where(a.q.UserSyncHead.UserID.Eq(userID)).Delete(); err != nil {
			return dbError(err)
		}
		if _, err := store.QueryOn(a.db, tx, a.q.SyncState.WithContext(ctx)).Where(a.q.SyncState.UserID.Eq(userID)).Delete(); err != nil {
			return dbError(err)
		}
		if _, err := store.QueryOn(a.db, tx, a.q.CredentialTombstone.WithContext(ctx)).Where(a.q.CredentialTombstone.OwnerID.Eq(userID)).Delete(); err != nil {
			return dbError(err)
		}
		if _, err := store.QueryOn(a.db, tx, a.q.SyncTombstone.WithContext(ctx)).Where(a.q.SyncTombstone.OwnerID.Eq(userID)).Delete(); err != nil {
			return dbError(err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	a.epochs.bump(userID)
	a.epochs.clearPending(userID)
	a.notifyUserBlocked(userID)
	return keptEncrypted, nil
}
