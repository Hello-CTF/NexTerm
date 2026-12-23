package sync

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// Turning encryption off: E2EEDisableCheck, E2EEDisablePrepare, E2EEDisableStart, E2EEDisableCancel. The account counts as
// encrypted on every device until the signed entry that ends it is in the server's log, so an interrupted attempt needs
// no phase of its own. Afterwards this device goes on at once, because its user has just decided it; every other device
// shows E2EEStateDisabled and needs E2EEConfirmDisabled there.

// e2eeDisabling is the new data key of the ordinary account, before the account uses it.
type e2eeDisabling struct {
	id string
	e2eeTarget
	dek       []byte
	envelopes *vault.UserDEKEnvelopes
	password  string // the one the envelopes were made with
	expires   time.Time
	timer     *time.Timer
}

func (s *Service) dropDisabling() {
	if s.disabling != nil {
		s.disabling.timer.Stop()
		clear(s.disabling.dek)
		s.disabling = nil
	}
}

type E2EEDisableCheckResult struct {
	Kinds      map[string]int   `json:"kinds"`
	Unreadable []E2EEUnreadable `json:"unreadable"`
	// Unexpected counts changes that an older app or server version stored without encryption after the account was
	// encrypted. Nobody has seen them on an encrypted device. E2EEDisableStartRequest.DiscardUnexpected agrees to lose them.
	Unexpected int64        `json:"unexpected"`
	Running    bool         `json:"running"`
	Own        bool         `json:"own"`
	Problem    *E2EEProblem `json:"problem,omitempty"`
}

// E2EEDisableCheck tells the user what would become readable for the server and what stands in the way.
func (s *Service) E2EEDisableCheck(ctx context.Context) (E2EEDisableCheckResult, error) {
	result := E2EEDisableCheckResult{Kinds: map[string]int{}, Unreadable: []E2EEUnreadable{}}
	err := s.switchRun(ctx, func(ctx context.Context) error {
		place, err := s.memberPlace(ctx)
		if err != nil {
			return err
		}
		status, err := s.switchStatus(ctx, place.e2eeTarget)
		if err != nil {
			return err
		}
		result.Running, result.Own, result.Unexpected = status.Mode == "disabling", status.Own, status.Unexpected
		check := s.disableCopy(place.e2eeTarget)
		err = check.catchUp(ctx)
		result.Kinds = check.counts()
		result.Unreadable = check.unreadable()
		return err
	})
	var problemErr error
	result.Problem, problemErr = e2eeResult(err)
	return result, problemErr
}

func (s *Service) disableCopy(target e2eeTarget) *e2eeCopy {
	copying := newE2EECopy(s, target)
	copying.disable = true
	copying.key = func(session *remoteSession, listed string) string {
		return session.accountProtocol.(*encryptedAccount).wireID(listed)
	}
	return copying
}

type E2EEDisablePrepareResult struct {
	ID string `json:"id,omitempty"`
	// RecoveryKey opens the ordinary account when the password is forgotten. It is returned by this call only, and the user
	// has to save it before the start: the switch can take effect although its answer is lost.
	RecoveryKey string       `json:"recoveryKey,omitempty"`
	Problem     *E2EEProblem `json:"problem,omitempty"`
}

// E2EEDisablePrepare creates the data key of the ordinary account, wrapped with the password of the linked account.
func (s *Service) E2EEDisablePrepare(ctx context.Context) (E2EEDisablePrepareResult, error) {
	result := E2EEDisablePrepareResult{}
	err := s.flowStep(ctx, e2eePairStepTimeout, true, func(ctx context.Context) error {
		// The recovery key of that request may be the valid one, so there must not be a second one next to it.
		if _, operation, err := s.sentDisable(ctx); err != nil || operation != nil {
			return cmp.Or(err, switchUnconfirmed(true, nil))
		}
		place, err := s.memberPlace(ctx)
		if err != nil {
			return err
		}
		secret, err := s.readLinkSecret(ctx)
		if err != nil {
			return err
		}
		next := &e2eeDisabling{e2eeTarget: place.e2eeTarget, password: secret.Password, expires: keyExpiry()}
		if next.id, err = newApprovalID(); err != nil {
			return err
		}
		if next.dek, next.envelopes, result.RecoveryKey, err = vault.GenerateUserDEKEnvelopes(secret.Password); err != nil {
			return err
		}
		s.dropDisabling()
		next.timer = s.expireKey(func() bool { return s.disabling == next }, s.dropDisabling)
		s.disabling, result.ID = next, next.id
		return nil
	})
	result.Problem, err = e2eeResult(err)
	return result, err
}

