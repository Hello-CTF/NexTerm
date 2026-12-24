package sync

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// Turning encryption on, step by step:
//
//	E2EEEnableCheck       reads and opens every object on the server and changes nothing
//	E2EEEnablePrepare     creates the account key and shows it
//	E2EEEnableConfirmKey  takes parts of the key back from the user and stores the keys of this device
//	E2EEEnableStart       copies the account and switches it
//	E2EEEnableCancel      stops before the switch
//
// The app can end anywhere. Before the switch, E2EEEnableStart starts over with the stored keys. After it was requested
// the account is in the state "switching": E2EESwitchResume asks again, and E2EESwitchGiveUp is the user's decision.

// e2eeEnabling is an account key the user has not confirmed yet.
type e2eeEnabling struct {
	id string
	e2eeTarget
	key     *e2ee.AccountKey
	device  *e2ee.Device
	created *e2ee.Change
	ask     []int
	expires time.Time
	timer   *time.Timer
}

func (s *Service) dropEnabling() {
	if s.enabling != nil {
		s.enabling.timer.Stop()
		s.enabling.key.Wipe()
		s.enabling = nil
	}
}

type E2EEEnableCheckResult struct {
	// Kinds counts the readable objects on the server by kind. Deletions are of the kind "tombstone".
	Kinds map[string]int `json:"kinds"`
	// Unreadable are the objects that stay behind. Each needs the user's decision; E2EEEnableRetired returns the content of
	// those with a kind.
	Unreadable []E2EEUnreadable `json:"unreadable"`
	// Missing are ids of objects this device has synced before and the server no longer lists. The copy is made from what the
	// server shows, so the user should know when it shows less than it did. This device uploads its own copies again.
	Missing []string `json:"missing"`
	// VaultUnprotected: this device stores its keys without a password, so whoever can read its app data can open them. The
	// user has to know this before turning encryption on.
	VaultUnprotected bool `json:"vaultUnprotected"`
	// Running is set when an attempt is open on the server, Own when it is the one of this device.
	Running bool         `json:"running"`
	Own     bool         `json:"own"`
	Problem *E2EEProblem `json:"problem,omitempty"`
}

// ordinaryPlace is the linked account, which must be an ordinary one without an open question.
func (s *Service) ordinaryPlace(ctx context.Context) (target e2eeTarget, err error) {
	// Turning encryption on again deletes the log that the kept data needs.
	if _, operation, err := s.sentDisable(ctx); err != nil {
		return target, err
	} else if operation != nil && operation.Sent.Damaged {
		return target, e2eeFail(E2EEReasonCopyDamaged)
	}
	err = s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if err := session.accountID(ctx); err != nil {
			return err
		}
		if err := session.blocked(); err != nil {
			return err
		}
		if _, ordinary := session.accountProtocol.(*ordinaryAccount); !ordinary || encryptedMode(session.client.accountMode()) {
			return e2eeFail(E2EEReasonAlreadyOn)
		}
		target = e2eeTarget{remoteConfigKey(config), session.userID}
		return nil
	})
	return target, err
}

func (s *Service) switchStatus(ctx context.Context, target e2eeTarget) (response E2EESwitchStatusResponse, err error) {
	err = s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if err := target.check(config, session); err != nil {
			return err
		}
		if err := session.blocked(); err != nil {
			return err
		}
		operation, err := s.engine.loadE2EEOperation(ctx, session.userID)
		if err != nil {
			return err
		}
		request := E2EESwitchStatusRequest{Protocol: E2EEProtocolVersion}
		if operation != nil {
			request.OperationID = operation.ID
		}
		return switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStatusPath, request, &response)
	})
	return response, err
}

