package sync

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// E2EEServerState describes the server in E2EEStateRestored, for the question to the user.
type E2EEServerState struct {
	// Token names exactly this key log, manifest and generation. E2EEAcceptRestored takes it back.
	Token                string `json:"token"`
	LogLength            int64  `json:"logLength"`
	ManifestVersion      int64  `json:"manifestVersion"`
	KnownLogLength       int64  `json:"knownLogLength"`
	KnownManifestVersion int64  `json:"knownManifestVersion"`
	// RemovalLost is set when the server lost the removal of a device or of an account key. Whoever was removed could
	// write to it since, so objects this device has not seen are not taken over without a second decision.
	RemovalLost bool `json:"removalLost"`
}

// E2EEUnknownChoice says what happens to the objects of a restored server that a removed device may have written.
type E2EEUnknownChoice string

const (
	E2EEUnknownAsk    E2EEUnknownChoice = ""
	E2EEUnknownAccept E2EEUnknownChoice = "accept"
	E2EEUnknownRemove E2EEUnknownChoice = "remove"
)

type E2EERestoreRequest struct {
	// Token is the one of the E2EEServerState the user saw.
	Token string `json:"token"`
	// Unknown decides about the objects of a former answer, which UnknownToken names.
	Unknown      E2EEUnknownChoice `json:"unknown,omitempty"`
	UnknownToken string            `json:"unknownToken,omitempty"`
}

// E2EEUnknownObjects are the objects of a restored server that this device has never seen and has no copy of.
type E2EEUnknownObjects struct {
	Token string `json:"token"`
	Count int    `json:"count"`
	// Kinds counts them by kind; "" stands for the ones that cannot be opened.
	Kinds map[string]int `json:"kinds"`
	// SwitchedOff counts the ones of kinds whose sync is switched off here. This device never keeps track of those, so
	// they may well be old data of the other devices.
	SwitchedOff int `json:"switchedOff"`
	// Objects lists at most maxUnknownListed of them.
	Objects []E2EEUnknownObject `json:"objects"`
}

type E2EEUnknownObject struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
	// SwitchedOff is set for a kind whose sync is switched off here.
	SwitchedOff bool `json:"switchedOff"`
}

type E2EERestoreResult struct {
	Report SyncReport `json:"report"`
	// Unknown is set when nothing was changed because the user has to decide about these objects first.
	Unknown *E2EEUnknownObjects `json:"unknown,omitempty"`
}

const maxUnknownListed = 200

// token names the state the answer shows. The manifest covers every object.
func (answer *e2eeAnswer) token() string {
	digest := sha256.New()
	point := answer.state.Point()
	_, _ = digest.Write(point.Tag[:])
	_ = binary.Write(digest, binary.BigEndian, []uint64{point.Length, uint64(answer.last.Generation)})
	_, _ = digest.Write(point.Head[:])
	_, _ = digest.Write(answer.manifest)
	return hex.EncodeToString(digest.Sum(nil))
}

// show keeps what the user has to decide about.
func (a *encryptedAccount) show(newest *e2eeAnswer) {
	shown := E2EEServerState{Token: newest.token(), LogLength: newest.last.LogLength, ManifestVersion: newest.last.ManifestVersion,
		KnownLogLength: int64(len(a.device.log)), KnownManifestVersion: int64(a.device.pin.Version())}
	if a.device.state != nil && a.device.state.Contains(newest.state.Point()) {
		shown.RemovalLost, _ = lostEntries(newest.state, a.device.log[len(newest.log):])
	}
	a.mu.Lock()
	a.shown = shown
	a.mu.Unlock()
}

// lostEntries looks through the log entries a restored server lost.
func lostEntries(state *e2ee.State, lost [][]byte) (removal, replacedKey bool) {
	for _, entry := range lost {
		next, err := state.Append(entry)
		if err != nil {
			return true, replacedKey
		}
		state = next
		replacedKey = replacedKey || state.LastAction() == e2ee.ActionReplaceKey
		removal = removal || replacedKey || state.LastAction() == e2ee.ActionRevoke
	}
	return removal, replacedKey
}

// restoredState returns what the interface shows in E2EEStateRestored.
func (a *encryptedAccount) restoredState() *E2EEServerState {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status != E2EEStateRestored || a.shown.Token == "" {
		return nil
	}
	shown := a.shown
	return &shown
}

