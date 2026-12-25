package sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var errHeadMismatch = errors.New("sync head mismatch")

const (
	headAADPrefix    = "nexterm/go/sync-head/v1"
	maxPushObjects   = 4096
	maxPullIDLookup  = 4096
	maxIDListEntries = 200000
	maxPullWireBytes = 128 << 20
)

func wireObjectCost(blob []byte) int64 {
	return int64((len(blob)+2)/3*4) + 256
}

type WireObject struct {
	ID   string `json:"id"`
	Blob []byte `json:"blob"`
}

type WireObjectSeq struct {
	ID   string `json:"id"`
	Seq  int64  `json:"seq"`
	Blob []byte `json:"blob"`
}

type IDEntry struct {
	ID       string `json:"id"`
	Seq      int64  `json:"seq"`
	BlobHash string `json:"blob_hash"`
}

func genesisHead(userID string) string {
	digest := sha256.Sum256([]byte(headAADPrefix + "\x00" + userID))
	return hex.EncodeToString(digest[:])
}

func hashBlob(blob []byte) [32]byte {
	return sha256.Sum256(blob)
}

func hashBlobHex(blob []byte) string {
	digest := hashBlob(blob)
	return hex.EncodeToString(digest[:])
}

type objectStore struct {
	db *gorm.DB
	// q is built once: the head long-poll re-reads the head every few seconds per client.
	q *query.Query
}

func newObjectStore(db *gorm.DB) *objectStore {
	return &objectStore{db: db, q: store.NewQuery(db)}
}

