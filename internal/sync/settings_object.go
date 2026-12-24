package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// aiProfilesStoreVersion aligns with internal/ai/profiles.StoreVersion; higher versions are owned by newer apps and sync must not rewrite them.
const aiProfilesStoreVersion = 1

// errAIProfilesCorrupt distinguishes "corrupt profile data" (skip and warn) from database errors (fail the whole round).
var errAIProfilesCorrupt = msg.New("AI model profile data is corrupted")

// aiProfileRecord is the persisted form in the ai.models setting (no revision); fields exactly match profiles.Profile.
type aiProfileRecord struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	BaseURL         string   `json:"baseUrl"`
	APIKey          string   `json:"apiKey"`
	Model           string   `json:"model"`
	FallbackModel   string   `json:"fallbackModel,omitempty"`
	Temperature     *float64 `json:"temperature,omitempty"`
	ReasoningEffort string   `json:"reasoningEffort,omitempty"`
	ContextWindow   uint64   `json:"contextWindow"`
	MaxTokens       *int     `json:"maxTokens,omitempty"`
	Proxy           *string  `json:"proxy"`
	Stream          bool     `json:"stream"`
	Provider        string   `json:"provider,omitempty"`
	Thinking        string   `json:"thinking,omitempty"`
	ThinkingBudget  *int     `json:"thinkingBudget,omitempty"`

	RequestTimeoutSeconds *int `json:"requestTimeoutSeconds,omitempty"`
	IdleTimeoutSeconds    *int `json:"idleTimeoutSeconds,omitempty"`

	CircuitFailureThreshold *int   `json:"circuitFailureThreshold,omitempty"`
	CircuitCooldownSeconds  *int   `json:"circuitCooldownSeconds,omitempty"`
	Privacy                 string `json:"privacy,omitempty"`

	// UpdatedAt is the profile's own LWW clock; zero (data from before it existed) falls back to the setting row time.
	UpdatedAt int64 `json:"updatedAt,omitempty"`
	// Received is profiles.Profile.Received.
	Received bool `json:"received,omitempty"`
}

// revision is the record's LWW time: its own stamp when present, otherwise the ai.models row time.
func (r aiProfileRecord) revision(rowRevision int64) int64 {
	if r.UpdatedAt > 0 {
		return r.UpdatedAt
	}
	return rowRevision
}

type aiProfilesState struct {
	Version  int               `json:"version"`
	Profiles []aiProfileRecord `json:"profiles"`
	ActiveID *string           `json:"activeId"`
}

func aiProfileRecordFromPayload(payload aiProfileObject) aiProfileRecord {
	return aiProfileRecord{
		ID: payload.ID, Name: payload.Name, BaseURL: payload.BaseURL, APIKey: payload.APIKey,
		Model: payload.Model, FallbackModel: payload.FallbackModel, Temperature: payload.Temperature,
		ReasoningEffort: payload.ReasoningEffort,
		ContextWindow:   payload.ContextWindow, MaxTokens: payload.MaxTokens, Proxy: payload.Proxy, Stream: payload.Stream,
		Provider: payload.Provider, Thinking: payload.Thinking, ThinkingBudget: payload.ThinkingBudget,
		RequestTimeoutSeconds: payload.RequestTimeoutSeconds, IdleTimeoutSeconds: payload.IdleTimeoutSeconds,
		CircuitFailureThreshold: payload.CircuitFailureThreshold, CircuitCooldownSeconds: payload.CircuitCooldownSeconds,
		Privacy: payload.Privacy, UpdatedAt: payload.UpdatedAt,
	}
}

func aiProfilePayloadFromRecord(record aiProfileRecord, updatedAt int64) aiProfileObject {
	return aiProfileObject{
		ID: record.ID, Name: record.Name, BaseURL: record.BaseURL, APIKey: record.APIKey,
		Model: record.Model, FallbackModel: record.FallbackModel, Temperature: record.Temperature,
		ReasoningEffort: record.ReasoningEffort,
		ContextWindow:   record.ContextWindow, MaxTokens: record.MaxTokens, Proxy: record.Proxy, Stream: record.Stream,
		Provider: record.Provider, Thinking: record.Thinking, ThinkingBudget: record.ThinkingBudget,
		RequestTimeoutSeconds: record.RequestTimeoutSeconds, IdleTimeoutSeconds: record.IdleTimeoutSeconds,
		CircuitFailureThreshold: record.CircuitFailureThreshold, CircuitCooldownSeconds: record.CircuitCooldownSeconds,
		Privacy: record.Privacy, UpdatedAt: updatedAt,
	}
}

