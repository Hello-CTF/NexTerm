package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// What turning end-to-end encryption on and off have in common: a device of the account reads every object from the
// server, seals it for the other kind of account and uploads the copy beside the original. When nothing is missing it
// asks the server to switch, in one request. Until then nothing of the account changes, and a run can be stopped and
// started again at any point. The switch itself is E2EEBeginSwitch and the phases described there.

// settingE2EEOperation holds the operation this device runs, by user id.
const settingE2EEOperation = settingE2EEPrefix + "operation."

type e2eeOperation struct {
	// ID names the operation to the server.
	ID      string `json:"id"`
	Disable bool   `json:"disable,omitempty"`
	// Request is what this device last asked the server to do, without the password. Sending it again is safe.
	Request *E2EESwitchCommitRequest `json:"request,omitempty"`
	// Sent is set while the outcome of a request to turn encryption off is open.
	Sent *e2eeSentDisable `json:"sent,omitempty"`
	// Refused is the last such request that did not take effect as far as the server said. If it did after all, its
	// recovery key is the valid one, although the user may have been shown another one since.
	Refused *e2eeSentDisable `json:"refused,omitempty"`
	// KeyConfirmed is set when the user entered the account key of an attempt that was given up before.
	KeyConfirmed bool `json:"keyConfirmed,omitempty"`
}

func (e *Engine) loadE2EEOperation(ctx context.Context, userID string) (*e2eeOperation, error) {
	raw, found, err := e.store.SettingGet(ctx, settingE2EEOperation+userID)
	if err != nil || !found {
		return nil, err
	}
	operation := &e2eeOperation{}
	if json.Unmarshal([]byte(raw), operation) != nil || operation.ID == "" {
		return nil, nil // without it the switch is settled by the server's log or by the user
	}
	return operation, nil
}

func (e *Engine) saveE2EEOperation(ctx context.Context, userID string, operation *e2eeOperation) error {
	encoded, err := json.Marshal(operation)
	if err != nil {
		return err
	}
	return e.store.SettingSet(ctx, settingE2EEOperation+userID, string(encoded))
}

// E2EESwitchStep is what a run is doing.
type E2EESwitchStep string

const (
	E2EESwitchReading   E2EESwitchStep = "reading"
	E2EESwitchCopying   E2EESwitchStep = "copying"
	E2EESwitchSwitching E2EESwitchStep = "switching"
)

// E2EESwitchProgress counts objects. Total can grow while other devices keep syncing.
type E2EESwitchProgress struct {
	Disable bool           `json:"disable"`
	Step    E2EESwitchStep `json:"step"`
	Done    int            `json:"done"`
	Total   int            `json:"total"`
}

// e2eeSwitchRun is the run of this process; there is at most one.
type e2eeSwitchRun struct {
	mu       stdsync.Mutex
	progress atomic.Pointer[E2EESwitchProgress]
	cancel   atomic.Pointer[context.CancelFunc]
	// server is what the server said last; asking keeps the requests for it apart.
	server atomic.Pointer[e2eeServerSwitch]
	asking stdsync.Mutex
}

// switchRun runs fn as the only switch of this device. E2EESwitchStop ends its context.
func (s *Service) switchRun(ctx context.Context, fn func(ctx context.Context) error) error {
	if err := s.requireDesktop(); err != nil {
		return err
	}
	if !s.switching.mu.TryLock() {
		return e2eeFail(E2EEReasonSwitchRunning)
	}
	defer s.switching.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.switching.cancel.Store(&cancel)
	defer func() {
		s.switching.cancel.Store(nil)
		s.switching.progress.Store(nil)
		s.switching.server.Store(nil)
		s.statusChanged(context.WithoutCancel(ctx))
	}()
	err := fn(ctx)
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return e2eeFail(E2EEReasonCancelled)
	}
	return err
}

// stopSwitchRun ends a run and waits for it.
func (s *Service) stopSwitchRun(ctx context.Context) error {
	if cancel := s.switching.cancel.Load(); cancel != nil {
		(*cancel)()
	}
	if err := lockStep(ctx, &s.switching.mu); err != nil {
		return err
	}
	s.switching.mu.Unlock()
	return nil
}

// switchPost sends one request of a switch. An expected refusal comes back with its reason.
func switchPost(ctx context.Context, c *remoteClient, path string, request, response any) error {
	status, rpcErr, err := c.post(ctx, path, request, response, true)
	if err != nil {
		return err
	}
	switch {
	case status == http.StatusOK:
		return nil
	case status == http.StatusUnauthorized:
		return errSessionExpired
	}
	if rpcErr != nil {
		if detail, ok := rpcErr.Detail.(map[string]any); ok {
			reason, _ := detail["reason"].(string)
			if seconds, _ := detail["retry_after"].(float64); reason == string(E2EEReasonThrottled) {
				return e2eeThrottled(int(min(seconds, 1e6)))
			}
			if refused := e2eeFail(E2EEReason(reason)); reason != "" && refused.Error() != "" {
				return refused
			}
		}
	}
	if status == http.StatusNotFound || missingRoute(status, rpcErr) {
		return e2eeFail(E2EEReasonServerOutdated)
	}
	return remoteAPIError(status, rpcErr)
}