func validObjectID(id string) bool {
	if id == "" || len(id) > 128 || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// requireOrdinary refuses an encrypted account, whose objects no longer live in this store. sealed comes from the
// head row the caller read: the switch sets it under the row lock push and delete take. The mode is checked as well,
// because a server older than the sealed column can have dropped or recreated the head row; it is read after the
// lock and before any other plain read, so MySQL's REPEATABLE READ snapshot cannot predate the lock.
func (o *objectStore) requireOrdinary(ctx context.Context, db *gorm.DB, userID string, sealed bool) error {
	if sealed {
		return account.ErrE2EEAccount
	}
	mode, err := account.ReadE2EEMode(ctx, o.q, o.db, db, userID)
	if err != nil {
		return err
	}
	if mode.Encrypted() {
		return account.ErrE2EEAccount
	}
	return nil
}

// currentHead returns the head of an account and refuses a sealed one, which also ends a long poll that was waiting
// when the account was switched.
func (o *objectStore) currentHead(ctx context.Context, userID string) (string, error) {
	head := o.q.UserSyncHead
	row, err := head.WithContext(ctx).Where(head.UserID.Eq(userID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return genesisHead(userID), nil
	}
	if err != nil {
		return "", ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	if row.Sealed {
		return "", account.ErrE2EEAccount
	}
	return row.HeadHash, nil
}

func (o *objectStore) maxSeq(ctx context.Context, userID string) (int64, error) {
	object := o.q.UserSyncObject
	var maxSeq int64
	if err := object.WithContext(ctx).
		Where(object.UserID.Eq(userID)).
		UnderlyingDB().
		Select("COALESCE(MAX(seq), 0)").
		Scan(&maxSeq).Error; err != nil {
		return 0, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return maxSeq, nil
}

type appliedEntry struct {
	seq      int64
	id       string
	blobHash string
}

func (o *objectStore) push(ctx context.Context, userID, knownHead string, objects []WireObject) (applied, skipped int, head string, maxSeq int64, returnErr error) {
	if len(objects) == 0 {
		current, err := o.currentHead(ctx, userID)
		if err != nil {
			return 0, 0, "", 0, err
		}
		if err := o.requireOrdinary(ctx, o.db, userID, false); err != nil {
			return 0, 0, "", 0, err
		}
		return 0, 0, current, 0, nil
	}
	if len(objects) > maxPushObjects {
		return 0, 0, "", 0, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("A single push contains more than %d objects", maxPushObjects))
	}
	err := o.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		headModel := o.q.UserSyncHead
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, DoNothing: true}).
			Create(&store.UserSyncHead{UserID: userID, HeadHash: genesisHead(userID)}).Error; err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		// Serialize sequence allocation on the per-user head row. Without a row
		// lock, concurrent transactions can observe the same MAX(seq) and
		// allocate duplicate sequence numbers on PostgreSQL.
		q := store.QueryOn(o.db, tx, headModel.WithContext(ctx)).Clauses(clause.Locking{Strength: "UPDATE"}).Where(headModel.UserID.Eq(userID))
		row, err := q.First()
		if err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		// Refuse before the head comparison: a client answers a head conflict by merging and pushing again.
		if err := o.requireOrdinary(ctx, tx, userID, row.Sealed); err != nil {
			return err
		}
		current := row.HeadHash
		if current != knownHead {
			return errHeadMismatch
		}
		objectModel := o.q.UserSyncObject
		if err := store.QueryOn(o.db, tx, objectModel.WithContext(ctx)).
			Where(objectModel.UserID.Eq(userID)).
			UnderlyingDB().
			Select("COALESCE(MAX(seq), 0)").
			Scan(&maxSeq).Error; err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		entries := make([]appliedEntry, 0, len(objects))
		seen := make(map[string]bool, len(objects))
		for _, object := range objects {
			if !validObjectID(object.ID) {
				return ipc.NewError(ipc.CodeBadParam, msg.T("The sync object ID is invalid"))
			}
			if len(object.Blob) == 0 || len(object.Blob) > maxSyncObjectBytes {
				return ipc.NewError(ipc.CodeBadParam, msg.T("The sync object size exceeds the limit"))
			}
			if seen[object.ID] {
				return ipc.NewError(ipc.CodeBadParam, msg.T("The same push contains duplicate object IDs"))
			}
			seen[object.ID] = true
			existing, err := store.QueryOn(o.db, tx, objectModel.WithContext(ctx)).
				Where(objectModel.UserID.Eq(userID), objectModel.ID.Eq(object.ID)).
				First()
			switch {
			case err == nil && bytes.Equal(existing.Blob, object.Blob):
				skipped++
				continue
			case err != nil && !errors.Is(err, gorm.ErrRecordNotFound):
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
			maxSeq++
			blobHash := hashBlob(object.Blob)
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "user_id"}, {Name: "id"}},
				DoUpdates: clause.AssignmentColumns([]string{"seq", "blob", "blob_hash"}),
			}).Create(&store.UserSyncObject{UserID: userID, ID: object.ID, Seq: maxSeq, Blob: object.Blob, BlobHash: blobHash[:]}).Error; err != nil {
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
			entries = append(entries, appliedEntry{seq: maxSeq, id: object.ID, blobHash: hashBlobHex(object.Blob)})
		}
		if len(entries) > 0 {
			sort.Slice(entries, func(i, j int) bool { return entries[i].seq < entries[j].seq })
			batch := sha256.New()
			for _, entry := range entries {
				fmt.Fprintf(batch, "%d\x00%s\x00%s\n", entry.seq, entry.id, entry.blobHash)
			}
			sum := sha256.Sum256(append([]byte(current+"\x00"), batch.Sum(nil)...))
			current = hex.EncodeToString(sum[:])
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "user_id"}},
				DoUpdates: clause.AssignmentColumns([]string{"head_hash"}),
			}).Create(&store.UserSyncHead{UserID: userID, HeadHash: current}).Error; err != nil {
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
			// Drop any server-side merge bases for the pushed IDs; a browser tab that supports
			// field merge records the new bases right after push, while an older tab leaves none.
			pushedIDs := make([]string, len(entries))
			for i, entry := range entries {
				pushedIDs[i] = entry.id
			}
			if err := tx.Model(&store.SyncState{}).
				Where("user_id = ? AND object_id IN ? AND base IS NOT NULL", userID, pushedIDs).
				UpdateColumn("base", nil).Error; err != nil {
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
		}
		applied = len(entries)
		head = current
		return nil
	})
	if err != nil {
		if errors.Is(err, errHeadMismatch) {
			return 0, 0, "", 0, errHeadMismatch
		}
		if errors.Is(err, account.ErrE2EEAccount) {
			return 0, 0, "", 0, account.ErrE2EEAccount
		}
		return 0, 0, "", 0, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return applied, skipped, head, maxSeq, nil
}