// pinLegacyRevisions stamps profiles that have no clock of their own with the row time before a write moves it,
// so later writes of unrelated profiles do not make them look newer.
func (s *aiProfilesState) pinLegacyRevisions(rowRevision int64) {
	if rowRevision <= 0 {
		return
	}
	for index := range s.Profiles {
		if s.Profiles[index].UpdatedAt == 0 {
			s.Profiles[index].UpdatedAt = rowRevision
		}
	}
}

func (s aiProfilesState) find(id string) (aiProfileRecord, bool) {
	for _, record := range s.Profiles {
		if record.ID == id {
			return record, true
		}
	}
	return aiProfileRecord{}, false
}

// ensureActive mirrors profiles.Manager: fall back to the first profile when the active one is missing.
func (s *aiProfilesState) ensureActive() {
	if s.ActiveID != nil {
		if _, exists := s.find(*s.ActiveID); exists {
			return
		}
	}
	s.ActiveID = nil
	for _, profile := range s.Profiles {
		if !profile.Received {
			s.ActiveID = &profile.ID
			return
		}
	}
}

func (s *aiProfilesState) upsert(record aiProfileRecord) {
	for index := range s.Profiles {
		if s.Profiles[index].ID == record.ID {
			s.Profiles[index] = record
			return
		}
	}
	s.Profiles = append(s.Profiles, record)
}

func (s *aiProfilesState) remove(id string) bool {
	for index := range s.Profiles {
		if s.Profiles[index].ID == id {
			s.Profiles = append(s.Profiles[:index], s.Profiles[index+1:]...)
			return true
		}
	}
	return false
}

// aiProfilesLoad reads the ai.models setting; the revision is the setting row's updated_at, the LWW fallback for profiles without their own UpdatedAt.
// found=false means the setting does not exist; callers treat it as empty profiles with revision 0.
func (e *Engine) aiProfilesLoad(ctx context.Context) (aiProfilesState, int64, bool, error) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		return aiProfilesState{}, 0, false, err
	}
	setting := e.store.Query().Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(store.AIProfilesSettingKeyForUser(ipc.OwnerID(ctx)))).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return aiProfilesState{Version: aiProfilesStoreVersion, Profiles: []aiProfileRecord{}}, 0, false, nil
	}
	if err != nil {
		return aiProfilesState{}, 0, false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	var state aiProfilesState
	if err := json.Unmarshal([]byte(row.Value), &state); err != nil {
		return aiProfilesState{}, 0, true, fmt.Errorf("%w: %v", errAIProfilesCorrupt, err)
	}
	if state.Version <= 0 || state.Version > aiProfilesStoreVersion {
		return aiProfilesState{}, 0, true, msg.Errorf("%w: unsupported version %d", errAIProfilesCorrupt, state.Version)
	}
	if state.Profiles == nil {
		state.Profiles = []aiProfileRecord{}
	}
	return state, row.UpdatedAt, true, nil
}

// aiProfilesSave writes the ai.models setting back as a whole, preserving the given revision verbatim; clearing the same-ID deletion tombstone happens in the same transaction.
func (e *Engine) aiProfilesSave(ctx context.Context, state aiProfilesState, updatedAt int64, clearTombstoneID string) error {
	if _, err := e.aiOwnerID(ctx); err != nil {
		return err
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return ipc.WrapError(ipc.CodeInternal, msg.T("Unable to encode the AI model profile"), err)
	}
	return e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
		}).Create(&store.Setting{Key: store.AIProfilesSettingKeyForUser(ipc.OwnerID(ctx)), Value: string(encoded), UpdatedAt: updatedAt}).Error; err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		if clearTombstoneID != "" {
			tombstone := e.store.Query().SyncTombstone
			if _, err := store.QueryOn(e.store.GORM(), tx, tombstone.WithContext(ctx)).
				Where(tombstone.ID.Eq(clearTombstoneID)).
				Where(ownerConditions(ctx, tombstone.TableName())...).
				Delete(); err != nil {
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
		}
		return nil
	})
}

