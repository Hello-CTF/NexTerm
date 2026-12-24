package sync

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	stdsync "sync"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// wireAliasPrefix starts the local id of an object whose real id is unknown because this device never opened it.
const wireAliasPrefix = "e2ee-wire:"

// errE2EEHistory marks a server state that does not continue the pinned one; classify finds out what it is.
var errE2EEHistory = errors.New("encrypted history does not continue the known one")

// encryptedAccount is the protocol of an end-to-end encrypted account. No data key exists for it: neither /auth/dek nor
// /sync/v2 may be used.
//
// The server is not trusted. verify follows the key log and the manifests from the pin and stores the new pin; list
// compares the complete list with that manifest; pull compares every blob with the list. Only then is anything applied.
// An answer for another version than the verified one is an ordinary race and starts the round again; an answer for the
// same version that does not match its signature stops sync.
type encryptedAccount struct {
	engine *Engine
	client *remoteClient
	userID string
	link   e2eeAccountLink
	// secret stands in for a data key where only a digest key is needed.
	secret []byte

	// mu guards what remote waits and status reads use while a round runs. Everything below it belongs to the holder
	// of engine.opMu.
	mu     stdsync.Mutex
	status E2EEState
	seen   e2eePosition
	shown  E2EEServerState
	// members names the verified key log of this device, for Status.EncryptionMembers.
	members string
	// barred is set while the server must not receive anything for this account; see e2eeRecords.bar.
	barred E2EEState

	// phase is this device's phase from the mark row.
	phase e2eePhase
	// linked is false while the mark does not name this link: the server only claims the user id until its log is verified.
	linked bool
	// excepted is set when the user separated the link from the account this device holds keys for.
	excepted bool
	// rejoining is set while E2EERejoin tries the kept keys: nothing is stored before everything is verified.
	rejoining  bool
	device     *e2eeDevice
	keys       *e2ee.Keyring
	generation int64
	// version is the manifest version on the server. It equals the pin's except while refill is set.
	version  int64
	manifest *e2ee.Manifest
	// refs is the verified list by wire id, nil when it has to be fetched.
	refs   map[string]e2eeRef
	maxSeq int64
	// refill is set while this device brings a restored server up to date after the user accepted it.
	refill *e2eeRefill
}

// maxRestoredLead bounds the signatures a commit makes to get past the version of a restored server.
const maxRestoredLead = 10_000

type e2eeRefill struct {
	log            [][]byte
	resetTokenHash string
	// removal is set when the log entries remove a device or an account key.
	removal bool
}

// openEncrypted returns the encrypted protocol for a signed-in account, or nil for an ordinary one. An account this
// device knows as encrypted never becomes ordinary because the server says so: it stays encrypted and barred.
func (e *Engine) openEncrypted(ctx context.Context, config RemoteConfig, client *remoteClient, userID string) (*encryptedAccount, error) {
	records, err := e.loadE2EERecords(ctx)
	if err != nil {
		return nil, err
	}
	encrypted := encryptedMode(client.accountMode())
	barred := records.bar(e2eeLink(config), userID, encrypted)
	if !encrypted && barred == "" {
		return nil, nil
	}
	if !e.native {
		return nil, account.ErrE2EEAccountBrowser
	}
	a := &encryptedAccount{engine: e, client: client, userID: userID, link: e2eeLink(config), secret: make([]byte, 32), excepted: records.excepted(e2eeLink(config), userID)}
	if _, err := rand.Read(a.secret); err != nil {
		return nil, err
	}
	if barred != "" {
		a.status, a.barred = barred, barred
		return a, nil
	}
	a.phase, a.linked, err = e.rememberEncrypted(ctx, records, config, userID)
	return a, err
}

// rememberEncrypted records that the server called the account encrypted, and returns its phase. linked is false when this
// device holds keys for the user id but does not know it at this link: only a verified log adds the link then.
func (e *Engine) rememberEncrypted(ctx context.Context, records *e2eeRecords, config RemoteConfig, userID string) (phase e2eePhase, linked bool, err error) {
	link := e2eeLink(config)
	if records.excepted(link, userID) {
		row, err := records.marks[userID].claimRow(link)
		if err == nil && row != "" {
			err = e.store.SettingSet(ctx, settingE2EEAccount+userID, row)
		}
		return e2eePhaseActive, false, err
	}
	if own := records.marks[userID]; own != nil && own.keys && (own.damaged || !own.names(link)) {
		return e2eePhaseActive, false, nil
	}
	phase = records.phase(link, userID)
	switch phase {
	case e2eePhasePrepared:
		phase = e2eePhaseClaimed
	case e2eePhaseCancelled:
		// The request landed after all, or the server says so: only a log with the keys of this device settles it.
		phase = e2eePhaseSwitching
	}
	rows, err := records.markRows(link, userID, phase)
	if err != nil {
		return phase, false, err
	}
	removed, err := records.replaceKeyless(link, userID, rows)
	if err != nil {
		return phase, false, err
	}
	return phase, true, e.store.SettingSetManyDelete(ctx, rows, removed...)
}

