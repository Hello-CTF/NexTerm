package sync

import (
	"context"
	"errors"
	"math"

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
		}
	}
	marks, err := e.e2eeMarks(ctx, e2eeLink(config), userID)
	if err != nil || len(marks) == 0 {
		return ""
	}
	for _, mark := range marks {
		if _, found, err := e.store.SettingGet(ctx, settingE2EEDevice+mark.UserID); err != nil || found {
			return E2EEStateActive
		}
	}
	return E2EEStateNeedsApproval
}

// withLinkedSession runs fn for the saved link under engine.opMu.
func (s *Service) withLinkedSession(ctx context.Context, fn func(config RemoteConfig, session *remoteSession) error) error {
	if err := s.requireDesktop(); err != nil {
		return err
	}
	s.engine.opMu.Lock()
	defer s.engine.opMu.Unlock()
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return err
	}
	config := remoteConfigFromSecret(secret)
	for attempt := 0; ; attempt++ {
		session, err := s.engine.ensureSession(ctx, config)
		if err != nil {
			return err
		}
		err = fn(config, session)
		if errors.Is(err, errSessionExpired) && attempt == 0 {
			s.engine.dropSession(session)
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
			return ipc.NewError(ipc.CodeForbidden, msg.T("This account is not end-to-end encrypted."))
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
		return ipc.NewError(ipc.CodeForbidden, msg.T("Too many sync conflicts; try again later"))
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

// E2EEInstallDevice stores the keys of this device for the linked account and starts to use them. It may run before the
// server switches the account, so that no crash can leave an encrypted account whose only keys are lost; the session
// then becomes encrypted once the server says so.
func (s *Service) E2EEInstallDevice(ctx context.Context, device E2EEDevice) error {
	state, err := e2ee.OpenLog(device.Log)
	if err != nil {
		return ipc.WrapError(ipc.CodeBadParam, msg.T("The encryption keys do not belong to this account"), err)
	}
	if device.Keys == nil || !state.Has(device.Keys) || !pinInLog(device.Pin, state) {
		return ipc.NewError(ipc.CodeBadParam, msg.T("The encryption keys do not belong to this account"))
	}
	err = s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if _, err := session.client.me(ctx); err != nil {
			return err
		}
		if err := s.engine.saveE2EEDevice(ctx, session.userID, &e2eeDevice{device: device.Keys, pin: device.Pin,
			resetTokenHash: device.ResetTokenHash, log: device.Log}, true, true); err != nil {
			return err
		}
		a, err := s.engine.openEncrypted(ctx, config, session.client, session.userID)
		if err != nil || a == nil {
			return err
		}
		s.engine.adoptEncrypted(ctx, config, a)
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
	err = s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if err := session.verify(ctx, config, session); err != nil {
			return err
		}
		state, device, pin = a.device.state, a.device.device, a.device.pin
		return nil
	})
	return state, device, pin, err
}

// E2EEChangeLog adds one entry to the key log together with a manifest for the state after it. build is called again
// with the newer state when another device was faster. It returns the reset token hash with a new account key and ""
// otherwise. The change must keep this device a member and must not turn encryption off.
func (s *Service) E2EEChangeLog(ctx context.Context, build func(*e2ee.State, *e2ee.Keyring, *e2ee.Device) (*e2ee.Change, string, error)) error {
	return s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if err := session.verify(ctx, config, session); err != nil {
			return err
		}
		change, resetTokenHash, err := build(a.device.state, a.keys, a.device.device)
		if err != nil {
			return err
		}
		_, err = a.commit(ctx, e2eeStep{change: change, resetTokenHash: resetTokenHash})
		return err
	})
}

// E2EEAcceptRestored continues with a server in the state E2EEStateRestored after the user confirmed it. When the server
// is behind this device, everything it lost that this device has is uploaded again.
func (s *Service) E2EEAcceptRestored(ctx context.Context) (SyncReport, error) {
	report := SyncReport{}
	err := s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) (returnErr error) {
		err := session.verify(ctx, config, session)
		if err == nil || e2eeStateOf(err) != E2EEStateRestored {
			return err // nil: another device repaired the server in the meantime
		}
		defer func() {
			if a.refill != nil || returnErr != nil {
				a.refill, a.device = nil, nil // read the stored state again
			}
		}()
		if err := a.adoptRestored(ctx); err != nil {
			return a.noted(err)
		}
		cursor, err := s.engine.loadCursor(ctx, a.userID)
		if err != nil {
			return err
		}
		if err := s.engine.saveCursor(ctx, a.userID, syncCursor{Ignored: cursor.Ignored}); err != nil {
			return err
		}
		if a.refill == nil {
			return nil
		}
		conflict, err := s.engine.syncOnce(applyingRemote(ctx), session, &report)
		if conflict {
			return errHeadMismatch
		}
		if err == nil && a.refill != nil {
			_, err = a.commit(ctx, e2eeStep{}) // nothing to upload, but the server has to continue this device's history
		}
		return err
	})
	s.reloadAfterSync(ctx, report)
	if err != nil {
		return report, err
	}
	return s.Sync(ctx)
}

