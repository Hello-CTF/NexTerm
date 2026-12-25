package sync

import (
	"context"
	"errors"
	"slices"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Turning end-to-end encryption on. A device of the account seals a copy of every ordinary object and uploads it beside
// the ordinary ones, into a generation of user_e2ee_object that nobody reads. The account stays ordinary and in use all
// the while. The switch is one transaction that compares the copy with the ordinary objects as they are at that moment,
// makes it the account's data and closes the ordinary store.
//
// State of user_e2ee:
//
//	(no row), off -- begin --> enabling -- switch --> active
//	enabling -- cancel, admin reset --> off
//	enabling, 7 days without a batch --> enabling without a staging generation; begin gives it a new one
//
// e2ee_disable_store.go has the way back.
//
// Lock order: user_e2ee, app_user, user_dek, user_sync_head. A push takes only the last of them.

// e2eeSwitchRefusal is the detail of an expected refusal, for the client to tell them apart.
type e2eeSwitchRefusal struct {
	Reason E2EEReason `json:"reason"`
	// RetryAfter is the number of seconds to wait after E2EEReasonThrottled.
	RetryAfter int `json:"retry_after,omitempty"`
}

// switchRefused is the server's side of e2eeFail: the reason travels as the detail of the error.
func switchRefused(reason E2EEReason) error {
	known := ipc.NormalizeError(errors.Unwrap(e2eeFail(reason)))
	return &ipc.Error{Code: known.Code, Message: known.Message, Detail: e2eeSwitchRefusal{Reason: reason}}
}

// SwitchThrottled refuses a password or code for the given number of seconds; 0 means that the time is not known.
func SwitchThrottled(seconds int) error {
	refused := e2eeThrottled(E2EEReasonThrottled, seconds)
	return &ipc.Error{Code: refused.cause.Code, Message: refused.cause.Message, Detail: e2eeSwitchRefusal{E2EEReasonThrottled, refused.retryAfter}}
}

type e2eeSwitchStatus struct {
	Mode       account.E2EEMode // ordinary, enabling, active or disabling
	Operation  string
	Generation int64 // where the objects of the running operation go
	Staged     int64
	Sources    int64
	// Unexpected counts ordinary objects that arrived after the account was encrypted.
	Unexpected int64
	UpdatedAt  int64
}

func (o *e2eeStore) switchRow(ctx context.Context, tx *gorm.DB, userID string) (*store.UserE2EE, account.E2EEMode, error) {
	state := o.q.UserE2EE
	row, err := store.QueryOn(o.db, tx, state.WithContext(ctx)).Clauses(clause.Locking{Strength: "UPDATE"}).Where(state.UserID.Eq(userID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, account.E2EEOrdinary, nil
	}
	if err != nil {
		return nil, "", err
	}
	return row, account.StoredE2EEMode(row.Mode), nil
}

// usableAccount locks the account after its user_e2ee row and refuses one that may not be changed now.
func (o *e2eeStore) usableAccount(ctx context.Context, tx *gorm.DB, userID string) (*store.AppUser, error) {
	user := o.q.AppUser
	row, err := store.QueryOn(o.db, tx, user.WithContext(ctx)).Clauses(clause.Locking{Strength: "UPDATE"}).Where(user.ID.Eq(userID)).First()
	if err != nil {
		return nil, err
	}
	if row.State != string(account.StateActive) || row.MustChangePassword || row.DeletingAt != nil {
		return nil, switchRefused(E2EEReasonPasswordReset)
	}
	return row, nil
}

func (o *e2eeStore) updateRow(ctx context.Context, tx *gorm.DB, userID string, columns map[string]any) error {
	columns["updated_at"] = o.now().UnixMilli()
	state := o.q.UserE2EE
	_, err := store.QueryOn(o.db, tx, state.WithContext(ctx)).Where(state.UserID.Eq(userID)).UpdateColumns(columns)
	return err
}

// ordinaryCount counts the objects the ordinary store holds; a deleted one leaves an empty blob.
func (o *e2eeStore) ordinaryCount(ctx context.Context, tx *gorm.DB, userID string) (int64, error) {
	object := o.q.UserSyncObject
	return store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Blob.Neq([]byte{})).Count()
}

func (o *e2eeStore) sealedCount(ctx context.Context, tx *gorm.DB, userID string, generation int64) (int64, error) {
	object := o.q.UserE2EEObject
	return store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Generation.Eq(generation)).Count()
}