// E2EEEnableCheck tells the user what would be copied and what stands in the way.
func (s *Service) E2EEEnableCheck(ctx context.Context) (E2EEEnableCheckResult, error) {
	result := E2EEEnableCheckResult{Kinds: map[string]int{}, Unreadable: []E2EEUnreadable{}, Missing: []string{}}
	err := s.switchRun(ctx, func(ctx context.Context) error {
		target, err := s.ordinaryPlace(ctx)
		if err != nil {
			return err
		}
		status, err := s.switchStatus(ctx, target)
		if err != nil {
			return err
		}
		result.Running, result.Own = status.Mode != "ordinary", status.Own
		result.VaultUnprotected = s.vault != nil && s.vault.Status().Passwordless
		if status.Refusal != "" {
			return e2eeFail(status.Refusal)
		}
		check := newE2EECopy(s, target)
		err = check.catchUp(ctx)
		result.Kinds = check.counts()
		result.Unreadable = check.unreadable()
		if err != nil {
			return err
		}
		known, err := s.engine.syncStateMap(ctx, target.userID)
		for _, id := range slices.Sorted(maps.Keys(known)) {
			_, copied := check.copied[id]
			if _, unread := check.unread[id]; !copied && !unread {
				result.Missing = append(result.Missing, id)
			}
		}
		return err
	})
	var problemErr error
	result.Problem, problemErr = e2eeResult(err)
	return result, problemErr
}

// E2EERetiredObject is an object of a feature that no longer exists, for the user to keep a copy of.
type E2EERetiredObject struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Content json.RawMessage `json:"content"`
}

type E2EERetiredResult struct {
	Objects []E2EERetiredObject `json:"objects"`
	Problem *E2EEProblem        `json:"problem,omitempty"`
}

// E2EEEnableRetired returns the content of the retired objects that E2EEEnableCheck listed.
func (s *Service) E2EEEnableRetired(ctx context.Context) (E2EERetiredResult, error) {
	result := E2EERetiredResult{Objects: []E2EERetiredObject{}}
	err := s.switchRun(ctx, func(ctx context.Context) error {
		target, err := s.ordinaryPlace(ctx)
		if err != nil {
			return err
		}
		check := newE2EECopy(s, target)
		objects := map[string]E2EERetiredObject{}
		check.keepRetired = func(opened openedObject) {
			content := json.RawMessage(opened.plaintext)
			if !json.Valid(content) {
				content, _ = json.Marshal(string(opened.plaintext))
			}
			objects[opened.id] = E2EERetiredObject{ID: opened.id, Kind: opened.kind, Content: content}
		}
		if err := check.catchUp(ctx); err != nil {
			return err
		}
		for _, id := range slices.Sorted(maps.Keys(objects)) {
			if _, listed := check.unread[id]; listed {
				result.Objects = append(result.Objects, objects[id])
			}
		}
		return nil
	})
	result.Problem, err = e2eeResult(err)
	return result, err
}

type E2EEEnablePrepareResult struct {
	ID string `json:"id,omitempty"`
	// AccountKey is returned by this call only.
	AccountKey string `json:"accountKey,omitempty"`
	// AskGroups are the groups of the key, counted from 1, that the user has to type back.
	AskGroups []int `json:"askGroups,omitempty"`
	// KeyKept is set instead of a new key when an earlier attempt was given up after its request was sent. That request may
	// still take effect, so its keys and the account key the user saved then are used again.
	KeyKept bool         `json:"keyKept"`
	Problem *E2EEProblem `json:"problem,omitempty"`
}

const (
	accountKeyGroups  = 14
	accountKeyAskSize = 3
)