// revealAIProfileKey restores the persisted form to payload plaintext: an empty string passes through, everything else is decrypted via the vault;
// non-envelope or undecryptable values uniformly report a decryption failure.
func (e *Engine) revealAIProfileKey(ctx context.Context, stored string) (string, error) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		return "", err
	}
	if stored == "" {
		return "", nil
	}
	if e.vault == nil {
		return "", ipc.NewError(ipc.CodeVaultLocked, msg.T("The credential vault is unavailable; the AI model profile key cannot be read"))
	}
	return e.vault.DecryptSecret(ctx, stored)
}

// protectAIProfileKey turns payload plaintext into the persisted envelope; the caller must already have passed requireVault.
func (e *Engine) protectAIProfileKey(ctx context.Context, plaintext string) (string, error) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		return "", err
	}
	if plaintext == "" {
		return "", nil
	}
	return e.vault.EncryptSecret(ctx, plaintext)
}

func (e *Engine) knownHostByID(ctx context.Context, id string) (store.KnownHostRow, bool, error) {
	knownHost := e.store.Query().KnownHostRow
	row, err := knownHost.WithContext(ctx).
		Where(knownHost.ID.Eq(id)).
		Where(ownerConditions(ctx, knownHost.TableName())...).
		First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return store.KnownHostRow{}, false, nil
	}
	if err != nil {
		return store.KnownHostRow{}, false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return *row, true, nil
}

// knownHostTombstoneMetaPrefix is the setting key prefix for known_host conflict-tombstone triple metadata.
// The sync_tombstone table only has (id, kind, deleted_at), so the triple must be stored on the side; otherwise a re-propagated tombstone degrades to
// user-deletion semantics and downstream devices would mistakenly delete the newer winning incarnation. Metadata follows the highest revision (guaranteed by the write gate).
const knownHostTombstoneMetaPrefix = "sync.kh_tombstone."

// knownHostSilentPrefix marks a conflict tombstone whose metadata was deleted from the server of an encrypted account.
// Without the metadata it would read as a deletion by the user, so it is kept for this side and never sent.
const knownHostSilentPrefix = "sync.kh_silent."

func knownHostSilentPrefixForUser(ctx context.Context) string {
	if ownerID := ipc.OwnerID(ctx); ownerID != "" {
		return knownHostSilentPrefix + ownerID + "."
	}
	return knownHostSilentPrefix
}

// knownHostSilentTombstones returns the ids of the tombstones that are not sent.
func (e *Engine) knownHostSilentTombstones(ctx context.Context) (map[string]bool, error) {
	prefix := knownHostSilentPrefixForUser(ctx)
	values, err := e.store.SettingListPrefix(ctx, prefix)
	if err != nil {
		return nil, err
	}
	silent := make(map[string]bool, len(values))
	for key := range values {
		silent[strings.TrimPrefix(key, prefix)] = true
	}
	return silent, nil
}

type knownHostTombstoneMeta struct {
	Host    string `json:"host"`
	Port    int32  `json:"port"`
	KeyType string `json:"keyType"`
}

func knownHostTombstoneMetaKey(id string) string {
	return knownHostTombstoneMetaPrefix + id
}

func knownHostTombstoneMetaPrefixForUser(ctx context.Context) string {
	if ownerID := ipc.OwnerID(ctx); ownerID != "" {
		return knownHostTombstoneMetaPrefix + ownerID + "."
	}
	return knownHostTombstoneMetaPrefix
}

func knownHostTombstoneMetaKeyForUser(ctx context.Context, id string) string {
	return knownHostTombstoneMetaPrefixForUser(ctx) + id
}