// deleteObject clears one opaque remote blob while retaining its sequence as a
// marker. A later push must never reuse a sequence already seen by a client.
func (o *objectStore) deleteObject(ctx context.Context, userID, id, knownHead, blobHash string) (head string, maxSeq int64, returnErr error) {
	if !validObjectID(id) || len(knownHead) != 64 || len(blobHash) != 64 {
		return "", 0, ipc.NewError(ipc.CodeBadParam, msg.T("The sync object deletion parameters are invalid"))
	}
	if _, err := hex.DecodeString(knownHead); err != nil {
		return "", 0, ipc.NewError(ipc.CodeBadParam, msg.T("The sync state digest is invalid"))
	}
	expectedHash, err := hex.DecodeString(blobHash)
	if err != nil {
		return "", 0, ipc.NewError(ipc.CodeBadParam, msg.T("The sync object digest is invalid"))
	}
	err = o.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		headModel := o.q.UserSyncHead
		row, err := store.QueryOn(o.db, tx, headModel.WithContext(ctx)).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Where(headModel.UserID.Eq(userID)).First()
		missing := errors.Is(err, gorm.ErrRecordNotFound)
		if err != nil && !missing {
			return err
		}
		if err := o.requireOrdinary(ctx, tx, userID, !missing && row.Sealed); err != nil {
			return err
		}
		if missing || row.HeadHash != knownHead {
			return errHeadMismatch
		}
		objectModel := o.q.UserSyncObject
		object, err := store.QueryOn(o.db, tx, objectModel.WithContext(ctx)).
			Where(objectModel.UserID.Eq(userID), objectModel.ID.Eq(id)).First()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errHeadMismatch
		}
		if err != nil {
			return err
		}
		if len(object.Blob) == 0 || !bytes.Equal(object.BlobHash, expectedHash) {
			return errHeadMismatch
		}
		var previousMax int64
		if err := store.QueryOn(o.db, tx, objectModel.WithContext(ctx)).
			Where(objectModel.UserID.Eq(userID)).UnderlyingDB().
			Select("COALESCE(MAX(seq), 0)").Scan(&previousMax).Error; err != nil {
			return err
		}
		maxSeq = previousMax + 1
		emptyHash := hashBlob(nil)
		if _, err := store.QueryOn(o.db, tx, objectModel.WithContext(ctx)).
			Where(objectModel.UserID.Eq(userID), objectModel.ID.Eq(id)).
			UpdateColumns(map[string]any{"seq": maxSeq, "blob": []byte{}, "blob_hash": emptyHash[:]}); err != nil {
			return err
		}
		batch := sha256.New()
		fmt.Fprintf(batch, "%d\x00%s\x00%s\n", maxSeq, id, hex.EncodeToString(emptyHash[:]))
		sum := sha256.Sum256(append([]byte(knownHead+"\x00"), batch.Sum(nil)...))
		head = hex.EncodeToString(sum[:])
		_, err = store.QueryOn(o.db, tx, headModel.WithContext(ctx)).Where(headModel.UserID.Eq(userID)).
			UpdateColumns(map[string]any{"head_hash": head})
		return err
	})
	if errors.Is(err, errHeadMismatch) {
		return "", 0, errHeadMismatch
	}
	if errors.Is(err, account.ErrE2EEAccount) {
		return "", 0, account.ErrE2EEAccount
	}
	if err != nil {
		return "", 0, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return head, maxSeq, nil
}

