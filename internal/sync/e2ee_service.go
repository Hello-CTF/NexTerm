package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// The functions below are what the flows for enabling, approving, revoking and disabling build on. They run one at a time
// with sync rounds and need the native app.

func (e *Engine) encryptionState(ctx context.Context, link Link, session *remoteSession) E2EEState {
	config := RemoteConfig{URL: link.URL, Username: link.Username}
	userID := ""
	if session != nil && session.key == remoteConfigKey(config) {
		userID = session.userID
		if a, ok := session.accountProtocol.(*encryptedAccount); ok {
			if state := a.state(); state != "" {
				return state
			}
			if a.excepted {
				return E2EEStateNeedsApproval // the keys here are not used for this link
			}
		}
	}
	records, err := e.loadE2EERecords(ctx)
	if err != nil {
		return ""
	}
	marks := records.others(e2eeLink(config), userID)
	if own := records.own(e2eeLink(config), userID); own != nil && own.protects() {
		marks = append(marks, own)
	}
	if len(marks) == 0 {
		return ""
	}
	for _, mark := range marks {
		if mark.Phase == e2eePhaseSwitching {
			return E2EEStateSwitching
		}
		if mark.keys {
			return E2EEStateActive
		}
	}
	return E2EEStateNeedsApproval
}

// withLinkedSession runs fn for the saved link under engine.opMu, which a flow step may hold already.
func (s *Service) withLinkedSession(ctx context.Context, fn func(config RemoteConfig, session *remoteSession) error) error {
	if err := s.requireDesktop(); err != nil {
		return err
	}
	release, err := s.engine.holdOp(ctx)
	if err != nil {
		return err
	}
	defer release()
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return err
	}
	config := remoteConfigFromSecret(secret)
	for expired := false; ; {
		session, err := s.engine.ensureSession(ctx, config)
		if err != nil {
			return err
		}
		err = fn(config, session)
		if errors.Is(err, errSessionExpired) && !expired {
			expired = true
			s.engine.dropSession(session)
			continue
		}
		if isSessionNotNative(err) {
			if err := s.engine.renewSession(ctx, config, session, err); err != nil {
				return err
			}
			continue
		}
		return err
	}
}

// withEncrypted is withLinkedSession for an encrypted account. fn is repeated while other devices change the account.
func (s *Service) withEncrypted(ctx context.Context, fn func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error) error {
	return s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		a, ok := session.accountProtocol.(*encryptedAccount)
		if !ok {
			return e2eeFail(E2EEReasonNotEncrypted)
		}
		for attempt := 0; attempt < maxSyncAttempts; attempt++ {
			err := fn(config, session, a)
			if !errors.Is(err, errHeadMismatch) {
				return err
			}
			if err := sleepContext(ctx, conflictBackoff(attempt)); err != nil {
				return err
			}
		}
		return ipc.WrapError(ipc.CodeForbidden, msg.T("Too many sync conflicts; try again later"), errE2EEConflicts)
	})
}

// E2EEDevice is what a device needs to take part in an encrypted account.
type E2EEDevice struct {
	Keys *e2ee.Device
	// Pin is authenticated by the caller: from creating the account, State.Trust with the typed account key, or Pin.Join.
	Pin e2ee.Pin
	// Log is the key log up to the pin.
	Log            [][]byte
	ResetTokenHash string
}

func (d E2EEDevice) check() (*e2eeDevice, error) {
	foreign := func(cause error) error {
		return ipc.WrapError(ipc.CodeBadParam, msg.T("The encryption keys do not belong to this account"), cause)
	}
	state, err := e2ee.OpenLog(d.Log)
	if err != nil {
		return nil, foreign(err)
	}
	if d.Keys == nil || !state.Has(d.Keys) || !pinInLog(d.Pin, state) {
		return nil, foreign(e2ee.ErrNotMember)
	}
	return &e2eeDevice{device: d.Keys, pin: d.Pin, resetTokenHash: d.ResetTokenHash, log: d.Log, state: state}, nil
}