// adoptEncrypted makes a the current session. The one it replaces is wiped; the caller holds opMu.
func (e *Engine) adoptEncrypted(ctx context.Context, config RemoteConfig, a *encryptedAccount) *remoteSession {
	a.client.encrypted.Store(true)
	session := &remoteSession{key: remoteConfigKey(config), userID: a.userID, client: a.client,
		credentialHash: linkCredentialHash(config, a.secret), accountProtocol: a}
	e.sessionMu.Lock()
	if e.session != nil {
		e.session.wipe()
	}
	e.session = session
	e.sessionMu.Unlock()
	if session.blocked() == nil {
		e.persistSession(ctx, config, session)
		e.rememberAccount(ctx, session.key, session.userID)
	}
	return session
}

// replaceSession opens the cached session again under the records of this device, with the same server session. The
// caller asks for the session again because of the returned error.
func (e *Engine) replaceSession(ctx context.Context, config RemoteConfig, session *remoteSession) error {
	a, err := e.openEncrypted(ctx, config, session.client, session.userID)
	if err != nil {
		return err
	}
	if a != nil {
		e.adoptEncrypted(ctx, config, a)
	}
	return errSessionExpired
}

// encryptedMeanwhile handles the refusal an ordinary session gets once another device encrypted the account.
func (e *Engine) encryptedMeanwhile(ctx context.Context, config RemoteConfig, session *remoteSession, refusal error) error {
	var refused *ipc.Error
	if !errors.As(refusal, &refused) || refused.Code != ipc.CodeForbidden {
		return refusal
	}
	if _, err := session.client.me(ctx); err != nil || !encryptedMode(session.client.accountMode()) {
		return refusal
	}
	return e.replaceSession(ctx, config, session)
}

// blocked returns the error of a session whose server must not receive anything.
func (s *remoteSession) blocked() error {
	if a, ok := s.accountProtocol.(*encryptedAccount); ok {
		return a.barError()
	}
	return nil
}

func (a *encryptedAccount) barError() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.barred == "" {
		return nil
	}
	return e2eeStopError(a.barred)
}

func (a *encryptedAccount) state() E2EEState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

func (a *encryptedAccount) setState(state E2EEState) {
	a.mu.Lock()
	a.status = state
	a.mu.Unlock()
}

// noteMembers tells status reads which key log this device uses now.
func (a *encryptedAccount) noteMembers() {
	head := a.device.state.Point().Head
	a.mu.Lock()
	a.members = hex.EncodeToString(head[:])
	a.mu.Unlock()
}

func (a *encryptedAccount) knownMembers() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.members
}

// noted records the state an error stopped sync in and returns the error.
func (a *encryptedAccount) noted(err error) error {
	if state := e2eeStateOf(err); state != "" {
		a.setState(state)
	}
	return err
}

func (a *encryptedAccount) verify(ctx context.Context, config RemoteConfig, session *remoteSession) error {
	unsettled := a.barError() != nil || a.phase != e2eePhaseActive
	if err := a.refresh(ctx, config); err != nil {
		return a.noted(err)
	}
	if unsettled {
		a.engine.persistSession(ctx, config, session)
		a.engine.rememberAccount(ctx, session.key, session.userID)
	}
	return nil
}

// recheck asks a server that is barred again. It clears the bar when the server calls the account encrypted, and ends the
// session when it no longer fits what this device remembers.
func (a *encryptedAccount) recheck(ctx context.Context, config RemoteConfig) error {
	userID, err := a.client.me(ctx)
	if err != nil {
		return err
	}
	records, err := a.engine.loadE2EERecords(ctx)
	if err != nil {
		return err
	}
	encrypted := encryptedMode(a.client.accountMode())
	if barred := records.bar(e2eeLink(config), userID, encrypted); barred != "" {
		a.mu.Lock()
		a.barred = barred
		a.mu.Unlock()
		return e2eeStopError(barred)
	}
	if userID != a.userID || !encrypted {
		return errSessionExpired
	}
	if a.phase, a.linked, err = a.engine.rememberEncrypted(ctx, records, config, userID); err != nil {
		return err
	}
	a.mu.Lock()
	a.barred, a.status = "", ""
	a.mu.Unlock()
	return nil
}

