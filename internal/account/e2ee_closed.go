package account

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// ErrE2EEServerClosed refuses a server feature that needs to read an account's content. It does not mean the login
// session ended, so callers must not clean the session up on it. The text rules of ErrE2EEAccount apply. The web page
// recognizes both errors by the words "end-to-end encrypted" (src/ipc/encryptedAccount.ts) and then asks for the mode.
var ErrE2EEServerClosed = ipc.NewError(ipc.CodeForbidden, msg.T("This feature is not available on the server for an end-to-end encrypted account. Use the NexTerm app instead."))

// SessionNotNative is the reason in the detail of a refusal that only a session of a native app would not get. Servers
// up to 2.0 did not record what a session belongs to, so an app that gets it signs in again. It changes nothing for the
// session that is refused.
const SessionNotNative = "session_not_native"

// ForNativeSessions marks a refusal with SessionNotNative.
func ForNativeSessions(refusal *ipc.Error) *ipc.Error {
	return refusal.WithDetail(map[string]any{"reason": SessionNotNative})
}

// RefuseEncrypted returns ErrE2EEServerClosed when the account is encrypted. Everything that acts for an account
// without a login session (jobs, tokens, links, reconnects) asks it before it starts. A failed read refuses too.
func (a *Accounts) RefuseEncrypted(ctx context.Context, userID string) error {
	if userID == "" {
		return nil
	}
	mode, err := a.E2EEMode(ctx, userID)
	if err != nil {
		return err
	}
	if mode.Encrypted() {
		return ErrE2EEServerClosed
	}
	return nil
}

// SessionClosure says what the encryption of an account closes for one of its login sessions.
type SessionClosure int

const (
	// SessionOpen is a session of an ordinary account, or no live session at all.
	SessionOpen SessionClosure = iota
	// SessionNativeOnly is a native app's session of an encrypted account.
	SessionNativeOnly
	// SessionClosed is any other session of an encrypted account.
	SessionClosed
)

// SessionClosure reads what is closed for the session of a token, from the database on every call. It costs an
// ordinary account one indexed query that finds nothing. It does not decide whether the session is valid; a token
// without a live session reports SessionOpen, and the caller's own session check refuses it.
func (a *Accounts) SessionClosure(ctx context.Context, token string) (SessionClosure, error) {
	e2ee, session := a.q.UserE2EE, a.q.UserSession
	var row struct {
		UserID    string
		Mode      string
		NativeApp bool
	}
	now := a.now()
	err := e2ee.WithContext(ctx).Select(e2ee.UserID, e2ee.Mode, session.NativeApp).
		Join(session, session.UserID.EqCol(e2ee.UserID)).
		Where(session.TokenHash.Eq(sessionTokenHash(token)), session.RevokedAt.IsNull(), session.ExpiresAt.Gt(now),
			session.CreatedAt.Gt(now-SessionAbsoluteTTL.Milliseconds())).
		Limit(1).Scan(&row)
	if err != nil {
		return SessionClosed, dbError(err)
	}
	if row.UserID == "" {
		return SessionOpen, nil
	}
	mode, err := e2eeMode(&store.UserE2EE{Mode: row.Mode}, nil)
	switch {
	case err != nil:
		return SessionClosed, err
	case !mode.Encrypted():
		return SessionOpen, nil
	case row.NativeApp:
		return SessionNativeOnly, nil
	default:
		return SessionClosed, nil
	}
}

// RefuseWebSession returns ErrE2EEServerClosed for a session of an encrypted account that is not a native app's. It
// guards the features the owner of an encrypted account keeps in the apps: managed devices and shared terminals.
func (a *Accounts) RefuseWebSession(ctx context.Context, token string) error {
	closure, err := a.SessionClosure(ctx, token)
	if err != nil {
		return err
	}
	if closure == SessionClosed {
		return ErrE2EEServerClosed
	}
	return nil
}

// CheckNativeSession is CheckSession for the recheck of a connection only native apps may keep on an encrypted
// account.
func (a *Accounts) CheckNativeSession(ctx context.Context, token string) (*Identity, error) {
	identity, err := a.CheckSession(ctx, token)
	if err != nil {
		return nil, err
	}
	if err := a.RefuseWebSession(ctx, token); err != nil {
		return nil, err
	}
	return identity, nil
}
