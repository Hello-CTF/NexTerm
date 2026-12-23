package sync

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// maxCommitLogEntries bounds the signature checks of one commit; a longer log is uploaded in several.
	maxCommitLogEntries = 512
	e2eeBusyRetry       = 10 * time.Second
	e2eeWriteBatchRows  = 200
	// e2eeWriteBatchBytes keeps a statement under the smallest default packet limit of the databases (16 MiB).
	e2eeWriteBatchBytes = 4 << 20
	e2eeReadBatchRows   = 500
)

// errE2EEConflict marks a refusal that the client resolves by reading the server's state again.
var errE2EEConflict = errors.New("encrypted sync conflict")

func e2eeConflict() error {
	return ipc.WrapError(ipc.CodeForbidden, msg.T("The encrypted data on the server has changed. Sync again, then retry."), errE2EEConflict)
}

// e2eeInvalid refuses a request that no correct client sends. The reason is for developers and stays in English.
func e2eeInvalid(reason string) error {
	return &ipc.Error{Code: ipc.CodeBadParam, Message: msg.T("The encrypted sync request is invalid"), Detail: reason}
}

func e2eeUnsigned() error {
	return ipc.NewError(ipc.CodeForbidden, msg.T("The change is not signed by a device of this encrypted account, so nothing was saved."))
}

func e2eeDamaged(reason string) error {
	return &ipc.Error{Code: ipc.CodeInternal, Message: msg.T("The encrypted data of this account on the server is damaged"), Detail: reason}
}

func syncDBError(err error) error {
	var appErr *ipc.Error
	if err == nil || errors.As(err, &appErr) {
		return err
	}
	return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
}

// e2eeStore holds the sealed objects, the key log and the manifests of end-to-end encrypted accounts.
//
// Locking: every write locks the account's user_e2ee row with the first statement of its transaction. Under that lock
// plain reads see current data on every backend: MySQL and MariaDB take the REPEATABLE READ snapshot at the first plain
// read, which comes after the lock; PostgreSQL takes one per statement; SQLite has a single writer.
type e2eeStore struct {
	db  *gorm.DB
	q   *query.Query
	now func() time.Time

	// Page limits of state and pull. One item is always returned, even when it exceeds the byte limit alone.
	logPageEntries int
	logPageBytes   int64
	manifestPage   int
	pullPage       int
}

func newE2EEStore(db *gorm.DB) *e2eeStore {
	return &e2eeStore{db: db, q: store.NewQuery(db), now: time.Now,
		logPageEntries: 1024, logPageBytes: 16 << 20, manifestPage: 4096, pullPage: 4096}
}

