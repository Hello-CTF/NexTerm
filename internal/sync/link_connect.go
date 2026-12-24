package sync

import (
	"context"
	"errors"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// Link login tri-state results: connected means the session is usable; mfa_required awaits a TOTP code;
// reset_required awaits a new password to complete the forced change.
const (
	LinkConnectConnected     = "connected"
	LinkConnectMFARequired   = "mfa_required"
	LinkConnectResetRequired = "reset_required"
)

type LinkConnectResult struct {
	State        string
	MFATicket    string
	MFAExpiresAt int64
	RecoveryKey  string
}

// The two truthful states that require manual interactive re-login: automatic probes (startup probe and 401 re-login) cannot complete them,
// so they are recorded in LastError and the settings page guides the user through LinkSet's step-by-step onboarding.
var (
	errReloginMFA   = ipc.NewError(ipc.CodeForbidden, msg.T("The account has two-factor authentication turned on. Complete the verification in the sync settings first."))
	errReloginReset = ipc.NewError(ipc.CodeForbidden, msg.T("The account password was reset by a super administrator. Complete the password reset in the sync settings first."))
)

// pendingLinkLogin is the intermediate state after the password has passed but a second factor or forced password change is pending: the client holds
// the ticket (MFA) or the restricted session cookie+CSRF (reset_required) per the server contract.
type pendingLinkLogin struct {
	client *remoteClient
	ticket string
	// change is the link that is saved once the login is complete, nil when the saved link itself signs in.
	change *linkChange
	// held is the session that ends once this login is complete.
	held *heldSession
}

// linkChange is a new password for the saved account. The link, the session and the login device stay as they are until
// the server has accepted it.
type linkChange struct {
	patch LinkPatch
	// link is the saved link with the patch.
	link linkSecret
}

func remoteConfigKey(config RemoteConfig) string {
	return config.URL + "\x00" + config.Username
}

// Connect probes login synchronously with the saved password: on success the session is established and cached, also when
// the state of an encrypted account does not let it sync yet, which Status shows; MFA/forced password change
// parks the intermediate state for CompleteMFA / CompleteResetPassword to finish onboarding.
func (e *Engine) Connect(ctx context.Context, config RemoteConfig) (LinkConnectResult, error) {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	return e.connectLocked(ctx, config, nil, nil)
}

// connectLocked is Connect for a caller that already holds opMu. change and accept belong together: accept saves the
// change, see openSession.
func (e *Engine) connectLocked(ctx context.Context, config RemoteConfig, change *linkChange, accept func() error) (LinkConnectResult, error) {
	key := remoteConfigKey(config)
	client, err := e.newLoginClient(ctx, config)
	if err != nil {
		return LinkConnectResult{}, err
	}
	outcome, err := client.login(ctx, config.Username, config.Password)
	e.savedPassword.later = nil
	e.noteSignIn(ctx, config, err)
	if err != nil {
		return LinkConnectResult{}, err
	}
	if outcome.mfaTicket != "" {
		e.sessionMu.Lock()
		e.pending[key] = &pendingLinkLogin{client: client, ticket: outcome.mfaTicket, change: change}
		e.sessionMu.Unlock()
		return LinkConnectResult{State: LinkConnectMFARequired, MFATicket: outcome.mfaTicket, MFAExpiresAt: outcome.mfaExpiresAt}, nil
	}
	if outcome.resetRequired {
		e.sessionMu.Lock()
		e.pending[key] = &pendingLinkLogin{client: client, change: change}
		e.sessionMu.Unlock()
		return LinkConnectResult{State: LinkConnectResetRequired}, nil
	}
	_, err = e.openSession(ctx, config, client, config.Password, accept)
	if err != nil {
		e.endSession(ctx, client)
		return LinkConnectResult{}, err
	}
	return LinkConnectResult{State: LinkConnectConnected}, nil
}

// savedPassword remembers with the saved link that the server refused its password.
type savedPassword struct {
	// later is the last answer to an automatic sign-in that asked to wait or for a password reset, and until the end of
	// that wait.
	later error
	until time.Time
	now   func() time.Time
	// held is why config must not sign in without the user now, nil when it may.
	held func(ctx context.Context, config RemoteConfig) error
	// note records that the server accepted or refused the password of config.
	note func(ctx context.Context, config RemoteConfig, accepted bool)
}

func (e *Engine) noteSignIn(ctx context.Context, config RemoteConfig, err error) {
	if e.savedPassword.note != nil && (err == nil || errors.Is(err, errWrongPassword)) {
		e.savedPassword.note(ctx, config, err == nil)
	}
}

func (e *Engine) savedPasswordHeld(ctx context.Context, config RemoteConfig) error {
	if e.savedPassword.held == nil { // an engine without a service
		return nil
	}
	return e.savedPassword.held(ctx, config)
}

// signInSaved signs in without the user. After the server refused the saved password twice that stops until the user signs
// in or saves the link again: every further attempt would extend the time in which the server refuses the right one, too.
// The second attempt follows after refusedPasswordWait, because servers up to 2.0.1 give the same answer when their
// database fails; a round the user asks for does not wait for that. When
// the server asks to wait, nothing is sent until then. Pages and rounds ask for a session every few seconds. The caller
// holds opMu.
func (e *Engine) signInSaved(ctx context.Context, config RemoteConfig, client *remoteClient) (*loginOutcome, error) {
	if err := e.savedPasswordHeld(ctx, config); err != nil {
		return nil, err
	}
	if e.savedPassword.now == nil { // an engine without a service
		e.savedPassword.now = time.Now
	}
	if e.savedPassword.later != nil && e.savedPassword.now().Before(e.savedPassword.until) {
		return nil, e.savedPassword.later
	}
	outcome, err := client.login(ctx, config.Username, config.Password)
	e.savedPassword.later = nil
	var wait *signInWait
	if errors.As(err, &wait) {
		e.savedPassword.later, e.savedPassword.until = err, e.savedPassword.now().Add(time.Duration(wait.seconds)*time.Second)
	}
	if err == nil && outcome.resetRequired {
		// Only the user can go on. Every device of the account asking again would use up the attempts of its owner.
		e.savedPassword.later, e.savedPassword.until = errReloginReset, e.savedPassword.now().Add(refusedPasswordWait)
	}
	e.noteSignIn(ctx, config, err)
	if errors.Is(err, errWrongPassword) {
		if held := e.savedPasswordHeld(ctx, config); held != nil {
			return nil, held
		}
		return nil, savedPasswordDoubted()
	}
	return outcome, err
}

// refusedPasswordWait is the time between the first refusal of the saved password and the attempt that decides.
const refusedPasswordWait = 10 * time.Minute

// savedPasswordDoubted is the answer to an automatic sign-in between the two.
func savedPasswordDoubted() error {
	wrong := account.ErrWrongCredentials
	return ipc.WrapError(wrong.Code, msg.Sprintf("Remote sign-in failed: %s", wrong.Message), errors.Join(errWrongPassword, errSignInLater))
}

func savedPasswordRefused(cause error) error {
	return &e2eeReasonError{reason: E2EEReasonSignInAgain, cause: ipc.WrapError(ipc.CodeForbidden,
		msg.T("The server does not accept the saved password of this account. Sign in again in the sync settings."), cause)}
}

func (e *Engine) takePending(key string) *pendingLinkLogin {
	e.sessionMu.Lock()
	defer e.sessionMu.Unlock()
	return e.pending[key]
}

// pendingChange returns the unsaved change the pending login of link was started with, if any.
func (e *Engine) pendingChange(link linkSecret) *linkChange {
	if pending := e.takePending(remoteConfigKey(remoteConfigFromSecret(link))); pending != nil {
		return pending.change
	}
	return nil
}

func (e *Engine) clearPending(key string) {
	e.sessionMu.Lock()
	defer e.sessionMu.Unlock()
	delete(e.pending, key)
}

// CompleteMFA submits a TOTP code to finish the second onboarding step; the password is unchanged, so the DEK is still unwrapped with the saved password.
func (e *Engine) CompleteMFA(ctx context.Context, config RemoteConfig, code string) (LinkConnectResult, error) {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	return e.completeMFALocked(ctx, config, code, nil)
}

// completeMFALocked is CompleteMFA for a caller that already holds opMu.
func (e *Engine) completeMFALocked(ctx context.Context, config RemoteConfig, code string, accept func() error) (LinkConnectResult, error) {
	key := remoteConfigKey(config)
	pending := e.takePending(key)
	if pending == nil || pending.ticket == "" {
		return LinkConnectResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("Your sign-in has expired. Reconnect."))
	}
	if err := pending.client.loginTOTP(ctx, pending.ticket, code); err != nil {
		return LinkConnectResult{}, err
	}
	// The code is used up now, whatever follows.
	e.clearPending(key)
	if _, err := e.openSession(ctx, config, pending.client, config.Password, accept); err != nil {
		e.endSession(ctx, pending.client)
		return LinkConnectResult{}, err
	}
	return LinkConnectResult{State: LinkConnectConnected}, nil
}

