package sync

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"slices"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// e2eeSentDisable describes a request to turn encryption off that may have left this device. It is stored before the
// request is sent and stays until the outcome is known, because the answer can be lost and the app can be closed. While it
// is stored, the recovery key of that attempt may be the valid one.
type e2eeSentDisable struct {
	// Entry is the signed end of the key log. Only this device knows it before the server does.
	Entry []byte `json:"entry"`
	// KeyHash recognizes the new data key without keeping it.
	KeyHash []byte `json:"keyHash"`
	// Targets names the objects of the copy in a short form, so that a missing one is noticed after a restart too.
	Targets []byte `json:"targets"`
	// PreparedID names the preparation whose recovery key belongs to the request.
	PreparedID string `json:"preparedId,omitempty"`
	// Damaged and Other remember what was found and told: the copy is not complete, or another request was faster.
	Damaged bool `json:"damaged,omitempty"`
	Other   bool `json:"other,omitempty"`
}

func earlierKeyText() string {
	return msg.T("End-to-end encryption is off through your earlier attempt. The recovery key shown for that attempt is valid. Do not use the one shown last.")
}

// recallRefused opens a refused request again when the key log ends with its entry.
func (s *Service) recallRefused(ctx context.Context) error {
	userID := s.linkedUser(ctx)
	operation, err := s.engine.loadE2EEOperation(ctx, userID)
	if err != nil || operation == nil || operation.Sent != nil || operation.Refused == nil {
		return err
	}
	took := false
	err = s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if err := session.verify(ctx, config, session); e2eeStateOf(err) != E2EEStateDisabled {
			return err
		}
		log := a.device.log
		took = len(log) > 0 && bytes.Equal(log[len(log)-1], operation.Refused.Entry)
		return nil
	})
	if err != nil || !took {
		return err
	}
	operation.Sent, operation.Refused = operation.Refused, nil
	return s.engine.saveE2EEOperation(ctx, userID, operation)
}

// confirmDisabled is the user's decision that this device goes on with an ordinary account. While a request of this
// device is open, that request and its copy are checked first. Only acceptDamage goes on without the copy.
func (s *Service) confirmDisabled(ctx context.Context, acceptDamage bool) (earlier bool, err error) {
	if err := s.recallRefused(ctx); err != nil {
		return false, err
	}
	userID, operation, err := s.sentDisable(ctx)
	if err != nil {
		return false, err
	}
	switch {
	case acceptDamage && (operation == nil || !operation.Sent.Damaged):
		return false, ipc.BadParam(msg.Errorf("No damage was found that you could accept"))
	case operation == nil || acceptDamage || operation.Sent.Other:
		return false, s.E2EEConfirmDisabled(ctx)
	}
	earlier = s.disabling != nil && s.disabling.id != operation.Sent.PreparedID
	return earlier, s.askDisable(ctx, userID, operation)
}

const targetMarkSize = 8

func targetMark(id string) [targetMarkSize]byte {
	sum := sha256.Sum256([]byte(id))
	return [targetMarkSize]byte(sum[:targetMarkSize])
}

// targetMarks returns the marks of the objects in the copy.
func (c *e2eeCopy) targetMarks() []byte {
	marks := []byte{}
	for _, copied := range c.copied {
		if copied.target != "" {
			mark := targetMark(copied.target)
			marks = append(marks, mark[:]...)
		}
	}
	return marks
}

func dataKeyHash(dek []byte) []byte {
	hash := sha256.Sum256(append([]byte("nexterm/e2ee/plain-key/v1\x00"), dek...))
	return hash[:]
}

// switchUnconfirmed is E2EEReasonUnconfirmed for a switch: nothing says yet whether the server did it.
func switchUnconfirmed(disable bool, cause error) error {
	text := msg.T("The answer of the server was lost, so it is not known whether end-to-end encryption is on. Ask the server again, and keep the new account key.")
	if disable {
		text = msg.T("The answer of the server was lost, so it is not known whether end-to-end encryption is off. Ask the server again, and keep both the account key and the new recovery key until then.")
	}
	return &e2eeReasonError{reason: E2EEReasonUnconfirmed, cause: ipc.WrapError(ipc.CodeDisconnected, text, cause)}
}

