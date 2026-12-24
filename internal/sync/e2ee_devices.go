package sync

import (
	"context"
	"errors"
	"math"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// The devices of an encrypted account and its account key: listing, removing, replacing the key, enrolling with the
// typed key and resetting the sign-in password with it.
//
// Removing a device and replacing the key start a new epoch. Nothing is uploaded again for it: the old epoch key stays
// readable for the remaining devices through the key log, a removed device could have read the old objects anyway, and
// everything written from then on is sealed with the new key. A sync round seals what it uploads under the key log it has
// just verified and stores no sealed objects, so a round the change interrupts simply seals them again.

// E2EEMember is a device of the account.
type E2EEMember struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Fingerprint is a short form of the device's keys, as both devices show it during an approval.
	Fingerprint string `json:"fingerprint"`
	ThisDevice  bool   `json:"thisDevice"`
	// NameTaken is set on every device whose name reads like that of another one in the list.
	NameTaken bool `json:"nameTaken,omitempty"`
	// AddedAt comes from the verified key log, in Unix milliseconds. The device that added this one signed it, so it is as
	// right as that device's clock.
	AddedAt int64 `json:"addedAt,omitempty"`
	// Platform is the operating system as Go names it: windows, darwin, linux, android or ios. Of this device it is a
	// fact, of any other one the server's word for what its last sign-in said, and empty when that is not known.
	Platform string `json:"platform,omitempty"`
	// Sessions and LastSeenAt describe the sign-ins the server links to the device. They are the server's word.
	Sessions   int   `json:"sessions"`
	LastSeenAt int64 `json:"lastSeenAt,omitempty"`
}

type E2EEDevicesResult struct {
	Members []E2EEMember `json:"members"`
	// UnlinkedSessions counts the sign-ins of apps that the server links to no device: a device that waits for approval, or
	// one that never said which it is.
	UnlinkedSessions int          `json:"unlinkedSessions"`
	Problem          *E2EEProblem `json:"problem,omitempty"`
}

func membersOf(state *e2ee.State, own string) []E2EEMember {
	members, names := []E2EEMember{}, map[string]int{}
	for _, member := range state.Members() {
		view := E2EEMember{ID: member.ID(), Label: memberName(member), Fingerprint: member.Fingerprint(), ThisDevice: member.ID() == own, AddedAt: state.AddedAt(member.ID())}
		if view.ThisDevice {
			view.Platform = runtime.GOOS
		}
		names[nameKey(view.Label)]++
		members = append(members, view)
	}
	for i := range members {
		members[i].NameTaken = names[nameKey(members[i].Label)] > 1
	}
	return members
}

// E2EEDevices lists the verified members. A failure to read the sign-ins leaves them at zero.
func (s *Service) E2EEDevices(ctx context.Context) (E2EEDevicesResult, error) {
	ctx, cancel := context.WithTimeout(ctx, e2eePairStepTimeout)
	defer cancel()
	place, err := s.memberPlace(ctx)
	if err != nil {
		problem, err := e2eeResult(err)
		return E2EEDevicesResult{Members: []E2EEMember{}, Problem: problem}, err
	}
	result := E2EEDevicesResult{Members: membersOf(place.state, place.device.ID())}
	var answer struct {
		Sessions []struct {
			LastSeenAt int64  `json:"last_seen_at"`
			NativeApp  bool   `json:"native_app"`
			Platform   string `json:"platform"`
			Member     string `json:"e2ee_member"`
		} `json:"sessions"`
	}
	if err := s.approvalCall(ctx, place.e2eeTarget, http.MethodGet, "/auth/sessions", nil, &answer); err != nil {
		s.engine.logger.Info("sign-ins of the devices not read", "error", err)
		return result, nil
	}
	for _, session := range answer.Sessions {
		i := slices.IndexFunc(result.Members, func(member E2EEMember) bool { return member.ID == session.Member })
		if i >= 0 {
			member := &result.Members[i]
			member.Sessions++
			if platform := account.SessionPlatform(session.Platform); platform != "" && !member.ThisDevice && (member.Platform == "" || session.LastSeenAt > member.LastSeenAt) {
				member.Platform = platform
			}
			member.LastSeenAt = max(member.LastSeenAt, session.LastSeenAt)
		} else if session.NativeApp {
			result.UnlinkedSessions++
		}
	}
	return result, nil
}

