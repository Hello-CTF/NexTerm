package account

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// E2EEMode is the end-to-end encryption mode of an account.
type E2EEMode string

const (
	// E2EEOrdinary is an account without a user_e2ee row, or with one that says StoredE2EEOff; it is never stored.
	E2EEOrdinary E2EEMode = "ordinary"
	// E2EEEnabling is still an ordinary account while its sealed copy is staged.
	E2EEEnabling  E2EEMode = "enabling"
	E2EEActive    E2EEMode = "active"
	E2EEDisabling E2EEMode = "disabling"

	// StoredE2EEOff is the stored mode of an account that is ordinary although it has a user_e2ee row: an attempt to turn
	// encryption on was cancelled, or encryption was turned off and the row still leads to the key log that proves it.
	// Every reader gets E2EEOrdinary for it.
	StoredE2EEOff = "off"
)

// Encrypted reports whether the server treats the account as end-to-end encrypted: every mode except ordinary and
// enabling, including a value it does not know.
func (m E2EEMode) Encrypted() bool {
	return m != E2EEOrdinary && m != E2EEEnabling
}

// ErrE2EEAccount refuses a request that only suits an ordinary account. Released 2.0 clients show its text and
// react to parts of other server texts, so no translation may contain "CSRF", "--auth=off" or "Shared workspace
// mode is active". Its code must stay forbidden: on not_found the released web page creates a new data key.
var ErrE2EEAccount = ipc.NewError(ipc.CodeForbidden, msg.T("This account is end-to-end encrypted and needs NexTerm 2.1 or newer. Update NexTerm on this device."))

// ErrE2EEAccountBrowser is ErrE2EEAccount for a client that is no native app, where an update would not help.
var ErrE2EEAccountBrowser = ipc.WrapError(ipc.CodeForbidden, msg.T("This account is end-to-end encrypted, so a browser cannot open its data. Use the NexTerm app instead."), ErrE2EEAccount)

// E2EEMode reads the mode of an account from the database. Access decisions must use this value, never a client
// header or a cached identity: a header is only a compatibility hint, and an identity can predate the switch.
func (a *Accounts) E2EEMode(ctx context.Context, userID string) (E2EEMode, error) {
	return ReadE2EEMode(ctx, a.q, a.db, a.db, userID)
}

// E2EEModes returns the mode of every account that was encrypted or is being encrypted. The others are ordinary.
func (a *Accounts) E2EEModes(ctx context.Context) (map[string]E2EEMode, error) {
	state := a.q.UserE2EE
	rows := []store.UserE2EE{}
	if err := state.WithContext(ctx).Select(state.UserID, state.Mode).Scan(&rows); err != nil {
		return nil, dbError(err)
	}
	modes := make(map[string]E2EEMode, len(rows))
	for _, row := range rows {
		modes[row.UserID] = StoredE2EEMode(row.Mode)
	}
	return modes, nil
}

// ReadE2EEMode is E2EEMode on the connection of db, a transaction or session of root, which q belongs to. Inside a
// transaction it is a plain read, so it decides correctly only when the transaction made no plain read before it
// took the lock the mode changes under.
func ReadE2EEMode(ctx context.Context, q *query.Query, root, db *gorm.DB, userID string) (E2EEMode, error) {
	return e2eeMode(store.QueryOn(root, db, q.UserE2EE.WithContext(ctx)).Where(q.UserE2EE.UserID.Eq(userID)).First())
}

// E2EEModeTx is E2EEMode for a decision inside a transaction that already holds the lock the mode changes under.
// The locking read is deliberate: under MySQL REPEATABLE READ a plain read could return the snapshot from before
// the caller got its lock. Call it before the transaction's first write: transactions that
// lock user_e2ee do so before app_user, user_dek and user_sync_head, so two of them cannot deadlock.
func (a *Accounts) E2EEModeTx(ctx context.Context, tx *gorm.DB, userID string) (E2EEMode, error) {
	return e2eeMode(a.lockE2EE(ctx, tx, userID))
}

func (a *Accounts) lockE2EE(ctx context.Context, tx *gorm.DB, userID string) (*store.UserE2EE, error) {
	return store.QueryOn(a.db, tx, a.q.UserE2EE.WithContext(ctx)).
		Clauses(clause.Locking{Strength: "UPDATE"}).Where(a.q.UserE2EE.UserID.Eq(userID)).First()
}

func e2eeMode(row *store.UserE2EE, err error) (E2EEMode, error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return E2EEOrdinary, nil
	}
	if err != nil {
		return "", dbError(err)
	}
	return StoredE2EEMode(row.Mode), nil
}