func (o *e2eeStore) transaction(ctx context.Context, fn func(tx *gorm.DB) error, options ...*sql.TxOptions) error {
	deadline := time.Now().Add(e2eeBusyRetry)
	for {
		err := o.db.WithContext(ctx).Transaction(fn, options...)
		if !store.IsBusy(err) || time.Now().After(deadline) {
			return syncDBError(err)
		}
		select {
		case <-ctx.Done():
			return syncDBError(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// snapshot runs reads that must agree with each other. Read-only also keeps SQLite from taking the write lock.
func (o *e2eeStore) snapshot(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return o.transaction(ctx, fn, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}

// readable returns the state row of an account whose encrypted objects may be read.
func (o *e2eeStore) readable(ctx context.Context, tx *gorm.DB, userID string) (*store.UserE2EE, error) {
	return e2eeAvailable(store.QueryOn(o.db, tx, o.q.UserE2EE.WithContext(ctx)).Where(o.q.UserE2EE.UserID.Eq(userID)).First())
}

func e2eeAvailable(row *store.UserE2EE, err error) (*store.UserE2EE, error) {
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if err != nil || !account.StoredE2EEMode(row.Mode).Encrypted() {
		return nil, ipc.NewError(ipc.CodeForbidden, msg.T("This account is not end-to-end encrypted."))
	}
	if row.Mode != string(account.E2EEActive) && row.Mode != string(account.E2EEDisabling) {
		return nil, e2eeChanging() // a mode of a later version
	}
	return row, nil
}

// e2eeHistory is e2eeAvailable for the key log alone, which stays readable after encryption was turned off: a device that
// was away has to see the signed entry that says so. The mode of such an answer is ordinary.
func e2eeHistory(row *store.UserE2EE, err error) (*store.UserE2EE, error) {
	if err == nil && row.LogLength > 0 && !account.StoredE2EEMode(row.Mode).Encrypted() {
		past := *row
		past.Mode = string(account.E2EEOrdinary)
		return &past, nil
	}
	return e2eeAvailable(row, err)
}

func e2eeChanging() error {
	return ipc.NewError(ipc.CodeForbidden, msg.T("The end-to-end encryption of this account is being changed. Try again later, or cancel the change on any device."))
}

type e2eePosition struct {
	Mode            string
	Generation      int64
	LogLength       int64
	ManifestVersion int64
}

func (o *e2eeStore) position(ctx context.Context, userID string) (e2eePosition, error) {
	state := o.q.UserE2EE
	row, err := e2eeHistory(state.WithContext(ctx).
		Select(state.Mode, state.Generation, state.LogLength, state.ManifestVersion).Where(state.UserID.Eq(userID)).First())
	if err != nil {
		return e2eePosition{}, syncDBError(err)
	}
	return e2eePosition{Mode: row.Mode, Generation: row.Generation, LogLength: row.LogLength, ManifestVersion: row.ManifestVersion}, nil
}

type e2eeState struct {
	e2eePosition
	MaxSeq        int64
	ResetToken    string // the stored hash
	Log           [][]byte
	LogMore       bool
	Manifests     []E2EEManifest
	ManifestsMore bool
}

func (o *e2eeStore) state(ctx context.Context, userID string, knownLog, knownManifest int64) (out e2eeState, err error) {
	err = o.snapshot(ctx, func(tx *gorm.DB) error {
		row, err := e2eeHistory(store.QueryOn(o.db, tx, o.q.UserE2EE.WithContext(ctx)).Where(o.q.UserE2EE.UserID.Eq(userID)).First())
		if err != nil {
			return err
		}
		out = e2eeState{MaxSeq: row.MaxSeq, ResetToken: row.ResetTokenHash, Log: [][]byte{}, Manifests: []E2EEManifest{}, e2eePosition: e2eePosition{
			Mode: row.Mode, Generation: row.Generation, LogLength: row.LogLength, ManifestVersion: row.ManifestVersion}}
		if out.Log, out.LogMore, err = o.logPage(ctx, tx, userID, max(knownLog, 0)); err != nil {
			return err
		}
		if knownManifest >= row.ManifestVersion {
			if row.ManifestVersion > 0 {
				out.Manifests = append(out.Manifests, E2EEManifest{Version: row.ManifestVersion, Manifest: row.Manifest})
			}
			return nil
		}
		manifest := o.q.UserE2EEManifest
		rows, err := store.QueryOn(o.db, tx, manifest.WithContext(ctx)).
			Where(manifest.UserID.Eq(userID), manifest.Version.Gt(knownManifest)).Order(manifest.Version).Limit(o.manifestPage + 1).Find()
		if err != nil {
			return err
		}
		if out.ManifestsMore = len(rows) > o.manifestPage; out.ManifestsMore {
			rows = rows[:o.manifestPage]
		}
		for _, row := range rows {
			out.Manifests = append(out.Manifests, E2EEManifest{Version: row.Version, Manifest: row.Manifest})
		}
		return nil
	})
	return out, err
}

func (o *e2eeStore) logPage(ctx context.Context, tx *gorm.DB, userID string, after int64) (entries [][]byte, more bool, err error) {
	log := o.q.UserE2EELog
	var sizes []struct{ Idx, Size int64 }
	if err := store.QueryOn(o.db, tx, log.WithContext(ctx)).Where(log.UserID.Eq(userID), log.Idx.Gte(after)).
		Order(log.Idx).Limit(o.logPageEntries+1).UnderlyingDB().
		Select("idx, LENGTH(?) AS size", clause.Column{Name: "entry"}).Scan(&sizes).Error; err != nil {
		return nil, false, err
	}
	entries = [][]byte{}
	count, budget := 0, o.logPageBytes
	for _, entry := range sizes {
		if count == o.logPageEntries || (count > 0 && entry.Size > budget) {
			break
		}
		budget -= entry.Size
		count++
	}
	if count == 0 {
		return entries, false, nil
	}
	rows, err := store.QueryOn(o.db, tx, log.WithContext(ctx)).Select(log.Entry).
		Where(log.UserID.Eq(userID), log.Idx.Between(after, sizes[count-1].Idx)).Order(log.Idx).Find()
	if err != nil {
		return nil, false, err
	}
	for _, row := range rows {
		entries = append(entries, row.Entry)
	}
	return entries, count < len(sizes), nil
}

type e2eeRef struct {
	seq  int64
	hash [32]byte
}

// refs loads the ids and hashes of a generation, never the blobs.
func (o *e2eeStore) refs(ctx context.Context, tx *gorm.DB, userID string, generation int64) (map[string]e2eeRef, error) {
	object := o.q.UserE2EEObject
	rows, err := store.QueryOn(o.db, tx, object.WithContext(ctx)).Select(object.WireID, object.Seq, object.BlobHash).
		Where(object.UserID.Eq(userID), object.Generation.Eq(generation)).Find()
	if err != nil {
		return nil, err
	}
	refs := make(map[string]e2eeRef, len(rows))
	for _, row := range rows {
		if len(row.BlobHash) != 32 {
			return nil, e2eeDamaged("object hash")
		}
		refs[row.WireID] = e2eeRef{seq: row.Seq, hash: [32]byte(row.BlobHash)}
	}
	return refs, nil
}

func (o *e2eeStore) ids(ctx context.Context, userID string, generation int64) (refs map[string]e2eeRef, manifestVersion, maxSeq int64, err error) {
	err = o.snapshot(ctx, func(tx *gorm.DB) error {
		row, err := o.readable(ctx, tx, userID)
		if err != nil {
			return err
		}
		if row.Generation != generation {
			return e2eeConflict()
		}
		manifestVersion, maxSeq = row.ManifestVersion, row.MaxSeq
		refs, err = o.refs(ctx, tx, userID, generation)
		return err
	})
	return refs, manifestVersion, maxSeq, err
}

type e2eePull struct {
	Objects         []WireObjectSeq
	ManifestVersion int64
	MaxSeq          int64
	NextSeq         int64
	CursorDone      bool
}

// pull returns objects after a sequence number in order, then the listed ids, until the byte limit is reached. A listed
// id that is unknown or does not fit is left out, as in the ordinary protocol.
func (o *e2eeStore) pull(ctx context.Context, userID string, generation, sinceSeq int64, ids []string, maxBytes int64) (out e2eePull, err error) {
	if len(ids) > maxPullIDLookup {
		return out, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("More than %d objects were requested by ID", maxPullIDLookup))
	}
	if maxBytes <= 0 || maxBytes > maxPullWireBytes {
		maxBytes = maxPullWireBytes
	}
	type size struct {
		WireID string
		Seq    int64
		Size   int64
	}
	err = o.snapshot(ctx, func(tx *gorm.DB) error {
		row, err := o.readable(ctx, tx, userID)
		if err != nil {
			return err
		}
		if row.Generation != generation {
			return e2eeConflict()
		}
		out = e2eePull{Objects: []WireObjectSeq{}, ManifestVersion: row.ManifestVersion, MaxSeq: row.MaxSeq, NextSeq: row.MaxSeq, CursorDone: true}
		object := o.q.UserE2EEObject
		sizes := func(limit int, conditions *gorm.DB) (rows []size, err error) {
			err = conditions.Select("wire_id, seq, LENGTH(?) AS size", clause.Column{Name: "blob"}).Order("seq").Limit(limit).Scan(&rows).Error
			return rows, err
		}
		budget := maxBytes
		chosen := []size{}
		seen := map[string]bool{}
		take := func(row size) bool {
			cost := (row.Size+2)/3*4 + 256
			if len(chosen) > 0 && cost > budget {
				return false
			}
			budget -= cost
			chosen = append(chosen, row)
			seen[row.WireID] = true
			return true
		}
		rows, err := sizes(o.pullPage+1, store.QueryOn(o.db, tx, object.WithContext(ctx)).
			Where(object.UserID.Eq(userID), object.Generation.Eq(generation), object.Seq.Gt(sinceSeq)).UnderlyingDB())
		if err != nil {
			return err
		}
		for i, row := range rows {
			if i == o.pullPage || !take(row) {
				out.NextSeq, out.CursorDone = chosen[len(chosen)-1].Seq, false
				break
			}
		}
		for start := 0; start < len(ids); start += e2eeReadBatchRows {
			rows, err := sizes(e2eeReadBatchRows, store.QueryOn(o.db, tx, object.WithContext(ctx)).
				Where(object.UserID.Eq(userID), object.Generation.Eq(generation), object.WireID.In(ids[start:min(start+e2eeReadBatchRows, len(ids))]...)).UnderlyingDB())
			if err != nil {
				return err
			}
			for _, row := range rows {
				if !seen[row.WireID] {
					take(row)
				}
			}
		}
		for start := 0; start < len(chosen); start += e2eeReadBatchRows {
			batch := chosen[start:min(start+e2eeReadBatchRows, len(chosen))]
			wireIDs := make([]string, len(batch))
			for i, row := range batch {
				wireIDs[i] = row.WireID
			}
			rows, err := store.QueryOn(o.db, tx, object.WithContext(ctx)).Select(object.WireID, object.Blob).
				Where(object.UserID.Eq(userID), object.Generation.Eq(generation), object.WireID.In(wireIDs...)).Find()
			if err != nil {
				return err
			}
			blobs := make(map[string][]byte, len(rows))
			for _, row := range rows {
				blobs[row.WireID] = row.Blob
			}
			for _, row := range batch {
				out.Objects = append(out.Objects, WireObjectSeq{ID: row.WireID, Seq: row.Seq, Blob: blobs[row.WireID]})
			}
		}
		return nil
	})
	return out, err
}

type e2eeCommit struct {
	Generation     int64
	Log            [][]byte
	Manifest       []byte
	Objects        []WireObject
	Deletes        []string
	ResetTokenHash string
	Restore        bool
	// SessionID is the login session that sent the commit.
	SessionID string
}

type e2eeCommitResult struct {
	LogLength       int64
	ManifestVersion int64
	MaxSeq          int64
	Applied         int
	Skipped         int
	Deleted         int
	Membership      E2EEMembership
}

// e2eeChanges are the object changes of a request after the checks that need no database.
type e2eeChanges struct {
	objects []WireObject
	hashes  [][32]byte
	deletes []string
}

func validWireID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == 32 && hex.EncodeToString(raw) == id
}

func checkE2EEChanges(objects []WireObject, deletes []string) (*e2eeChanges, error) {
	if len(objects) > maxPushObjects || len(deletes) > maxPushObjects {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("A single push contains more than %d objects", maxPushObjects))
	}
	changes := &e2eeChanges{objects: objects, deletes: deletes, hashes: make([][32]byte, len(objects))}
	seen := make(map[string]bool, len(objects)+len(deletes))
	check := func(id string) error {
		if !validWireID(id) {
			return ipc.NewError(ipc.CodeBadParam, msg.T("The sync object ID is invalid"))
		}
		if seen[id] {
			return ipc.NewError(ipc.CodeBadParam, msg.T("The same push contains duplicate object IDs"))
		}
		seen[id] = true
		return nil
	}
	for i, object := range objects {
		if err := check(object.ID); err != nil {
			return nil, err
		}
		if len(object.Blob) == 0 || len(object.Blob) > maxSyncObjectBytes {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The sync object size exceeds the limit"))
		}
		changes.hashes[i] = e2ee.BlobHash(object.Blob)
	}
	for _, id := range deletes {
		if err := check(id); err != nil {
			return nil, err
		}
	}
	return changes, nil
}

// commit applies one signed step of an account: key log entries, objects and the manifest that covers the result. It
// checks everything before the first write.
func (o *e2eeStore) commit(ctx context.Context, userID string, request e2eeCommit) (result e2eeCommitResult, err error) {
	changes, err := checkE2EEChanges(request.Objects, request.Deletes)
	if err != nil {
		return result, err
	}
	switch {
	case len(request.Log) > maxCommitLogEntries:
		return result, e2eeInvalid("too many log entries")
	case len(request.Manifest) > e2ee.MaxManifestBytes:
		return result, e2eeInvalid("manifest too large")
	case len(request.Log) == 0 && len(request.Manifest) == 0:
		return result, e2eeInvalid("no log entry and no manifest")
	}
	err = o.transaction(ctx, func(tx *gorm.DB) error {
		state := o.q.UserE2EE
		row, err := e2eeAvailable(store.QueryOn(o.db, tx, state.WithContext(ctx)).
			Clauses(clause.Locking{Strength: "UPDATE"}).Where(state.UserID.Eq(userID)).First())
		if err != nil {
			return err
		}
		if row.Mode != string(account.E2EEActive) {
			return e2eeChanging()
		}
		if row.Generation != request.Generation {
			return e2eeConflict()
		}
		before, err := o.openLog(ctx, tx, row)
		if err != nil {
			return err
		}
		after, entries, replacedKey, err := appendE2EELog(before, request.Log)
		if err != nil {
			return err
		}
		if err := checkResetTokenHash(request.ResetTokenHash, row.ResetTokenHash, replacedKey); err != nil {
			return err
		}
		now := o.now().UnixMilli()
		update := map[string]any{"updated_at": now}
		result = e2eeCommitResult{LogLength: row.LogLength + int64(len(entries)), ManifestVersion: row.ManifestVersion, MaxSeq: row.MaxSeq}
		result.Membership = membershipChange(before, after, replacedKey)
		var plan *e2eePlan
		if len(request.Manifest) == 0 {
			if after.Epoch() != before.Epoch() || len(changes.objects)+len(changes.deletes) > 0 {
				return e2eeInvalid("manifest missing")
			}
		} else {
			manifest, err := nextManifest(row, after, request.Manifest, request.Restore)
			if err != nil {
				return err
			}
			for _, object := range changes.objects {
				if epoch, err := e2ee.ObjectEpoch(object.Blob); err != nil {
					return e2eeInvalid("object is not sealed")
				} else if epoch != after.Epoch() {
					return ipc.NewError(ipc.CodeBadParam, msg.T("An object was encrypted with an outdated key, so nothing was saved. Sync again, then retry."))
				}
			}
			if plan, err = o.plan(ctx, tx, userID, row.Generation, row.MaxSeq, changes, manifest); err != nil {
				return err
			}
			result.ManifestVersion, result.MaxSeq = int64(manifest.Version), plan.maxSeq
			result.Applied, result.Skipped, result.Deleted = len(plan.upserts), len(changes.objects)-len(plan.upserts), len(plan.deletes)
		}

		// Every check has passed; only writes follow.
		if len(entries) > 0 {
			for i := range entries {
				entries[i].UserID, entries[i].CreatedAt = userID, now
				if err := tx.Omit(clause.Associations).Create(&entries[i]).Error; err != nil {
					return err
				}
			}
			update["log_length"], update["log_head"] = result.LogLength, entries[len(entries)-1].EntryHash
		}
		if replacedKey {
			update["reset_token_hash"] = request.ResetTokenHash
		}
		if plan != nil {
			if err := tx.Omit(clause.Associations).Create(&store.UserE2EEManifest{
				UserID: userID, Version: result.ManifestVersion, Manifest: request.Manifest, CreatedAt: now}).Error; err != nil {
				return err
			}
			if err := o.write(ctx, tx, userID, row.Generation, plan); err != nil {
				return err
			}
			update["manifest"], update["manifest_version"], update["max_seq"] = request.Manifest, result.ManifestVersion, result.MaxSeq
		}
		if _, err = store.QueryOn(o.db, tx, state.WithContext(ctx)).Where(state.UserID.Eq(userID)).UpdateColumns(update); err != nil {
			return err
		}
		return o.settleSessions(ctx, tx, userID, request.SessionID, after, &result.Membership)
	})
	if err != nil {
		return e2eeCommitResult{}, err
	}
	return result, nil
}

func (o *e2eeStore) openLog(ctx context.Context, tx *gorm.DB, row *store.UserE2EE) (*e2ee.State, error) {
	log := o.q.UserE2EELog
	rows, err := store.QueryOn(o.db, tx, log.WithContext(ctx)).Select(log.Entry).Where(log.UserID.Eq(row.UserID)).Order(log.Idx).Find()
	if err != nil {
		return nil, err
	}
	entries := make([][]byte, len(rows))
	for i, entry := range rows {
		entries[i] = entry.Entry
	}
	state, err := e2ee.OpenLog(entries)
	if err != nil {
		return nil, e2eeDamaged(err.Error())
	}
	if point := state.Point(); int64(point.Length) != row.LogLength || !bytes.Equal(point.Head[:], row.LogHead) {
		return nil, e2eeDamaged("log head")
	}
	return state, nil
}

// appendE2EELog verifies the new entries. The caller fills in the owner and the time of the returned rows.
func appendE2EELog(state *e2ee.State, log [][]byte) (after *e2ee.State, rows []store.UserE2EELog, replacedKey bool, err error) {
	for i, data := range log {
		next, err := state.Append(data)
		switch {
		case errors.Is(err, e2ee.ErrInvalidLog) && i == 0 && !state.Follows(data):
			return nil, nil, false, e2eeConflict()
		case errors.Is(err, e2ee.ErrInvalidLog):
			return nil, nil, false, e2eeUnsigned()
		case err != nil:
			return nil, nil, false, e2eeInvalid(err.Error())
		case next.Disabled():
			return nil, nil, false, e2eeInvalid("encryption cannot be turned off with a commit")
		}
		replacedKey = replacedKey || next.LastAction() == e2ee.ActionReplaceKey
		point := next.Point()
		rows = append(rows, store.UserE2EELog{Idx: int64(point.Length) - 1, Entry: data, EntryHash: point.Head[:]})
		state = next
	}
	return state, rows, replacedKey, nil
}

func checkResetTokenHash(hash, stored string, replacedKey bool) error {
	switch {
	case !replacedKey && hash != "":
		return e2eeInvalid("reset token hash without a new account key")
	case replacedKey && !validWireID(hash): // the same form: a SHA-256 value in lowercase hex
		return e2eeInvalid("a new account key needs its reset token hash")
	case replacedKey && hash == stored:
		return e2eeInvalid("the reset token hash still belongs to the old account key")
	}
	return nil
}

// nextManifest verifies the manifest that replaces the stored one. The position is checked before the signature, so a
// device that lost a race against a removal is told to sync again instead of being refused.
func nextManifest(row *store.UserE2EE, state *e2ee.State, data []byte, restore bool) (*e2ee.Manifest, error) {
	chain, err := e2ee.ChainAfter(row.Manifest)
	if err != nil {
		return nil, e2eeDamaged("stored manifest: " + err.Error())
	}
	if !restore {
		switch err := chain.Add(data); {
		case errors.Is(err, e2ee.ErrRollback):
			return nil, e2eeConflict()
		case err != nil:
			return nil, e2eeInvalid("manifest: " + err.Error())
		}
	}
	manifest, err := state.VerifyManifest(data)
	switch {
	case errors.Is(err, e2ee.ErrInvalidManifest):
		return nil, e2eeUnsigned()
	case err != nil:
		return nil, e2eeInvalid("manifest: " + err.Error())
	case manifest.Version > math.MaxInt64-1:
		return nil, e2eeInvalid("manifest version")
	case int64(manifest.Version) <= row.ManifestVersion: // also the stored manifest again, which the chain accepts
		return nil, e2eeConflict()
	}
	if !restore {
		if _, _, err := chain.Finish(state); err != nil {
			return nil, e2eeDamaged("stored manifest: " + err.Error())
		}
	}
	return manifest, nil
}

// e2eePlan is a verified change of a generation's objects.
type e2eePlan struct {
	upserts []store.UserE2EEObject
	deletes []string
	maxSeq  int64
}

// plan computes the object list after the changes and compares it with the manifest. The caller holds the account's lock.
func (o *e2eeStore) plan(ctx context.Context, tx *gorm.DB, userID string, generation, maxSeq int64, changes *e2eeChanges, manifest *e2ee.Manifest) (*e2eePlan, error) {
	refs, err := o.refs(ctx, tx, userID, generation)
	if err != nil {
		return nil, err
	}
	plan := &e2eePlan{maxSeq: maxSeq}
	for i, object := range changes.objects {
		if existing, ok := refs[object.ID]; ok && existing.hash == changes.hashes[i] {
			continue
		}
		plan.maxSeq++
		refs[object.ID] = e2eeRef{seq: plan.maxSeq, hash: changes.hashes[i]}
		plan.upserts = append(plan.upserts, store.UserE2EEObject{UserID: userID, Generation: generation, WireID: object.ID,
			Seq: plan.maxSeq, Blob: object.Blob, BlobHash: changes.hashes[i][:]})
	}
	for _, id := range changes.deletes {
		if _, ok := refs[id]; ok {
			delete(refs, id)
			plan.deletes = append(plan.deletes, id)
		}
	}
	if len(refs) > maxIDListEntries {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("The number of sync objects exceeds the manifest limit"))
	}
	list := make([]e2ee.BlobRef, 0, len(refs))
	for id, ref := range refs {
		list = append(list, e2ee.BlobRef{WireID: id, Hash: ref.hash})
	}
	if err := manifest.Check(list); err != nil {
		return nil, ipc.WrapError(ipc.CodeForbidden, msg.T("The objects on the server differ from the signed list, so nothing was saved. Sync again, then retry."), errE2EEConflict)
	}
	return plan, nil
}

func (o *e2eeStore) write(ctx context.Context, tx *gorm.DB, userID string, generation int64, plan *e2eePlan) error {
	for start := 0; start < len(plan.upserts); {
		end, size := start, 0
		for end < len(plan.upserts) && end-start < e2eeWriteBatchRows && (end == start || size+len(plan.upserts[end].Blob) <= e2eeWriteBatchBytes) {
			size += len(plan.upserts[end].Blob)
			end++
		}
		if err := tx.Omit(clause.Associations).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "generation"}, {Name: "wire_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"seq", "blob", "blob_hash"}),
		}).Create(plan.upserts[start:end]).Error; err != nil {
			return err
		}
		start = end
	}
	object := o.q.UserE2EEObject
	for start := 0; start < len(plan.deletes); start += e2eeReadBatchRows {
		if _, err := store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Generation.Eq(generation),
			object.WireID.In(plan.deletes[start:min(start+e2eeReadBatchRows, len(plan.deletes))]...)).Delete(); err != nil {
			return err
		}
	}
	return nil
}