// E2EEWaiting is a device that waits to be picked. Everything here is the word of the server and of whoever asks, not
// proof: only the code identifies the device, and E2EEPairing.Label is its proven name.
type E2EEWaiting struct {
	ID string `json:"id"`
	// Label is the name typed on the new device; empty when it sent none or one that must not be shown.
	Label string `json:"label,omitempty"`
	// Platform is the operating system as Go names it, or empty; see E2EEMember.Platform.
	Platform    string `json:"platform,omitempty"`
	Name        string `json:"name"`
	Origin      string `json:"origin"`
	CreatedAt   int64  `json:"createdAt"`
	ExpiresInMS int64  `json:"expiresInMs"`
}

type E2EERequestsResult struct {
	Requests []E2EEWaiting `json:"requests"`
	Problem  *E2EEProblem  `json:"problem,omitempty"`
}

// E2EERequests lists every waiting request, so that the user sees when there is more than the one they expect.
func (s *Service) E2EERequests(ctx context.Context) (E2EERequestsResult, error) {
	result := E2EERequestsResult{Requests: []E2EEWaiting{}}
	if err := s.requireDesktop(); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, e2eePairStepTimeout)
	defer cancel()
	var answer struct {
		Requests []approvalRequestView `json:"requests"`
	}
	err := s.approvalCall(ctx, e2eeTarget{}, http.MethodGet, approvalPath, nil, &answer)
	for _, request := range answer.Requests {
		if !ValidDeviceLabel(request.Label) {
			request.Label = ""
		}
		result.Requests = append(result.Requests, E2EEWaiting{ID: request.ID, Label: request.Label, Platform: account.SessionPlatform(request.Platform), Name: request.Name, Origin: request.Origin,
			CreatedAt: request.CreatedAt, ExpiresInMS: request.ExpiresInMS})
	}
	result.Problem, err = e2eeResult(err)
	return result, err
}

// e2eeKeyTTL bounds how long a new or typed account key stays in memory.
var e2eeKeyTTL = 30 * time.Minute

// expireKey runs drop after e2eeKeyTTL when current still reports the key as the kept one. A step that uses the key holds
// pairMu, so the key never disappears under it.
func (s *Service) expireKey(current func() bool, drop func()) *time.Timer {
	return time.AfterFunc(e2eeKeyTTL, func() {
		s.pairMu.Lock()
		defer s.pairMu.Unlock()
		if current() {
			drop()
		}
	})
}

// keyExpiry is a wall clock time: the timer stands still while the computer sleeps, this does not.
func keyExpiry() time.Time { return time.Now().Add(e2eeKeyTTL).Round(0) }

// e2eeNewKey is an account key the interface has shown and the account does not use yet.
type e2eeNewKey struct {
	id string
	e2eeTarget
	key     *e2ee.AccountKey
	expires time.Time
	timer   *time.Timer
}

type E2EENewKeyResult struct {
	ID string `json:"id,omitempty"`
	// AccountKey is returned by this call only. No other call and no device can show it again.
	AccountKey string       `json:"accountKey,omitempty"`
	Problem    *E2EEProblem `json:"problem,omitempty"`
}