// accountID asks the server for the account again and refuses an answer for another one.
func (s *remoteSession) accountID(ctx context.Context) error {
	userID, err := s.client.me(ctx)
	if err == nil && userID != s.userID {
		return errSessionExpired
	}
	return err
}

// storeKeys installs next in a phase, together with the mark, and makes the matching session current.
func (s *Service) storeKeys(ctx context.Context, config RemoteConfig, session *remoteSession, next *e2eeDevice, phase e2eePhase) error {
	e := s.engine
	records, err := e.loadE2EERecords(ctx)
	if err != nil {
		return err
	}
	link := e2eeLink(config)
	if records.bar(link, session.userID, true) == E2EEStateOtherAccount {
		return e2eeStopError(E2EEStateOtherAccount)
	}
	previous, err := e.loadE2EEDevice(ctx, session.userID)
	if errors.Is(err, errE2EEKeysUnreadable) {
		return e2eeStopError(E2EEStateUnreadable)
	}
	if err != nil {
		return err
	}
	own, known := records.marks[session.userID], records.phase(link, session.userID)
	replace := known == e2eePhasePrepared || known == e2eePhaseClaimed
	switch {
	case known == e2eePhaseCancelled && phase == e2eePhaseActive && encryptedMode(session.client.accountMode()):
		return e.replaceSession(ctx, config, session) // comes back as switching
	case known == e2eePhaseCancelled && phase != e2eePhaseSwitching:
		return ipc.NewError(ipc.CodeForbidden, msg.T("The encryption keys of the cancelled attempt can still take effect on the server. Turn on end-to-end encryption with them again, or remove them from this device first."))
	case phase == e2eePhaseActive && known == e2eePhaseSwitching:
		// Only a verified look at the server tells that the keys here are not the ones of the account.
		if err := session.verify(ctx, config, session); e2eeStateOf(err) != E2EEStateSwitchedElsewhere {
			if err == nil { // the keys here are the ones of the account after all
				return s.storeKeys(ctx, config, session, next, phase)
			}
			return err
		}
		replace = true
	case known == e2eePhaseCancelled:
		replace = true
	}
	if previous != nil && !own.names(link) && (phase != e2eePhaseActive || !pinContinues(previous.pin, next, false)) {
		// The keys belong to an account at another address, and the server here only claims its user id.
		others := own.elsewhere(link)
		if len(others) == 0 { // the memory of the address is damaged
			return ipc.NewError(ipc.CodeForbidden, msg.T("This device already holds encryption keys for this account ID at another server address. Remove these keys completely first."))
		}
		return ipc.NewError(ipc.CodeForbidden, msg.Sprintf("This device already holds encryption keys for this account ID at another server address: %s. Link that address and remove its keys there, or remove these keys completely.", addressText(others)))
	}
	if previous != nil && next.resetTokenHash == "" && !replacedKeySince(previous.pin, next.log) {
		next.resetTokenHash = previous.resetTokenHash
	}
	marks := map[string]string{}
	if previous == nil || own.names(link) || own.excepts(link) {
		if marks, err = records.markRows(link, session.userID, phase); err != nil {
			return err
		}
	}
	if previous != nil && !replace && !pinContinues(previous.pin, next, false) {
		return ipc.WrapError(ipc.CodeForbidden, msg.T("The encryption keys belong to an older or different state of this account than the one this device already knows"), errE2EEPinBackwards)
	}
	// Whatever fails from here on, the next request signs in under the stored marks.
	e.dropSession(session)
	err = e.saveE2EEDevice(ctx, session.userID, e2eeSave{previous: previous, next: next, keys: true, log: true, marks: marks, replace: replace})
	e.reopen(ctx, config, session)
	return err
}

// E2EEInstallDevice stores the keys this device got from an approval or with the typed account key, and starts to use
// them. The account counts as encrypted on this device from then on, whatever the server says: an error with a state
// after that means that the keys are stored and sync is stopped. A pin this device already holds is never moved back;
// E2EEAcceptRestored and E2EEForget are the ways out then.
func (s *Service) E2EEInstallDevice(ctx context.Context, device E2EEDevice) error {
	return s.installDevice(ctx, nil, device)
}

