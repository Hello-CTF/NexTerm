package sync

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Turning end-to-end encryption off is the reverse of turning it on. The copy goes into user_sync_object, whose sealed
// head keeps everybody from reading or writing it until the switch.
//
//	active -- begin --> disabling -- switch --> off
//	disabling -- cancel by any session --> active
//
// While disabling, the encrypted objects can be read and not changed. The key log stays after the switch with the entry
// that turned encryption off, because other devices believe nothing else.

// beginDisable starts the operation, or goes on with it.
func (o *e2eeStore) beginDisable(ctx context.Context, userID, operation string) error {
	// What an earlier switch or attempt left in user_sync_object would count as part of the copy.
	if err := o.dropOrdinaryObjects(ctx, userID); err != nil {
		return err
	}
	return o.transaction(ctx, func(tx *gorm.DB) error {
		row, mode, err := o.switchRow(ctx, tx, userID)
		switch {
		case err != nil:
			return err
		case row == nil || !mode.Encrypted():
			return switchRefused(E2EEReasonNotEncrypted)
		case mode == account.E2EEDisabling && row.OperationID != operation:
			return switchRefused(E2EEReasonSwitchBusy)
		case row.Mode != string(account.E2EEActive) && row.Mode != string(account.E2EEDisabling):
			return e2eeChanging() // a mode of a later version
		case row.CleanupState != "":
			return e2eeChanging()
		}
		if _, err := o.usableAccount(ctx, tx, userID); err != nil {
			return err
		}
		return o.updateRow(ctx, tx, userID, map[string]any{"mode": string(account.E2EEDisabling), "operation_id": operation})
	})
}

func (o *e2eeStore) restartPlain(ctx context.Context, tx *gorm.DB, userID string) error {
	object := o.q.UserSyncObject
	if _, err := store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID)).Delete(); err != nil {
		return err
	}
	return o.updateRow(ctx, tx, userID, map[string]any{})
}

// stagePlain stores a batch of objects sealed with the new data key of the ordinary account.
func (o *e2eeStore) stagePlain(ctx context.Context, tx *gorm.DB, row *store.UserE2EE, objects []WireObject, deletes []string) error {
	if len(objects) > maxPushObjects || len(deletes) > maxPushObjects {
		return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("A single push contains more than %d objects", maxPushObjects))
	}
	seen, seq := map[string]bool{}, row.MaxSeq
	rows := make([]store.UserSyncObject, 0, len(objects))
	for _, object := range objects {
		switch {
		case !validObjectID(object.ID):
			return ipc.NewError(ipc.CodeBadParam, msg.T("The sync object ID is invalid"))
		case len(object.Blob) == 0 || len(object.Blob) > maxSyncObjectBytes:
			return ipc.NewError(ipc.CodeBadParam, msg.T("The sync object size exceeds the limit"))
		case seen[object.ID]:
			return ipc.NewError(ipc.CodeBadParam, msg.T("The same push contains duplicate object IDs"))
		}
		seen[object.ID] = true
		seq++
		hash := hashBlob(object.Blob)
		rows = append(rows, store.UserSyncObject{UserID: row.UserID, ID: object.ID, Seq: seq, Blob: object.Blob, BlobHash: hash[:]})
	}
	for start := 0; start < len(rows); {
		end, size := start, 0
		for end < len(rows) && end-start < e2eeWriteBatchRows && (end == start || size+len(rows[end].Blob) <= e2eeWriteBatchBytes) {
			size += len(rows[end].Blob)
			end++
		}
		if err := tx.Omit(clause.Associations).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "id"}},
			DoUpdates: clause.AssignmentColumns([]string{"seq", "blob", "blob_hash"}),
		}).Create(rows[start:end]).Error; err != nil {
			return err
		}
		start = end
	}
	if len(deletes) > 0 {
		object := o.q.UserSyncObject
		for batch := range slices.Chunk(deletes, e2eeReadBatchRows) {
			if _, err := store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(row.UserID), object.ID.In(batch...)).Delete(); err != nil {
				return err
			}
		}
	}
	return o.updateRow(ctx, tx, row.UserID, map[string]any{"max_seq": seq})
}

type e2eeDisable struct {
	Operation string
	// ManifestVersion names the state the copy was made from.
	ManifestVersion int64
	// Skipped are the wire ids of the objects the copy leaves out.
	Skipped   []string
	Entry     []byte
	Envelopes *vault.UserDEKEnvelopes
	// PasswordHash is the hash of the password the envelopes were made with, as it was verified before.
	PasswordHash string
}