func (o *e2eeStore) ordinaryMaxSeq(ctx context.Context, tx *gorm.DB, userID string) (seq int64, err error) {
	object := o.q.UserSyncObject
	err = store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID)).UnderlyingDB().Select("COALESCE(MAX(seq), 0)").Scan(&seq).Error
	return seq, err
}

func (o *e2eeStore) switchStatus(ctx context.Context, userID string) (out e2eeSwitchStatus, err error) {
	err = o.snapshot(ctx, func(tx *gorm.DB) error {
		out = e2eeSwitchStatus{Mode: account.E2EEOrdinary}
		state := o.q.UserE2EE
		row, err := store.QueryOn(o.db, tx, state.WithContext(ctx)).Where(state.UserID.Eq(userID)).First()
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil {
			out = e2eeSwitchStatus{Mode: account.StoredE2EEMode(row.Mode), Operation: row.OperationID, Generation: row.StagingGeneration, UpdatedAt: row.UpdatedAt}
		}
		switch out.Mode {
		case account.E2EEOrdinary, account.E2EEEnabling:
			if out.Sources, err = o.ordinaryCount(ctx, tx, userID); err == nil && out.Mode == account.E2EEEnabling {
				out.Staged, err = o.sealedCount(ctx, tx, userID, out.Generation)
			}
		case account.E2EEActive:
			out.Unexpected, err = o.unexpected(ctx, tx, row)
		case account.E2EEDisabling:
			if out.Sources, err = o.sealedCount(ctx, tx, userID, row.Generation); err == nil {
				if out.Unexpected, err = o.unexpected(ctx, tx, row); err == nil {
					out.Staged, err = o.ordinaryCount(ctx, tx, userID)
					out.Staged -= out.Unexpected
				}
			}
		default:
			return nil
		}
		return err
	})
	return out, err
}

// unexpected counts the ordinary objects of an encrypted account that neither wait for a cleanup nor belong to the copy of
// a running attempt to turn encryption off. A server that ran an older version for a while can hold some. That version
// numbers an object after the newest one it finds, so in an emptied table it starts again at 1.
func (o *e2eeStore) unexpected(ctx context.Context, tx *gorm.DB, row *store.UserE2EE) (int64, error) {
	object := o.q.UserSyncObject
	all := store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(row.UserID))
	switch {
	case row.Mode == string(account.E2EEDisabling):
		all = all.Where(o.q.UserSyncObject.WithContext(ctx).Where(object.Seq.Lte(row.CleanupSeq)).Or(object.Seq.Gt(row.MaxSeq)))
	case row.CleanupState == store.E2EECleanupOrdinaryObjects:
		all = all.Where(object.Seq.Gt(row.CleanupSeq))
	}
	return all.Count()
}

// beginEnable names a fresh generation in user_e2ee before anything is stored in it. The same operation gets its
// generation again, or a new one when housekeeping dropped it.
func (o *e2eeStore) beginEnable(ctx context.Context, userID, operation string) (generation int64, err error) {
	err = o.transaction(ctx, func(tx *gorm.DB) error {
		now := o.now().UnixMilli()
		// The row exists before it is locked: without one, two attempts would not see each other.
		if err := tx.Omit(clause.Associations).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, DoNothing: true}).
			Create(&store.UserE2EE{UserID: userID, Mode: account.StoredE2EEOff, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
			return err
		}
		row, mode, err := o.switchRow(ctx, tx, userID)
		switch {
		case err != nil:
			return err
		case row == nil:
			return switchRefused(E2EEReasonSwitchExpired)
		case mode.Encrypted():
			return switchRefused(E2EEReasonAlreadyOn)
		case mode == account.E2EEEnabling && row.OperationID != operation:
			return switchRefused(E2EEReasonSwitchBusy)
		}
		if _, err := o.usableAccount(ctx, tx, userID); err != nil {
			return err
		}
		if generation = row.StagingGeneration; mode != account.E2EEEnabling || generation == 0 {
			if generation, err = o.freshGeneration(ctx, tx, row); err != nil {
				return err
			}
		}
		return o.updateRow(ctx, tx, userID, map[string]any{"mode": string(account.E2EEEnabling), "operation_id": operation, "staging_generation": generation})
	})
	return generation, err
}