// E2EEAcceptRestored continues with a server in the state E2EEStateRestored after the user confirmed it. request.Token
// comes from Status.EncryptionServer; the call is refused when the server shows something else by then. When the server
// is behind this device, everything it lost that this device has is uploaded again.
//
// If the server lost the removal of a device, objects this device has never seen are not applied: its own copies replace
// them, and for the ones it has no copy of it returns result.Unknown without having changed anything. The call goes on
// when it is repeated with a choice and the token of that answer.
func (s *Service) E2EEAcceptRestored(ctx context.Context, request E2EERestoreRequest) (result E2EERestoreResult, err error) {
	if !slices.Contains([]E2EEUnknownChoice{E2EEUnknownAsk, E2EEUnknownAccept, E2EEUnknownRemove}, request.Unknown) {
		return result, ipc.NewError(ipc.CodeBadParam, msg.T("Unknown choice for the objects of the restored server"))
	}
	repaired := false
	err = s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) (returnErr error) {
		result = E2EERestoreResult{}
		err := session.verify(ctx, config, session)
		if err == nil || e2eeStateOf(err) != E2EEStateRestored {
			repaired = err == nil // another device was faster
			return err
		}
		defer func() {
			if a.refill != nil || returnErr != nil {
				a.refill, a.device = nil, nil // read the stored state again
			}
		}()
		if err := a.adoptRestored(ctx, request.Token); err != nil {
			return a.noted(err)
		}
		compareAgain := func() error {
			cursor, err := s.engine.loadCursor(ctx, a.userID)
			if err != nil {
				return err
			}
			return s.engine.saveCursor(ctx, a.userID, syncCursor{Ignored: cursor.Ignored})
		}
		if a.refill != nil && a.refill.removal {
			unseen, err := s.unseenObjects(ctx, session, a)
			if err != nil {
				return err
			}
			if len(unseen.foreign) > 0 && (request.Unknown == E2EEUnknownAsk || request.UnknownToken != unseen.token(request.Token)) {
				result.Unknown, err = unseen.describe(ctx, a, request.Token)
				return err
			}
			if request.Unknown == E2EEUnknownAccept {
				unseen.foreign = nil
			}
			if err := compareAgain(); err != nil {
				return err
			}
			if drop := slices.Concat(unseen.replaced, unseen.foreign); len(drop) > 0 {
				if len(drop) > maxPushObjects {
					return ipc.NewError(ipc.CodeUnsupported, msg.T("The restored server holds too many objects that this device has never seen to be repaired from this device"))
				}
				// One commit takes all of them out of the signed list, so no crash leaves one there that a later round
				// would trust. The round below uploads this device's copies.
				if _, err := a.commit(ctx, e2eeStep{deletes: drop}); err != nil {
					return err
				}
			}
		}
		repaired = true
		if err := compareAgain(); err != nil {
			return err
		}
		if a.refill == nil {
			return nil
		}
		conflict, err := s.engine.syncOnce(applyingRemote(ctx), session, &result.Report)
		if conflict {
			return errHeadMismatch
		}
		if err == nil && a.refill != nil {
			_, err = a.commit(ctx, e2eeStep{}) // nothing to upload, but the server has to continue this device's history
		}
		return err
	})
	s.reloadAfterSync(ctx, result.Report)
	if err != nil || !repaired {
		return result, err
	}
	result.Report, err = s.Sync(ctx)
	return result, err
}

// adoptRestored prepares a round with a restored server. A server that is not behind the pin becomes the new pin at
// once. Otherwise the pin stays, the round verifies the server's list with the server's own manifest, and the first
// commit continues the pin. Devices that saw the same state as this one need no confirmation then, unless the server was
// already past that version and the commit had to skip some.
func (a *encryptedAccount) adoptRestored(ctx context.Context, token string) error {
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
	if newest.token() != token {
		a.show(newest)
		return e2eeStopError(E2EEStateRestored)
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
			return a.advance(ctx, newest, pin, manifest, true)
		}
	}
	next := *a.device
	if ahead {
		next.state, next.log = newest.state, newest.log
		if replacedKeySince(next.pin, newest.log) {
			next.resetTokenHash = newest.last.ResetTokenHash
		}
	} else if next.state == nil || !next.state.Contains(newest.state.Point()) {
		return e2eeStopError(E2EEStateRollback)
	}
	refill := &e2eeRefill{log: next.log[len(newest.log):]}
	if len(refill.log) > maxCommitLogEntries {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("The restored server is missing too many changes of the device list to be repaired from this device"))
	}
	var replacedKey bool
	if refill.removal, replacedKey = lostEntries(newest.state, refill.log); replacedKey {
		refill.resetTokenHash = next.resetTokenHash
	}
	if a.keys, err = next.state.Unlock(next.device); err != nil {
		return e2eeStopError(E2EEStateRollback)
	}
	a.device, a.manifest, a.refs, a.refill = &next, manifest, nil, refill
	a.noteMembers()
	a.generation, a.version, a.maxSeq = newest.last.Generation, newest.last.ManifestVersion, newest.last.MaxSeq
	return nil
}

