package store

import (
	"context"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	syncKnownHostOptInPrefix = "sync.optin.known_host."
	syncAIProfileOptInPrefix = "sync.optin.ai_profile."
)

const (
	SyncTombstoneKindKnownHost = "known_host"
	SyncTombstoneKindAIProfile = "ai_profile"
	SyncTombstoneKindAIGrant   = "ai_grant"
)

func knownHostOptInKey(userID string) string { return syncKnownHostOptInPrefix + userID }
func aiProfileOptInKey(userID string) string { return syncAIProfileOptInPrefix + userID }

// SetLinkedUser sets how a request without an identity finds the account this device syncs with. resolve may read the
// database and is never called inside a transaction.
func (s *Store) SetLinkedUser(resolve func(context.Context) (string, bool)) {
	s.linkedUser.Store(&resolve)
}

// SyncUser is the account whose sync switches decide whether a deletion is recorded: the identity of the request, or else
// the linked account of the device, whose requests carry none. The data itself still belongs to ipc.OwnerID.
func (s *Store) SyncUser(ctx context.Context) (string, bool) {
	if userID, ok := ipc.UserIDFromContext(ctx); ok {
		return userID, true
	}
	if resolve := s.linkedUser.Load(); resolve != nil {
		return (*resolve)(ctx)
	}
	return "", false
}

func (s *Store) syncTombstonePut(ctx context.Context, db *gorm.DB, id, kind string, deletedAt int64) error {
	return db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "owner_id"}, {Name: "id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"deleted_at": MaxExpression(db, "sync_tombstone", "deleted_at", nil),
		}),
		Where: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: clause.Column{Name: "owner_id"}, Value: ipc.OwnerID(ctx)}}},
	}).Create(&SyncTombstone{ID: id, Kind: kind, DeletedAt: deletedAt, OwnerID: ipc.OwnerID(ctx)}).Error
}

func (s *Store) SyncTombstoneRecord(ctx context.Context, id, kind string, deletedAt int64) error {
	if err := s.syncTombstonePut(ctx, s.db, id, kind, deletedAt); err != nil {
		return dbError(err)
	}
	return nil
}

// SyncTombstoneTime returns when an object was deleted, or 0.
func (s *Store) SyncTombstoneTime(ctx context.Context, id string) (int64, error) {
	tombstone := s.q.SyncTombstone
	row, err := tombstone.WithContext(ctx).Where(tombstone.ID.Eq(id)).Where(ownerConditions(ctx, tombstone.TableName())...).First()
	if isNoRows(err) {
		return 0, nil
	}
	if err != nil {
		return 0, dbError(err)
	}
	return row.DeletedAt, nil
}

func (s *Store) syncOptInGet(ctx context.Context, key string) (bool, error) {
	raw, found, err := s.SettingGet(ctx, key)
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	return raw == "1", nil
}

func syncOptInValue(enabled bool) string {
	if enabled {
		return "1"
	}
	return "0"
}

func (s *Store) KnownHostSyncOptIn(ctx context.Context, userID string) (bool, error) {
	if userID == "" {
		return false, badParam(msg.Errorf("You must sign in to an account before turning on known hosts sync"))
	}
	return s.syncOptInGet(ctx, knownHostOptInKey(userID))
}

func (s *Store) SetKnownHostSyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if userID == "" {
		return badParam(msg.Errorf("You must sign in to an account before turning on known hosts sync"))
	}
	return s.SettingSet(ctx, knownHostOptInKey(userID), syncOptInValue(enabled))
}

func (s *Store) AIProfileSyncOptIn(ctx context.Context, userID string) (bool, error) {
	if userID == "" {
		return false, badParam(msg.Errorf("You must sign in to an account before turning on AI model profile sync"))
	}
	return s.syncOptInGet(ctx, aiProfileOptInKey(userID))
}

func (s *Store) SetAIProfileSyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if userID == "" {
		return badParam(msg.Errorf("You must sign in to an account before turning on AI model profile sync"))
	}
	return s.SettingSet(ctx, aiProfileOptInKey(userID), syncOptInValue(enabled))
}