// freshGeneration is a number that no object has. Objects of an abandoned attempt may still wait for housekeeping.
func (o *e2eeStore) freshGeneration(ctx context.Context, tx *gorm.DB, row *store.UserE2EE) (int64, error) {
	object := o.q.UserE2EEObject
	var used int64
	err := store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(row.UserID)).UnderlyingDB().
		Select("COALESCE(MAX(generation), 0)").Scan(&used).Error
	return max(used, row.Generation, row.StagingGeneration) + 1, err
}

// restartStaging gives a running operation an empty generation. An app that was closed in between no longer knows what it
// staged, and a commit of the earlier run is refused from here on.
func (o *e2eeStore) restartStaging(ctx context.Context, userID, operation string) (generation int64, err error) {
	replaced := int64(0)
	err = o.transaction(ctx, func(tx *gorm.DB) error {
		replaced = 0
		row, mode, err := o.running(ctx, tx, userID, operation)
		if err != nil {
			return err
		}
		if mode == account.E2EEDisabling {
			generation, err = o.restartPlain(ctx, tx, row)
			return err
		}
		if row.StagingGeneration == 0 {
			return switchRefused(E2EEReasonSwitchExpired)
		}
		if generation, err = o.freshGeneration(ctx, tx, row); err != nil {
			return err
		}
		replaced = row.StagingGeneration
		return o.updateRow(ctx, tx, userID, map[string]any{"staging_generation": generation})
	})
	if err == nil && replaced != 0 {
		err = o.dropGeneration(ctx, userID, replaced)
	}
	return generation, err
}

// running returns the locked row of an operation that takes objects now.
func (o *e2eeStore) running(ctx context.Context, tx *gorm.DB, userID, operation string) (*store.UserE2EE, account.E2EEMode, error) {
	row, mode, err := o.switchRow(ctx, tx, userID)
	if err != nil {
		return nil, "", err
	}
	if row == nil || operation == "" || row.OperationID != operation || mode != account.E2EEEnabling && mode != account.E2EEDisabling {
		return nil, "", switchRefused(E2EEReasonSwitchExpired)
	}
	return row, mode, nil
}

// stage stores a batch of the copy, whichever way the running operation goes.
func (o *e2eeStore) stage(ctx context.Context, userID, operation string, generation int64, objects []WireObject, deletes []string) error {
	return o.transaction(ctx, func(tx *gorm.DB) error {
		row, mode, err := o.running(ctx, tx, userID, operation)
		if err != nil {
			return err
		}
		if row.StagingGeneration == 0 || row.StagingGeneration != generation {
			return switchRefused(E2EEReasonSwitchExpired)
		}
		if mode == account.E2EEDisabling {
			return o.stagePlain(ctx, tx, row, objects, deletes)
		}
		return o.stageSealed(ctx, tx, row, objects, deletes)
	})
}

// stageSealed sets updated_at, which keeps housekeeping away from the generation.
func (o *e2eeStore) stageSealed(ctx context.Context, tx *gorm.DB, row *store.UserE2EE, objects []WireObject, deletes []string) error {
	changes, err := checkE2EEChanges(objects, deletes)
	if err != nil {
		return err
	}
	for _, object := range objects {
		// A new log always starts with epoch 1.
		if epoch, err := e2ee.ObjectEpoch(object.Blob); err != nil || epoch != 1 {
			return e2eeInvalid("object is not sealed for a new log")
		}
	}
	plan := &e2eePlan{maxSeq: row.MaxSeq, deletes: deletes}
	for i, object := range objects {
		plan.maxSeq++
		plan.upserts = append(plan.upserts, store.UserE2EEObject{UserID: row.UserID, Generation: row.StagingGeneration, WireID: object.ID,
			Seq: plan.maxSeq, Blob: object.Blob, BlobHash: changes.hashes[i][:]})
	}
	if err := o.write(ctx, tx, row.UserID, row.StagingGeneration, plan); err != nil {
		return err
	}
	return o.updateRow(ctx, tx, row.UserID, map[string]any{"max_seq": plan.maxSeq})
}