func (a *encryptedAccount) refresh(ctx context.Context, config RemoteConfig) error {
	a.refs, a.manifest = nil, nil
	if a.device == nil && !a.excepted {
		device, err := a.engine.loadE2EEDevice(ctx, a.userID)
		if errors.Is(err, errE2EEKeysUnreadable) {
			if a.barError() != nil {
				if err := a.recheck(ctx, config); err != nil {
					return err
				}
			}
			return e2eeStopError(E2EEStateUnreadable)
		}
		if err != nil {
			return err
		}
		a.device, a.keys = device, nil
	}
	if a.device != nil && a.device.state != nil && a.device.state.Disabled() {
		return e2eeStopError(E2EEStateDisabled)
	}
	if a.barError() != nil {
		if err := a.recheck(ctx, config); err != nil {
			if e2eeStateOf(err) == E2EEStateDowngraded && a.device != nil {
				return a.proveDisabled(ctx, config, err)
			}
			return err
		}
	}
	if a.device == nil {
		return e2eeStopError(E2EEStateNeedsApproval)
	}

	known := a.device
	answer, err := a.fetchState(ctx, known.log, known.state, known.pin.Chain(), int64(known.pin.Version()))
	if err == nil && !pinInLog(known.pin, answer.state) {
		err = errE2EEHistory
	}
	if errors.Is(err, errE2EEHistory) {
		return a.classify(ctx)
	}
	if err != nil {
		return err
	}
	if err := a.checkMembership(ctx, answer); err != nil {
		return err
	}
	pin, manifest, err := answer.chain.Finish(answer.state)
	if errors.Is(err, e2ee.ErrUnsupported) {
		return e2eeNewerVersion()
	}
	if err != nil || manifest.Version != uint64(answer.last.ManifestVersion) {
		return a.classify(ctx)
	}
	if err := a.advance(ctx, answer, pin, manifest, false); err != nil {
		return err
	}
	return a.nameSession(ctx, answer.last.SessionID, answer.last.SessionMember)
}

// proveDisabled looks for the signed end of encryption when the server calls the account ordinary. The request holds
// nothing but counters. Without the proof the account stays encrypted and barred.
func (a *encryptedAccount) proveDisabled(ctx context.Context, config RemoteConfig, downgraded error) error {
	records, err := a.engine.loadE2EERecords(ctx)
	if err != nil {
		return err
	}
	if own := records.own(e2eeLink(config), a.userID); own == nil || !own.names(e2eeLink(config)) {
		return downgraded // the keys here belong to the account at another address
	}
	answer, err := a.fetchState(ctx, a.device.log, a.device.state, a.device.pin.Chain(), int64(a.device.pin.Version()))
	var refusal *e2eeRefusal
	if errors.As(err, &refusal) || errors.Is(err, errE2EEHistory) {
		return downgraded
	}
	if err != nil {
		return err
	}
	if err := a.checkMembership(ctx, answer); e2eeStateOf(err) == E2EEStateDisabled {
		return err
	}
	return downgraded
}

// save stores a step of this device and starts over from the stored state when something else changed it.
func (a *encryptedAccount) save(ctx context.Context, save e2eeSave) error {
	err := a.engine.saveE2EEDevice(ctx, a.userID, save)
	if errors.Is(err, errHeadMismatch) {
		a.device = nil
	}
	if errors.Is(err, errE2EEPinBackwards) {
		return e2eeStopError(E2EEStateRollback)
	}
	return err
}