// E2EEEnablePrepare creates the account key. While a confirmed one is stored it refuses with E2EEReasonKeyStored; only
// E2EEEnableCancel makes room for another. The key stays in memory until the user confirmed it.
func (s *Service) E2EEEnablePrepare(ctx context.Context, label string) (E2EEEnablePrepareResult, error) {
	result := E2EEEnablePrepareResult{}
	err := s.flowStep(ctx, e2eePairStepTimeout, true, func(ctx context.Context) error {
		target, err := s.ordinaryPlace(ctx)
		if err != nil {
			return err
		}
		if phase, err := s.linkedPhase(ctx, target); err != nil {
			return err
		} else if phase == e2eePhaseCancelled {
			result.KeyKept = true
			return nil
		} else if phase == e2eePhasePrepared {
			// The user has saved that key. A second one would be saved over it and never be used.
			return e2eeFail(E2EEReasonKeyStored)
		}
		// On a server that cannot switch the user would save a key that opens nothing.
		if status, err := s.switchStatus(ctx, target); err != nil {
			return err
		} else if status.Refusal != "" {
			return e2eeFail(status.Refusal)
		}
		next := &e2eeEnabling{e2eeTarget: target, key: e2ee.NewAccountKey(), expires: keyExpiry()}
		if next.device, err = e2ee.NewDevice(); err != nil {
			return err
		}
		if next.created, err = e2ee.CreateLog(next.key, next.device, deviceLabel(label), time.Now().UnixMilli()); err != nil {
			return cryptoFailed(err)
		}
		if next.id, err = newApprovalID(); err != nil {
			return err
		}
		next.ask = rand.Perm(accountKeyGroups)[:accountKeyAskSize]
		slices.Sort(next.ask)
		s.dropEnabling()
		next.timer = s.expireKey(func() bool { return s.enabling == next }, s.dropEnabling)
		s.enabling = next
		result.ID, result.AccountKey = next.id, next.key.Text()
		for _, group := range next.ask {
			result.AskGroups = append(result.AskGroups, group+1)
		}
		return nil
	})
	result.Problem, err = e2eeResult(err)
	return result, err
}

// dropPreparedHere forgets an account key and device keys for which this device has not sent anything yet.
func (s *Service) dropPreparedHere(ctx context.Context) (bool, error) {
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return false, err
	}
	config, userID := remoteConfigFromSecret(secret), s.linkedUser(ctx)
	dropped := s.enabling != nil
	s.dropEnabling()
	records, err := s.engine.loadE2EERecords(ctx)
	if err != nil || records.phase(e2eeLink(config), userID) != e2eePhasePrepared {
		return dropped, err
	}
	if operation, err := s.engine.loadE2EEOperation(ctx, userID); err != nil || operation != nil {
		return false, err
	}
	return true, s.engine.dropUnused(ctx, records, e2eeLink(config), userID)
}

func (s *Service) linkedPhase(ctx context.Context, target e2eeTarget) (e2eePhase, error) {
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return "", err
	}
	records, err := s.engine.loadE2EERecords(ctx)
	if err != nil {
		return "", err
	}
	return records.phase(e2eeLink(remoteConfigFromSecret(secret)), target.userID), nil
}

// E2EEEnableConfirmKey compares the parts the user typed from the saved key, in the order of AskGroups. After that this
// device stores its own keys, and the account key is gone from it.
func (s *Service) E2EEEnableConfirmKey(ctx context.Context, id string, typed []string) (*E2EEProblem, error) {
	return e2eeResult(s.flowStep(ctx, e2eePairStepTimeout, true, func(ctx context.Context) error {
		if s.enabling != nil && time.Now().After(s.enabling.expires) {
			s.dropEnabling()
		}
		open := s.enabling
		if open == nil || id == "" || open.id != id {
			return e2eeFail(E2EEReasonKeyNotPrepared)
		}
		target, err := s.ordinaryPlace(ctx)
		if err != nil {
			return err
		}
		if target != open.e2eeTarget {
			s.dropEnabling()
			return e2eeFail(E2EEReasonCancelled)
		}
		if len(typed) != len(open.ask) {
			return e2eeFail(E2EEReasonKeyNotConfirmed)
		}
		groups := strings.Split(open.key.Text(), "-")
		for i, group := range open.ask {
			groups[group] = strings.TrimSpace(typed[i])
			if len(groups[group]) != 4 {
				return e2eeFail(E2EEReasonKeyNotConfirmed)
			}
		}
		// Parsing accepts what people confuse, as it does for the whole key.
		parsed, err := e2ee.ParseAccountKey(strings.Join(groups, "-"))
		if err != nil {
			return e2eeFail(E2EEReasonKeyNotConfirmed)
		}
		same := parsed.Text() == open.key.Text()
		parsed.Wipe()
		if !same {
			return e2eeFail(E2EEReasonKeyNotConfirmed)
		}
		// The pin of an empty list stands in until the switch replaces it with the one of the real list.
		_, pin, err := open.created.State.SignManifest(open.device, nil, nil)
		if err != nil {
			return cryptoFailed(err)
		}
		if err := s.E2EEPrepare(ctx, E2EEDevice{Keys: open.device, Pin: pin, Log: [][]byte{open.created.Entry},
			ResetTokenHash: e2ee.ResetTokenHash(open.key.ResetToken())}); err != nil {
			return err
		}
		s.dropEnabling()
		return nil
	}))
}