// unseenObjects are the listed objects whose content this device has never seen, as wire ids.
type unseenObjects struct {
	// replaced have a copy on this device, foreign have none.
	replaced, foreign []string
	hashes            map[string][32]byte
	optIn             kindOptIn
}

func (s *Service) unseenObjects(ctx context.Context, session *remoteSession, a *encryptedAccount) (*unseenObjects, error) {
	if err := a.loadRefs(ctx); err != nil {
		return nil, err
	}
	states, err := s.engine.syncStateMap(ctx, a.userID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]string, len(states))
	for id, state := range states {
		seen[a.wireID(id)] = state.blobHash
	}
	optIn, err := s.engine.loadKindOptIn(ctx, a.userID)
	if err != nil {
		return nil, err
	}
	objects, err := s.engine.collectLocalObjects(ctx, &SyncReport{}, optIn, a.userID)
	if err != nil {
		return nil, err
	}
	local := make(map[string]bool, len(objects))
	for id := range objects {
		local[a.keys.WireID(id)] = true
	}
	unseen := &unseenObjects{hashes: map[string][32]byte{}, optIn: optIn}
	for wire, ref := range a.refs {
		if seen[wire] == hex.EncodeToString(ref.hash[:]) {
			continue
		}
		unseen.hashes[wire] = ref.hash
		if local[wire] {
			unseen.replaced = append(unseen.replaced, wire)
		} else {
			unseen.foreign = append(unseen.foreign, wire)
		}
	}
	slices.Sort(unseen.replaced)
	slices.Sort(unseen.foreign)
	return unseen, nil
}

// token binds a choice to the server state and to these objects.
func (u *unseenObjects) token(state string) string {
	digest := sha256.New()
	_, _ = digest.Write([]byte(state))
	for _, wire := range u.foreign {
		hash := u.hashes[wire]
		_, _ = digest.Write([]byte(wire))
		_, _ = digest.Write(hash[:])
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func (u *unseenObjects) describe(ctx context.Context, a *encryptedAccount, state string) (*E2EEUnknownObjects, error) {
	found := &E2EEUnknownObjects{Token: u.token(state), Count: len(u.foreign), Kinds: map[string]int{}, Objects: []E2EEUnknownObject{}}
	remaining := u.foreign
	for len(remaining) > 0 {
		page, err := a.pull(ctx, 0, listedAliases(remaining[:min(len(remaining), maxPullIDLookup)]), maxPullBytes)
		if err != nil {
			return nil, err
		}
		got := map[string]bool{}
		for _, object := range page.Objects {
			got[strings.TrimPrefix(object.ID, wireAliasPrefix)] = true
			entry := E2EEUnknownObject{ID: object.ID, Name: object.ID}
			if opened, err := a.open(object); err == nil {
				entry.ID, entry.Name, entry.Kind = opened.id, opened.id, opened.kind
				if !opened.unknown && !opened.retired {
					entry.Name = compareName(opened.id, opened.kind, opened.plaintext)
				}
				if entry.SwitchedOff = !opened.unknown && !opened.retired && !u.optIn.allowsRemote(opened.kind, opened.plaintext); entry.SwitchedOff {
					found.SwitchedOff++
				}
			}
			found.Kinds[entry.Kind]++
			found.Objects = append(found.Objects, entry)
		}
		remaining = slices.DeleteFunc(slices.Clone(remaining), func(wire string) bool { return got[wire] })
	}
	slices.SortFunc(found.Objects, func(x, y E2EEUnknownObject) int {
		return cmp.Or(cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.Name, y.Name), cmp.Compare(x.ID, y.ID))
	})
	found.Objects = found.Objects[:min(len(found.Objects), maxUnknownListed)]
	return found, nil
}

func listedAliases(wires []string) []string {
	ids := make([]string, 0, len(wires))
	for _, wire := range wires {
		ids = append(ids, wireAliasPrefix+wire)
	}
	return ids
}