// installDevice is E2EEInstallDevice for the account the keys were made for; target may be nil.
func (s *Service) installDevice(ctx context.Context, target *e2eeTarget, device E2EEDevice) error {
	next, err := device.check()
	if err != nil {
		return err
	}
	err = s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if target != nil {
			if err := target.check(config, session); err != nil {
				return err
			}
		}
		if err := session.accountID(ctx); err != nil {
			return err
		}
		if err := s.storeKeys(ctx, config, session, next, e2eePhaseActive); err != nil {
			return err
		}
		return s.engine.currentBar()
	})
	if err == nil {
		s.wake()
	}
	return err
}

func (e *Engine) currentBar() error {
	e.sessionMu.Lock()
	session := e.session
	e.sessionMu.Unlock()
	if session == nil {
		return nil
	}
	return session.blocked()
}

// reopen signs in to the account again with the same server session, after what this device remembers about it changed.
// Without the server the next round does it.
func (e *Engine) reopen(ctx context.Context, config RemoteConfig, session *remoteSession) {
	client := session.client
	e.dropSession(session)
	if _, err := e.establishSession(ctx, config, client, config.Password); err != nil {
		e.logger.Warn("sync session not reopened", "error", err)
	}
}

// Turning encryption on goes through three durable phases. E2EEPrepare stores the keys while the account stays ordinary.
// E2EEBeginSwitch must return before the switch request is sent; from then on nothing readable leaves this device. The
// phase ends in a round, or in E2EEResumeSwitch, when the server's verified log holds the prepared keys, or with
// E2EECancelSwitch. RemoteProxy is closed in between; E2EESwitchRequest sends the request.

// E2EEPrepare stores the keys for turning encryption on, or replaces the ones prepared before. It does not replace the
// keys of a cancelled switch, which may still become the only ones of the account.
func (s *Service) E2EEPrepare(ctx context.Context, device E2EEDevice) error {
	next, err := device.check()
	if err != nil {
		return err
	}
	return s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if err := session.accountID(ctx); err != nil {
			return err
		}
		if err := session.blocked(); err != nil {
			return err
		}
		if _, ordinary := session.accountProtocol.(*ordinaryAccount); !ordinary || encryptedMode(session.client.accountMode()) {
			return e2eeAlreadyOn()
		}
		return s.storeKeys(ctx, config, session, next, e2eePhasePrepared)
	})
}

func e2eeAlreadyOn() error {
	return ipc.NewError(ipc.CodeForbidden, msg.T("End-to-end encryption is already turned on for this account"))
}

// E2EEBeginSwitch records that the switch request is about to be sent. pin names the manifest the request carries.
// Ordinary sync, requests to the server and the data key are closed until the switch is settled.
func (s *Service) E2EEBeginSwitch(ctx context.Context, pin e2ee.Pin) error {
	return s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if err := session.accountID(ctx); err != nil {
			return err
		}
		if err := session.blocked(); err != nil {
			return err
		}
		records, err := s.engine.loadE2EERecords(ctx)
		if err != nil {
			return err
		}
		if encryptedMode(session.client.accountMode()) {
			return e2eeAlreadyOn()
		}
		prepared, err := s.engine.loadE2EEDevice(ctx, session.userID)
		if errors.Is(err, errE2EEKeysUnreadable) {
			return e2eeStopError(E2EEStateUnreadable)
		}
		if err != nil {
			return err
		}
		if prepared == nil || prepared.state == nil || !slices.Contains([]e2eePhase{e2eePhasePrepared, e2eePhaseCancelled}, records.phase(e2eeLink(config), session.userID)) || !pinInLog(pin, prepared.state) {
			return ipc.NewError(ipc.CodeBadParam, msg.T("The encryption keys do not belong to this account"))
		}
		next := *prepared
		next.pin = pin
		return s.storeKeys(ctx, config, session, &next, e2eePhaseSwitching)
	})
}