// E2EEEnableStartRequest has the password and the second factor of the account again. Without a password the call goes
// on with an attempt that is still open on the server. GiveUp are the unreadable objects the user decided to lose.
type E2EEEnableStartRequest struct {
	Password string           `json:"password,omitempty"`
	Code     string           `json:"code,omitempty"`
	GiveUp   []E2EEUnreadable `json:"giveUp,omitempty"`
	// AccountKey is needed once when E2EEEnablePrepareResult.KeyKept is set: the user has to prove that the key of the
	// attempt that was given up is still there.
	AccountKey string `json:"accountKey,omitempty"`
}

type E2EESwitchResult struct {
	// Done is set when the account is switched and this device has verified it.
	Done       bool             `json:"done"`
	Unreadable []E2EEUnreadable `json:"unreadable"`
	// Copied, LeftOut and Retired count the objects of a finished run; Retired is a part of LeftOut.
	Copied  int `json:"copied"`
	LeftOut int `json:"leftOut"`
	Retired int `json:"retired"`
	// EarlierKey is set when encryption was turned off by an earlier request of this device. The recovery key shown for
	// that one is valid, not the one shown last. Message says so.
	EarlierKey bool         `json:"earlierKey"`
	Message    string       `json:"message,omitempty"`
	Problem    *E2EEProblem `json:"problem,omitempty"`
}

func (r *E2EESwitchResult) count(c *e2eeCopy) {
	r.LeftOut, r.Retired = c.leftOut()
	r.Copied = len(c.copied) - r.LeftOut
}

func (r *E2EESwitchResult) finish(err error) (E2EESwitchResult, error) {
	r.Done = err == nil
	if r.Unreadable == nil {
		r.Unreadable = []E2EEUnreadable{}
	}
	r.Problem, err = e2eeResult(err)
	return *r, err
}

// E2EEEnableStart runs until the account is switched or something needs the user. E2EESwitchStatus shows the progress. The
// account syncs as before until the switch.
func (s *Service) E2EEEnableStart(ctx context.Context, request E2EEEnableStartRequest) (E2EESwitchResult, error) {
	result := E2EESwitchResult{}
	return result.finish(s.switchRun(ctx, func(ctx context.Context) error {
		// A request is still open: its outcome comes first.
		if target, err := s.linkedTarget(ctx, s.linkedUser(ctx)); err != nil {
			return err
		} else if phase, err := s.linkedPhase(ctx, target); err == nil && phase == e2eePhaseSwitching {
			return s.resumeEnable(ctx)
		}
		target, err := s.ordinaryPlace(ctx)
		if err != nil {
			return err
		}
		phase, err := s.linkedPhase(ctx, target)
		if err != nil {
			return err
		}
		device, err := s.engine.loadE2EEDevice(ctx, target.userID)
		if errors.Is(err, errE2EEKeysUnreadable) {
			return e2eeStopError(E2EEStateUnreadable)
		}
		if err != nil {
			return err
		}
		if phase != e2eePhasePrepared && phase != e2eePhaseCancelled || device == nil || device.state == nil || device.state.Point().Length != 1 {
			return e2eeFail(E2EEReasonKeyNotPrepared)
		}
		keys, err := device.state.Unlock(device.device)
		if err != nil {
			return cryptoFailed(err)
		}
		confirmed := false
		if phase == e2eePhaseCancelled {
			if confirmed, err = s.keyConfirmed(ctx, target.userID, device.state, request.AccountKey); err != nil {
				return err
			}
		}
		operation, generation, err := s.beginEnable(ctx, target, request, confirmed)
		if err != nil {
			return err
		}
		enable := newE2EECopy(s, target)
		enable.giveUp, enable.convert = request.GiveUp, sealedCopy(keys)
		enable.upload = func(ctx context.Context, session *remoteSession, objects []WireObject, deletes []string) error {
			return switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStagePath, E2EESwitchStageRequest{Protocol: E2EEProtocolVersion,
				OperationID: operation.ID, Generation: generation, Objects: objects, Deletes: deletes}, &E2EESwitchStageResponse{})
		}
		for attempt := 0; attempt < maxSyncAttempts; attempt++ {
			if err := enable.catchUp(ctx); err != nil {
				return err
			}
			if result.Unreadable = enable.unreadable(); len(result.Unreadable) > 0 {
				return e2eeFail(E2EEReasonUnreadableObjects)
			}
			if err := s.commitEnable(ctx, enable, operation, generation, device); !errors.Is(err, errCopyBehind) {
				if err == nil {
					result.count(enable)
				}
				return err
			}
		}
		return ipc.WrapError(ipc.CodeForbidden, msg.T("Too many sync conflicts; try again later"), errE2EEConflicts)
	}))
}