// E2EEDisableStartRequest names the prepared data key and has the password and second factor again.
type E2EEDisableStartRequest struct {
	ID       string           `json:"id"`
	Password string           `json:"password"`
	Code     string           `json:"code,omitempty"`
	GiveUp   []E2EEUnreadable `json:"giveUp,omitempty"`
	// DiscardUnexpected repeats E2EEDisableCheckResult.Unexpected after the user agreed to lose these changes.
	DiscardUnexpected int64 `json:"discardUnexpected,omitempty"`
}

// plainCopy seals an object with the data key of the ordinary account and opens the result again.
func plainCopy(dek []byte) func(id string, object localObject) (WireObject, error) {
	return func(id string, object localObject) (WireObject, error) {
		if !validObjectID(id) {
			return WireObject{}, errCopyDiffers
		}
		blob, err := sealObjectWire(dek, object.plaintext, id, object.kind)
		if err != nil {
			return WireObject{}, err
		}
		kind, plaintext, err := tryOpenObject(dek, blob, id)
		if err != nil {
			// A kind this version does not know, or no longer reads, goes along unchanged.
			kind = object.kind
			plaintext, err = openObject(dek, blob, id, kind)
		}
		if err != nil {
			return WireObject{}, err
		}
		if kind != object.kind || !bytes.Equal(plaintext, object.plaintext) {
			return WireObject{}, errCopyDiffers
		}
		return WireObject{ID: id, Blob: blob}, nil
	}
}

// E2EEDisableStart runs until the account is an ordinary one or something needs the user. When the answer to an earlier
// request was lost, it first asks what became of that one.
func (s *Service) E2EEDisableStart(ctx context.Context, request E2EEDisableStartRequest) (E2EESwitchResult, error) {
	result := E2EESwitchResult{}
	return result.finish(s.switchRun(ctx, func(ctx context.Context) error {
		if err := s.recallRefused(ctx); err != nil {
			return err
		}
		if userID, operation, err := s.sentDisable(ctx); err != nil {
			return err
		} else if operation != nil {
			earlier := operation.Sent.PreparedID != request.ID
			if err := s.askDisable(ctx, userID, operation); !hasReason(err, E2EEReasonStillEncrypted) {
				if err == nil && earlier {
					result.EarlierKey, result.Message = true, earlierKeyText()
				}
				return err
			}
		}
		prepared, err := s.takeDisabling(ctx, request.ID)
		if err != nil {
			return err
		}
		defer clear(prepared.dek)
		place, err := s.memberPlace(ctx)
		if err != nil {
			return err
		}
		if place.e2eeTarget != prepared.e2eeTarget {
			return e2eeFail(E2EEReasonCancelled)
		}
		operation, run, err := s.beginDisable(ctx, place.e2eeTarget, request)
		if err != nil {
			return err
		}
		disable := s.disableCopy(place.e2eeTarget)
		disable.giveUp, disable.convert = request.GiveUp, plainCopy(prepared.dek)
		disable.upload = func(ctx context.Context, session *remoteSession, objects []WireObject, deletes []string) error {
			return switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStagePath, E2EESwitchStageRequest{Protocol: E2EEProtocolVersion,
				OperationID: operation.ID, Generation: run, Objects: objects, Deletes: deletes}, &E2EESwitchStageResponse{})
		}
		for attempt := 0; attempt < maxSyncAttempts; attempt++ {
			if err := disable.catchUp(ctx); err != nil {
				return err
			}
			if result.Unreadable = disable.unreadable(); len(result.Unreadable) > 0 {
				return e2eeFail(E2EEReasonUnreadableObjects)
			}
			if err := s.commitDisable(ctx, disable, operation, run, prepared); !errors.Is(err, errCopyBehind) && !errors.Is(err, errHeadMismatch) {
				if err == nil {
					result.count(disable)
				}
				return err
			}
		}
		return ipc.WrapError(ipc.CodeForbidden, msg.T("Too many sync conflicts; try again later"), errE2EEConflicts)
	}))
}

