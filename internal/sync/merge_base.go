package sync

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
)

// The base of an object is the last version that this device and the account had in common. It tells which side changed
// a unit (see mergeUnits) since, and is stored beside the row of sync_state:
//
//	version(1) | key id(4) | start of the blob hash(8) | revision(8) | n x ( unit id(4) | fingerprint of its value(8) )
//
// Unit ids and fingerprints are keyed, so the database does not tell what an option password is or whether two are the
// same. The key id and the blob hash make a base invalid that belongs to another key or to an older version of the
// object, which an older app on the same database leaves behind.
const (
	// mergeBaseVersion also covers the split into units: raise it when a member moves to another unit.
	mergeBaseVersion  = 1
	mergeBaseHeadSize = 1 + 4 + 8
	mergeBaseUnitsAt  = mergeBaseHeadSize + 8
	mergeBaseUnitSize = 4 + 8

	settingMergeKey = "sync.merge.key"

	// keyedPayloadHashPrefix marks a sync_state.payload_hash that is keyed with the database's merge key
	// so the database does not hold an unkeyed SHA-256 of credential or secret payloads.
	keyedPayloadHashPrefix = "hmac:v1:"
)

type mergeKey [32]byte

func (k *mergeKey) sum(parts ...string) []byte {
	mac := hmac.New(sha256.New, k[:])
	for _, part := range parts {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		mac.Write(size[:])
		mac.Write([]byte(part))
	}
	return mac.Sum(nil)
}

func (k *mergeKey) unit(name string) [4]byte { return [4]byte(k.sum("unit", name)) }

// value is all zero for an absent unit, which a base does not list.
func (k *mergeKey) value(objectID, name, value string) (fingerprint [8]byte) {
	if value != "" {
		copy(fingerprint[:], k.sum("value", objectID, name, value))
	}
	return fingerprint
}

func (k *mergeKey) head(blobHash []byte) []byte {
	head := append([]byte{mergeBaseVersion}, k.sum("id")[:4]...)
	return append(head, blobHash[:8]...)
}

type mergeBase struct {
	revision int64
	values   map[[4]byte][8]byte
}

func (k *mergeKey) validHead(state syncStateSnapshot) bool {
	blobHash, err := hex.DecodeString(state.blobHash)
	return err == nil && len(blobHash) >= 8 && bytes.Equal(state.baseHead, k.head(blobHash))
}

func (k *mergeKey) encode(objectID string, units mergeUnits, revision int64, blobHash []byte) []byte {
	encoded := binary.BigEndian.AppendUint64(k.head(blobHash), uint64(revision))
	for name, value := range units {
		id, fingerprint := k.unit(name), k.value(objectID, name, value)
		encoded = append(append(encoded, id[:]...), fingerprint[:]...)
	}
	return encoded
}

func (k *mergeKey) decode(encoded, blobHash []byte) (mergeBase, bool) {
	if len(encoded) < mergeBaseUnitsAt || (len(encoded)-mergeBaseUnitsAt)%mergeBaseUnitSize != 0 ||
		len(blobHash) < 8 || !slices.Equal(encoded[:mergeBaseHeadSize], k.head(blobHash)) {
		return mergeBase{}, false
	}
	base := mergeBase{revision: int64(binary.BigEndian.Uint64(encoded[mergeBaseHeadSize:])), values: map[[4]byte][8]byte{}}
	for rest := encoded[mergeBaseUnitsAt:]; len(rest) > 0; rest = rest[mergeBaseUnitSize:] {
		base.values[[4]byte(rest)] = [8]byte(rest[4:])
	}
	return base, true
}

func (k *mergeKey) changed(base mergeBase, objectID, name, value string) bool {
	return base.values[k.unit(name)] != k.value(objectID, name, value)
}

func (k *mergeKey) payloadHash(objectID, plainHash string) string {
	return keyedPayloadHashPrefix + hex.EncodeToString(k.sum("payload", objectID, plainHash))
}

func (e *Engine) cachedMergeKey() *mergeKey {
	e.mergeKeyMu.Lock()
	defer e.mergeKeyMu.Unlock()
	return e.mergeKey
}

// storedPayloadHash returns the keyed payload hash for sync_state when the merge key is available,
// or the plain hash while the vault is locked or absent.
func (e *Engine) storedPayloadHash(ctx context.Context, objectID, plainHash string) string {
	if key := e.loadMergeKey(ctx); key != nil {
		return key.payloadHash(objectID, plainHash)
	}
	return plainHash
}

// payloadHashMatches accepts both the keyed hash and a legacy unkeyed SHA-256 written by an earlier
// version (or an older app sharing this database) so upgrading does not cause a push storm.
func (e *Engine) payloadHashMatches(key *mergeKey, objectID, stored, plainHash string) bool {
	if stored == "" {
		return false
	}
	if key != nil && stored == key.payloadHash(objectID, plainHash) {
		return true
	}
	return stored == plainHash
}

type payloadHashUpgrade struct {
	objectID, blobHash, plainHash string
}

