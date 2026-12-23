package account

import (
	"context"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// E2EEMode is the end-to-end encryption mode of an account.
type E2EEMode string

const (
	// E2EEOrdinary is an account without a user_e2ee row; it is never stored.
	E2EEOrdinary E2EEMode = "ordinary"
	// E2EEEnabling is still an ordinary account while its sealed copy is staged.
	E2EEEnabling  E2EEMode = "enabling"
	E2EEActive    E2EEMode = "active"
	E2EEDisabling E2EEMode = "disabling"
)

// E2EEMode reads the mode of an account from the database. Access decisions must use this value, never a client
// header or a cached identity: a header is only a compatibility hint, and an identity can predate the switch.
func (a *Accounts) E2EEMode(ctx context.Context, userID string) (E2EEMode, error) {
	return e2eeMode(a.q.UserE2EE.WithContext(ctx).Where(a.q.UserE2EE.UserID.Eq(userID)).First())
}

// E2EEModeTx is E2EEMode for a decision inside a transaction that already holds the lock the mode changes under.
// The locking read is deliberate: under MySQL REPEATABLE READ a plain read could return the snapshot from before
// the caller got its lock.
func (a *Accounts) E2EEModeTx(ctx context.Context, tx *gorm.DB, userID string) (E2EEMode, error) {
	return e2eeMode(store.QueryOn(a.db, tx, a.q.UserE2EE.WithContext(ctx)).
		Clauses(clause.Locking{Strength: "UPDATE"}).Where(a.q.UserE2EE.UserID.Eq(userID)).First())
}

func e2eeMode(row *store.UserE2EE, err error) (E2EEMode, error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return E2EEOrdinary, nil
	}
	if err != nil {
		return "", dbError(err)
	}
	switch mode := E2EEMode(row.Mode); mode {
	case E2EEEnabling, E2EEActive, E2EEDisabling:
		return mode, nil
	default:
		// A row with a mode this version does not know, even "ordinary", is an encrypted account.
		return E2EEActive, nil
	}
}