// adoptRestored prepares a round with a restored server. A server that is not behind the pin becomes the new pin at
// once. Otherwise the pin stays, the round verifies the server's list with the server's own manifest, and the first
// commit continues the pin, so devices that saw the same state as this one need no confirmation.
func (a *encryptedAccount) adoptRestored(ctx context.Context) error {
	newest, err := a.fetchState(ctx, nil, nil, nil, math.MaxInt64)
	if errors.Is(err, errE2EEHistory) {
		return e2eeStopError(E2EEStateRollback)
	}
	if err != nil {
		return err
	}
	manifest, err := newest.state.VerifyManifest(newest.manifest)
	if err != nil || manifest.Version != uint64(newest.last.ManifestVersion) {
		return e2eeStopError(E2EEStateRollback)
	}
	ahead := pinInLog(a.device.pin, newest.state)
	if ahead {
		if err := a.checkMembership(ctx, newest); err != nil {
			return err
		}
		if manifest.Version >= a.device.pin.Version() {
			pin, manifest, err := a.device.pin.AcceptRestored(newest.state, newest.manifest)
			if err != nil {
				return e2eeStopError(E2EEStateRollback)
			}
			return a.advance(ctx, newest, pin, manifest)
		}
	}
	next := *a.device
	if ahead {
		next.state, next.log = newest.state, newest.log
	} else if next.state == nil || !next.state.Contains(newest.state.Point()) {
		return e2eeStopError(E2EEStateRollback)
	}
	refill := &e2eeRefill{log: next.log[len(newest.log):]}
	if len(refill.log) > maxCommitLogEntries {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("The restored server is missing too many changes of the device list to be repaired from this device"))
	}
	state := newest.state
	for _, entry := range refill.log {
		if state, err = state.Append(entry); err != nil {
			return e2eeStopError(E2EEStateRollback)
		}
		if state.LastAction() == e2ee.ActionReplaceKey {
			refill.resetTokenHash = next.resetTokenHash
		}
	}
	if a.keys, err = next.state.Unlock(next.device); err != nil {
		return e2eeStopError(E2EEStateRollback)
	}
	a.device, a.manifest, a.refs, a.refill = &next, manifest, nil, refill
	a.generation, a.version, a.maxSeq = newest.last.Generation, newest.last.ManifestVersion, newest.last.MaxSeq
	return nil
}

// E2EEConfirmDisabled turns the account into an ordinary one on this device after the user confirmed it. It needs both
// the verified disable entry and a server that treats the account as ordinary.
func (s *Service) E2EEConfirmDisabled(ctx context.Context) error {
	err := s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if err := session.verify(ctx, config, session); e2eeStateOf(err) != E2EEStateDisabled {
			if err != nil {
				return err
			}
			return ipc.NewError(ipc.CodeForbidden, msg.T("End-to-end encryption is still turned on for this account"))
		}
		if _, err := session.client.me(ctx); err != nil {
			return err
		}
		if encryptedMode(session.client.accountMode()) {
			return e2eeChanging()
		}
		return s.engine.forgetE2EE(ctx, config, session.userID)
	})
	if err == nil {
		s.wake()
	}
	return err
}

// E2EEForget removes the keys of the linked account and the memory that it is encrypted. It is the way out for an account
// that was created anew under the same name, or whose end of encryption this device can no longer verify. The caller has
// to warn the user: afterwards the server decides again whether the account is encrypted.
func (s *Service) E2EEForget(ctx context.Context) error {
	if err := s.requireDesktop(); err != nil {
		return err
	}
	s.engine.opMu.Lock()
	defer s.engine.opMu.Unlock()
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return err
	}
	return s.engine.forgetE2EE(ctx, remoteConfigFromSecret(secret), "")
}

// forgetE2EE makes the next sign-in start from what the server says. The caller holds opMu.
func (e *Engine) forgetE2EE(ctx context.Context, config RemoteConfig, userID string) error {
	marks, err := e.e2eeMarks(ctx, e2eeLink(config), userID)
	if err != nil {
		return err
	}
	rows := []string{settingLinkSession}
	for _, mark := range marks {
		if err := e.resetSyncProgress(ctx, mark.UserID); err != nil {
			return err
		}
		rows = append(rows, append(e2eeKeyRows(mark.UserID), settingE2EEAccount+mark.UserID)...)
	}
	if err := e.store.SettingSetManyDelete(ctx, nil, rows...); err != nil {
		return err
	}
	e.resetSessionLocked()
	return nil
}