type e2eeEnable struct {
	Operation  string
	Generation int64
	// KnownHead is the head of the ordinary store that the sealed copy was made from.
	KnownHead string
	// Skipped are the ordinary objects the copy leaves out: those the user gave up and those of kinds nobody reads.
	Skipped        []string
	Entry          []byte
	Manifest       []byte
	ResetTokenHash string
	SessionID      string
}

type e2eeSwitched struct {
	// Repeated is set when the operation had been switched before; nothing was changed then.
	Repeated bool
	// Ended are the sessions this switch revoked.
	Ended []string
	// Tokens and Links count the revoked MCP tokens and live preview links.
	Tokens, Links int64
	Objects       int64
}

func (o *e2eeStore) sameEntry(ctx context.Context, tx *gorm.DB, userID string, entry []byte, length int64) (bool, error) {
	log := o.q.UserE2EELog
	row, err := store.QueryOn(o.db, tx, log.WithContext(ctx)).Select(log.Entry).Where(log.UserID.Eq(userID), log.Idx.Eq(length-1)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil && slices.Equal(row.Entry, entry), err
}

// checkEnable verifies what the request proves by itself.
func checkEnable(request e2eeEnable) (*e2ee.State, *e2ee.Manifest, error) {
	created, err := e2ee.OpenLog([][]byte{request.Entry})
	if err != nil {
		return nil, nil, e2eeInvalid("log: " + err.Error())
	}
	manifest, err := created.VerifyManifest(request.Manifest)
	switch {
	case err != nil:
		return nil, nil, e2eeInvalid("manifest: " + err.Error())
	case manifest.Version != 1 || created.Epoch() != 1 || len(created.Members()) != 1:
		return nil, nil, e2eeInvalid("not a first state")
	case !validWireID(request.ResetTokenHash):
		return nil, nil, e2eeInvalid("reset token hash")
	case len(request.Skipped) > maxIDListEntries:
		return nil, nil, e2eeInvalid("too many skipped objects")
	}
	return created, manifest, nil
}

// enable is the switch. Every check comes before the first change of the account.
func (o *e2eeStore) enable(ctx context.Context, userID string, request e2eeEnable) (result e2eeSwitched, err error) {
	created, manifest, err := checkEnable(request)
	if err != nil {
		return result, err
	}
	err = o.transaction(ctx, func(tx *gorm.DB) error {
		result = e2eeSwitched{}
		row, mode, err := o.switchRow(ctx, tx, userID)
		if err != nil {
			return err
		}
		if row != nil && mode.Encrypted() && request.Operation != "" && row.OperationID == request.Operation {
			// The answer to the first request was lost.
			if result.Repeated, err = o.sameEntry(ctx, tx, userID, request.Entry, 1); err != nil || result.Repeated {
				return err
			}
		}
		if mode.Encrypted() {
			return switchRefused(E2EEReasonAlreadyOn)
		}
		if row, _, err = o.running(ctx, tx, userID, request.Operation); err != nil {
			return err
		}
		if row.StagingGeneration == 0 || row.StagingGeneration != request.Generation {
			return switchRefused(E2EEReasonSwitchExpired)
		}
		if _, err := o.usableAccount(ctx, tx, userID); err != nil {
			return err
		}
		dek := o.q.UserDEK
		if _, err := store.QueryOn(o.db, tx, dek.WithContext(ctx)).Clauses(clause.Locking{Strength: "UPDATE"}).Where(dek.UserID.Eq(userID)).First(); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		// From here on no push can run: it takes this lock first, and finds the account sealed afterwards.
		head, err := o.lockHead(ctx, tx, userID)
		if err != nil {
			return err
		}
		if head.Sealed || head.HeadHash != request.KnownHead {
			return switchRefused(E2EEReasonSwitchMoved)
		}
		refs, err := o.refs(ctx, tx, userID, row.StagingGeneration)
		if err != nil {
			return err
		}
		if err := o.accounted(ctx, tx, userID, len(refs), request.Skipped); err != nil {
			return err
		}
		list := make([]e2ee.BlobRef, 0, len(refs))
		for id, ref := range refs {
			list = append(list, e2ee.BlobRef{WireID: id, Hash: ref.hash})
		}
		if err := manifest.Check(list); err != nil {
			return switchRefused(E2EEReasonSwitchMoved)
		}
		seq, err := o.ordinaryMaxSeq(ctx, tx, userID)
		if err != nil {
			return err
		}

		// Every check has passed; only writes follow.
		now := o.now().UnixMilli()
		log, manifests := o.q.UserE2EELog, o.q.UserE2EEManifest
		if _, err := store.QueryOn(o.db, tx, log.WithContext(ctx)).Where(log.UserID.Eq(userID)).Delete(); err != nil {
			return err // the log of an encryption that was turned off
		}
		if _, err := store.QueryOn(o.db, tx, manifests.WithContext(ctx)).Where(manifests.UserID.Eq(userID)).Delete(); err != nil {
			return err
		}
		point := created.Point()
		if err := tx.Omit(clause.Associations).Create(&store.UserE2EELog{UserID: userID, Entry: request.Entry, EntryHash: point.Head[:], CreatedAt: now}).Error; err != nil {
			return err
		}
		if err := tx.Omit(clause.Associations).Create(&store.UserE2EEManifest{UserID: userID, Version: 1, Manifest: request.Manifest, CreatedAt: now}).Error; err != nil {
			return err
		}
		if err := o.updateRow(ctx, tx, userID, map[string]any{
			"mode": string(account.E2EEActive), "generation": row.StagingGeneration, "staging_generation": 0,
			"log_length": 1, "log_head": point.Head[:], "manifest": request.Manifest, "manifest_version": 1,
			// Sequence numbers go on where the ordinary ones ended, so that no store ever gives one out twice.
			"max_seq": max(row.MaxSeq, seq), "reset_token_hash": request.ResetTokenHash, "cleanup_state": store.E2EECleanupOrdinaryObjects, "cleanup_seq": seq,
		}); err != nil {
			return err
		}
		if err := o.closeDEK(tx, userID, now); err != nil {
			return err
		}
		heads := o.q.UserSyncHead
		if _, err := store.QueryOn(o.db, tx, heads.WithContext(ctx)).Where(heads.UserID.Eq(userID)).UpdateColumns(map[string]any{"sealed": true}); err != nil {
			return err
		}
		if result.Ended, err = o.endOtherSessions(ctx, tx, userID, request.SessionID, created.Members()[0].ID(), now); err != nil {
			return err
		}
		token := o.q.MCPToken
		tokens, err := store.QueryOn(o.db, tx, token.WithContext(ctx)).Where(token.OwnerID.Eq(userID)).Delete()
		if err != nil {
			return err
		}
		link := o.q.SharePreviewLink
		links, err := store.QueryOn(o.db, tx, link.WithContext(ctx)).Where(link.OwnerID.Eq(userID), link.RevokedAt.IsNull()).UpdateColumns(map[string]any{"revoked_at": now})
		if err != nil {
			return err
		}
		result.Tokens, result.Links, result.Objects = tokens.RowsAffected, links.RowsAffected, int64(len(refs))
		if err := tx.Model(&store.SyncState{}).Where("user_id = ? AND base IS NOT NULL", userID).UpdateColumn("base", nil).Error; err != nil {
			return err
		}
		return store.ForgetE2EEWorkspace(ctx, o.db, tx, o.q, userID)
	})
	if err != nil {
		return e2eeSwitched{}, err
	}
	return result, nil
}

// lockHead locks the head row of the ordinary store and creates a missing one first, or a first push could run beside.
func (o *e2eeStore) lockHead(ctx context.Context, tx *gorm.DB, userID string) (*store.UserSyncHead, error) {
	if err := tx.Omit(clause.Associations).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, DoNothing: true}).
		Create(&store.UserSyncHead{UserID: userID, HeadHash: genesisHead(userID)}).Error; err != nil {
		return nil, err
	}
	head := o.q.UserSyncHead
	return store.QueryOn(o.db, tx, head.WithContext(ctx)).Clauses(clause.Locking{Strength: "UPDATE"}).Where(head.UserID.Eq(userID)).First()
}