// advance stores a verified server state as the new pin and uses it from now on.
func (a *encryptedAccount) advance(ctx context.Context, answer *e2eeAnswer, pin e2ee.Pin, manifest *e2ee.Manifest, accepted bool) error {
	known := a.device
	next := &e2eeDevice{device: known.device, pin: pin, resetTokenHash: known.resetTokenHash, log: answer.log, state: answer.state, savedPin: known.savedPin}
	keys := a.keys
	if keys == nil || known.state == nil || known.state.Point() != next.state.Point() {
		var err error
		if keys, err = next.state.Unlock(next.device); err != nil {
			return e2eeStopError(E2EEStateRollback)
		}
	}
	logChanged := known.state == nil || known.state.Point() != next.state.Point()
	if logChanged && replacedKeySince(known.pin, answer.log) {
		// Nobody signs the hash; it is taken only when a member replaced the key it belongs to.
		next.resetTokenHash = answer.last.ResetTokenHash
	}
	if logChanged || next.pin != known.pin || a.phase != e2eePhaseActive || !a.linked {
		step := e2eeSave{previous: known, next: next, log: logChanged, accepted: accepted}
		if a.phase != e2eePhaseActive || !a.linked {
			records, err := a.engine.loadE2EERecords(ctx)
			if err != nil {
				return err
			}
			if step.marks, err = records.markRows(a.link, a.userID, e2eePhaseActive); err != nil {
				return err
			}
		}
		if err := a.save(ctx, step); err != nil {
			return err
		}
		a.phase, a.linked = e2eePhaseActive, true
	}
	a.device, a.keys, a.manifest = next, keys, manifest
	a.noteMembers()
	a.generation, a.version, a.maxSeq = answer.last.Generation, answer.last.ManifestVersion, answer.last.MaxSeq
	return nil
}

// checkMembership handles a verified log that ends this device's part in the account.
func (a *encryptedAccount) checkMembership(ctx context.Context, answer *e2eeAnswer) error {
	if a.device.pin.CheckDisabled(answer.state) == nil {
		if a.rejoining {
			return e2eeStopError(E2EEStateDisabled) // the kept keys still serve another address, which may not know the entry
		}
		// The next encryption replaces the log on the server, so the proof is kept for the confirmation.
		proof := *a.device
		proof.log, proof.state = answer.log, answer.state
		if err := a.save(ctx, e2eeSave{previous: a.device, next: &proof, log: true}); err != nil {
			return err
		}
		a.device = &proof
		return e2eeStopError(E2EEStateDisabled)
	}
	if !answer.state.Has(a.device.device) {
		return e2eeStopError(E2EEStateRemoved)
	}
	return nil
}

// classify tells a server that was restored from a backup, or that shows an authentic state this device has not
// followed, from data nobody signed. It decides only which message the user gets: both stop sync.
func (a *encryptedAccount) classify(ctx context.Context) error {
	newest, err := a.fetchState(ctx, nil, nil, nil, math.MaxInt64)
	if errors.Is(err, errE2EEHistory) {
		return e2eeStopError(E2EEStateRollback)
	}
	if err != nil {
		return err
	}
	ahead := pinInLog(a.device.pin, newest.state)
	if ahead {
		if err := a.checkMembership(ctx, newest); err != nil {
			return err
		}
	}
	behind := a.device.state != nil && a.device.state.Contains(newest.state.Point())
	if _, err := newest.state.VerifyManifest(newest.manifest); err != nil {
		return e2eeStopError(E2EEStateRollback)
	}
	if a.phase == e2eePhaseClaimed && !ahead {
		// Another device turned encryption on first. The keys prepared here never belonged to the account.
		if err := a.engine.dropPrepared(ctx, a.link, a.userID); err != nil {
			return err
		}
		a.device, a.keys, a.phase = nil, nil, e2eePhaseActive
		return e2eeStopError(E2EEStateNeedsApproval)
	}
	if !ahead && !behind {
		if a.phase == e2eePhaseSwitching {
			// This device never saw the account encrypted, so another device may simply have been faster.
			return e2eeStopError(E2EEStateSwitchedElsewhere)
		}
		return e2eeStopError(E2EEStateRollback)
	}
	a.show(newest)
	return e2eeStopError(E2EEStateRestored)
}

// e2eeAnswer is the server's state after all pages. The log is valid in itself; the manifests are only chained.
type e2eeAnswer struct {
	log      [][]byte
	state    *e2ee.State
	chain    *e2ee.Chain
	manifest []byte
	// manifests are those the chain took, in order.
	manifests [][]byte
	last      E2EEStateResponse
}