// E2EENewAccountKey creates the key for E2EEReplaceKey or E2EERemoveDevice. Nothing changes yet. The interface shows it
// and lets the user save it before it calls either of them, because the change can take effect although its answer is
// lost. A new call drops the previous unused key.
func (s *Service) E2EENewAccountKey(ctx context.Context) (E2EENewKeyResult, error) {
	result := E2EENewKeyResult{}
	err := s.flowStep(ctx, e2eePairStepTimeout, true, func(ctx context.Context) error {
		place, err := s.memberPlace(ctx)
		if err != nil {
			return err
		}
		id, err := newApprovalID()
		if err != nil {
			return err
		}
		s.dropNewKey()
		s.newKey = &e2eeNewKey{id: id, e2eeTarget: place.e2eeTarget, key: e2ee.NewAccountKey(), expires: keyExpiry()}
		key := s.newKey
		key.timer = s.expireKey(func() bool { return s.newKey == key }, s.dropNewKey)
		result.ID, result.AccountKey = id, s.newKey.key.Text()
		return nil
	})
	result.Problem, err = e2eeResult(err)
	return result, err
}

func (s *Service) dropNewKey() {
	if s.newKey != nil {
		s.newKey.timer.Stop()
		s.newKey.key.Wipe()
		s.newKey = nil
	}
}

func (s *Service) preparedKey(place *e2eePlace, id string) (*e2ee.AccountKey, error) {
	if s.newKey != nil && time.Now().After(s.newKey.expires) {
		s.dropNewKey()
	}
	if s.newKey == nil || id == "" || s.newKey.id != id || s.newKey.e2eeTarget != place.e2eeTarget {
		return nil, e2eeFail(E2EEReasonKeyNotPrepared)
	}
	return s.newKey.key, nil
}

// E2EEReplaceKey makes a prepared account key valid instead of the current one. After a problem the same call goes on
// or finds out that it is done.
func (s *Service) E2EEReplaceKey(ctx context.Context, keyID string) (*E2EEProblem, error) {
	return e2eeResult(s.changeMembers(ctx, "", nil, keyID))
}

// E2EERemoveDevice removes another device and ends its sign-ins on the server. A device that is lost or was not under
// the user's control needs a new account key in the same step, which is the normal case: without one, the device and a
// dishonest server could continue the key log from before the removal for somebody who enrols with the old key.
// keepAccountKey is only for a device the user still has and retires. seen are the members the user decided by: if there is
// another one by now, nothing is removed, because the lost device may have added it. A device that was removed before
// counts as success, so a call whose answer was lost can be repeated.
//
// The device keeps the data it already has, and its saved sign-in password still works. After losing a device the user
// has to change that password too; the interface says so.
func (s *Service) E2EERemoveDevice(ctx context.Context, memberID string, seen []string, keyID string, keepAccountKey bool) (*E2EEProblem, error) {
	switch {
	case memberID == "":
		return e2eeResult(e2eeFail(E2EEReasonUnknownDevice))
	case !keepAccountKey && keyID == "":
		return e2eeResult(e2eeFail(E2EEReasonKeyNotPrepared))
	case keepAccountKey:
		keyID = ""
	}
	return e2eeResult(s.changeMembers(ctx, memberID, seen, keyID))
}

// changeMembers removes a member, replaces the account key, or both in one step of the server: a manifest signed after
// the last entry covers them together, so no failure leaves a lost device removed under the old key.
func (s *Service) changeMembers(ctx context.Context, memberID string, seen []string, keyID string) error {
	return s.flowStep(ctx, e2eeChangeTimeout, true, func(ctx context.Context) error {
		return s.changeMembersLocked(ctx, memberID, seen, keyID)
	})
}