// accounted makes sure that every ordinary object has a sealed copy or was left out by name. The server cannot tell which
// copy belongs to which object, but it can count.
func (o *e2eeStore) accounted(ctx context.Context, tx *gorm.DB, userID string, staged int, skipped []string) error {
	sources, err := o.ordinaryCount(ctx, tx, userID)
	if err != nil {
		return err
	}
	known, err := o.knownIDs(skipped, func(ids []string) (int64, error) {
		object := o.q.UserSyncObject
		return store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Blob.Neq([]byte{}), object.ID.In(ids...)).Count()
	})
	if err != nil {
		return err
	}
	if !known || int64(staged+len(skipped)) != sources {
		return switchRefused(E2EEReasonSwitchMoved)
	}
	return nil
}

// knownIDs reports whether the ids are distinct and all of them exist.
func (o *e2eeStore) knownIDs(ids []string, count func(ids []string) (int64, error)) (bool, error) {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	if len(slices.Compact(sorted)) != len(ids) {
		return false, nil
	}
	total := int64(0)
	for batch := range slices.Chunk(ids, e2eeReadBatchRows) {
		found, err := count(batch)
		if err != nil {
			return false, err
		}
		total += found
	}
	return total == int64(len(ids)), nil
}

// closeDEK replaces the data key envelope with one that nothing opens: the KDF parameters do not parse, and the recovery
// hash is no hex text. A server of an older version would answer a missing row by letting its web page store a new key.
func (o *e2eeStore) closeDEK(tx *gorm.DB, userID string, now int64) error {
	closed := []byte("closed: this account is end-to-end encrypted")
	return tx.Omit(clause.Associations).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"dek_envelope", "kdf_salt", "kdf_params", "recovery_envelope", "recovery_hash", "updated_at"}),
	}).Create(&store.UserDEK{UserID: userID, DEKEnvelope: closed, KDFSalt: closed, KDFParams: vault.ClosedKDFParams,
		RecoveryEnvelope: closed, RecoveryHash: vault.ClosedKDFParams, CreatedAt: now, UpdatedAt: now}).Error
}