// keyConfirmed makes sure that the user has the account key of the stored log. The log cannot be replaced while the
// request of the earlier attempt may still take effect, and without its key nobody could recover the account.
func (s *Service) keyConfirmed(ctx context.Context, userID string, state *e2ee.State, typed string) (bool, error) {
	operation, err := s.engine.loadE2EEOperation(ctx, userID)
	if err != nil || operation != nil && operation.KeyConfirmed {
		return err == nil, err
	}
	if strings.TrimSpace(typed) == "" {
		return false, e2eeFail(E2EEReasonAccountKeyNeeded)
	}
	key, err := e2ee.ParseAccountKey(typed)
	if err != nil {
		return false, e2eeFail(E2EEReasonInvalidKey)
	}
	defer key.Wipe()
	if !state.MatchesAccountKey(key) {
		return false, e2eeFail(E2EEReasonWrongKey)
	}
	return true, nil
}

// beginEnable opens the operation on the server, or goes on with the open one, and returns an empty generation.
func (s *Service) beginEnable(ctx context.Context, target e2eeTarget, request E2EEEnableStartRequest, keyConfirmed bool) (operation *e2eeOperation, generation int64, err error) {
	err = s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if err := target.check(config, session); err != nil {
			return err
		}
		if err := session.blocked(); err != nil {
			return err
		}
		var err error
		if operation, err = s.engine.loadE2EEOperation(ctx, target.userID); err != nil {
			return err
		}
		if operation == nil || operation.Disable || operation.KeyConfirmed != keyConfirmed {
			if operation == nil || operation.Disable {
				operation = &e2eeOperation{}
				if operation.ID, err = newOperationID(); err != nil {
					return err
				}
			}
			operation.KeyConfirmed = keyConfirmed
			// Stored first: an operation the server knows can always be continued from here.
			if err := s.engine.saveE2EEOperation(ctx, target.userID, operation); err != nil {
				return err
			}
		}
		if request.Password != "" {
			if err := switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchBeginPath, E2EESwitchBeginRequest{Protocol: E2EEProtocolVersion,
				OperationID: operation.ID, Password: request.Password, Code: request.Code}, &E2EESwitchBeginResponse{}); err != nil {
				return err
			}
			request.Password = "" // a second factor works once, so a repeated call goes on with what it began
		}
		var answer E2EESwitchStageResponse
		if err := switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStagePath, E2EESwitchStageRequest{Protocol: E2EEProtocolVersion,
			OperationID: operation.ID, Restart: true}, &answer); err != nil {
			return err
		}
		generation = answer.Generation
		return nil
	})
	return operation, generation, err
}