// E2EEUnreadable is an object on the server that would be lost: this device cannot open it, or it belongs to a feature
// that no longer exists, which Kind names then. BlobHash is part of the user's decision about it: an object that changed
// since is asked about again.
type E2EEUnreadable struct {
	ID       string `json:"id"`
	Kind     string `json:"kind,omitempty"`
	BlobHash string `json:"blobHash"`
	Bytes    int    `json:"bytes"`
	// TooLarge is set when the object can be read, but its copy would exceed the size limit of the server.
	TooLarge bool `json:"tooLarge,omitempty"`
}

func (u E2EEUnreadable) key() E2EEUnreadable { return E2EEUnreadable{ID: u.ID, BlobHash: u.BlobHash} }

// e2eeCopied is an object of the server that a copy accounts for.
type e2eeCopied struct {
	source string // the hash of the original
	id     string // the id of the original, as a request names it
	target string // the id of the copy; empty when the object was left out
	hash   [32]byte
	kind   string // empty when the object was left out
	// retired is set when it was left out as an object of a retired kind.
	retired bool
}

// e2eeCopy is the copy of an account in progress. It lives in memory only: a new run starts with an empty one.
type e2eeCopy struct {
	s       *Service
	place   e2eeTarget
	disable bool
	giveUp  []E2EEUnreadable
	copied  map[string]e2eeCopied // by the key of the original
	kinds   map[string]int
	unread  map[string]E2EEUnreadable
	// key is a name of the original that stays the same between listings.
	key func(session *remoteSession, listed string) string
	// convert seals a readable object for the other kind of account and proves that the copy opens to the same content.
	// It is nil for a check, which uploads nothing.
	convert func(id string, object localObject) (WireObject, error)
	upload  func(ctx context.Context, session *remoteSession, objects []WireObject, deletes []string) error
	// maxBlob is the largest object the server takes.
	maxBlob int
	// keepRetired gets the objects of retired kinds, if set. An object that changes meanwhile comes again.
	keepRetired func(openedObject)
}

// maxCopyPageBytes keeps one step small enough for a phone.
const maxCopyPageBytes = 16 << 20

// maxIdleCopyPages is how many pages in a row may leave the copy as far behind as before.
const maxIdleCopyPages = 20

// errCopyBehind: the account changed since the copy was brought up to date.
var errCopyBehind = errors.New("sync: the copy is behind the account")

// session runs fn on the verified account the copy belongs to.
func (c *e2eeCopy) session(ctx context.Context, fn func(config RemoteConfig, session *remoteSession) error) error {
	return c.s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		if err := c.place.check(config, session); err != nil {
			return err
		}
		if err := session.blocked(); err != nil {
			return err
		}
		if err := session.verify(ctx, config, session); err != nil {
			return err
		}
		if _, encrypted := session.accountProtocol.(*encryptedAccount); encrypted != c.disable {
			if c.disable {
				return e2eeFail(E2EEReasonNotEncrypted)
			}
			return e2eeFail(E2EEReasonAlreadyOn)
		}
		return fn(config, session)
	})
}

// behind compares the copy with a listing.
func (c *e2eeCopy) behind(session *remoteSession, listing *IDsResponse) (missing []IDEntry, gone []string) {
	listed := make(map[string]bool, len(listing.Entries))
	for _, entry := range listing.Entries {
		key := c.key(session, entry.ID)
		listed[key] = true
		if copied, ok := c.copied[key]; (!ok || copied.source != entry.BlobHash) && c.unread[key].BlobHash != entry.BlobHash {
			missing = append(missing, entry)
		}
	}
	for key := range c.copied {
		if !listed[key] {
			gone = append(gone, key)
		}
	}
	for key := range c.unread {
		if !listed[key] {
			gone = append(gone, key)
		}
	}
	return missing, gone
}