// rekeyPayloadHashes replaces legacy unkeyed payload_hash rows in-place once verified equal to the local payload.
// Each update is bound to the blob_hash it was verified against so a concurrent app on this database is not clobbered.
func (e *Engine) rekeyPayloadHashes(ctx context.Context, userID string, key *mergeKey, items []payloadHashUpgrade) error {
	if key == nil || len(items) == 0 {
		return nil
	}
	for batch := range slices.Chunk(items, seedBatch) {
		if err := e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			for _, item := range batch {
				blobHash, err := hex.DecodeString(item.blobHash)
				if err != nil || len(blobHash) != sha256.Size {
					continue
				}
				keyed := []byte(key.payloadHash(item.objectID, item.plainHash))
				if err := tx.Model(&store.SyncState{}).
					Where("user_id = ? AND object_id = ? AND blob_hash = ?", userID, item.objectID, blobHash).
					UpdateColumn("payload_hash", keyed).Error; err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
	}
	return nil
}

// loadMergeKey returns the key of this database, or nil while the vault cannot be read: then nothing is merged and no
// base is written. Once read it stays in memory, since rounds also run while the vault is locked.
func (e *Engine) loadMergeKey(ctx context.Context) *mergeKey {
	e.mergeKeyMu.Lock()
	defer e.mergeKeyMu.Unlock()
	if e.mergeKey != nil || e.vault == nil {
		return e.mergeKey
	}
	read := func() (key *mergeKey, replace bool) {
		envelope, found, err := e.store.SettingGet(ctx, settingMergeKey)
		if err != nil {
			return nil, false
		}
		if !found || envelope == "" {
			return nil, true
		}
		encoded, err := e.vault.DecryptSecret(ctx, envelope)
		if err != nil {
			var appErr *ipc.Error
			return nil, errors.As(err, &appErr) && appErr.Code == ipc.CodeDecrypt
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(raw) != len(mergeKey{}) {
			return nil, true
		}
		return (*mergeKey)(raw), false
	}
	key, replace := read()
	if replace {
		raw := make([]byte, len(mergeKey{}))
		if _, err := rand.Read(raw); err != nil {
			return nil
		}
		envelope, err := e.vault.EncryptSecret(ctx, base64.StdEncoding.EncodeToString(raw))
		if err != nil {
			return nil
		}
		if err := e.store.SettingSet(ctx, settingMergeKey, envelope); err != nil {
			e.logger.Warn("sync merge key persist failed", "error", err)
			return nil
		}
		// Another app on this database may have stored its own at the same moment.
		key, _ = read()
	}
	e.mergeKey = key
	return key
}

// baseOf returns the base record for a version of an object, or nil when it has none.
func (e *Engine) baseOf(ctx context.Context, objectID, kind string, plaintext []byte, blobHash [32]byte) []byte {
	revision := localRevision(kind, plaintext)
	if !mergedTarget(kind, objectID) || farFuture(revision) {
		return nil
	}
	key := e.loadMergeKey(ctx)
	if key == nil {
		return nil
	}
	object, ok := decodeMerged(kind, plaintext)
	if !ok {
		return nil
	}
	return key.encode(objectID, object.units, revision, blobHash[:])
}

// mergeBaseRow reads the base of an object; ok is false when there is no valid one.
func (e *Engine) mergeBaseRow(ctx context.Context, key *mergeKey, userID, objectID string) (mergeBase, bool, error) {
	state := e.store.Query().SyncState
	row, err := state.WithContext(ctx).Where(state.UserID.Eq(userID), state.ObjectID.Eq(objectID)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return mergeBase{}, false, nil
	}
	if err != nil {
		return mergeBase{}, false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	base, ok := key.decode(row.Base, row.BlobHash)
	return base, ok, nil
}

const seedBatch = 500

type baseSeed struct{ objectID, kind, blobHash string }

// seedBases records a base for objects that are in sync and have no valid one: once after the update, and after a round
// that ran without the key.
func (e *Engine) seedBases(ctx context.Context, userID string, seeds []baseSeed, objects map[string]localObject) error {
	for batch := range slices.Chunk(seeds, seedBatch) {
		if err := e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			for _, seed := range batch {
				blobHash, err := hex.DecodeString(seed.blobHash)
				if err != nil || len(blobHash) != sha256.Size {
					continue
				}
				base := e.baseOf(ctx, seed.objectID, seed.kind, objects[seed.objectID].plaintext, [32]byte(blobHash))
				if base == nil {
					continue
				}
				// Bound to the version it was made for: another app may sync the same database.
				if err := tx.Model(&store.SyncState{}).Where("user_id = ? AND object_id = ? AND blob_hash = ?", userID, seed.objectID, blobHash).
					UpdateColumn("base", base).Error; err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
	}
	return nil
}

// forgetOtherBases drops the bases of every other account. What is edited while this account is signed in is not a
// change made on top of what the other one last had.
func (e *Engine) forgetOtherBases(ctx context.Context, userID string) error {
	return e.store.GORM().WithContext(ctx).Model(&store.SyncState{}).
		Where("user_id <> ? AND base IS NOT NULL", userID).UpdateColumn("base", nil).Error
}