// commitEnable signs the copy and asks for the switch. From the last listing to the outcome no sync round of this device
// comes in between; a change of another device makes the server refuse.
func (s *Service) commitEnable(ctx context.Context, enable *e2eeCopy, operation *e2eeOperation, generation int64, device *e2eeDevice) error {
	release, err := s.engine.holdOp(ctx)
	if err != nil {
		return err
	}
	defer release()
	ctx = withOpMode(ctx, opHeld)
	var pin e2ee.Pin
	err = enable.session(ctx, func(_ RemoteConfig, session *remoteSession) error {
		listing, err := session.list(ctx, "")
		if err != nil {
			return err
		}
		if missing, gone := enable.behind(session, listing); len(missing)+len(gone) > 0 {
			return errCopyBehind
		}
		leftOut, refs := enable.result()
		manifest, next, err := device.state.SignManifest(device.device, nil, refs)
		if err != nil {
			return cryptoFailed(err)
		}
		pin = next
		operation.Request = &E2EESwitchCommitRequest{Protocol: E2EEProtocolVersion, OperationID: operation.ID, Generation: generation,
			KnownHead: listing.Head, Skipped: leftOut, Entry: device.log[0], Manifest: manifest, ResetTokenHash: device.resetTokenHash}
		return s.engine.saveE2EEOperation(ctx, enable.place.userID, operation)
	})
	if err != nil {
		return err
	}
	s.switching.progress.Store(&E2EESwitchProgress{Step: E2EESwitchSwitching, Done: len(enable.copied), Total: len(enable.copied)})
	if err := s.E2EEBeginSwitch(ctx, pin); err != nil {
		return err
	}
	return s.settleSwitch(ctx, operation)
}

// E2EESwitchResume asks again for the outcome of a switch that was requested, in either direction. When turning encryption
// on it repeats the request if the server still shows the account unchanged. When turning it off it makes sure that the
// request can do nothing any more in that case, and answers with E2EEReasonStillEncrypted.
func (s *Service) E2EESwitchResume(ctx context.Context) (E2EESwitchResult, error) {
	result := E2EESwitchResult{}
	return result.finish(s.switchRun(ctx, func(ctx context.Context) error {
		if userID, sent, err := s.sentDisable(ctx); err != nil {
			return err
		} else if sent != nil {
			return s.askDisable(ctx, userID, sent)
		}
		if operation, err := s.engine.loadE2EEOperation(ctx, s.linkedUser(ctx)); err != nil {
			return err
		} else if operation != nil && operation.Disable {
			return e2eeFail(E2EEReasonStillEncrypted) // nothing was requested yet; start again or cancel
		}
		return s.resumeEnable(ctx)
	}))
}

// resumeEnable finds out what became of the request to turn encryption on, and repeats it when nothing did.
func (s *Service) resumeEnable(ctx context.Context) error {
	release, err := s.engine.holdOp(ctx)
	if err != nil {
		return err
	}
	defer release()
	ctx = withOpMode(ctx, opHeld)
	done, err := s.E2EEResumeSwitch(ctx)
	if err != nil && leavesOpen(err) {
		if target, targetErr := s.linkedTarget(ctx, s.linkedUser(ctx)); targetErr == nil {
			if phase, phaseErr := s.linkedPhase(ctx, target); phaseErr == nil && phase == e2eePhaseSwitching {
				return switchUnconfirmed(false, err)
			}
		}
	}
	if err != nil {
		return err
	}
	if done {
		return s.finishEnable(ctx)
	}
	operation, err := s.engine.loadE2EEOperation(ctx, s.linkedUser(ctx))
	if err != nil {
		return err
	}
	return s.settleSwitch(ctx, operation)
}

// linkedUser is the account id of the open session, or the remembered one.
func (s *Service) linkedUser(ctx context.Context) string {
	s.engine.sessionMu.Lock()
	session := s.engine.session
	s.engine.sessionMu.Unlock()
	if link, err := s.LinkGet(ctx); err == nil && session != nil && session.key == link.URL+"\x00"+link.Username {
		return session.userID
	}
	return s.rememberedAccount(ctx)
}