func (s *Store) AIPermissionSyncOptIn(ctx context.Context, userID string) (bool, error) {
	if userID == "" {
		return false, badParam(msg.Errorf("You must sign in to an account before turning on AI permission sync"))
	}
	return s.syncOptInGet(ctx, "sync.optin.ai_permission."+userID)
}

func (s *Store) SetAIPermissionSyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if userID == "" {
		return badParam(msg.Errorf("You must sign in to an account before turning on AI permission sync"))
	}
	return s.SettingSet(ctx, "sync.optin.ai_permission."+userID, syncOptInValue(enabled))
}

func (s *Store) PreferencesSyncOptIn(ctx context.Context, userID string) (bool, error) {
	if userID == "" {
		return false, badParam(msg.Errorf("You must sign in to an account before turning on appearance and shortcut sync"))
	}
	return s.syncOptInGet(ctx, "sync.optin.preferences."+userID)
}

func (s *Store) SetPreferencesSyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if userID == "" {
		return badParam(msg.Errorf("You must sign in to an account before turning on appearance and shortcut sync"))
	}
	return s.SettingSet(ctx, "sync.optin.preferences."+userID, syncOptInValue(enabled))
}

func (s *Store) AIGrantSyncOptIn(ctx context.Context, userID string) (bool, error) {
	if userID == "" {
		return false, badParam(msg.Errorf("You must sign in to an account before turning on AI authorization sync"))
	}
	return s.syncOptInGet(ctx, "sync.optin.ai_grant."+userID)
}

func (s *Store) SetAIGrantSyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if userID == "" {
		return badParam(msg.Errorf("You must sign in to an account before turning on AI authorization sync"))
	}
	return s.SettingSet(ctx, "sync.optin.ai_grant."+userID, syncOptInValue(enabled))
}

// syncOptInGetOr reads an opt-in switch that falls back to fallback while unset.
func (s *Store) syncOptInGetOr(ctx context.Context, key string, fallback bool) (bool, error) {
	raw, found, err := s.SettingGet(ctx, key)
	if err != nil {
		return false, err
	}
	if !found {
		return fallback, nil
	}
	return raw == "1", nil
}

// syncOptInUser requires an account for a sync opt-in; signedOut is the message that names the content.
func syncOptInUser(userID, signedOut string) error {
	if userID == "" {
		return badParam(errors.New(signedOut))
	}
	return nil
}

func (s *Store) StateRuleSyncOptIn(ctx context.Context, userID string) (bool, error) {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on status rule sync")); err != nil {
		return false, err
	}
	return s.syncOptInGetOr(ctx, "sync.optin.state_rule."+userID, true)
}

func (s *Store) SetStateRuleSyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on status rule sync")); err != nil {
		return err
	}
	return s.SettingSet(ctx, "sync.optin.state_rule."+userID, syncOptInValue(enabled))
}

func (s *Store) SkillSyncOptIn(ctx context.Context, userID string) (bool, error) {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on AI skill sync")); err != nil {
		return false, err
	}
	return s.syncOptInGetOr(ctx, "sync.optin.skill."+userID, true)
}

func (s *Store) SetSkillSyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on AI skill sync")); err != nil {
		return err
	}
	return s.SettingSet(ctx, "sync.optin.skill."+userID, syncOptInValue(enabled))
}

// MemorySyncOptIn defaults off: AI memory may hold sensitive notes, so it syncs only when the user opts in.
func (s *Store) MemorySyncOptIn(ctx context.Context, userID string) (bool, error) {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on AI memory sync")); err != nil {
		return false, err
	}
	return s.syncOptInGetOr(ctx, "sync.optin.memory."+userID, false)
}

func (s *Store) SetMemorySyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on AI memory sync")); err != nil {
		return err
	}
	return s.SettingSet(ctx, "sync.optin.memory."+userID, syncOptInValue(enabled))
}

// CronSyncOptIn defaults off: synced scheduled jobs carry AI prompts and only ever run on the device they are bound to.
func (s *Store) CronSyncOptIn(ctx context.Context, userID string) (bool, error) {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on scheduled task sync")); err != nil {
		return false, err
	}
	return s.syncOptInGetOr(ctx, "sync.optin.cron."+userID, false)
}