// fetchState reads the log after the known entries and the manifests after version. The last page is one snapshot of
// the server that covers everything read before. Without a chain only the newest manifest is read.
func (a *encryptedAccount) fetchState(ctx context.Context, log [][]byte, state *e2ee.State, chain *e2ee.Chain, version int64) (*e2eeAnswer, error) {
	answer := &e2eeAnswer{log: slices.Clip(log), state: state, chain: chain}
	for page := 0; page < maxPullPages; page++ {
		var response E2EEStateResponse
		err := e2eePost(ctx, a.client, "state", E2EEStateRequest{Protocol: E2EEProtocolVersion,
			KnownLogLength: int64(len(answer.log)), KnownManifestVersion: version}, &response)
		if err != nil {
			return nil, a.refused(ctx, err)
		}
		ordinary := !encryptedMode(response.Mode)
		if page > 0 && response.Generation != answer.last.Generation {
			return nil, errHeadMismatch
		}
		answer.last = response
		a.saw(e2eePosition{Mode: response.Mode, Generation: response.Generation, LogLength: response.LogLength, ManifestVersion: response.ManifestVersion})
		progress := false
		for _, entry := range response.Log {
			var err error
			if answer.state == nil {
				answer.state, err = e2ee.OpenLog([][]byte{entry})
			} else {
				answer.state, err = answer.state.Append(entry)
			}
			if errors.Is(err, e2ee.ErrUnsupported) {
				return nil, e2eeNewerVersion()
			}
			if err != nil {
				return nil, errE2EEHistory
			}
			answer.log, progress = append(answer.log, entry), true
		}
		for _, manifest := range response.Manifests {
			if chain != nil {
				// A page without new manifests repeats the newest one.
				if answer.manifest != nil && manifest.Version <= version {
					continue
				}
				if err := chain.Add(manifest.Manifest); errors.Is(err, e2ee.ErrUnsupported) {
					return nil, e2eeNewerVersion()
				} else if err != nil {
					return nil, errE2EEHistory
				}
				if manifest.Version > version {
					version, progress = manifest.Version, true
				}
			}
			answer.manifest = manifest.Manifest
			if chain != nil {
				answer.manifests = append(answer.manifests, manifest.Manifest)
			}
		}
		if ordinary && !response.LogMore {
			// Only the signed entry that ends the log makes the account an ordinary one.
			if answer.state == nil || a.device == nil || a.device.pin.CheckDisabled(answer.state) != nil {
				return nil, e2eeStopError(E2EEStateDowngraded)
			}
			return answer, nil
		}
		complete := !response.LogMore && !response.ManifestsMore && int64(len(answer.log)) == response.LogLength &&
			(chain == nil || version == response.ManifestVersion)
		if complete && answer.state != nil && answer.manifest != nil {
			return answer, nil
		}
		if !progress || int64(len(answer.log)) > response.LogLength {
			return nil, errE2EEHistory
		}
	}
	return nil, errE2EEHistory
}

// refused finds out whether a refusal means that the server no longer treats the account as encrypted.
func (a *encryptedAccount) refused(ctx context.Context, err error) error {
	var refusal *e2eeRefusal
	if !errors.As(err, &refusal) {
		return err
	}
	if _, meErr := a.client.me(ctx); meErr != nil {
		return meErr
	}
	if !encryptedMode(a.client.accountMode()) {
		return e2eeStopError(E2EEStateDowngraded)
	}
	return err
}

// head names the verified state; it changes with every manifest, log entry and generation.
func (a *encryptedAccount) head() string {
	digest := sha256.Sum256(a.device.pin.Marshal())
	return fmt.Sprintf("e2ee:%d:%s", a.generation, hex.EncodeToString(digest[:16]))
}

func (a *encryptedAccount) revision() string { return a.head() }

func (a *encryptedAccount) wireID(id string) string {
	if wire, ok := strings.CutPrefix(id, wireAliasPrefix); ok {
		return wire
	}
	return a.keys.WireID(id)
}

func (a *encryptedAccount) listedID(id string) string { return wireAliasPrefix + a.wireID(id) }

func (a *encryptedAccount) list(ctx context.Context, knownHead string) (*IDsResponse, error) {
	head := a.head()
	if knownHead != "" && knownHead == head {
		a.setState(E2EEStateActive)
		return &IDsResponse{Head: head, MaxSeq: a.maxSeq, Unchanged: true}, nil
	}
	if err := a.loadRefs(ctx); err != nil {
		return nil, err
	}
	states, err := a.engine.syncStateMap(ctx, a.userID)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(states))
	for id := range states {
		if !strings.HasPrefix(id, wireAliasPrefix) {
			names[a.keys.WireID(id)] = id
		}
	}
	entries := make([]IDEntry, 0, len(a.refs))
	for wire, ref := range a.refs {
		entries = append(entries, IDEntry{ID: cmp.Or(names[wire], wireAliasPrefix+wire), Seq: ref.seq, BlobHash: hex.EncodeToString(ref.hash[:])})
	}
	slices.SortFunc(entries, func(x, y IDEntry) int { return cmp.Or(cmp.Compare(x.Seq, y.Seq), cmp.Compare(x.ID, y.ID)) })
	a.setState(E2EEStateActive)
	return &IDsResponse{Head: head, MaxSeq: a.maxSeq, Entries: entries}, nil
}