// StoredE2EEMode reads the mode column of a user_e2ee row.
func StoredE2EEMode(stored string) E2EEMode {
	switch mode := E2EEMode(stored); mode {
	case E2EEEnabling, E2EEActive, E2EEDisabling:
		return mode
	case StoredE2EEOff:
		return E2EEOrdinary
	default:
		// A mode this version does not know, even "ordinary", is an encrypted account.
		return E2EEActive
	}
}

// E2EEReset is a password reset of an encrypted account by its account key, whose new password hash was derived by
// PrepareE2EEReset, outside RevocationMu.
type E2EEReset struct {
	username  string
	tokenHash string
	newHash   string
}

// PrepareE2EEReset checks the reset token before it derives the new password hash, so a wrong token costs no key
// derivation.
func (a *Accounts) PrepareE2EEReset(ctx context.Context, username, resetToken, newPassword string) (*E2EEReset, error) {
	if err := validatePassword(newPassword); err != nil {
		return nil, err
	}
	reset := &E2EEReset{username: username, tokenHash: e2ee.ResetTokenHash(resetToken)}
	if _, err := a.e2eeResetTarget(ctx, a.db, reset); err != nil {
		return nil, err
	}
	newHash, err := hashPassword(newPassword)
	if err != nil {
		return nil, err
	}
	reset.newHash = newHash
	return reset, nil
}

// e2eeResetTarget resolves the account a reset token belongs to. An unknown name, an account that is not encrypted
// and a wrong token are refused alike; only the holder of the token learns that the account is disabled.
func (a *Accounts) e2eeResetTarget(ctx context.Context, db *gorm.DB, reset *E2EEReset) (*store.AppUser, error) {
	refused := ipc.NewError(ipc.CodeForbidden, msg.T("Incorrect username or recovery key"))
	appUser := a.q.AppUser
	user, err := store.QueryOn(a.db, db, appUser.WithContext(ctx)).Where(appUser.Username.Lower().Eq(strings.ToLower(reset.username))).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, refused
	}
	if err != nil {
		return nil, dbError(err)
	}
	row, err := a.lockE2EE(ctx, db, user.ID)
	mode, modeErr := e2eeMode(row, err)
	if modeErr != nil {
		return nil, modeErr
	}
	// An account without a stored hash has no reset token, whatever is presented.
	if !mode.Encrypted() || row.ResetTokenHash == "" ||
		subtle.ConstantTimeCompare([]byte(reset.tokenHash), []byte(row.ResetTokenHash)) != 1 {
		return nil, refused
	}
	if user.State == string(StateDisabled) {
		return nil, ipc.NewError(ipc.CodeForbidden, msg.T("The account is disabled"))
	}
	return user, nil
}

// CommitE2EEReset checks the token again inside the transaction and applies the prepared reset. It sets the password
// and ends every session; the mode, ciphertext, key log and second factor stay.
func (a *Accounts) CommitE2EEReset(ctx context.Context, reset *E2EEReset) error {
	if reset == nil {
		return ipc.BadParam(msg.New("Password reset is not prepared"))
	}
	var userID string
	var activated *User
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user, err := a.e2eeResetTarget(ctx, tx, reset)
		if err != nil {
			return err
		}
		userID = user.ID
		if activated, err = a.applyPasswordReset(ctx, tx, user, reset.newHash); err != nil {
			return err
		}
		return a.revokeSessionsTx(ctx, tx, user.ID)
	})
	if err != nil {
		return err
	}
	a.epochs.bump(userID)
	a.notifyActiveSuperadmin(ctx, activated)
	return nil
}

// applyPasswordReset stores the new password hash and completes a pending reset. It returns the user to announce
// when that made a super administrator active.
func (a *Accounts) applyPasswordReset(ctx context.Context, tx *gorm.DB, user *store.AppUser, newHash string) (*User, error) {
	state := user.State
	if state == string(StateResetRequired) {
		state = string(StateActive)
	}
	appUser := a.q.AppUser
	if _, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).Where(appUser.ID.Eq(user.ID)).UpdateColumns(map[string]any{
		"password_hash": newHash, "must_change_password": false, "state": state, "updated_at": a.now(),
	}); err != nil {
		return nil, dbError(err)
	}
	if user.Role == string(RoleSuperadmin) && user.State == string(StateResetRequired) {
		return &User{Role: RoleSuperadmin, State: State(state)}, nil
	}
	return nil, nil
}

func (a *Accounts) revokeSessionsTx(ctx context.Context, tx *gorm.DB, userID string) error {
	userSession := a.q.UserSession
	if _, err := store.QueryOn(a.db, tx, userSession.WithContext(ctx)).
		Where(userSession.UserID.Eq(userID), userSession.RevokedAt.IsNull()).
		UpdateColumns(map[string]any{"revoked_at": a.now()}); err != nil {
		return dbError(err)
	}
	return nil
}