// leavesOpen reports whether err says nothing about the outcome of a request that was sent.
func leavesOpen(err error) bool {
	problem := e2eeProblemOf(err)
	return problem == nil || slices.Contains([]E2EEReason{E2EEReasonOffline, E2EEReasonConflict, E2EEReasonSyncing}, problem.Reason)
}

func hasReason(err error, reason E2EEReason) bool {
	problem := e2eeProblemOf(err)
	return problem != nil && problem.Reason == reason
}

// finishDisable ends encryption on this device when the server shows the end of the log and the copy that belong to sent.
// E2EEReasonStillEncrypted says that the server still shows the account encrypted; it is no proof that a request that is
// still on its way does nothing.
func (s *Service) finishDisable(ctx context.Context, disable *e2eeCopy, sent *e2eeSentDisable) error {
	err := s.checkDisabled(ctx, disable, sent)
	if err == nil {
		err = s.E2EEConfirmDisabled(ctx)
	}
	if err != nil && leavesOpen(err) {
		return switchUnconfirmed(true, err)
	}
	return err
}

// askDisable finds out what became of a request whose answer was lost. It returns nil when encryption is off by that
// request and this device has finished, and E2EEReasonStillEncrypted when the request can no longer do anything.
func (s *Service) askDisable(ctx context.Context, userID string, operation *e2eeOperation) (err error) {
	defer func() {
		damaged, other := hasReason(err, E2EEReasonCopyDamaged), hasReason(err, E2EEReasonSwitchedByOther)
		if sent := operation.Sent; sent != nil && (damaged || other) && (sent.Damaged != damaged || sent.Other != other) {
			sent.Damaged, sent.Other = damaged, other
			err = cmp.Or(s.engine.saveE2EEOperation(ctx, userID, operation), err)
		}
	}()
	release, err := s.engine.holdOp(ctx)
	if err != nil {
		return err
	}
	defer release()
	ctx = withOpMode(ctx, opHeld)
	disable := &e2eeCopy{s: s, copied: map[string]e2eeCopied{}}
	if disable.place, err = s.linkedTarget(ctx, userID); err != nil {
		return err
	}
	if err := s.finishDisable(ctx, disable, operation.Sent); !hasReason(err, E2EEReasonStillEncrypted) {
		return err
	}
	// The request may still be on its way. A new run makes the server refuse it, unless it was faster.
	err = s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, _ *encryptedAccount) error {
		if err := disable.place.check(config, session); err != nil {
			return err
		}
		return switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStagePath, E2EESwitchStageRequest{Protocol: E2EEProtocolVersion,
			OperationID: operation.ID, Restart: true}, &E2EESwitchStageResponse{})
	})
	switch {
	case err == nil || hasReason(err, E2EEReasonSwitchExpired):
	case leavesOpen(err):
		return switchUnconfirmed(true, err)
	default:
		return err
	}
	if err := s.finishDisable(ctx, disable, operation.Sent); !hasReason(err, E2EEReasonStillEncrypted) {
		return err
	}
	operation.Refused, operation.Sent = operation.Sent, nil
	if err := s.engine.saveE2EEOperation(ctx, userID, operation); err != nil {
		return err
	}
	return e2eeFail(E2EEReasonStillEncrypted)
}

func (s *Service) linkedTarget(ctx context.Context, userID string) (e2eeTarget, error) {
	secret, err := s.readLinkSecret(ctx)
	return e2eeTarget{remoteConfigKey(remoteConfigFromSecret(secret)), userID}, err
}

// sentDisable returns the operation of a request to turn encryption off whose outcome is open, or nil.
func (s *Service) sentDisable(ctx context.Context) (userID string, operation *e2eeOperation, err error) {
	userID = s.linkedUser(ctx)
	operation, err = s.engine.loadE2EEOperation(ctx, userID)
	if err != nil || operation == nil || !operation.Disable || operation.Sent == nil {
		return userID, nil, err
	}
	return userID, operation, nil
}