func (s *Service) changeMembersLocked(ctx context.Context, memberID string, seen []string, keyID string) error {
	place, err := s.memberPlace(ctx)
	if err != nil {
		return err
	}
	if memberID == place.device.ID() {
		return e2eeFail(E2EEReasonThisDevice)
	}
	var key *e2ee.AccountKey
	hash := ""
	if keyID != "" {
		if key, err = s.preparedKey(place, keyID); err != nil {
			return err
		}
		hash = e2ee.ResetTokenHash(key.ResetToken())
	}
	if memberID != "" && !slices.Contains(memberIDs(place.state), memberID) && !place.state.Removed(memberID) {
		return e2eeFail(E2EEReasonUnknownDevice)
	}
	err = s.changeLog(ctx, &place.e2eeTarget, func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (e2eeStep, error) {
		if key != nil && state.MatchesAccountKey(key) {
			if memberID != "" && slices.Contains(memberIDs(state), memberID) {
				return e2eeStep{}, e2eeFail(E2EEReasonKeyNotPrepared) // the key went into another change, without this removal
			}
			return e2eeStep{resetTokenHash: hash}, nil // an earlier attempt arrived
		}
		if key == nil && !slices.Contains(memberIDs(state), memberID) {
			return e2eeStep{}, nil // it is removed already
		}
		if memberID != "" && slices.ContainsFunc(memberIDs(state), func(id string) bool { return !slices.Contains(seen, id) }) {
			return e2eeStep{}, e2eeFail(E2EEReasonMembersChanged)
		}
		step, now := e2eeStep{}, time.Now().UnixMilli()
		if memberID != "" && slices.Contains(memberIDs(state), memberID) {
			change, err := state.Revoke(device.Signer(), keys, memberID, now)
			if err != nil {
				return e2eeStep{}, cryptoFailed(err)
			}
			step.change = change
		}
		if key != nil {
			if step.change != nil {
				step.before, state, keys = [][]byte{step.change.Entry}, step.change.State, step.change.Keys
			}
			change, err := state.ReplaceAccountKey(device.Signer(), keys, key, now)
			if err != nil {
				return e2eeStep{}, cryptoFailed(err)
			}
			step.change, step.resetTokenHash = change, hash
		}
		return step, nil
	})
	if err != nil {
		return err
	}
	if key != nil {
		s.dropNewKey()
	}
	s.statusChanged(ctx)
	s.wake()
	return nil
}

func cryptoFailed(err error) error {
	return ipc.WrapError(ipc.CodeCrypto, msg.T("The change could not be signed with the encryption keys of this device"), err)
}

type E2EEKeyCheckResult struct {
	Current bool         `json:"current"`
	Problem *E2EEProblem `json:"problem,omitempty"`
}

// E2EECheckKey tells whether a typed account key is the current one, against the verified key log. It answers which of
// two saved keys counts after an interrupted replacement.
func (s *Service) E2EECheckKey(ctx context.Context, typed string) (E2EEKeyCheckResult, error) {
	ctx, cancel := context.WithTimeout(ctx, e2eePairStepTimeout)
	defer cancel()
	result := E2EEKeyCheckResult{}
	key, err := parseTypedKey(typed)
	if err == nil {
		defer key.Wipe()
		var place *e2eePlace
		if place, err = s.memberPlace(ctx); err == nil {
			result.Current = place.state.MatchesAccountKey(key)
		}
	}
	result.Problem, err = e2eeResult(err)
	return result, err
}

func parseTypedKey(typed string) (*e2ee.AccountKey, error) {
	key, err := e2ee.ParseAccountKey(typed)
	if errors.Is(err, e2ee.ErrAccountKey) {
		return nil, e2eeFail(E2EEReasonInvalidKey)
	}
	return key, err
}

// e2eeKeyJoin is an enrolment with the typed account key between showing the members and the user's confirmation.
type e2eeKeyJoin struct {
	id string
	e2eeTarget
	key    *e2ee.AccountKey
	device *e2ee.Device
	shown  e2ee.Point
	// sent is set before the entry that adds the device is sent.
	sent    bool
	expires time.Time
	timer   *time.Timer
}

type E2EEKeyJoinResult struct {
	ID string `json:"id,omitempty"`
	// Members are the devices the account lists now. The user has to recognize all of them before this device joins.
	Members []E2EEMember `json:"members"`
	Joined  bool         `json:"joined"`
	// UnconfirmedIDs are the member ids of earlier attempts with a typed key whose answer was lost. Members may list them,
	// and a dishonest server can hide them; the user should remove them. An id stays here until a problem named it, this
	// device joined, or the key log shows that the device was removed.
	UnconfirmedIDs []string     `json:"unconfirmedIds,omitempty"`
	Problem        *E2EEProblem `json:"problem,omitempty"`
}