// E2EESwitchRequest posts the switch request, or sends it again, with the session of the linked account. It works only
// between E2EEBeginSwitch and the end of that phase, and is the only request to an ordinary account route then. Whatever
// it returns, E2EEResumeSwitch tells the outcome.
func (s *Service) E2EESwitchRequest(ctx context.Context, path string, request, response any) error {
	return s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		records, err := s.engine.loadE2EERecords(ctx)
		if err != nil {
			return err
		}
		if records.phase(e2eeLink(config), session.userID) != e2eePhaseSwitching {
			return records.notSwitching(e2eeLink(config), session.userID)
		}
		return switchPost(ctx, a.client, path, request, response)
	})
}

// E2EEResumeSwitch asks the server for the outcome of an interrupted switch. done is true when the server's verified log
// holds the keys of this device. False means that the server still calls the account ordinary: the request may not have
// arrived, may still be on its way, or the server hides the switch. Sending the same request again is safe.
func (s *Service) E2EEResumeSwitch(ctx context.Context) (done bool, err error) {
	err = s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, _ *encryptedAccount) error {
		return session.verify(ctx, config, session)
	})
	if e2eeStateOf(err) == E2EEStateSwitching {
		return false, nil
	}
	if err == nil {
		s.wake()
	}
	return err == nil, err
}

// E2EECancelSwitch goes back to an ordinary account while the outcome of the switch is unknown. Nothing proves that the
// server did not switch, so it may only be called after the user decided that readable data may be sent again. The keys
// stay: if the request still takes effect later, this device recognizes its own account. E2EEBeginSwitch tries again with
// them; E2EEPrepare refuses to replace them, and E2EEForget is the way to a fresh start.
func (s *Service) E2EECancelSwitch(ctx context.Context) error {
	return s.endSwitching(ctx, e2eePhaseCancelled, nil)
}

// endSwitching leaves the switching phase for one in which the account syncs as an ordinary one. operation replaces the
// stored one in the same step, or is nil.
func (s *Service) endSwitching(ctx context.Context, phase e2eePhase, operation *e2eeOperation) error {
	err := s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if err := session.accountID(ctx); err != nil {
			return err
		}
		if encryptedMode(session.client.accountMode()) {
			return e2eeAlreadyOn()
		}
		records, err := s.engine.loadE2EERecords(ctx)
		if err != nil {
			return err
		}
		if records.phase(e2eeLink(config), session.userID) != e2eePhaseSwitching {
			return records.notSwitching(e2eeLink(config), session.userID)
		}
		rows, err := records.markRows(e2eeLink(config), session.userID, phase)
		if err != nil {
			return err
		}
		if operation != nil {
			encoded, err := json.Marshal(operation)
			if err != nil {
				return err
			}
			rows[settingE2EEOperation+session.userID] = string(encoded)
		}
		if err := s.engine.store.SettingSetMany(ctx, rows); err != nil {
			return err
		}
		s.engine.reopen(ctx, config, session)
		return nil
	})
	if err == nil {
		s.wake()
	}
	return err
}

// E2EEConfirmOrdinary lets the linked ordinary account sync next to an encrypted one, after the user confirmed that its
// server may read the data of this device. It is remembered for this link and account.
func (s *Service) E2EEConfirmOrdinary(ctx context.Context) error {
	err := s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if err := session.accountID(ctx); err != nil {
			return err
		}
		records, err := s.engine.loadE2EERecords(ctx)
		if err != nil {
			return err
		}
		switch barred := records.bar(e2eeLink(config), session.userID, encryptedMode(session.client.accountMode())); barred {
		case E2EEStateUnconfirmed:
		case "":
			return nil
		default:
			return e2eeStopError(barred)
		}
		if err := s.engine.rememberOrdinary(ctx, config, session.userID); err != nil {
			return err
		}
		s.engine.reopen(ctx, config, session)
		return nil
	})
	if err == nil {
		s.wake()
	}
	return err
}

