package account

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"gorm.io/gorm"
)

// VerifyPassword compares the password of a signed-in account again and returns the hash it matched, so that a later
// transaction can make sure that the password is still that one. ok is false for a wrong password.
func (a *Accounts) VerifyPassword(ctx context.Context, userID, password string) (hash string, ok bool, err error) {
	appUser := a.q.AppUser
	user, err := appUser.WithContext(ctx).Where(appUser.ID.Eq(userID)).First()
	if err == gorm.ErrRecordNotFound {
		return "", false, ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
	}
	if err != nil {
		return "", false, dbError(err)
	}
	return user.PasswordHash, verifyPassword(user.PasswordHash, password), nil
}

// CheckEnvelopes refuses incomplete data key envelopes.
func CheckEnvelopes(envelopes *vault.UserDEKEnvelopes) error { return validateEnvelopes(envelopes) }