// endOtherSessions revokes every session except the one that switches, and links that one to its member.
func (o *e2eeStore) endOtherSessions(ctx context.Context, tx *gorm.DB, userID, sessionID, member string, now int64) (ended []string, err error) {
	session := o.q.UserSession
	if err := store.QueryOn(o.db, tx, session.WithContext(ctx)).Where(session.UserID.Eq(userID), session.RevokedAt.IsNull(), session.ID.Neq(sessionID)).
		Pluck(session.ID, &ended); err != nil {
		return nil, err
	}
	if _, err := store.QueryOn(o.db, tx, session.WithContext(ctx)).Where(session.UserID.Eq(userID), session.RevokedAt.IsNull(), session.ID.Neq(sessionID)).
		UpdateColumns(map[string]any{"revoked_at": now}); err != nil {
		return nil, err
	}
	_, err = store.QueryOn(o.db, tx, session.WithContext(ctx)).Where(session.UserID.Eq(userID), session.ID.Eq(sessionID)).UpdateColumns(map[string]any{"e2ee_member": member})
	return ended, err
}

// cancelSwitch ends a running operation and reports whether there was one. It never undoes a finished switch. The copy
// made so far is dropped later: housekeeping deletes sealed objects no generation names.
func (o *e2eeStore) cancelSwitch(ctx context.Context, userID, operation string) (cancelled bool, mode account.E2EEMode, err error) {
	err = o.transaction(ctx, func(tx *gorm.DB) error {
		cancelled = false
		var err error
		var row *store.UserE2EE
		if row, mode, err = o.switchRow(ctx, tx, userID); err != nil {
			return err
		}
		if mode == account.E2EEDisabling && row.Mode == string(mode) {
			cancelled, mode = true, account.E2EEActive
			if err := o.dropCopy(ctx, tx, row); err != nil {
				return err
			}
			return o.updateRow(ctx, tx, userID, map[string]any{"mode": string(account.E2EEActive), "operation_id": "", "cancelled_operation": row.OperationID, "staging_generation": 0})
		}
		if mode == account.E2EEActive && row.Mode == string(mode) && operation != "" {
			// Its begin may still be on the way.
			return o.updateRow(ctx, tx, userID, map[string]any{"cancelled_operation": operation})
		}
		if mode != account.E2EEEnabling {
			return err
		}
		cancelled, mode = true, account.E2EEOrdinary
		return o.updateRow(ctx, tx, userID, map[string]any{"mode": account.StoredE2EEOff, "operation_id": "", "staging_generation": 0})
	})
	return cancelled, mode, err
}