func (s *Service) dropKeyJoin() {
	if s.keyJoin != nil {
		s.keyJoin.timer.Stop()
		s.keyJoin.key.Wipe()
		if s.keyJoin.sent {
			s.leftJoins = append(s.leftJoins, leftJoin{s.keyJoin.id, s.keyJoin.device.ID(), s.keyJoin.e2eeTarget})
		}
		s.keyJoin = nil
	}
}

// leftJoin names a device that may be listed although its keys are gone, until the interface was told. id is the check it
// was confirmed with.
type leftJoin struct {
	id, memberID string
	e2eeTarget
}

// takeLeftJoin returns the member id that was left behind under the given check id, or "".
func (s *Service) takeLeftJoin(id string) string {
	i := slices.IndexFunc(s.leftJoins, func(left leftJoin) bool { return left.id == id })
	if i < 0 {
		return ""
	}
	memberID := s.leftJoins[i].memberID
	s.leftJoins = slices.Delete(s.leftJoins, i, i+1)
	return memberID
}

// unconfirmedJoins returns what was left behind in this account and forgets the devices that were removed since.
func (s *Service) unconfirmedJoins(target e2eeTarget, state *e2ee.State) (ids []string) {
	s.leftJoins = slices.DeleteFunc(s.leftJoins, func(left leftJoin) bool {
		if left.e2eeTarget != target {
			return false
		}
		if state.Removed(left.memberID) {
			return true
		}
		ids = append(ids, left.memberID)
		return false
	})
	return ids
}

// renew gives the join new keys when its device was added and removed since: the log never takes a removed one again.
func (j *e2eeKeyJoin) renew(state *e2ee.State) error {
	if !state.Removed(j.device.ID()) {
		return nil
	}
	device, err := e2ee.NewDevice()
	if err != nil {
		return err
	}
	j.device, j.sent = device, false
	return nil
}

// E2EEKeyJoinCheck opens the account with the typed key and returns its devices. It sends nothing but reads: the key
// proves the log only up to its own introduction, so a stranger among the later devices shows only in this list.
func (s *Service) E2EEKeyJoinCheck(ctx context.Context, typed string) (E2EEKeyJoinResult, error) {
	result := E2EEKeyJoinResult{Members: []E2EEMember{}}
	err := s.flowStep(ctx, e2eePairStepTimeout, true, func(ctx context.Context) error {
		key, err := parseTypedKey(typed)
		if err != nil {
			return err
		}
		join := &e2eeKeyJoin{key: key, expires: keyExpiry()}
		defer func() {
			if s.keyJoin != join {
				key.Wipe()
			}
		}()
		place, err := s.newcomerPlace(ctx)
		if err != nil {
			return err
		}
		join.e2eeTarget = place.e2eeTarget
		// After an entry whose answer was lost the same device goes on, so that no second one is added.
		earlier := s.keyJoin
		if earlier != nil && (!earlier.sent || earlier.e2eeTarget != join.e2eeTarget) {
			earlier = nil
		}
		if earlier != nil {
			join.device, join.sent = earlier.device, true
		} else if join.device, err = e2ee.NewDevice(); err != nil {
			return err
		}
		if join.id, err = newApprovalID(); err != nil {
			return err
		}
		err = s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
			answer, _, err := join.open(ctx, config, session, a)
			if err != nil {
				return err
			}
			if err := join.renew(answer.state); err != nil {
				return err
			}
			join.shown = answer.state.Point()
			result.Members = membersOf(answer.state, join.device.ID())
			result.UnconfirmedIDs = s.unconfirmedJoins(join.e2eeTarget, answer.state)
			return nil
		})
		if err != nil {
			return err
		}
		if earlier != nil {
			earlier.sent = false // join carries it on
		}
		s.dropKeyJoin()
		join.timer = s.expireKey(func() bool { return s.keyJoin == join }, s.dropKeyJoin)
		s.keyJoin, result.ID = join, join.id
		return nil
	})
	result.Problem, err = e2eeResult(err)
	return result, err
}