func (s *Store) SetCronSyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on scheduled task sync")); err != nil {
		return err
	}
	return s.SettingSet(ctx, "sync.optin.cron."+userID, syncOptInValue(enabled))
}

// AnyCronSyncOptIn reports whether scheduled jobs sync for any account used on this device.
func (s *Store) AnyCronSyncOptIn(ctx context.Context) (bool, error) {
	values, err := s.SettingListPrefix(ctx, "sync.optin.cron.")
	if err != nil {
		return false, err
	}
	for _, value := range values {
		if value == syncOptInValue(true) {
			return true, nil
		}
	}
	return false, nil
}

// VoiceSyncOptIn defaults on like AI model profiles: voice input profiles carry keys, which sync only while the
// credential vault is unlocked.
func (s *Store) VoiceSyncOptIn(ctx context.Context, userID string) (bool, error) {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on voice input sync")); err != nil {
		return false, err
	}
	return s.syncOptInGetOr(ctx, "sync.optin.voice."+userID, true)
}

func (s *Store) SetVoiceSyncOptIn(ctx context.Context, userID string, enabled bool) error {
	if err := syncOptInUser(userID, msg.T("You must sign in to an account before turning on voice input sync")); err != nil {
		return err
	}
	return s.SettingSet(ctx, "sync.optin.voice."+userID, syncOptInValue(enabled))
}

// VoiceProfilesDeleteTx writes the voice profile list after a delete and, in the same transaction, records the
// tombstone only when userID's voice input sync is on (default on), as AIProfilesDeleteTx does for AI model
// profiles: without an account identity, or with sync off, the delete stays local and the synced copy survives.
func (s *Store) VoiceProfilesDeleteTx(ctx context.Context, userID, key, value, tombstoneID, kind string, deletedAt int64) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		optIn := userID != ""
		if optIn {
			setting := s.q.Setting
			row, err := s.queryOn(tx, setting.WithContext(ctx)).Where(setting.Key.Eq("sync.optin.voice." + userID)).First()
			if err != nil && !isNoRows(err) {
				return err
			}
			if err == nil {
				optIn = row.Value == "1"
			}
		}
		if err := settingUpsert(ctx, tx, key, value, deletedAt); err != nil {
			return err
		}
		if !optIn {
			return nil
		}
		return s.syncTombstonePut(ctx, tx, tombstoneID, kind, deletedAt)
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

// SettingSetWithTombstone writes a setting and records the deletion of the
// caller's sync object id in one transaction, for stores that keep several
// objects in one setting.
func (s *Store) SettingSetWithTombstone(ctx context.Context, key, value, id, kind string, deletedAt int64) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := settingUpsert(ctx, tx, key, value, deletedAt); err != nil {
			return err
		}
		return s.syncTombstonePut(ctx, tx, id, kind, deletedAt)
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

func (s *Store) AIProfilesDeleteTx(ctx context.Context, stateJSON string, tombstoneID string, deletedAt int64) error {
	userID, hasIdentity := s.SyncUser(ctx)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		optIn := hasIdentity
		if hasIdentity {
			setting := s.q.Setting
			row, err := s.queryOn(tx, setting.WithContext(ctx)).Where(setting.Key.Eq(aiProfileOptInKey(userID))).First()
			if err != nil && !isNoRows(err) {
				return err
			}
			if err == nil {
				optIn = row.Value == "1"
			}
		}
		if err := settingUpsert(ctx, tx, AIProfilesSettingKeyForUser(ipc.OwnerID(ctx)), stateJSON, deletedAt); err != nil {
			return err
		}
		if !optIn {
			return nil
		}
		return s.syncTombstonePut(ctx, tx, tombstoneID, SyncTombstoneKindAIProfile, deletedAt)
	})
	if err != nil {
		return dbError(err)
	}
	return nil
}

// SyncStateKnown reports whether this device has seen the object in the user's account.
func (s *Store) SyncStateKnown(ctx context.Context, userID, objectID string) (bool, error) {
	state := s.q.SyncState
	count, err := state.WithContext(ctx).Where(state.UserID.Eq(userID), state.ObjectID.Eq(objectID)).Count()
	if err != nil {
		return false, dbError(err)
	}
	return count > 0, nil
}