// E2EESwitchGiveUp goes back to an ordinary account after a switch was requested and its outcome is unknown. Only the user
// can decide this, because nothing proves that the server did not switch: the interface says that readable data is sent
// to the server again. The server is asked to cancel first, so that an honest one can no longer switch.
func (s *Service) E2EESwitchGiveUp(ctx context.Context) (*E2EEProblem, error) {
	err := s.requireDesktop()
	if err == nil {
		err = s.stopSwitchRun(ctx)
	}
	if err == nil {
		err = func() error {
			ctx, cancel := context.WithTimeout(ctx, e2eeChangeTimeout)
			defer cancel()
			release, err := s.engine.holdOp(ctx)
			if err != nil {
				return err
			}
			defer release()
			ctx = withOpMode(ctx, opHeld)
			var answer E2EESwitchCancelResponse
			if err := s.E2EESwitchRequest(ctx, e2eePathPrefix+e2eeSwitchCancelPath, E2EESwitchStatusRequest{Protocol: E2EEProtocolVersion}, &answer); err != nil {
				return err
			}
			if err := s.E2EECancelSwitch(ctx); err != nil {
				return err
			}
			// The next attempt asks for the account key.
			return s.store.SettingDelete(ctx, settingE2EEOperation+s.linkedUser(ctx))
		}()
		s.switching.server.Store(nil)
	}
	return e2eeResult(err)
}

// E2EEEnableCancel stops an attempt before the switch and forgets its keys. While another device is turning encryption on,
// it cancels that attempt instead and keeps what was prepared here. Nothing of the account has changed until then.
func (s *Service) E2EEEnableCancel(ctx context.Context) (*E2EEProblem, error) {
	if err := s.requireDesktop(); err != nil {
		return nil, err
	}
	if err := s.stopSwitchRun(ctx); err != nil {
		return e2eeResult(err)
	}
	return e2eeResult(s.flowStep(ctx, e2eeChangeTimeout, true, func(ctx context.Context) error {
		defer s.switching.server.Store(nil)
		var forget *RemoteConfig
		userID := ""
		err := s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
			if err := session.blocked(); err != nil {
				return err
			}
			status := E2EESwitchStatusRequest{Protocol: E2EEProtocolVersion}
			if operation, err := s.engine.loadE2EEOperation(ctx, session.userID); err != nil {
				return err
			} else if operation != nil {
				status.OperationID = operation.ID
			}
			var before E2EESwitchStatusResponse
			outdated := switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchStatusPath, status, &before)
			if outdated != nil && !hasReason(outdated, E2EEReasonServerOutdated) {
				return outdated
			}
			if outdated == nil {
				var answer E2EESwitchCancelResponse
				if err := switchPost(ctx, session.client, e2eePathPrefix+e2eeSwitchCancelPath, E2EESwitchStatusRequest{Protocol: E2EEProtocolVersion}, &answer); err != nil {
					return err
				}
				if encryptedMode(answer.Mode) {
					return e2eeFail(E2EEReasonAlreadyOn)
				}
				if before.Mode == string(account.E2EEEnabling) && !before.Own {
					return nil
				}
			} else if err := session.accountID(ctx); err != nil {
				return err
			} else if encryptedMode(session.client.accountMode()) {
				return outdated // something between here and the server answered
			}
			unconfirmed := s.enabling != nil
			s.dropEnabling()
			records, err := s.engine.loadE2EERecords(ctx)
			if err != nil {
				return err
			}
			userID = session.userID
			if records.phase(e2eeLink(config), userID) == e2eePhasePrepared {
				forget = &config
				return s.engine.dropUnused(ctx, records, e2eeLink(config), userID)
			}
			if outdated != nil {
				// Only keys that were never part of a request go without the word of the server.
				if unconfirmed {
					return nil
				}
				return outdated
			}
			return s.store.SettingDelete(ctx, settingE2EEOperation+userID)
		})
		if problem := e2eeProblemOf(err); err != nil && (problem == nil || problem.Reason == E2EEReasonOffline || problem.Reason == E2EEReasonSignInAgain) {
			// The server was asked because another device may be the one that is turning encryption on. Without an answer,
			// keys that no request has used go all the same.
			if dropped, dropErr := s.dropPreparedHere(ctx); dropErr != nil || dropped {
				return dropErr
			}
		}
		if err != nil {
			return err
		}
		if forget != nil {
			s.engine.reopenCurrent(ctx, *forget)
		}
		return nil
	}))
}