// open reads the account and checks it with the typed key only. The pin is the first contact of this device.
func (j *e2eeKeyJoin) open(ctx context.Context, config RemoteConfig, session *remoteSession, a *encryptedAccount) (*e2eeAnswer, e2ee.Pin, error) {
	if err := j.check(config, session); err != nil {
		return nil, e2ee.Pin{}, err
	}
	answer, err := a.fetchState(ctx, nil, nil, nil, math.MaxInt64)
	if errors.Is(err, errE2EEHistory) {
		err = e2eeStopError(E2EEStateRollback)
	}
	if err != nil {
		return nil, e2ee.Pin{}, err
	}
	if !answer.state.MatchesAccountKey(j.key) {
		return nil, e2ee.Pin{}, e2eeFail(E2EEReasonWrongKey)
	}
	pin, _, err := answer.state.Trust(answer.manifest)
	if errors.Is(err, e2ee.ErrUnsupported) {
		return nil, e2ee.Pin{}, e2eeNewerVersion()
	}
	if err != nil {
		return nil, e2ee.Pin{}, e2eeStopError(E2EEStateRollback)
	}
	return answer, pin, nil
}

// E2EEKeyJoinConfirm adds this device after the user recognized the devices of E2EEKeyJoinCheck. When the list changed
// since, it returns the new one with a new id and adds nothing. After a problem that can pass the same call goes on; any
// other one forgets the key. When the entry had gone to the server by then, the problem names this device's member id.
func (s *Service) E2EEKeyJoinConfirm(ctx context.Context, id, label string) (E2EEKeyJoinResult, error) {
	result, memberID := E2EEKeyJoinResult{ID: id, Members: []E2EEMember{}}, ""
	err := s.flowStep(ctx, e2eeChangeTimeout, true, func(ctx context.Context) (err error) {
		if err := s.requireDesktop(); err != nil {
			return err
		}
		if s.keyJoin != nil && time.Now().After(s.keyJoin.expires) {
			s.dropKeyJoin()
		}
		join := s.keyJoin
		if join == nil || id == "" || join.id != id {
			if id != "" {
				memberID = s.takeLeftJoin(id)
			}
			return e2eeFail(E2EEReasonNoRequest)
		}
		defer func() {
			if problem := e2eeProblemOf(err); problem != nil && !problem.Reason.passing() {
				s.dropKeyJoin()
				memberID = s.takeLeftJoin(join.id)
			}
		}()
		var joined E2EEDevice
		if err := s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
			answer, pin, err := join.open(ctx, config, session, a)
			if err != nil {
				return err
			}
			if err := join.renew(answer.state); err != nil {
				return err
			}
			result.Members = membersOf(answer.state, join.device.ID())
			result.UnconfirmedIDs = s.unconfirmedJoins(join.e2eeTarget, answer.state)
			if answer.state.Has(join.device) {
				if !answer.state.Contains(join.shown) {
					return e2eeStopError(E2EEStateRollback)
				}
				joined = E2EEDevice{Keys: join.device, Pin: pin, Log: answer.log, ResetTokenHash: e2ee.ResetTokenHash(join.key.ResetToken())}
				return nil
			}
			if answer.state.Point() != join.shown {
				// Only a user who has seen the new list knows the new id.
				id, err := newApprovalID()
				if err != nil {
					return err
				}
				join.id, join.shown, result.ID = id, answer.state.Point(), id
				return e2eeFail(E2EEReasonMembersChanged)
			}
			if err := join.add(ctx, a, answer, deviceLabel(label)); err != nil {
				return err
			}
			return errHeadMismatch // read the account again: it lists this device now
		}); err != nil {
			return err
		}
		if err := s.installDevice(ctx, &join.e2eeTarget, joined); err != nil {
			return err
		}
		join.sent = false // it is settled
		s.dropKeyJoin()
		// The answer names what was left behind here, and from now on this device lists it.
		s.leftJoins = slices.DeleteFunc(s.leftJoins, func(left leftJoin) bool { return left.e2eeTarget == join.e2eeTarget })
		result.ID, result.Joined = "", true
		s.statusChanged(ctx)
		return nil
	})
	result.Problem, err = e2eeResult(err)
	if result.Problem != nil && memberID != "" {
		result.Problem.MemberID = memberID
	}
	return result, err
}