// CompleteResetPassword submits a new password to finish forced-password-change onboarding: the admin reset deleted the server-side
// DEK envelope, so a brand-new DEK envelope is issued with the new password and uploaded here (same semantics as WEB completeResetRequired;
// old ciphertext is unrecoverable and relies on the local replica re-syncing later). The server keeps the current restricted session, which becomes a formal session after the change.
func (e *Engine) CompleteResetPassword(ctx context.Context, config RemoteConfig, newPassword string) (LinkConnectResult, error) {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	return e.completeResetPasswordLocked(ctx, config, newPassword)
}

// completeResetPasswordLocked is CompleteResetPassword for a caller that already holds opMu.
func (e *Engine) completeResetPasswordLocked(ctx context.Context, config RemoteConfig, newPassword string) (LinkConnectResult, error) {
	key := remoteConfigKey(config)
	pending := e.takePending(key)
	if pending == nil {
		return LinkConnectResult{}, ipc.NewError(ipc.CodeBadParam, msg.T("Your sign-in has expired. Reconnect."))
	}
	// An encrypted account keeps its objects and has no DEK. One this device knows as encrypted must not get a DEK
	// either when the server says that it is ordinary.
	records, err := e.loadE2EERecords(ctx)
	if err != nil {
		return LinkConnectResult{}, err
	}
	encrypted := encryptedMode(pending.client.accountMode())
	// The password of an unconfirmed ordinary account may be set; its first round still asks.
	if barred := records.bar(e2eeLink(config), pending.client.accountID(), encrypted); barred != "" && barred != E2EEStateUnconfirmed {
		return LinkConnectResult{}, e2eeStopError(barred)
	}
	var envelopes *vault.UserDEKEnvelopes
	recoveryKey := ""
	if !encrypted {
		var dek []byte
		if dek, envelopes, recoveryKey, err = vault.GenerateUserDEKEnvelopes(newPassword); err != nil {
			return LinkConnectResult{}, err
		}
		clear(dek)
	}
	if err := pending.client.changeMyPassword(ctx, config.Password, newPassword, envelopes); err != nil {
		if errors.Is(err, errSessionExpired) {
			return LinkConnectResult{}, ipc.NewError(ipc.CodeForbidden, msg.T("Your sign-in has expired. Reconnect."))
		}
		return LinkConnectResult{}, err
	}
	connectedConfig := config
	connectedConfig.Password = newPassword
	// The password is changed on the server now, so the caller has to save it and show the recovery key also when the
	// session is barred; the next round reports that.
	if _, err := e.establishSession(ctx, connectedConfig, pending.client, newPassword); err != nil {
		return LinkConnectResult{}, err
	}
	e.clearPending(key)
	return LinkConnectResult{State: LinkConnectConnected, RecoveryKey: recoveryKey}, nil
}