// takeDisabling copies the prepared key, so that a failed start can be repeated with it.
func (s *Service) takeDisabling(ctx context.Context, id string) (*e2eeDisabling, error) {
	var taken *e2eeDisabling
	err := s.flowStep(ctx, e2eePairStepTimeout, true, func(context.Context) error {
		if s.disabling != nil && time.Now().After(s.disabling.expires) {
			s.dropDisabling()
		}
		if s.disabling == nil || id == "" || s.disabling.id != id {
			return e2eeFail(E2EEReasonSwitchExpired)
		}
		taken = &e2eeDisabling{id: id, e2eeTarget: s.disabling.e2eeTarget, dek: bytes.Clone(s.disabling.dek), envelopes: s.disabling.envelopes, password: s.disabling.password}
		return nil
	})
	return taken, err
}

func (s *Service) beginDisable(ctx context.Context, target e2eeTarget, request E2EEDisableStartRequest) (operation *e2eeOperation, run int64, err error) {
	err = s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if err := target.check(config, session); err != nil {
			return err
		}
		// This also links a new session to the device, which the server asks for.
		if err := session.verify(ctx, config, session); err != nil {
			return err
		}
		var err error
		if operation, err = s.engine.loadE2EEOperation(ctx, target.userID); err != nil {
			return err
		}
		if operation != nil && operation.Disable {
			var status E2EESwitchStatusResponse
			if err := switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStatusPath, E2EESwitchStatusRequest{Protocol: E2EEProtocolVersion}, &status); err != nil {
				return err
			}
			if status.Mode == string(account.E2EEActive) {
				operation.ID = "" // somebody cancelled it, or it never began: the server takes a cancelled one only once
			}
		} else {
			operation = &e2eeOperation{Disable: true}
		}
		if operation.ID == "" {
			if operation.ID, err = newOperationID(); err != nil {
				return err
			}
			if err := s.engine.saveE2EEOperation(ctx, target.userID, operation); err != nil {
				return err
			}
		}
		if request.Password != "" {
			if err := switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchBeginPath, E2EESwitchBeginRequest{Protocol: E2EEProtocolVersion, Disable: true,
				OperationID: operation.ID, Password: request.Password, Code: request.Code, DiscardUnexpected: request.DiscardUnexpected}, &E2EESwitchBeginResponse{}); err != nil {
				return err
			}
			request.Password = ""
		}
		var answer E2EESwitchStageResponse
		err = switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStagePath, E2EESwitchStageRequest{Protocol: E2EEProtocolVersion,
			OperationID: operation.ID, Restart: true}, &answer)
		run = answer.Generation
		return err
	})
	return operation, run, err
}