// knownHostTombstoneRecordTx writes/merges a known_host tombstone in a transaction: sync_tombstone merges revisions via
// max; conflict triple metadata is written only when this revision is not behind the existing tombstone (user deletion
// passes nil, meaning clear metadata). The gate is evaluated after the tombstone merge, so it equals "new revision >= old revision";
// when conflict tombstones of two different triples land concurrently, the metadata deterministically follows the highest revision, never mixing tombstones.
func (e *Engine) knownHostTombstoneRecordTx(ctx context.Context, tx *gorm.DB, id string, deletedAt int64, conflict *knownHostTombstoneMeta) error {
	if err := tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "owner_id"}, {Name: "id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"deleted_at": store.MaxExpression(tx, "sync_tombstone", "deleted_at", nil),
		}),
		Where: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Name: "owner_id"}, Value: ipc.OwnerID(ctx)}}},
	}).Create(&store.SyncTombstone{ID: id, Kind: KindKnownHost, DeletedAt: deletedAt, OwnerID: ipc.OwnerID(ctx)}).Error; err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	tombstone := e.store.Query().SyncTombstone
	merged, err := store.QueryOn(e.store.GORM(), tx, tombstone.WithContext(ctx)).
		Where(tombstone.ID.Eq(id)).
		Where(ownerConditions(ctx, tombstone.TableName())...).
		First()
	if err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	if deletedAt < merged.DeletedAt {
		return nil
	}
	setting := e.store.Query().Setting
	if _, err := store.QueryOn(e.store.GORM(), tx, setting.WithContext(ctx)).Where(setting.Key.Eq(knownHostSilentPrefixForUser(ctx) + id)).Delete(); err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	if conflict != nil {
		encoded, err := json.Marshal(conflict)
		if err != nil {
			return ipc.WrapError(ipc.CodeInternal, msg.T("Unable to encode the conflict deletion marker metadata"), err)
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
		}).Create(&store.Setting{Key: knownHostTombstoneMetaKeyForUser(ctx, id), Value: string(encoded), UpdatedAt: deletedAt}).Error; err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		return nil
	}
	if _, err := store.QueryOn(e.store.GORM(), tx, setting.WithContext(ctx)).Where(setting.Key.Eq(knownHostTombstoneMetaKeyForUser(ctx, id))).Delete(); err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return nil
}

// knownHostTombstoneMetas reads the current user's known_host conflict-tombstone metadata for restoring the triple when tombstones are re-propagated.
func (e *Engine) knownHostTombstoneMetas(ctx context.Context) (map[string]knownHostTombstoneMeta, error) {
	prefix := knownHostTombstoneMetaPrefixForUser(ctx)
	values, err := e.store.SettingListPrefix(ctx, prefix)
	if err != nil {
		return nil, err
	}
	metas := make(map[string]knownHostTombstoneMeta, len(values))
	for key, value := range values {
		var meta knownHostTombstoneMeta
		if err := json.Unmarshal([]byte(value), &meta); err != nil {
			continue
		}
		metas[strings.TrimPrefix(key, prefix)] = meta
	}
	return metas, nil
}

// knownHostTombstoneLoser tombstones the loser of a triple conflict at the winner's revision (an existing later tombstone is kept).
// A local live row with the same ID (an incarnation with a different triple than the loser) must not coexist with a same-ID tombstone: the ambiguous
// object slot would keep the server from converging, and a later same-ID tombstone would mistakenly delete it. The incarnation yields its original ID
// in the same transaction - the trusted content is preserved verbatim under a fresh ID (same revision, no duplicate object), and the original ID is
// tombstoned for the remote loser; when other devices pull that tombstone, the original-ID row is already gone locally, so they only merge the tombstone
// record and never touch the re-IDed incarnation.
func (e *Engine) knownHostTombstoneLoser(ctx context.Context, payload knownHostObject, incarnation *store.KnownHostRow, winnerAddedAt int64) error {
	return e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		knownHost := e.store.Query().KnownHostRow
		if incarnation != nil {
			newID, err := e.knownHostReincarnationID(incarnation)
			if err != nil {
				return err
			}
			if _, err := store.QueryOn(e.store.GORM(), tx, knownHost.WithContext(ctx)).
				Where(knownHost.ID.Eq(incarnation.ID)).
				Where(ownerConditions(ctx, knownHost.TableName())...).
				UpdateColumns(map[string]any{"id": newID}); err != nil {
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
		} else if _, err := store.QueryOn(e.store.GORM(), tx, knownHost.WithContext(ctx)).
			Where(knownHost.ID.Eq(payload.ID), knownHost.Host.Eq(payload.Host), knownHost.Port.Eq(payload.Port), knownHost.KeyType.Eq(payload.KeyType)).
			Where(ownerConditions(ctx, knownHost.TableName())...).
			Delete(); err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		return e.knownHostTombstoneRecordTx(ctx, tx, payload.ID, winnerAddedAt, &knownHostTombstoneMeta{Host: payload.Host, Port: payload.Port, KeyType: payload.KeyType})
	})
}