// renewSession answers a sessionNotNative refusal: it signs in again with the saved password, makes the new session the
// current one and ends the old one. The link, the keys and the changes that wait are untouched. A session is renewed once.
// When only the user can sign in, or the server does not take sign-ins now, the old session stays, because it still
// syncs. The caller holds opMu.
func (e *Engine) renewSession(ctx context.Context, config RemoteConfig, session *remoteSession, refusal error) error {
	needsUser := func(cause error) error {
		session.client.renewal.Store(renewalNeedsUser)
		if cause != nil {
			e.logger.Warn("sync session not renewed", "error", cause)
		}
		return e2eeFail(E2EEReasonSignInAgain)
	}
	switch session.client.renewal.Load() {
	case renewalDone:
		return refusal
	case renewalNeedsUser:
		return e2eeFail(E2EEReasonSignInAgain)
	}
	if config.Password == "" {
		return needsUser(nil)
	}
	unreachable := func(err error) bool {
		var appErr *ipc.Error
		return ctx.Err() != nil || errors.As(err, &appErr) && appErr.Code == ipc.CodeDisconnected
	}
	if failure := session.client.recentFailure(); failure != nil && !unreachable(failure.err) {
		return failure.err
	}
	later := func(err error) error {
		session.client.unrenewed.Store(&renewalFailure{at: time.Now(), err: err})
		return err
	}
	client, err := e.newLoginClient(ctx, config)
	if err != nil {
		return err
	}
	outcome, err := e.signInSaved(ctx, config, client)
	switch {
	case err != nil && (unreachable(err) || errors.Is(err, errSignInLater)):
		return later(err)
	case err != nil:
		return needsUser(err)
	case outcome.mfaTicket != "" || outcome.resetRequired:
		return needsUser(nil)
	}
	next, err := e.establishSession(ctx, config, client, config.Password)
	if err != nil {
		e.endSession(ctx, client)
		return later(err)
	}
	client.renewal.Store(renewalDone)
	if next != session {
		e.sessionMu.Lock()
		session.wipe()
		e.sessionMu.Unlock()
	}
	e.endSession(ctx, session.client)
	return nil
}