// loadRefs fetches the list of the verified version and compares it with the signed summary.
func (a *encryptedAccount) loadRefs(ctx context.Context) error {
	a.refs = nil
	var response E2EEIDsResponse
	if err := e2eePost(ctx, a.client, "ids", E2EEIDsRequest{Protocol: E2EEProtocolVersion, Generation: a.generation}, &response); err != nil {
		return a.noted(a.refused(ctx, err))
	}
	if response.Generation != a.generation || response.ManifestVersion != a.version {
		return errHeadMismatch
	}
	refs := make(map[string]e2eeRef, len(response.Entries))
	list := make([]e2ee.BlobRef, 0, len(response.Entries))
	for _, entry := range response.Entries {
		hash, err := hex.DecodeString(entry.BlobHash)
		if err != nil || len(hash) != 32 {
			return a.noted(e2eeStopError(E2EEStateRollback))
		}
		ref := e2eeRef{seq: entry.Seq, hash: [32]byte(hash)}
		refs[entry.ID] = ref
		list = append(list, e2ee.BlobRef{WireID: entry.ID, Hash: ref.hash})
	}
	if a.manifest.Check(list) != nil {
		return a.noted(e2eeStopError(E2EEStateRollback))
	}
	a.refs, a.maxSeq = refs, response.MaxSeq
	return nil
}

// pull fetches objects of the verified list. The caller's cursor does not matter here: a sequence number is the server's
// word, the list is signed.
func (a *encryptedAccount) pull(ctx context.Context, _ int64, ids []string, maxBytes int64) (*PullResponse, error) {
	result := &PullResponse{Protocol: ProtocolVersion, Head: a.head(), Objects: []WireObjectSeq{}, NextSeq: a.maxSeq, CursorDone: true}
	if len(ids) == 0 {
		return result, nil
	}
	if a.refs == nil {
		if err := a.loadRefs(ctx); err != nil {
			return nil, err
		}
	}
	requested := make(map[string]string, len(ids))
	wires := make([]string, 0, len(ids))
	for _, id := range ids {
		wire := a.wireID(id)
		if _, listed := a.refs[wire]; listed && requested[wire] == "" {
			requested[wire] = id
			wires = append(wires, wire)
		}
	}
	if len(wires) == 0 {
		return result, nil
	}
	var response E2EEPullResponse
	if err := e2eePost(ctx, a.client, "pull", E2EEPullRequest{Protocol: E2EEProtocolVersion, Generation: a.generation,
		SinceSeq: a.maxSeq, IDs: wires, MaxBytes: maxBytes}, &response); err != nil {
		return nil, a.noted(a.refused(ctx, err))
	}
	if response.Generation != a.generation || response.ManifestVersion != a.version {
		return nil, errHeadMismatch
	}
	// The whole page is compared before any of it is applied. The server always has room for one requested object.
	for _, object := range response.Objects {
		id, ref := requested[object.ID], a.refs[object.ID]
		if id == "" || e2ee.BlobHash(object.Blob) != ref.hash {
			return nil, a.noted(e2eeStopError(E2EEStateRollback))
		}
		delete(requested, object.ID)
		result.Objects = append(result.Objects, WireObjectSeq{ID: id, Seq: ref.seq, Blob: object.Blob})
	}
	if len(result.Objects) == 0 {
		return nil, a.noted(e2eeStopError(E2EEStateRollback))
	}
	return result, nil
}

func (a *encryptedAccount) push(ctx context.Context, knownHead string, objects []WireObject) (*PushResponse, error) {
	if knownHead != a.head() {
		return nil, errHeadMismatch
	}
	result := &PushResponse{Protocol: ProtocolVersion}
	for batch := range slices.Chunk(objects, maxPushObjects) {
		step := e2eeStep{}
		for _, object := range batch {
			step.objects = append(step.objects, WireObject{ID: a.wireID(object.ID), Blob: object.Blob})
		}
		response, err := a.commit(ctx, step)
		if err != nil {
			return nil, err
		}
		result.Applied += response.Applied
		result.Skipped += response.Skipped
	}
	result.Head = a.head()
	return result, nil
}