// dropOrdinaryObjects deletes the ordinary objects that a sealed copy has replaced. Objects that arrived later stay.
func (o *e2eeStore) dropOrdinaryObjects(ctx context.Context, userID string) error {
	for done := false; !done; {
		if err := o.transaction(ctx, func(tx *gorm.DB) (err error) {
			done, err = store.DropReplacedObjects(ctx, o.db, tx, o.q, userID, e2eeWriteBatchRows)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// requireMember refuses a session that no current member has signed for.
func (o *e2eeStore) requireMember(ctx context.Context, userID, sessionID string) error {
	return o.snapshot(ctx, func(tx *gorm.DB) error {
		row, err := store.QueryOn(o.db, tx, o.q.UserE2EE.WithContext(ctx)).Where(o.q.UserE2EE.UserID.Eq(userID)).First()
		if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && !account.StoredE2EEMode(row.Mode).Encrypted() {
			return nil // there is nothing to protect, and the operation itself says why it cannot go on
		}
		if err != nil {
			return err
		}
		_, err = o.sessionMemberOf(ctx, tx, row, sessionID)
		return err
	})
}

// sessionMemberOf returns the member of the encrypted account that signed for the session, or refuses.
func (o *e2eeStore) sessionMemberOf(ctx context.Context, tx *gorm.DB, row *store.UserE2EE, sessionID string) (string, error) {
	session := o.q.UserSession
	named, err := store.QueryOn(o.db, tx, session.WithContext(ctx)).Select(session.E2EEMember).
		Where(session.ID.Eq(sessionID), session.UserID.Eq(row.UserID), session.RevokedAt.IsNull()).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", switchRefused(E2EEReasonNotMember)
	}
	if err != nil {
		return "", err
	}
	log, err := o.openLog(ctx, tx, row)
	if err != nil {
		return "", err
	}
	if !slices.Contains(memberIDs(log), named.E2EEMember) {
		return "", switchRefused(E2EEReasonNotMember)
	}
	return named.E2EEMember, nil
}

// ready finds out without a lock whether a switch request can succeed or repeats a finished one.
func (o *e2eeStore) ready(ctx context.Context, userID, operation string, generation int64) error {
	state := o.q.UserE2EE
	row, err := state.WithContext(ctx).Where(state.UserID.Eq(userID)).First()
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return syncDBError(err)
	}
	if err != nil || operation == "" || row.OperationID != operation {
		return switchRefused(E2EEReasonSwitchExpired)
	}
	mode := account.StoredE2EEMode(row.Mode)
	if (mode == account.E2EEEnabling || mode == account.E2EEDisabling) && (generation == 0 || row.StagingGeneration != generation) {
		return switchRefused(E2EEReasonSwitchExpired)
	}
	return nil
}

// dropGeneration deletes the sealed objects of a run that was started over.
func (o *e2eeStore) dropGeneration(ctx context.Context, userID string, generation int64) error {
	object := o.q.UserE2EEObject
	for done := false; !done; {
		if err := o.transaction(ctx, func(tx *gorm.DB) error {
			row, _, err := o.switchRow(ctx, tx, userID)
			if err != nil {
				return err
			}
			if done = row == nil || row.Generation == generation || row.StagingGeneration == generation; done {
				return nil
			}
			var ids []string
			mine := store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Generation.Eq(generation))
			if err := mine.Limit(e2eeWriteBatchRows).Pluck(object.WireID, &ids); err != nil {
				return err
			}
			if done = len(ids) == 0; done {
				return nil
			}
			_, err = store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Generation.Eq(generation), object.WireID.In(ids...)).Delete()
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// pendingCleanups lists the accounts whose old ordinary objects are not deleted yet.
func (o *e2eeStore) pendingCleanups(ctx context.Context) (userIDs []string, err error) {
	state := o.q.UserE2EE
	err = state.WithContext(ctx).Where(state.CleanupState.Eq(store.E2EECleanupOrdinaryObjects)).Pluck(state.UserID, &userIDs)
	return userIDs, syncDBError(err)
}