// catchUp copies what is missing, page by page. Other sync rounds run in between, so it lists again until nothing is
// missing. Objects that cannot be read are collected, not skipped. When other devices write faster than this one copies,
// it gives up with a conflict instead of running for ever.
func (c *e2eeCopy) catchUp(ctx context.Context) error {
	conflicts, least, idle := 0, math.MaxInt, 0
	for {
		more := false
		err := c.session(ctx, func(_ RemoteConfig, session *remoteSession) error {
			listing, err := session.list(ctx, "")
			if err != nil {
				return err
			}
			missing, gone := c.behind(session, listing)
			c.report(len(listing.Entries)-len(missing), len(listing.Entries))
			open := len(missing) + len(gone)
			if more = open > 0; !more {
				return nil
			}
			if idle++; open < least {
				least, idle = open, 0
			}
			if idle >= maxIdleCopyPages {
				return ipc.WrapError(ipc.CodeForbidden, msg.T("Too many sync conflicts; try again later"), errE2EEConflicts)
			}
			return c.page(ctx, session, listing, missing, gone)
		})
		if errors.Is(err, errHeadMismatch) || errors.Is(err, errCopyBehind) {
			// Every page that got through starts the count again.
			if conflicts++; conflicts >= maxSyncAttempts {
				return ipc.WrapError(ipc.CodeForbidden, msg.T("Too many sync conflicts; try again later"), errE2EEConflicts)
			}
			if err := sleepContext(ctx, conflictBackoff(conflicts)); err != nil {
				return err
			}
			continue
		}
		if err != nil || !more {
			return err
		}
		conflicts = 0
	}
}

func (c *e2eeCopy) report(done, total int) {
	step := E2EESwitchCopying
	if c.convert == nil {
		step = E2EESwitchReading
	}
	c.s.switching.progress.Store(&E2EESwitchProgress{Disable: c.disable, Step: step, Done: done, Total: total})
}

func (c *e2eeCopy) page(ctx context.Context, session *remoteSession, listing *IDsResponse, missing []IDEntry, gone []string) error {
	ids := []string{}
	for _, entry := range missing[:min(len(missing), maxPullIDLookup)] {
		ids = append(ids, entry.ID)
	}
	var objects []WireObjectSeq
	if len(ids) > 0 {
		answer, err := session.pull(ctx, listing.MaxSeq, ids, min(maxPullBytes, maxCopyPageBytes))
		if err != nil {
			return err
		}
		if objects = answer.Objects; len(objects) == 0 {
			return errCopyBehind // all of them changed or went away meanwhile
		}
	}
	type result struct {
		key    string
		copied *e2eeCopied
		unread E2EEUnreadable
	}
	results, uploads, deletes := []result{}, []WireObject{}, []string{}
	drop := func(key, unless string) {
		if copied, ok := c.copied[key]; ok && copied.target != "" && copied.target != unless {
			deletes = append(deletes, copied.target)
		}
	}
	for _, object := range objects {
		key, hash := c.key(session, object.ID), hashBlobHex(object.Blob)
		done := result{key: key, copied: &e2eeCopied{source: hash, id: object.ID}}
		if c.disable {
			done.copied.id = key
		}
		opened, err := session.open(object)
		retiredKind := ""
		if err == nil && opened.retired && !c.disable {
			if retiredKind = opened.kind; c.keepRetired != nil {
				c.keepRetired(opened)
			}
		}
		retired, tooLarge := retiredKind != "", false
		done.copied.retired = retired
		if err == nil && opened.kind == "" {
			err = e2ee.ErrUnsupported // authentic, but in a format of a newer version
		}
		if err == nil && !retired && c.convert != nil {
			var wire WireObject
			if wire, err = c.convert(opened.id, localObject{kind: opened.kind, plaintext: opened.plaintext}); err == nil {
				// Sealing adds padding, so an object near the limit can grow beyond it.
				if tooLarge = len(wire.Blob) > c.maxBlob; tooLarge {
					err = errCopyTooLarge
				} else {
					uploads, done.copied.target, done.copied.hash = append(uploads, wire), wire.ID, e2ee.BlobHash(wire.Blob)
				}
			}
		}
		switch unread := (E2EEUnreadable{ID: done.copied.id, BlobHash: hash, Kind: retiredKind, Bytes: len(object.Blob), TooLarge: tooLarge}); {
		case err == nil && !retired:
			done.copied.kind = opened.kind
		case !slices.ContainsFunc(c.giveUp, func(given E2EEUnreadable) bool { return given.key() == unread.key() }):
			done.copied, done.unread = nil, unread
		}
		target := ""
		if done.copied != nil {
			target = done.copied.target
		}
		drop(key, target)
		results = append(results, done)
	}
	for _, key := range gone {
		drop(key, "")
	}
	if c.upload != nil && len(uploads)+len(deletes) > 0 {
		for len(deletes) > maxPushObjects {
			if err := c.upload(ctx, session, nil, deletes[:maxPushObjects]); err != nil {
				return err
			}
			deletes = deletes[maxPushObjects:]
		}
		if err := c.upload(ctx, session, uploads, deletes); err != nil {
			return err
		}
	}
	for _, key := range gone {
		delete(c.copied, key)
		delete(c.unread, key)
	}
	for _, done := range results {
		delete(c.copied, done.key)
		delete(c.unread, done.key)
		if done.copied == nil {
			c.unread[done.key] = done.unread
			continue
		}
		c.copied[done.key] = *done.copied
	}
	return nil
}