func (a *encryptedAccount) remove(ctx context.Context, knownHead, id, blobHash string) (*DeleteResponse, error) {
	if knownHead != a.head() {
		return nil, errHeadMismatch
	}
	if a.refs == nil {
		if err := a.loadRefs(ctx); err != nil {
			return nil, err
		}
	}
	wire := a.wireID(id)
	if ref, ok := a.refs[wire]; !ok || hex.EncodeToString(ref.hash[:]) != blobHash {
		return nil, errHeadMismatch
	}
	response, err := a.commit(ctx, e2eeStep{deletes: []string{wire}})
	if err != nil {
		return nil, err
	}
	return &DeleteResponse{Protocol: ProtocolVersion, Head: a.head(), Deleted: response.Deleted == 1}, nil
}

// e2eeStep is one signed change of the account. Ids are wire ids.
type e2eeStep struct {
	objects []WireObject
	deletes []string
	// before are the log entries that change builds on; the server takes all of them or none.
	before         [][]byte
	change         *e2ee.Change
	resetTokenHash string
	// posting is called right before the request leaves; from then on the server can have the change.
	posting func()
}

// commit signs the complete list after the step and sends both. The pin moves after the server accepted it. Nothing is
// lost when the process ends in between or the answer never arrives: the server's manifest then names the stored pin as
// its predecessor, so the next round follows it like any other change and finds its own objects unchanged.
func (a *encryptedAccount) commit(ctx context.Context, step e2eeStep) (*E2EECommitResponse, error) {
	if a.refs == nil {
		if err := a.loadRefs(ctx); err != nil {
			return nil, err
		}
	}
	refs := maps.Clone(a.refs)
	for _, object := range step.objects {
		refs[object.ID] = e2eeRef{seq: a.maxSeq, hash: e2ee.BlobHash(object.Blob)}
	}
	for _, id := range step.deletes {
		delete(refs, id)
	}
	list := make([]e2ee.BlobRef, 0, len(refs))
	for id, ref := range refs {
		list = append(list, e2ee.BlobRef{WireID: id, Hash: ref.hash})
	}
	next, keys := *a.device, a.keys
	request := E2EECommitRequest{Protocol: E2EEProtocolVersion, Generation: a.generation, Objects: step.objects, Deletes: step.deletes,
		ResetTokenHash: step.resetTokenHash}
	if a.refill != nil {
		request.Restore, request.Log = true, a.refill.log
		request.ResetTokenHash = cmp.Or(step.resetTokenHash, a.refill.resetTokenHash)
	}
	if step.change != nil {
		entries := append(slices.Clip(step.before), step.change.Entry)
		request.Log = append(slices.Clip(request.Log), entries...)
		next.state, next.log, keys = step.change.State, append(slices.Clip(next.log), entries...), step.change.Keys
		next.resetTokenHash = cmp.Or(step.resetTokenHash, next.resetTokenHash)
	}
	if a.refill != nil {
		// Other devices may have continued the backup past the version this device knows.
		if a.version-int64(next.pin.Version()) > maxRestoredLead {
			return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("The restored server was changed too often since the backup to be repaired from this device"))
		}
		for next.pin.Version() < uint64(a.version) {
			_, pin, err := next.state.SignManifest(next.device, &next.pin, nil)
			if err != nil {
				return nil, ipc.WrapError(ipc.CodeCrypto, msg.T("The change could not be signed with the encryption keys of this device"), err)
			}
			next.pin = pin
		}
	}
	var err error
	if request.Manifest, next.pin, err = next.state.SignManifest(next.device, &next.pin, list); err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.T("The change could not be signed with the encryption keys of this device"), err)
	}
	manifest, err := next.state.VerifyManifest(request.Manifest)
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.T("The change could not be signed with the encryption keys of this device"), err)
	}

	a.refs = nil // whatever happens next, the list is no longer known until the server confirmed the step
	if step.posting != nil {
		step.posting()
	}
	var response E2EECommitResponse
	if err := e2eePost(ctx, a.client, "commit", request, &response); err != nil {
		return nil, a.noted(a.refused(ctx, err))
	}
	if response.ManifestVersion != int64(next.pin.Version()) || response.LogLength != int64(next.state.Point().Length) {
		return nil, errHeadMismatch
	}
	if err := a.save(ctx, e2eeSave{previous: a.device, next: &next, log: step.change != nil || a.refill != nil}); err != nil {
		return nil, err
	}
	a.device, a.keys, a.manifest, a.refs, a.refill = &next, keys, manifest, refs, nil
	a.noteMembers()
	a.version, a.maxSeq = response.ManifestVersion, response.MaxSeq
	a.mu.Lock()
	a.seen.LogLength, a.seen.ManifestVersion = response.LogLength, response.ManifestVersion
	a.mu.Unlock()
	return &response, nil
}