// add sends the log entry alone, without a manifest: this device has not checked the objects yet, so it signs nothing
// about them.
func (j *e2eeKeyJoin) add(ctx context.Context, a *encryptedAccount, answer *e2eeAnswer, label string) error {
	keys, err := answer.state.UnlockWithAccountKey(j.key)
	if err != nil {
		return cryptoFailed(err)
	}
	signer, err := j.key.Signer()
	if err != nil {
		return cryptoFailed(err)
	}
	change, err := answer.state.Add(signer, keys, j.device.Member(label), time.Now().UnixMilli())
	if errors.Is(err, e2ee.ErrTooManyMembers) {
		return e2eeFail(E2EEReasonTooManyDevices)
	}
	if err != nil {
		return cryptoFailed(err)
	}
	j.sent = true
	var response E2EECommitResponse
	return e2eePost(ctx, a.client, "commit", E2EECommitRequest{Protocol: E2EEProtocolVersion, Generation: answer.last.Generation, Log: [][]byte{change.Entry}}, &response)
}

// E2EEKeyJoinCancel forgets the typed key. When the answer to adding this device was lost, it reports
// E2EEReasonUnconfirmed with the member id: the account may list a device whose keys are gone now. Earlier ones, which
// E2EEKeyJoinResult.UnconfirmedIDs has named, stay for the next call.
func (s *Service) E2EEKeyJoinCancel(ctx context.Context) (*E2EEProblem, error) {
	return e2eeResult(s.flowStep(ctx, e2eePairStepTimeout, false, func(context.Context) error {
		s.dropKeyJoin()
		if last := len(s.leftJoins) - 1; last >= 0 {
			memberID := s.leftJoins[last].memberID
			s.leftJoins = s.leftJoins[:last]
			return approvalUnknown(memberID)
		}
		return nil
	}))
}

// E2EEResetPasswordRequest names the account by the saved link unless URL and Username are given. How to connect is saved
// with the new password.
type E2EEResetPasswordRequest struct {
	URL         string `json:"url,omitempty"`
	Username    string `json:"username,omitempty"`
	AccountKey  string `json:"accountKey"`
	NewPassword string `json:"newPassword"`
	// Insecure skips the check of the server's certificate. Without it the saved choice counts, but only for the address
	// it was made for.
	Insecure *bool `json:"insecure,omitempty"`
	// Proxy replaces the saved proxy, as in LinkPatch; without it the saved one is used.
	Proxy *LinkProxyPatch `json:"proxy,omitempty"`
}

type E2EEResetPasswordResult struct {
	// Reset is set once the server took the new password. With a Problem as well, the password is changed and only what
	// came after failed: the problem says what. Doing it again is not needed; signing in with the new password is.
	Reset bool `json:"reset"`
	// Link is the result of signing in again, as from sync_link_set: a second factor is still asked for.
	Link    *LinkResult  `json:"link,omitempty"`
	Problem *E2EEProblem `json:"problem,omitempty"`
}