// E2EESnapshot returns the verified key log, the keys of this device and its pin, for showing members and approving a
// device.
func (s *Service) E2EESnapshot(ctx context.Context) (state *e2ee.State, device *e2ee.Device, pin e2ee.Pin, err error) {
	return s.snapshot(ctx, nil)
}

// snapshot is E2EESnapshot of the target account only, unless target is nil.
func (s *Service) snapshot(ctx context.Context, target *e2eeTarget) (state *e2ee.State, device *e2ee.Device, pin e2ee.Pin, err error) {
	err = s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if target != nil {
			if err := target.check(config, session); err != nil {
				return err
			}
		}
		if err := session.verify(ctx, config, session); err != nil {
			return err
		}
		state, device, pin = a.device.state, a.device.device, a.device.pin
		return nil
	})
	return state, device, pin, err
}

// E2EEChangeLog adds one entry to the key log together with a manifest for the state after it. It returns the reset token
// hash with a new account key and "" otherwise. The change must keep this device a member and must not turn encryption
// off.
//
// build may run several times: it is called again with the newer state when another device was faster, and only its last
// change can count. A new account key must be created and shown to the user, or saved, before the call, because the
// change can take effect although this function fails. When the answer to the change is lost, the server's log decides:
// the call succeeds if the entry is there. An error after a failed look at the log leaves the outcome open; the next
// E2EESnapshot shows it.
func (s *Service) E2EEChangeLog(ctx context.Context, build func(*e2ee.State, *e2ee.Keyring, *e2ee.Device) (*e2ee.Change, string, error)) error {
	return s.changeLog(ctx, nil, func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (e2eeStep, error) {
		change, resetTokenHash, err := build(state, keys, device)
		return e2eeStep{change: change, resetTokenHash: resetTokenHash}, err
	})
}

// e2eeUnanswered marks an error after which a sent change may have taken effect.
type e2eeUnanswered struct{ error }

func (e *e2eeUnanswered) Unwrap() error { return e.error }

// changeLog is E2EEChangeLog for several entries that count together, with e2eeStep.before. A step without a change
// means that the log already says what the caller wants; a reset token hash in it is the one of the current account key.
// With a target every attempt first checks that this is still the linked account.
func (s *Service) changeLog(ctx context.Context, target *e2eeTarget, build func(*e2ee.State, *e2ee.Keyring, *e2ee.Device) (e2eeStep, error)) error {
	type sentChange struct {
		entry          []byte
		resetTokenHash string
	}
	var sent []sentChange
	return s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if target != nil {
			if err := target.check(config, session); err != nil {
				return err
			}
		}
		keepHash := func(resetTokenHash string) error {
			if resetTokenHash == "" || resetTokenHash == a.device.resetTokenHash {
				return nil
			}
			next := *a.device
			next.resetTokenHash = resetTokenHash
			if err := a.save(ctx, e2eeSave{previous: a.device, next: &next}); err != nil {
				return err
			}
			a.device = &next
			return nil
		}
		applied := func() (bool, error) {
			if err := session.verify(ctx, config, session); err != nil {
				return false, err
			}
			for _, change := range sent {
				if slices.ContainsFunc(a.device.log, func(entry []byte) bool { return bytes.Equal(entry, change.entry) }) {
					err := keepHash(change.resetTokenHash)
					return err == nil, err
				}
			}
			return false, nil
		}
		if done, err := applied(); err != nil || done {
			return err
		}
		step, err := build(a.device.state, a.keys, a.device.device)
		if err != nil {
			return err
		}
		if step.change == nil {
			return keepHash(step.resetTokenHash)
		}
		sent = append(sent, sentChange{step.change.Entry, step.resetTokenHash})
		_, commitErr := a.commit(ctx, step)
		if commitErr == nil || errors.Is(commitErr, errHeadMismatch) || errors.Is(commitErr, errSessionExpired) {
			return commitErr
		}
		done, err := applied()
		switch {
		case err != nil:
			return &e2eeUnanswered{commitErr}
		case done:
			return nil
		}
		return commitErr
	})
}