// knownHostReincarnationID generates a new ID for the incarnation: content and addedAt stay unchanged, but the new payload must beat the old payload
// in the same-revision hash tiebreak. Old-ID replicas on other devices therefore only take the displaced path (keeping the new ID) when meeting the
// re-IDed object and never tombstone the new ID in reverse; the path destroying both old and new IDs is constructively excluded.
func (e *Engine) knownHostReincarnationID(incarnation *store.KnownHostRow) (string, error) {
	oldPayload, err := marshalObject(knownHostObject{
		ID: incarnation.ID, Host: incarnation.Host, Port: incarnation.Port, KeyType: incarnation.KeyType,
		Fingerprint: incarnation.Fingerprint, AddedAt: incarnation.AddedAt,
	})
	if err != nil {
		return "", err
	}
	for {
		candidate := ids.New()
		newPayload, err := marshalObject(knownHostObject{
			ID: candidate, Host: incarnation.Host, Port: incarnation.Port, KeyType: incarnation.KeyType,
			Fingerprint: incarnation.Fingerprint, AddedAt: incarnation.AddedAt,
		})
		if err != nil {
			return "", err
		}
		if remoteWins(incarnation.AddedAt, incarnation.AddedAt, newPayload, oldPayload) {
			return candidate, nil
		}
	}
}

// knownHostUpsert writes idempotently by ID and preserves the peer revision added_at; the loser row of a triple conflict and its tombstone are cleared in the same transaction.
// The write binds to the snapshot the planner's LWW decision was made on (nil for a known host that did not exist locally): the equal-revision winner lands only while that
// snapshot is still current, and a concurrent write is never overwritten. op_token is cleared in the assignments, so a sync apply still invalidates the accept token.
func (e *Engine) knownHostUpsert(ctx context.Context, payload knownHostObject, displacedID string, snapshot *store.KnownHostRow) error {
	return e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		knownHost := e.store.Query().KnownHostRow
		if displacedID != "" {
			if _, err := store.QueryOn(e.store.GORM(), tx, knownHost.WithContext(ctx)).
				Where(knownHost.ID.Eq(displacedID)).
				Where(ownerConditions(ctx, knownHost.TableName())...).
				Delete(); err != nil {
				return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
			}
			if err := e.knownHostTombstoneRecordTx(ctx, tx, displacedID, payload.AddedAt, &knownHostTombstoneMeta{Host: payload.Host, Port: payload.Port, KeyType: payload.KeyType}); err != nil {
				return err
			}
		}
		row := &store.KnownHostRow{ID: payload.ID, Host: payload.Host, Port: payload.Port, KeyType: payload.KeyType, Fingerprint: payload.Fingerprint, AddedAt: payload.AddedAt, OwnerID: ipc.OwnerID(ctx)}
		columns := []string{"host", "port", "key_type", "fingerprint", "added_at", "op_token"}
		if snapshot != nil && snapshot.Fingerprint != payload.Fingerprint {
			// Rotation: the stored key material belongs to the old fingerprint. The
			// fingerprint-only payload cannot transport the new key, so clear the stale
			// material instead of pairing the new fingerprint with the old public key;
			// the next verified accept refills it (KnownHostFillKeyMaterial / PutHostKey).
			columns = append(columns, "key")
		}
		if snapshot == nil {
			if err := store.UpsertOwnerGuardedExpected(ctx, tx, row, columns, 0); err != nil {
				return err
			}
		} else {
			if _, err := store.UpsertOwnerGuardedExpectedContent(ctx, tx, row, columns, snapshot); err != nil {
				return err
			}
		}
		tombstone := e.store.Query().SyncTombstone
		if _, err := store.QueryOn(e.store.GORM(), tx, tombstone.WithContext(ctx)).
			Where(tombstone.ID.Eq(payload.ID)).
			Where(ownerConditions(ctx, tombstone.TableName())...).
			Delete(); err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		setting := e.store.Query().Setting
		if _, err := store.QueryOn(e.store.GORM(), tx, setting.WithContext(ctx)).
			Where(setting.Key.In(knownHostTombstoneMetaKeyForUser(ctx, payload.ID), knownHostSilentPrefixForUser(ctx)+payload.ID)).Delete(); err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		return nil
	})
}