// E2EEResetPassword sets a new sign-in password with the account key and signs in with it. Only a token derived from the
// key leaves the device; it opens no data. The server ends every session of the account. It refuses an unknown name, an
// ordinary account and a wrong key alike, so the answer tells no more than that. The key is not compared with what this
// device knows first: another device may have replaced it since.
func (s *Service) E2EEResetPassword(ctx context.Context, request E2EEResetPasswordRequest) (E2EEResetPasswordResult, error) {
	result := E2EEResetPasswordResult{}
	if err := s.requireDesktop(); err != nil {
		return result, err
	}
	request.URL, request.Username = linkURLWithScheme(request.URL), strings.TrimSpace(request.Username)
	patch := LinkPatch{Password: &request.NewPassword, Proxy: request.Proxy}
	err := func() error {
		key, err := parseTypedKey(request.AccountKey)
		if err != nil {
			return err
		}
		defer key.Wipe()
		if request.NewPassword == "" {
			return ipc.NewError(ipc.CodeBadParam, msg.T("The new password cannot be empty"))
		}
		// The new password has to be saved here afterwards, so find out first whether that is possible.
		if _, err := s.protectSettingSecret(ctx, "probe"); err != nil {
			return err
		}
		saved, err := s.readLinkSecret(ctx)
		if err != nil {
			if paused, _ := vaultPauseState(err); paused || request.URL == "" || request.Username == "" {
				return err
			}
			saved = linkSecret{}
		}
		if request.URL != "" {
			patch.URL = &request.URL
		}
		if request.Username != "" {
			patch.Username = &request.Username
		}
		link, err := patch.apply(saved)
		if err != nil {
			return err
		}
		if request.Insecure != nil {
			link.Insecure = *request.Insecure
		} else if !sameAddress(link.URL, saved.URL) {
			link.Insecure = false
		}
		// The address and the choice are saved together, also if the link changes meanwhile.
		patch.URL, patch.Username, patch.Insecure = &link.URL, &link.Username, &link.Insecure
		config := remoteConfigFromSecret(link)
		client, err := newRemoteClient(config)
		if err != nil {
			return err
		}
		status, rpcErr, err := client.request(ctx, http.MethodPost, "/auth/e2ee/reset", map[string]string{
			"username": config.Username, "reset_token": key.ResetToken(), "new_password": request.NewPassword}, nil)
		if err != nil {
			return err
		}
		switch {
		case status == http.StatusOK:
			return nil
		case missingRoute(status, rpcErr):
			return &e2eeReasonError{reason: E2EEReasonServerOutdated, cause: ipc.NewError(ipc.CodeForbidden, msg.T("This server does not support end-to-end encrypted accounts. Update NexTerm on the server."))}
		case status == http.StatusForbidden && rpcErr != nil:
			return &e2eeReasonError{reason: E2EEReasonWrongKey, cause: ipc.NewError(ipc.CodeForbidden, rpcErr.Message)}
		case status == http.StatusTooManyRequests:
			return &e2eeReasonError{reason: E2EEReasonTooManyRequests, cause: ipc.NewError(ipc.CodeForbidden, msg.T("Too many attempts; try again later"))}
		}
		return remoteAPIError(status, rpcErr)
	}()
	if err != nil {
		result.Problem, err = e2eeResult(err)
		return result, err
	}
	result.Reset = true
	link, err := s.linkSet(ctx, patch, true)
	if err == nil {
		result.Link = &link
		if link.Connect != "" || link.LastError == "" {
			return result, nil
		}
		result.Problem = passwordChanged(E2EEReasonSignInFailed, link.LastError)
		return result, nil
	}
	// An error would hide from the caller that the old password is gone.
	if result.Problem = e2eeProblemOf(err); result.Problem != nil {
		state := result.Problem.State
		result.Problem = passwordChanged(result.Problem.Reason, result.Problem.Message)
		result.Problem.State = state
		return result, nil
	}
	s.engine.logger.Warn("sign-in after a password reset failed", "error", err)
	result.Problem = passwordChanged(E2EEReasonSignInFailed, ipc.NormalizeError(err).Message)
	return result, nil
}

func sameAddress(a, b string) bool {
	first, err := normalizeBase(a)
	second, otherErr := normalizeBase(b)
	return err == nil && otherErr == nil && first == second
}

func passwordChanged(reason E2EEReason, cause string) *E2EEProblem {
	return &E2EEProblem{Reason: reason, Message: msg.Sprintf("The password was changed, but this device could not save it or sign in with it: %s", cause)}
}