// E2EEConfirmDisabled turns the account into an ordinary one on this device after the user confirmed it. It needs the
// verified disable entry and a server that has finished with the log it belongs to.
func (s *Service) E2EEConfirmDisabled(ctx context.Context) error {
	err := s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if err := session.verify(ctx, config, session); e2eeStateOf(err) != E2EEStateDisabled {
			if err != nil {
				return err
			}
			return e2eeFail(E2EEReasonStillEncrypted)
		}
		if _, err := session.client.me(ctx); err != nil {
			return err
		}
		encrypted := encryptedMode(session.client.accountMode())
		if encrypted {
			// Only a new log shows that encryption was turned on again; until then the end of this one is not complete.
			newest, err := a.fetchState(ctx, nil, nil, nil, math.MaxInt64)
			if err != nil {
				return err
			}
			if newest.state.Point().Tag == a.device.state.Point().Tag {
				return e2eeFail(E2EEReasonStillEncrypted)
			}
		}
		if err := s.engine.forgetE2EE(ctx, config, true, session.userID); err != nil {
			return err
		}
		if !encrypted { // otherwise it was turned on again meanwhile, with new keys, and this device needs an approval
			if err := s.engine.rememberOrdinary(ctx, config, session.userID); err != nil {
				return err
			}
		}
		s.engine.reopen(ctx, config, session)
		return nil
	})
	if err == nil {
		s.wake()
	}
	return err
}

// E2EEForget removes the keys of the linked account and the memory that it is encrypted. It is the way out for an account
// that was created anew under the same name, or whose end of encryption this device can no longer verify. The caller has
// to warn the user: afterwards the server decides again whether the account is encrypted. An account that this device also
// knows at another address keeps its keys and only loses this link, because any server can claim its user id.
func (s *Service) E2EEForget(ctx context.Context) error {
	if err := s.requireDesktop(); err != nil {
		return err
	}
	release, err := s.engine.holdOp(ctx)
	if err != nil {
		return err
	}
	defer release()
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return err
	}
	config := remoteConfigFromSecret(secret)
	userIDs := []string{s.rememberedAccount(ctx)}
	s.engine.sessionMu.Lock()
	session := s.engine.session
	s.engine.sessionMu.Unlock()
	if session != nil && session.key == remoteConfigKey(config) {
		userIDs = append(userIDs, session.userID)
	} else {
		session = nil
	}
	if err := s.engine.forgetE2EE(ctx, config, false, userIDs...); err != nil {
		return err
	}
	if session != nil {
		s.engine.reopen(ctx, config, session)
	}
	s.wake()
	return nil
}

// forgetE2EE removes what this device remembers about the encrypted accounts behind the link or the user ids, also keys
// without a mark and prepared ones. Accounts at other links lose only this one unless everywhere is set. The caller holds
// opMu and opens the session again.
func (e *Engine) forgetE2EE(ctx context.Context, config RemoteConfig, everywhere bool, userIDs ...string) error {
	records, err := e.loadE2EERecords(ctx)
	if err != nil {
		return err
	}
	link := e2eeLink(config)
	rows, removed := map[string]string{}, []string{}
	for _, mark := range records.marks {
		// Another account whose mark is damaged goes only when it stands in the way of this one.
		inTheWay := slices.ContainsFunc(userIDs, func(userID string) bool { return slices.Contains(records.others(link, userID), mark) })
		if mark.excepts(link) || !inTheWay && !slices.Contains(userIDs, mark.UserID) && (mark.damaged || !mark.names(link)) {
			continue
		}
		row, kept, err := mark.separate(link, true)
		if err != nil {
			return err
		}
		if kept && !everywhere {
			rows[settingE2EEAccount+mark.UserID] = row
			continue
		}
		gone, err := e.dropMark(ctx, records, mark, link, rows)
		if err != nil {
			return err
		}
		removed = append(removed, gone...)
	}
	if len(rows)+len(removed) == 0 {
		return e2eeFail(E2EEReasonNoKeys)
	}
	return e.store.SettingSetManyDelete(ctx, rows, append(removed, settingLinkSession)...)
}