func (a *encryptedAccount) saw(position e2eePosition) {
	a.mu.Lock()
	a.seen = position
	a.mu.Unlock()
}

func (p e2eePosition) String() string {
	return fmt.Sprintf("%d:%d:%d:%s", p.LogLength, p.ManifestVersion, p.Generation, p.Mode)
}

func (a *encryptedAccount) position(syncCursor) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.seen.String()
}

// wait also runs for a device without keys, which has to notice its approval. It sends only counters.
func (a *encryptedAccount) wait(ctx context.Context, known string) (string, bool, error) {
	if err := a.barError(); err != nil {
		return "", false, err
	}
	var seen e2eePosition
	// An unknown mode is empty and ends the scan early.
	_, _ = fmt.Sscanf(known, "%d:%d:%d:%s", &seen.LogLength, &seen.ManifestVersion, &seen.Generation, &seen.Mode)
	var response E2EEWaitResponse
	if err := e2eePost(ctx, a.client, "wait", E2EEWaitRequest{Protocol: E2EEProtocolVersion, KnownLogLength: seen.LogLength,
		KnownManifestVersion: seen.ManifestVersion, KnownMode: seen.Mode}, &response); err != nil {
		return "", false, err
	}
	current := e2eePosition{Mode: response.Mode, Generation: response.Generation, LogLength: response.LogLength, ManifestVersion: response.ManifestVersion}
	return current.String(), response.Changed || current != seen, nil
}

func (a *encryptedAccount) seal(id string, object localObject, _ bool) ([]byte, error) {
	kind, content := object.kind, object.plaintext
	if kind == KindTranscript {
		packed, err := packTranscriptPlaintext(content)
		if err != nil {
			return nil, err
		}
		if packed != nil {
			kind, content = wireKindTranscriptPack, packed
		}
	}
	_, blob, err := a.keys.Seal(e2ee.Object{Kind: kind, ID: id, Content: content})
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeCrypto, msg.Sprintf("Encryption error: %s", err.Error()), err)
	}
	return blob, nil
}

func (a *encryptedAccount) open(object WireObjectSeq) (openedObject, error) {
	failed := func(err error) (openedObject, error) {
		return openedObject{}, ipc.WrapError(ipc.CodeDecrypt, msg.T("Credential decryption failed (key mismatch or corrupted data)"), err)
	}
	inner, err := a.keys.Open(a.wireID(object.ID), object.Blob)
	if errors.Is(err, e2ee.ErrUnsupported) {
		return openedObject{id: object.ID, unknown: true}, nil
	}
	if err != nil {
		return failed(err)
	}
	if !validObjectID(inner.ID) || strings.HasPrefix(inner.ID, wireAliasPrefix) {
		return failed(e2ee.ErrMalformed)
	}
	opened := openedObject{id: inner.ID, kind: inner.Kind, plaintext: inner.Content}
	switch inner.Kind {
	case wireKindTranscriptPack:
		opened.kind = KindTranscript
		opened.plaintext, err = decompressPackedTranscript(inner.Content)
	case wireKindTranscriptGzip:
		opened.kind = KindTranscript
		opened.plaintext, err = decompressGzipPlaintext(inner.Content)
	default:
		opened.retired = slices.Contains(retiredKinds, inner.Kind)
		if _, known := lookupKind(inner.Kind); !known && !opened.retired {
			opened.unknown = true
		}
	}
	if err != nil {
		return failed(err)
	}
	return opened, nil
}

func (a *encryptedAccount) credentialKey() []byte { return a.secret }

func (a *encryptedAccount) persist(saved *persistedSession) {
	saved.E2EE, saved.CredentialKey = true, a.secret
}

func (a *encryptedAccount) wipe() { clear(a.secret) }