func (c *e2eeCopy) unreadable() []E2EEUnreadable {
	list := []E2EEUnreadable{}
	for _, object := range c.unread {
		list = append(list, object)
	}
	slices.SortFunc(list, func(a, b E2EEUnreadable) int { return strings.Compare(a.ID, b.ID) })
	return list
}

// counts are the read objects by kind.
func (c *e2eeCopy) counts() map[string]int {
	kinds := map[string]int{}
	for _, copied := range c.copied {
		if copied.kind != "" {
			kinds[copied.kind]++
		}
	}
	return kinds
}

// leftOut counts the objects without a copy, and those of retired kinds among them.
func (c *e2eeCopy) leftOut() (all, retired int) {
	for _, copied := range c.copied {
		if copied.target == "" {
			all++
			if copied.retired {
				retired++
			}
		}
	}
	return all, retired
}

// result returns the ids of the originals without a copy, and the copies.
func (c *e2eeCopy) result() (leftOut []string, refs []e2ee.BlobRef) {
	for _, copied := range c.copied {
		if copied.target == "" {
			leftOut = append(leftOut, copied.id)
		} else {
			refs = append(refs, e2ee.BlobRef{WireID: copied.target, Hash: copied.hash})
		}
	}
	slices.Sort(leftOut)
	return leftOut, refs
}

func newE2EECopy(s *Service, place e2eeTarget) *e2eeCopy {
	return &e2eeCopy{s: s, place: place, maxBlob: maxSyncObjectBytes, copied: map[string]e2eeCopied{}, unread: map[string]E2EEUnreadable{},
		key: func(_ *remoteSession, listed string) string { return listed }}
}

var errCopyTooLarge = errors.New("sync: the sealed copy is too large")

var errCopyDiffers = errors.New("sync: the sealed copy does not open to the same content")

// sealedCopy seals an object under the keys of a new log and opens the result again.
func sealedCopy(keys *e2ee.Keyring) func(id string, object localObject) (WireObject, error) {
	codec := &encryptedAccount{keys: keys}
	return func(id string, object localObject) (WireObject, error) {
		blob, err := codec.seal(id, object, true)
		if err != nil {
			return WireObject{}, err
		}
		wire := keys.WireID(id)
		opened, err := codec.open(WireObjectSeq{ID: wireAliasPrefix + wire, Blob: blob})
		if err != nil {
			return WireObject{}, err
		}
		if opened.id != id || opened.kind != object.kind || !bytes.Equal(opened.plaintext, object.plaintext) {
			return WireObject{}, errCopyDiffers
		}
		return WireObject{ID: wire, Blob: blob}, nil
	}
}

func newOperationID() (string, error) { return newApprovalID() }

var switchRequestTimeout = 3 * time.Minute

// settleSwitch sends the switch request and finds out from the server's signed log what became of it. Only the log ends
// the phase; a refusal is returned as the reason why the user has to decide.
func (s *Service) settleSwitch(ctx context.Context, operation *e2eeOperation) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), switchRequestTimeout)
	defer cancel()
	var sent error
	if operation != nil && operation.Request != nil {
		sent = s.E2EESwitchRequest(ctx, e2eePathPrefix+e2eeSwitchCommitPath, operation.Request, &E2EESwitchCommitResponse{})
	}
	done, err := s.E2EEResumeSwitch(ctx)
	switch {
	case done:
		return s.finishEnable(ctx)
	case err != nil && leavesOpen(err):
		return switchUnconfirmed(false, err)
	case err != nil:
		return err
	case hasReason(sent, E2EEReasonSwitchMoved):
		if err := s.backToPrepared(ctx, operation); err != nil {
			return err
		}
		return sent
	case sent != nil && leavesOpen(sent):
		return switchUnconfirmed(false, sent)
	case sent != nil:
		return sent
	}
	return e2eeStopError(E2EEStateSwitching)
}

// finishEnable ends an operation whose result the server's log proves.
func (s *Service) finishEnable(ctx context.Context) error {
	err := s.withEncrypted(ctx, func(_ RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if a.phase != e2eePhaseActive {
			return nil
		}
		// Every object has a new hash. Without the old records the next round compares each one with its local copy.
		if err := s.engine.resetSyncProgress(ctx, session.userID); err != nil {
			return err
		}
		return s.store.SettingDelete(ctx, settingE2EEOperation+session.userID)
	})
	if err == nil {
		s.wake()
	}
	return err
}