// checkDisabled finds out whether the account became an ordinary one by the request that sent describes and holds the copy.
func (s *Service) checkDisabled(ctx context.Context, disable *e2eeCopy, sent *e2eeSentDisable) error {
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return err
	}
	return s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if err := disable.place.check(config, session); err != nil {
			return err
		}
		if err := session.verify(ctx, config, session); e2eeStateOf(err) != E2EEStateDisabled {
			if err != nil {
				return err
			}
			return e2eeFail(E2EEReasonStillEncrypted)
		}
		if log := a.device.log; len(log) == 0 || !bytes.Equal(log[len(log)-1], sent.Entry) {
			return e2eeFail(E2EEReasonSwitchedByOther)
		}
		envelopes, err := session.client.dekEnvelopes(ctx)
		if err != nil {
			return err
		}
		dek, err := vault.UnwrapUserDEK(secret.Password, envelopes.DEKEnvelope, envelopes.KDFSalt, envelopes.KDFParams)
		if err != nil || !bytes.Equal(dataKeyHash(dek), sent.KeyHash) {
			clear(dek)
			return e2eeFail(E2EEReasonSwitchedByOther)
		}
		defer clear(dek)
		return disable.checkPlain(ctx, session.client, dek, sent.Targets)
	})
}

// backToPrepared ends the switching phase after the server refused the request because the account had changed. It decides
// that before it writes anything, and the request names a state of the account that never comes back, so it cannot take
// effect later either. Should the server have lied, the keys are still here and this device recognizes the log.
func (s *Service) backToPrepared(ctx context.Context, operation *e2eeOperation) error {
	next := *operation
	next.Request = nil
	return s.endSwitching(ctx, e2eePhasePrepared, &next)
}

const (
	serverSwitchMaxAge  = time.Minute
	serverSwitchTimeout = 5 * time.Second
)

// e2eeServerSwitch is the last answer of the server about the switch, for one account.
type e2eeServerSwitch struct {
	target e2eeTarget
	at     time.Time
	// seen is the mode sync had read from the server by then.
	seen string
	mode string
	own  bool
	// unexpected is E2EESwitchStatus.Unexpected.
	unexpected int64
	refusal    *E2EEProblem
}

// serverSwitch asks the server for its view of the switch, over the open session and at most once a minute: the interface
// reads the status often. Without a session or an answer it returns what is known, or nil.
func (s *Service) serverSwitch(ctx context.Context, config RemoteConfig) *e2eeServerSwitch {
	session := s.engine.cachedSession(config)
	if session == nil {
		return nil
	}
	target := e2eeTarget{remoteConfigKey(config), session.userID}
	seen := ""
	if a, ok := session.accountProtocol.(*encryptedAccount); ok {
		seen = a.serverMode()
	}
	known := s.switching.server.Load()
	if known != nil && known.target != target {
		known = nil
	}
	if s.switching.progress.Load() != nil || known != nil && known.seen == seen && time.Since(known.at) < serverSwitchMaxAge ||
		session.blocked() != nil || !s.switching.asking.TryLock() {
		return known
	}
	defer s.switching.asking.Unlock()
	next := &e2eeServerSwitch{target: target, at: time.Now(), seen: seen}
	request := E2EESwitchStatusRequest{Protocol: E2EEProtocolVersion}
	if operation, err := s.engine.loadE2EEOperation(ctx, session.userID); err == nil && operation != nil {
		request.OperationID = operation.ID
	}
	ctx, cancel := context.WithTimeout(ctx, serverSwitchTimeout)
	defer cancel()
	var answer E2EESwitchStatusResponse
	err := switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStatusPath, request, &answer)
	switch {
	case err == nil:
		next.mode, next.own, next.unexpected = answer.Mode, answer.Own, answer.Unexpected
		if answer.Refusal != "" && !encryptedMode(answer.Mode) {
			next.refusal = e2eeProblemOf(e2eeFail(answer.Refusal))
		}
	case hasReason(err, E2EEReasonServerOutdated):
		next.refusal = e2eeProblemOf(err)
	case known != nil:
		copied := *known
		copied.at, copied.seen = next.at, seen
		next = &copied
	}
	s.switching.server.Store(next)
	return next
}

// serverMode is the account mode sync read from the server last.
func (a *encryptedAccount) serverMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.seen.Mode
}

// changesEnd reports whether the server refuses changes because some device is turning encryption off.
func (a *encryptedAccount) changesEnd() bool {
	return a.serverMode() == string(account.E2EEDisabling)
}