func (o *objectStore) pull(ctx context.Context, userID string, sinceSeq int64, ids []string, maxBytes int64) (objects []WireObjectSeq, head string, maxSeq, nextSeq int64, cursorDone bool, returnErr error) {
	if len(ids) > maxPullIDLookup {
		return nil, "", 0, 0, false, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("More than %d objects were requested by ID", maxPullIDLookup))
	}
	if maxBytes <= 0 || maxBytes > maxPullWireBytes {
		maxBytes = maxPullWireBytes
	}
	head, err := o.currentHead(ctx, userID)
	if err != nil {
		return nil, "", 0, 0, false, err
	}
	if maxSeq, err = o.maxSeq(ctx, userID); err != nil {
		return nil, "", 0, 0, false, err
	}
	objects = []WireObjectSeq{}
	seen := map[string]bool{}
	budget := maxBytes
	nextSeq = sinceSeq
	objectModel := o.q.UserSyncObject
	rows := []store.UserSyncObject{}
	if err := objectModel.WithContext(ctx).
		Where(objectModel.UserID.Eq(userID), objectModel.Seq.Gt(sinceSeq)).
		Order(objectModel.Seq).
		Scan(&rows); err != nil {
		return nil, "", 0, 0, false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	for _, row := range rows {
		if len(row.Blob) == 0 {
			if row.Seq > nextSeq {
				nextSeq = row.Seq
			}
			continue
		}
		object := WireObjectSeq{ID: row.ID, Seq: row.Seq, Blob: row.Blob}
		if cost := wireObjectCost(object.Blob); len(objects) > 0 && cost > budget {
			break
		} else {
			budget -= cost
		}
		objects = append(objects, object)
		seen[object.ID] = true
		if object.Seq > nextSeq {
			nextSeq = object.Seq
		}
	}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		row, err := objectModel.WithContext(ctx).
			Where(objectModel.UserID.Eq(userID), objectModel.ID.Eq(id)).
			First()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return nil, "", 0, 0, false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		if len(row.Blob) == 0 {
			continue
		}
		object := WireObjectSeq{ID: row.ID, Seq: row.Seq, Blob: row.Blob}
		if cost := wireObjectCost(object.Blob); len(objects) > 0 && cost > budget {
			continue
		} else {
			budget -= cost
		}
		objects = append(objects, object)
	}
	cursorDone = nextSeq >= maxSeq
	return objects, head, maxSeq, nextSeq, cursorDone, nil
}

func (o *objectStore) idList(ctx context.Context, userID string) (entries []IDEntry, head string, maxSeq int64, returnErr error) {
	head, err := o.currentHead(ctx, userID)
	if err != nil {
		return nil, "", 0, err
	}
	if maxSeq, err = o.maxSeq(ctx, userID); err != nil {
		return nil, "", 0, err
	}
	objectModel := o.q.UserSyncObject
	rows := []store.UserSyncObject{}
	if err := objectModel.WithContext(ctx).
		Where(objectModel.UserID.Eq(userID), objectModel.Blob.Neq([]byte{})).
		Order(objectModel.Seq).
		Limit(maxIDListEntries + 1).
		Scan(&rows); err != nil {
		return nil, "", 0, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	entries = []IDEntry{}
	for _, row := range rows {
		entries = append(entries, IDEntry{ID: row.ID, Seq: row.Seq, BlobHash: hex.EncodeToString(row.BlobHash)})
	}
	if len(entries) > maxIDListEntries {
		return nil, "", 0, ipc.NewError(ipc.CodeBadParam, msg.T("The number of sync objects exceeds the manifest limit"))
	}
	return entries, head, maxSeq, nil
}