// dropUnused removes prepared keys together with their mark. The account was never encrypted with them, so the sync
// progress stays.
func (e *Engine) dropUnused(ctx context.Context, records *e2eeRecords, link e2eeAccountLink, userID string) error {
	mark, rows := records.marks[userID], map[string]string{}
	successor, err := records.successorRow(mark, link)
	if err != nil {
		return err
	}
	removed := e2eeKeyRows(userID)
	if successor != "" {
		rows[settingE2EEAccount+userID] = successor
	} else {
		removed = append(removed, settingE2EEAccount+userID)
	}
	return e.store.SettingSetManyDelete(ctx, rows, removed...)
}

func (e *Engine) reopenCurrent(ctx context.Context, config RemoteConfig) {
	if session := e.cachedSession(config); session != nil {
		e.reopen(ctx, config, session)
	}
}

// E2EESwitchStatus is what this device knows about turning encryption on or off. Mode, Elsewhere and Refusal come from the
// server; they are up to a minute old and empty until this device has a session.
type E2EESwitchStatus struct {
	// Phase is empty, "prepared" (the keys are stored, start or cancel), "switching" (resume or give up) or "cancelled" (given
	// up; the stored keys are used again by the next attempt).
	Phase string `json:"phase"`
	// Started is set when this device opened an operation that is not finished; Disable says which one.
	Started bool `json:"started"`
	Disable bool `json:"disable"`
	// Unconfirmed is set while the outcome of a request of this device is open; it stays after a restart. E2EESwitchResume
	// asks the server again. With Disable, the recovery key of that attempt may be the valid one until then.
	Unconfirmed bool `json:"unconfirmed"`
	// Mode is ordinary, enabling, active or disabling. While it is disabling, the server refuses the changes of every device.
	Mode string `json:"mode,omitempty"`
	// Elsewhere is set while another device is turning encryption on or off. This one can cancel that with E2EEEnableCancel
	// or E2EEDisableCancel.
	Elsewhere bool `json:"elsewhere"`
	// Refusal is why encryption cannot be turned on for this account, such as E2EEReasonForbidden or
	// E2EEReasonServerOutdated.
	Refusal *E2EEProblem `json:"refusal,omitempty"`
	// Unexpected counts the objects on the server of an encrypted account that were stored without end-to-end encryption,
	// by a server of an older version. No device syncs them; turning encryption off deletes them.
	Unexpected int64 `json:"unexpected,omitempty"`
	// Progress is set while a run is active in this process.
	Progress *E2EESwitchProgress `json:"progress,omitempty"`
}

func (s *Service) E2EESwitchStatus(ctx context.Context) (E2EESwitchStatus, error) {
	status := E2EESwitchStatus{Progress: s.switching.progress.Load()}
	if err := s.requireDesktop(); err != nil {
		return status, err
	}
	link, err := s.LinkGet(ctx)
	if err != nil || !link.IsConfigured() {
		return status, err
	}
	userID := s.linkedUser(ctx)
	records, err := s.engine.loadE2EERecords(ctx)
	if err != nil {
		return status, err
	}
	phase := records.phase(e2eeLink(RemoteConfig{URL: link.URL, Username: link.Username}), userID)
	if phase == e2eePhasePrepared || phase == e2eePhaseSwitching || phase == e2eePhaseCancelled {
		status.Phase = string(phase)
	}
	status.Unconfirmed = phase == e2eePhaseSwitching
	if secret, err := s.readLinkSecret(ctx); err == nil {
		if server := s.serverSwitch(ctx, remoteConfigFromSecret(secret)); server != nil {
			status.Mode, status.Refusal, status.Unexpected = server.mode, server.refusal, server.unexpected
			status.Elsewhere = !server.own && (server.mode == string(account.E2EEEnabling) || server.mode == string(account.E2EEDisabling))
		}
	}
	operation, err := s.engine.loadE2EEOperation(ctx, userID)
	if err != nil || operation == nil {
		return status, err
	}
	status.Unconfirmed = status.Unconfirmed || operation.Disable && operation.Sent != nil
	// An operation to turn encryption on is over once the account is encrypted, also when a sync round found that out.
	status.Started, status.Disable = operation.Disable || status.Phase != "", operation.Disable
	return status, nil
}