func (e *Engine) endSession(ctx context.Context, client *remoteClient) {
	if _, err := revokeRemoteSession(context.WithoutCancel(ctx), client); err != nil {
		e.logger.Warn("replaced sync session not ended on the server", "error", err)
	}
}

// remoteCall is the session supply and 401 re-login loop for typed remote methods: same semantics as Sync
// (ensureSession cache reuse, 401 dropSession then re-login with the saved password). Calls holding a valid cached
// session run fn concurrently without opMu; opMu is taken only to establish or replace a session, so dropSession
// clearing the DEK stays mutually exclusive with sync rounds, and concurrent 401s on one session share a single re-login.
func (e *Engine) remoteCall(ctx context.Context, config RemoteConfig, fn func(ctx context.Context, client *remoteClient) error) error {
	var expired *remoteSession
	for attempt := 0; attempt < maxSyncAttempts; attempt++ {
		session := e.cachedSession(config)
		if session == nil || session == expired {
			release, err := e.holdOp(ctx)
			if err != nil {
				return err
			}
			current := e.cachedSession(config)
			if current != nil && current != expired {
				session = current
				release()
			} else {
				if expired != nil && current == expired {
					e.dropSession(expired)
				}
				session, err = e.ensureSession(ctx, config)
				release()
				if err != nil {
					return err
				}
			}
		}
		if err := session.blocked(); err != nil {
			return err
		}
		err := fn(ctx, session.client)
		if errors.Is(err, errSessionExpired) {
			expired = session
			continue
		}
		if isSessionNotNative(err) {
			if err := e.renewCurrent(ctx, config, session, err); err != nil {
				return err
			}
			continue
		}
		return err
	}
	return ipc.NewError(ipc.CodeDisconnected, msg.T("The remote session keeps expiring. Sign in again."))
}

// renewCurrent is renewSession for a caller without opMu. Another call may have renewed the session meanwhile.
func (e *Engine) renewCurrent(ctx context.Context, config RemoteConfig, session *remoteSession, refusal error) error {
	release, err := e.holdOp(ctx)
	if err != nil {
		return err
	}
	defer release()
	if e.cachedSession(config) != session {
		return nil
	}
	return e.renewSession(ctx, config, session, refusal)
}

// heldSession is the session this device has for the account of a link, in memory or saved for the next start.
type heldSession struct {
	session *remoteSession
	client  *remoteClient
	userID  string
}

// heldSession returns the session for the account of link, or nil. The caller holds opMu.
func (s *Service) heldSession(ctx context.Context, link linkSecret) *heldSession {
	s.engine.sessionMu.Lock()
	session := s.engine.session
	s.engine.sessionMu.Unlock()
	if session != nil {
		if session.key != remoteConfigKey(remoteConfigFromSecret(link)) {
			return nil
		}
		return &heldSession{session: session, client: session.client, userID: session.userID}
	}
	persisted, found := s.engine.loadPersistedSession(ctx)
	if !found || persisted.URL != link.URL || persisted.Username != link.Username {
		return nil
	}
	if client := s.persistedSessionClient(ctx); client != nil {
		return &heldSession{client: client, userID: persisted.UserID}
	}
	return nil
}

// holdUntilLogin keeps held for the second step of the pending login of link, because a new route to the server has
// already closed it here.
func (e *Engine) holdUntilLogin(link linkSecret, held *heldSession) {
	if pending := e.takePending(remoteConfigKey(remoteConfigFromSecret(link))); pending != nil {
		pending.held = held
	}
}

// endReplaced ends held on the server once a new session of the same account works, so that it does not stay in the list
// of sign-ins until it expires. A session that cannot sync yet is not saved for the next start, so the old one stays then.
func (e *Engine) endReplaced(ctx context.Context, held *heldSession) {
	if held == nil {
		return
	}
	e.sessionMu.Lock()
	current := e.session
	e.sessionMu.Unlock()
	if current == nil || current.blocked() != nil {
		return
	}
	e.sessionMu.Lock()
	replaced := e.session == current && current.client != held.client && current.userID == held.userID
	if replaced && held.session != nil {
		held.session.wipe()
	}
	e.sessionMu.Unlock()
	if replaced {
		e.endSession(ctx, held.client)
	}
}