func (s *Service) commitDisable(ctx context.Context, disable *e2eeCopy, operation *e2eeOperation, run int64, prepared *e2eeDisabling) error {
	release, err := s.engine.holdOp(ctx)
	if err != nil {
		return err
	}
	defer release()
	ctx = withOpMode(ctx, opHeld)
	var request *E2EESwitchDisableRequest
	err = disable.session(ctx, func(_ RemoteConfig, session *remoteSession) error {
		listing, err := session.list(ctx, "")
		if err != nil {
			return err
		}
		if missing, gone := disable.behind(session, listing); len(missing)+len(gone) > 0 {
			return errCopyBehind
		}
		a := session.accountProtocol.(*encryptedAccount)
		change, err := a.device.state.Disable(a.device.device.Signer(), a.keys, time.Now().UnixMilli())
		if err != nil {
			return cryptoFailed(err)
		}
		leftOut, copied := disable.result()
		envelopes := prepared.envelopes
		request = &E2EESwitchDisableRequest{Protocol: E2EEProtocolVersion, OperationID: operation.ID, Generation: run,
			CopyHash: plainCopyHash(operation.ID, run, prepared.envelopes, copied), ManifestVersion: a.version, Skipped: leftOut,
			Entry: change.Entry, Password: prepared.password, DEKEnvelope: envelopes.DEKEnvelope, KDFSalt: envelopes.KDFSalt, KDFParams: envelopes.KDFParams,
			RecoveryEnvelope: envelopes.RecoveryEnvelope, RecoveryHash: envelopes.RecoveryHash}
		operation.Sent = &e2eeSentDisable{PreparedID: prepared.id, Entry: change.Entry, KeyHash: dataKeyHash(prepared.dek), Targets: disable.targetMarks()}
		return s.engine.saveE2EEOperation(ctx, disable.place.userID, operation)
	})
	if err != nil {
		return err
	}
	s.switching.progress.Store(&E2EESwitchProgress{Disable: true, Step: E2EESwitchSwitching, Done: len(disable.copied), Total: len(disable.copied)})
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), switchRequestTimeout)
	defer cancel()
	sent := disable.session(ctx, func(_ RemoteConfig, session *remoteSession) error {
		return switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchDisablePath, request, &E2EESwitchCommitResponse{})
	})
	// The signed log says what became of the request. The keys go only after this device has seen that the account took its
	// own request and returns its own copy; until then the user can still decide otherwise.
	err = s.finishDisable(ctx, disable, operation.Sent)
	var refused *e2eeReasonError
	switch {
	case !hasReason(err, E2EEReasonStillEncrypted):
		return err
	case !errors.As(sent, &refused) || refused.reason == E2EEReasonServerOutdated:
		// Without a refusal of NexTerm itself, the request may have gone through.
		return switchUnconfirmed(true, sent)
	}
	// The server says that it refused it before it changed anything.
	operation.Refused, operation.Sent = operation.Sent, nil
	if err := s.engine.saveE2EEOperation(ctx, disable.place.userID, operation); err != nil {
		return err
	}
	return sent
}

// maxCheckedCopyBytes is how much of the ordinary copy is read back after the switch. The hashes of all of it are compared.
const maxCheckedCopyBytes = 64 << 20

// checkPlain compares the server's listing with the copy and opens objects in random order until the limit is reached. An
// object that another device has changed since has to open with the new data key.
func (c *e2eeCopy) checkPlain(ctx context.Context, client *remoteClient, dek, targets []byte) error {
	listing, err := client.ids(ctx, "")
	if err != nil {
		return err
	}
	listed, ids, marks := map[string]string{}, []string{}, map[[targetMarkSize]byte]bool{}
	for _, entry := range listing.Entries {
		listed[entry.ID], ids = entry.BlobHash, append(ids, entry.ID)
		marks[targetMark(entry.ID)] = true
	}
	for mark := range slices.Chunk(targets, targetMarkSize) {
		if len(mark) != targetMarkSize || !marks[[targetMarkSize]byte(mark)] {
			return e2eeFail(E2EEReasonCopyDamaged)
		}
	}
	want := map[string]string{}
	for _, copied := range c.copied {
		if copied.target == "" {
			continue
		}
		if want[copied.target] = hex.EncodeToString(copied.hash[:]); listed[copied.target] != want[copied.target] {
			want[copied.target] = "" // changed since; it is opened first
		}
	}
	rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	slices.SortStableFunc(ids, func(a, b string) int {
		return cmp.Compare(min(len(want[a]), 1), min(len(want[b]), 1))
	})
	for read := 0; len(ids) > 0 && read < maxCheckedCopyBytes; {
		answer, err := client.pull(ctx, listing.MaxSeq, ids[:min(len(ids), maxPullIDLookup)], maxCopyPageBytes)
		if err != nil {
			return err
		}
		if len(answer.Objects) == 0 {
			return errHeadMismatch // all of them changed meanwhile
		}
		done := map[string]bool{}
		for _, object := range answer.Objects {
			done[object.ID], read = true, read+len(object.Blob)
			if len(object.Blob) == 0 || want[object.ID] != "" && want[object.ID] == hashBlobHex(object.Blob) {
				continue // opened when it was sealed
			}
			account := &ordinaryAccount{dek: dek}
			if _, err := account.open(object); err != nil {
				return e2eeFail(E2EEReasonCopyDamaged)
			}
		}
		ids = slices.DeleteFunc(ids, func(id string) bool { return done[id] })
	}
	return nil
}