// disable is the switch. As in enable, every check comes before the first change.
func (o *e2eeStore) disable(ctx context.Context, userID string, request e2eeDisable) (result e2eeSwitched, err error) {
	if err := account.CheckEnvelopes(request.Envelopes); err != nil {
		return result, err
	}
	if len(request.Skipped) > maxIDListEntries {
		return result, e2eeInvalid("too many skipped objects")
	}
	err = o.transaction(ctx, func(tx *gorm.DB) error {
		result = e2eeSwitched{}
		row, mode, err := o.switchRow(ctx, tx, userID)
		if err != nil {
			return err
		}
		if row != nil && !mode.Encrypted() && request.Operation != "" && row.OperationID == request.Operation {
			if result.Repeated, err = o.sameEntry(ctx, tx, userID, request.Entry, row.LogLength); err != nil || result.Repeated {
				return err
			}
		}
		if !mode.Encrypted() {
			return switchRefused(E2EEReasonNotEncrypted)
		}
		if row, mode, err = o.running(ctx, tx, userID, request.Operation); err != nil {
			return err
		}
		if mode != account.E2EEDisabling || row.CleanupState != "" {
			return switchRefused(E2EEReasonSwitchExpired)
		}
		user, err := o.usableAccount(ctx, tx, userID)
		if err != nil {
			return err
		}
		if user.PasswordHash != request.PasswordHash {
			return switchRefused(E2EEReasonWrongPassword)
		}
		dek := o.q.UserDEK
		if _, err := store.QueryOn(o.db, tx, dek.WithContext(ctx)).Clauses(clause.Locking{Strength: "UPDATE"}).Where(dek.UserID.Eq(userID)).First(); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		head, err := o.lockHead(ctx, tx, userID)
		if err != nil {
			return err
		}
		if row.ManifestVersion != request.ManifestVersion {
			return switchRefused(E2EEReasonSwitchMoved)
		}
		state, err := o.openLog(ctx, tx, row)
		if err != nil {
			return err
		}
		if !state.Follows(request.Entry) {
			return switchRefused(E2EEReasonSwitchMoved)
		}
		after, err := state.Append(request.Entry)
		if err != nil {
			return e2eeUnsigned()
		}
		if !after.Disabled() {
			return e2eeInvalid("the entry does not turn encryption off")
		}
		object := o.q.UserE2EEObject
		sources, err := o.sealedCount(ctx, tx, userID, row.Generation)
		if err != nil {
			return err
		}
		known, err := o.knownIDs(request.Skipped, func(ids []string) (int64, error) {
			return store.QueryOn(o.db, tx, object.WithContext(ctx)).Where(object.UserID.Eq(userID), object.Generation.Eq(row.Generation), object.WireID.In(ids...)).Count()
		})
		if err != nil {
			return err
		}
		plain := o.q.UserSyncObject
		staged, err := store.QueryOn(o.db, tx, plain.WithContext(ctx)).Select(plain.ID, plain.Seq, plain.BlobHash).Where(plain.UserID.Eq(userID), plain.Blob.Neq([]byte{})).Find()
		if err != nil {
			return err
		}
		if !known || int64(len(staged)+len(request.Skipped)) != sources {
			return switchRefused(E2EEReasonSwitchMoved)
		}

		// Every check has passed; only writes follow.
		now, point := o.now().UnixMilli(), after.Point()
		if err := tx.Omit(clause.Associations).Create(&store.UserE2EELog{UserID: userID, Idx: row.LogLength, Entry: request.Entry, EntryHash: point.Head[:], CreatedAt: now}).Error; err != nil {
			return err
		}
		if err := o.updateRow(ctx, tx, userID, map[string]any{
			// Without a generation, housekeeping deletes the encrypted objects.
			"mode": account.StoredE2EEOff, "generation": 0, "staging_generation": 0,
			"log_length": int64(point.Length), "log_head": point.Head[:], "reset_token_hash": "",
		}); err != nil {
			return err
		}
		envelopes := request.Envelopes
		if err := tx.Omit(clause.Associations).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"dek_envelope", "kdf_salt", "kdf_params", "recovery_envelope", "recovery_hash", "updated_at"}),
		}).Create(&store.UserDEK{UserID: userID, DEKEnvelope: envelopes.DEKEnvelope, KDFSalt: envelopes.KDFSalt, KDFParams: envelopes.KDFParams,
			RecoveryEnvelope: envelopes.RecoveryEnvelope, RecoveryHash: envelopes.RecoveryHash, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
			return err
		}
		heads := o.q.UserSyncHead
		if _, err := store.QueryOn(o.db, tx, heads.WithContext(ctx)).Where(heads.UserID.Eq(userID)).
			UpdateColumns(map[string]any{"sealed": false, "head_hash": nextOrdinaryHead(head.HeadHash, staged)}); err != nil {
			return err
		}
		session := o.q.UserSession
		if _, err := store.QueryOn(o.db, tx, session.WithContext(ctx)).Where(session.UserID.Eq(userID)).UpdateColumns(map[string]any{"e2ee_member": ""}); err != nil {
			return err
		}
		result.Objects = int64(len(staged))
		return nil
	})
	if err != nil {
		return e2eeSwitched{}, err
	}
	return result, nil
}

// nextOrdinaryHead is the head after a push of the rows, which also differs from every head before.
func nextOrdinaryHead(current string, rows []*store.UserSyncObject) string {
	slices.SortFunc(rows, func(a, b *store.UserSyncObject) int { return cmp.Compare(a.Seq, b.Seq) })
	batch := sha256.New()
	for _, row := range rows {
		fmt.Fprintf(batch, "%d\x00%s\x00%s\n", row.Seq, row.ID, hex.EncodeToString(row.BlobHash))
	}
	sum := sha256.Sum256(append([]byte(current+"\x00"), batch.Sum(nil)...))
	return hex.EncodeToString(sum[:])
}