type E2EEDisableCancelResult struct {
	// Off is set when there was nothing to cancel any more: the lost request of this device had turned encryption off, and
	// this device has finished. The recovery key of that attempt is the valid one.
	Off bool `json:"off"`
	// Cancelled is set when the account stays encrypted.
	Cancelled bool `json:"cancelled"`
	// EntryValid is set when the attempt was cancelled, but the entry that takes back a signed end of encryption could not
	// be added. Until it is, the server could show other devices that signed end; the same call tries again.
	EntryValid bool         `json:"entryValid"`
	Problem    *E2EEProblem `json:"problem,omitempty"`
}

// E2EEDisableCancel stops an attempt, also that of another device. The account stays encrypted. The server deletes the
// copy at once and stores the wrapped data key only with the switch. It has received both by then, though, and possibly
// the signed entry: a server that does not follow the rules can keep them. An entry in the log takes the signed one back
// for every device that syncs afterwards. The interface has to say this before E2EEDisableStart.
func (s *Service) E2EEDisableCancel(ctx context.Context) (E2EEDisableCancelResult, error) {
	result := E2EEDisableCancelResult{}
	err := s.requireDesktop()
	if err == nil {
		err = s.stopSwitchRun(ctx)
	}
	if err == nil {
		err = s.flowStep(ctx, e2eeChangeTimeout, true, func(ctx context.Context) error {
			return s.cancelDisable(ctx, &result)
		})
	}
	s.switching.server.Store(nil)
	result.Problem, err = e2eeResult(err)
	return result, err
}

func (s *Service) cancelDisable(ctx context.Context, result *E2EEDisableCancelResult) error {
	userID, sent, err := s.sentDisable(ctx)
	if err != nil {
		return err
	}
	err = s.cancelDisabling(ctx, result)
	if sent == nil || result.Cancelled {
		return err
	}
	if leavesOpen(err) {
		return switchUnconfirmed(true, err)
	}
	// Nothing is left to cancel. The request of this device may be the reason.
	if err := s.askDisable(ctx, userID, sent); err != nil {
		return err
	}
	result.Off = true
	return nil
}

func (s *Service) cancelDisabling(ctx context.Context, result *E2EEDisableCancelResult) error {
	var target e2eeTarget
	pending := false
	err := s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, _ *encryptedAccount) error {
		if err := session.blocked(); err != nil {
			return err
		}
		target = e2eeTarget{remoteConfigKey(config), session.userID}
		operation, err := s.engine.loadE2EEOperation(ctx, target.userID)
		if err != nil {
			return err
		}
		var status E2EESwitchStatusResponse
		if err := switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStatusPath, E2EESwitchStatusRequest{Protocol: E2EEProtocolVersion}, &status); err != nil {
			return err
		}
		// The row stays until the signed entry is taken back, also when the attempt belongs to another device.
		pending = operation != nil && operation.Disable
		own := pending || status.Mode != string(account.E2EEDisabling)
		if !pending && status.Mode == string(account.E2EEDisabling) {
			operation = &e2eeOperation{Disable: true}
			if operation.ID, err = newOperationID(); err != nil {
				return err
			}
			if err := s.engine.saveE2EEOperation(ctx, target.userID, operation); err != nil {
				return err
			}
			pending = true
		}
		cancelled := ""
		if pending {
			cancelled = operation.ID
		}
		var answer E2EESwitchCancelResponse
		if err := switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchCancelPath, E2EESwitchStatusRequest{Protocol: E2EEProtocolVersion, OperationID: cancelled}, &answer); err != nil {
			return err
		}
		if !encryptedMode(answer.Mode) {
			return e2eeFail(E2EEReasonNotEncrypted)
		}
		result.Cancelled = true
		if own { // what the user prepared here stays when only the attempt of another device was cancelled
			s.dropDisabling()
		}
		if pending && operation.Sent != nil {
			operation.Sent = nil // the server refuses the request from here on
			return s.engine.saveE2EEOperation(ctx, target.userID, operation)
		}
		return nil
	})
	if err != nil || !pending {
		return err
	}
	result.EntryValid = true
	err = s.changeLog(ctx, &target, func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (e2eeStep, error) {
		change, err := state.Keep(device.Signer(), keys, time.Now().UnixMilli())
		return e2eeStep{change: change}, err
	})
	if err != nil {
		return err
	}
	result.EntryValid = false
	return s.store.SettingDelete(ctx, settingE2EEOperation+target.userID)
}
