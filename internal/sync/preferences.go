package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const preferenceObjectPrefix = "preference:"

// aiGrantFutureTolerance bounds how far ahead of the local clock a remote grant revision may be.
const aiGrantFutureTolerance = 5 * time.Minute

// aiGrantObjectID prefixes split the ai_grant kind into its three entity families (see object.go).
const (
	aiGrantDevicePrefix = "device/"
	aiGrantRulePrefix   = "rule/"
	aiGrantModePrefix   = "mode/"
	// aiGrantScopedRulePrefix is deliberately not prefixed by "rule/" (see guard.AIGrantSyncScopedRulePrefix).
	aiGrantScopedRulePrefix = guard.AIGrantSyncScopedRulePrefix
)

func (e *Engine) collectAIPermission(ctx context.Context, objects map[string]localObject) error {
	if _, err := e.aiOwnerID(ctx); err != nil {
		return err
	}
	setting := e.store.Query().Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(guard.PermissionSettingKeyForUser(ctx))).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	var config guard.Config
	if err := json.Unmarshal([]byte(row.Value), &config); err != nil {
		return ipc.WrapError(ipc.CodeBadParam, msg.T("AI permission configuration data is corrupted"), err)
	}
	config = config.Normalized()
	payload, err := marshalObject(aiPermissionObject{ID: "global", Mode: string(config.Mode), DangerRules: config.DangerRules, UpdatedAt: row.UpdatedAt})
	if err != nil {
		return err
	}
	objects["global"] = localObject{KindAIPermission, payload}
	return nil
}

func (e *Engine) collectPreferences(ctx context.Context, userID string, objects map[string]localObject, report *SyncReport) error {
	prefix := account.PreferenceUserKeyPrefix(userID)
	rows, err := e.store.SettingRowsWithPrefix(ctx, prefix)
	if err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	put := func(key, value string, updatedAt int64) error {
		id := preferenceObjectPrefix + key
		payload, err := marshalObject(preferenceObject{ID: id, Key: key, Value: json.RawMessage(value), UpdatedAt: updatedAt})
		if err != nil {
			return err
		}
		objects[id] = localObject{KindPreference, payload}
		return nil
	}
	for _, row := range rows {
		key := strings.TrimPrefix(row.Key, prefix)
		if !account.PreferenceKeySynced(key) {
			continue
		}
		normalized, err := account.NormalizePreferenceValue(key, json.RawMessage(row.Value))
		if err != nil {
			if account.PreferenceKeyMerged(key) {
				if err := e.skipDamagedList(ctx, userID, key, report); err != nil {
					return err
				}
			}
			continue
		}
		if err := put(key, normalized, row.UpdatedAt); err != nil {
			return err
		}
	}
	return e.collectElsewherePreferences(applyingRemote(ctx), userID, report, put)
}

// settingRow reads one settings row with its revision (updated_at); found=false means the row does not exist.
func (e *Engine) settingRow(ctx context.Context, key string) (string, int64, bool, error) {
	setting := e.store.Query().Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(key)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return row.Value, row.UpdatedAt, true, nil
}

// deviceModeClocks reads the per-device mode revisions; unreadable data counts as empty, which makes every entry
// fall back to the row revision.
func (e *Engine) deviceModeClocks(ctx context.Context) map[string]int64 {
	clocks := map[string]int64{}
	value, _, found, err := e.settingRow(ctx, guard.DeviceModeClockSettingKeyForUser(ctx))
	if err != nil || !found || value == "" || json.Unmarshal([]byte(value), &clocks) != nil || clocks == nil {
		return map[string]int64{}
	}
	return clocks
}

func (e *Engine) putDeviceModeClocks(ctx context.Context, clocks map[string]int64, updatedAt int64) error {
	encoded, err := json.Marshal(clocks)
	if err != nil {
		return err
	}
	return e.settingPut(ctx, guard.DeviceModeClockSettingKeyForUser(ctx), string(encoded), updatedAt)
}

// generalAIMode is the mode of this device for hosts without one of their own.
func (e *Engine) generalAIMode(ctx context.Context) (guard.Mode, error) {
	config, err := guard.GeneralConfig(ctx, e.store)
	return config.Mode, err
}

func modeClock(clocks map[string]int64, deviceID string, rowRevision int64) int64 {
	if clock := clocks[deviceID]; clock > 0 {
		return clock
	}
	return rowRevision
}

func aiGrantModeValid(mode guard.Mode) bool {
	return mode.Valid()
}

func aiGrantKindStrings(kinds []guard.GrantKind) []string {
	values := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		values = append(values, string(kind))
	}
	return values
}

// collectAIGrantObjects emits one object per device grant, grant rule, and per-device permission mode;
// grants and rules carry per-entry revisions, modes share the mode map row's revision as their LWW clock (same tradeoff as ai_profiles).
// Grants, rules, and modes use the request owner's settings keys; the sync object IDs and payload shapes stay unchanged.
func (e *Engine) collectAIGrantObjects(ctx context.Context, objects map[string]localObject) error {
	if _, err := e.aiOwnerID(ctx); err != nil {
		return err
	}
	value, _, found, err := e.settingRow(ctx, guard.DeviceGrantsSettingKeyForUser(ctx))
	if err != nil {
		return err
	}
	if found && value != "" {
		grants, err := guard.DecodeDeviceGrants(value)
		if err != nil {
			return ipc.WrapError(ipc.CodeBadParam, msg.T("AI device authorization data is corrupted"), err)
		}
		for _, grant := range grants.Current {
			id := aiGrantDevicePrefix + grant.DeviceID
			payload, err := marshalObject(aiGrantDeviceObject{ID: id, DeviceID: grant.DeviceID, Kinds: aiGrantKindStrings(grant.Kinds), UpdatedAt: grant.UpdatedAt})
			if err != nil {
				return err
			}
			objects[id] = localObject{KindAIGrant, payload}
		}
	}
	value, _, found, err = e.settingRow(ctx, guard.GrantRulesSettingKeyForUser(ctx))
	if err != nil {
		return err
	}
	if found && value != "" {
		rules, err := guard.DecodeGrantRules(value)
		if err != nil {
			return ipc.WrapError(ipc.CodeBadParam, msg.T("AI authorization rule data is corrupted"), err)
		}
		for _, rule := range rules.Current {
			id := guard.RuleSyncObjectID(rule)
			payload, err := marshalObject(aiGrantRuleObjectFor(id, rule))
			if err != nil {
				return err
			}
			objects[id] = localObject{KindAIGrant, payload}
		}
	}
	value, revision, found, err := e.settingRow(ctx, guard.DevicePermissionSettingKeyForUser(ctx))
	if err != nil {
		return err
	}
	if found && value != "" {
		var modes map[string]guard.Mode
		if err := json.Unmarshal([]byte(value), &modes); err != nil {
			return ipc.WrapError(ipc.CodeBadParam, msg.T("AI device permission mode data is corrupted"), err)
		}
		clocks := e.deviceModeClocks(ctx)
		for deviceID, mode := range modes {
			if !aiGrantModeValid(mode) {
				continue
			}
			id := aiGrantModePrefix + deviceID
			payload, err := marshalObject(aiGrantModeObject{ID: id, DeviceID: deviceID, Mode: string(mode), UpdatedAt: modeClock(clocks, deviceID, revision)})
			if err != nil {
				return err
			}
			objects[id] = localObject{KindAIGrant, payload}
		}
	}
	return nil
}

// aiGrantSettingPut writes a guard settings row back as a whole, preserving the given revision verbatim (same semantics as settingPut for ai_permission).
// Device grant and rule sets go through the guard codec so current records keep their generations.
func (e *Engine) aiGrantSettingPut(ctx context.Context, key string, value any, updatedAt int64) error {
	if _, err := e.aiOwnerID(ctx); err != nil {
		return err
	}
	var encoded string
	switch set := value.(type) {
	case guard.DeviceGrantSet:
		raw, err := set.Encode()
		if err != nil {
			return err
		}
		encoded = raw
	case guard.GrantRuleSet:
		raw, err := set.Encode()
		if err != nil {
			return err
		}
		encoded = raw
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		encoded = string(raw)
	}
	return e.settingPut(ctx, key, encoded, updatedAt)
}

func (e *Engine) applyAIPermissionObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("Applying AI permissions requires an account identity: %v"), err)
		return false, false
	}
	var payload aiPermissionObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("AI permission data is corrupted: %v"), err)
		return false, false
	}
	if payload.ID != "global" {
		report.warnf(msg.T("AI permission object ID %s is not supported"), payload.ID)
		return false, false
	}
	config := guard.Config{Mode: guard.Mode(payload.Mode), DangerRules: payload.DangerRules}.Normalized()
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the AI permission deletion marker: %v"), err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	}
	updatedAt, found, err := e.settingRevision(ctx, guard.PermissionSettingKeyForUser(ctx))
	if err != nil {
		report.warnf(msg.T("Unable to read the AI permission settings: %v"), err)
		return false, false
	}
	if found {
		var local guard.Config
		raw, _, err := e.store.SettingGet(ctx, guard.PermissionSettingKeyForUser(ctx))
		if err != nil {
			report.warnf(msg.T("Unable to read the AI permission settings: %v"), err)
			return false, false
		}
		if err := json.Unmarshal([]byte(raw), &local); err != nil {
			report.warnf(msg.T("AI permission configuration data is corrupted: %v"), err)
			return false, false
		}
		local = local.Normalized()
		localPlaintext, err := marshalObject(aiPermissionObject{ID: "global", Mode: string(local.Mode), DangerRules: local.DangerRules, UpdatedAt: updatedAt})
		if err != nil {
			return false, false
		}
		if bytes.Equal(plaintext, localPlaintext) {
			return false, true
		}
		if !remoteTakes(ctx, payload.UpdatedAt, updatedAt, plaintext, localPlaintext) {
			return false, false
		}
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return false, false
	}
	if err := e.putAIPermission(ctx, string(encoded), len(config.DangerRules) > 0, payload.UpdatedAt); err != nil {
		report.warnf(msg.T("Failed to apply the AI permission configuration: %v"), err)
		return false, false
	}
	if err := e.clearTombstone(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Failed to clear AI permission deletion markers: %v"), err)
		return false, false
	}
	return true, false
}

// putAIPermission stores the settings of an app and ends the restriction of an account whose settings were deleted from
// the server, see package restricted. Only rules replace lost block rules, and nothing here replaces the lost mode of a
// host.
func (e *Engine) putAIPermission(ctx context.Context, value string, rules bool, updatedAt int64) error {
	key := guard.PermissionSettingKeyForUser(ctx)
	mark, marked, err := restricted.In(ctx, e.store, restricted.Permission)
	if err != nil {
		return err
	}
	rulesLost, hostLost, known := restricted.Parts(mark)
	next := restricted.Of(rulesLost && !rules, hostLost)
	if !marked || !known || next == mark && mark != restricted.Mark {
		return e.settingPut(ctx, key, value, updatedAt)
	}
	userID, _ := ipc.UserIDFromContext(ctx)
	return e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{workspaceColumn("key")}, DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"})}).
			Create(&store.Setting{Key: key, Value: value, UpdatedAt: updatedAt}).Error; err != nil {
			return err
		}
		row := tx.Where(clause.Eq{Column: workspaceColumn("key"), Value: restricted.Key(restricted.Permission, userID)})
		if next != restricted.Mark {
			return row.Model(&store.Setting{}).UpdateColumn("value", next).Error
		}
		return row.Delete(&store.Setting{}).Error
	})
}

func (e *Engine) applyAIGrantObject(ctx context.Context, objectID string, plaintext []byte, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("Applying AI authorizations requires an account identity: %v"), err)
		return false, false
	}
	// A remote revision far in the future would outrank every later revocation tombstone (LWW), so such
	// objects are refused until the clock catches up.
	var clock struct {
		UpdatedAt int64 `json:"updatedAt"`
	}
	if err := unmarshalObject(plaintext, &clock); err == nil && clock.UpdatedAt > time.Now().Add(aiGrantFutureTolerance).UnixMilli() {
		report.warnf(msg.T("The timestamp of AI authorization object %s is ahead of the local clock; rejected"), objectID)
		report.markUnresolvedRef(objectID)
		return false, false
	}
	switch {
	case strings.HasPrefix(objectID, aiGrantDevicePrefix):
		return e.applyAIGrantDevice(ctx, plaintext, report)
	case strings.HasPrefix(objectID, aiGrantRulePrefix), strings.HasPrefix(objectID, aiGrantScopedRulePrefix):
		return e.applyAIGrantRule(ctx, plaintext, report)
	case strings.HasPrefix(objectID, aiGrantModePrefix):
		return e.applyAIGrantMode(ctx, plaintext, report)
	default:
		report.warnf(msg.T("AI authorization object ID %s is not supported"), objectID)
		return false, false
	}
}

func (e *Engine) applyAIGrantDevice(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("Applying AI authorizations requires an account identity: %v"), err)
		return false, false
	}
	var payload aiGrantDeviceObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("AI authorization data is corrupted: %v"), err)
		return false, false
	}
	// DeviceID is normalized exactly like guard.Grant trims it locally; the object ID must match the normalized form,
	// keeping LWW and tombstone identity (recorded by the guard trimmed) consistent.
	payload.DeviceID = strings.TrimSpace(payload.DeviceID)
	if payload.ID != aiGrantDevicePrefix+payload.DeviceID || payload.DeviceID == "" {
		report.warnf(msg.T("AI authorization object ID %s is not supported"), payload.ID)
		return false, false
	}
	kinds, err := guard.ParseGrantKinds(payload.Kinds)
	if err != nil {
		report.warnf(msg.T("AI authorization object %s has an invalid kind: %v"), payload.ID, err)
		return false, false
	}
	if err := e.validateAIGrantTarget(ctx, payload.DeviceID); err != nil {
		report.warnf(msg.T("AI authorization target validation failed: %v"), err)
		return false, false
	}
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for AI authorization %s: %v"), payload.ID, err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	}
	value, revision, _, err := e.settingRow(ctx, guard.DeviceGrantsSettingKeyForUser(ctx))
	if err != nil {
		report.warnf(msg.T("Unable to read the AI device authorizations: %v"), err)
		return false, false
	}
	grants, err := guard.DecodeDeviceGrants(value)
	if err != nil {
		report.warnf(msg.T("AI device authorization data is corrupted: %v"), err)
		return false, false
	}
	local, exists := grants.Current[payload.DeviceID]
	if exists {
		localPlaintext, err := marshalObject(aiGrantDeviceObject{ID: payload.ID, DeviceID: local.DeviceID, Kinds: aiGrantKindStrings(local.Kinds), UpdatedAt: local.UpdatedAt})
		if err != nil {
			return false, false
		}
		if bytes.Equal(plaintext, localPlaintext) {
			return false, true
		}
		if !remoteWins(payload.UpdatedAt, local.UpdatedAt, plaintext, localPlaintext) {
			return false, false
		}
	}
	// A device grant in the guard store is a long-term authorization, so permanence is bound
	// explicitly and a fresh generation is issued exactly like guard.Grant writes it locally.
	// Bystander records keep their generations.
	grants.Current[payload.DeviceID] = guard.DeviceGrant{DeviceID: payload.DeviceID, Kinds: kinds, Permanent: true, UpdatedAt: payload.UpdatedAt}.Renewed()
	if err := e.aiGrantSettingPut(ctx, guard.DeviceGrantsSettingKeyForUser(ctx), grants, max(revision, payload.UpdatedAt)); err != nil {
		report.warnf(msg.T("Failed to apply AI device authorization: %v"), err)
		return false, false
	}
	if err := e.clearTombstone(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Failed to clear AI authorization deletion markers: %v"), err)
		return false, false
	}
	return true, false
}

func aiGrantRuleObjectFor(id string, rule guard.GrantRule) aiGrantRuleObject {
	object := aiGrantRuleObject{
		ID: id, DeviceID: rule.DeviceID, Action: rule.Action, Path: rule.Path,
		Programs: append([]string(nil), rule.Programs...), Unattended: rule.Unattended,
		ExpiresAt: rule.ExpiresAt, CreatedAt: rule.CreatedAt, UpdatedAt: rule.UpdatedAt,
	}
	for _, kind := range rule.Kinds {
		object.Kinds = append(object.Kinds, string(kind))
	}
	if len(object.Programs) == 0 {
		object.Programs = nil
	}
	return object
}

func (e *Engine) applyAIGrantRule(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("Applying AI authorization rules requires an account identity: %v"), err)
		return false, false
	}
	var payload aiGrantRuleObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("AI authorization rule data is corrupted: %v"), err)
		return false, false
	}
	ruleID := ruleIDFromObjectID(payload.ID)
	// DeviceID and Path are normalized exactly like guard.AddRule trims them locally; the object ID must match
	// the normalized form, keeping LWW and tombstone identity (recorded by the guard trimmed) consistent.
	payload.DeviceID = strings.TrimSpace(payload.DeviceID)
	payload.Path = strings.TrimSpace(payload.Path)
	if ruleID == "" || payload.DeviceID == "" {
		report.warnf(msg.T("AI authorization rule object ID %s is not supported"), payload.ID)
		return false, false
	}
	if !guard.RuleActionSupported(payload.Action) {
		report.warnf(msg.T("The action of AI authorization rule %s is not supported: %s"), payload.ID, payload.Action)
		return false, false
	}
	scope := guard.RuleScope{Kinds: make([]guard.Kind, 0, len(payload.Kinds)), Programs: append([]string(nil), payload.Programs...), Unattended: payload.Unattended}
	for _, kind := range payload.Kinds {
		scope.Kinds = append(scope.Kinds, guard.Kind(kind))
	}
	slices.Sort(scope.Kinds)
	scope.Kinds = slices.Compact(scope.Kinds)
	slices.Sort(scope.Programs)
	scope.Programs = slices.Compact(scope.Programs)
	// A whole-device command rule from a release before 2.0.0 has no approval kinds and fails here.
	if err := guard.ValidateRuleScope(payload.Action, payload.Path, scope); err != nil {
		report.warnf(msg.T("AI authorization rule %s is not supported: %v"), payload.ID, err)
		return false, false
	}
	if len(scope.Kinds) == 0 {
		scope.Kinds = nil
	}
	if len(scope.Programs) == 0 {
		scope.Programs = nil
	}
	if err := e.validateAIGrantTarget(ctx, payload.DeviceID); err != nil {
		report.warnf(msg.T("AI authorization target validation failed: %v"), err)
		return false, false
	}
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for AI authorization rule %s: %v"), payload.ID, err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	}
	value, revision, _, err := e.settingRow(ctx, guard.GrantRulesSettingKeyForUser(ctx))
	if err != nil {
		report.warnf(msg.T("Unable to read the AI authorization rules: %v"), err)
		return false, false
	}
	rules, err := guard.DecodeGrantRules(value)
	if err != nil {
		report.warnf(msg.T("AI authorization rule data is corrupted: %v"), err)
		return false, false
	}
	applied := guard.GrantRule{
		ID: ruleID, DeviceID: payload.DeviceID, Action: payload.Action, Path: payload.Path,
		Kinds: scope.Kinds, Programs: scope.Programs, Unattended: payload.Unattended,
		ExpiresAt: payload.ExpiresAt, CreatedAt: payload.CreatedAt, UpdatedAt: payload.UpdatedAt,
	}.Renewed()
	// The prefix follows the immutable scope fields: a scoped-rule/ object must carry a scope and match its own ID,
	// and a rule/ object with a scope can only come from an unreleased build.
	if guard.RuleSyncObjectID(applied) != payload.ID {
		report.warnf(msg.T("AI authorization rule object ID %s does not match its scope fields; skipped"), payload.ID)
		return false, false
	}
	index := -1
	for i, rule := range rules.Current {
		if rule.ID == ruleID {
			index = i
			break
		}
	}
	if index >= 0 {
		local := rules.Current[index]
		if guard.RuleSyncObjectID(local) != payload.ID {
			// An older client pushing a scope-stripped copy back, or a rule whose identity differs: never overwrite.
			report.warnf(msg.T("The scope of AI authorization rule %s does not match the local rule with the same ID; skipped"), payload.ID)
			return false, false
		}
		localPlaintext, err := marshalObject(aiGrantRuleObjectFor(payload.ID, local))
		if err != nil {
			return false, false
		}
		if bytes.Equal(plaintext, localPlaintext) {
			return false, true
		}
		if !remoteWins(payload.UpdatedAt, local.UpdatedAt, plaintext, localPlaintext) {
			return false, false
		}
		rules.Current[index] = applied
	} else {
		rules.Current = append(rules.Current, applied)
	}
	if err := e.aiGrantSettingPut(ctx, guard.GrantRulesSettingKeyForUser(ctx), rules, max(revision, payload.UpdatedAt)); err != nil {
		report.warnf(msg.T("Failed to apply AI authorization rule: %v"), err)
		return false, false
	}
	if err := e.clearTombstone(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Failed to clear AI authorization rule deletion markers: %v"), err)
		return false, false
	}
	return true, false
}

func (e *Engine) applyAIGrantMode(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("Applying the AI device permission mode requires an account identity: %v"), err)
		return false, false
	}
	var payload aiGrantModeObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("AI device permission mode data is corrupted: %v"), err)
		return false, false
	}
	// DeviceID is normalized exactly like guard.SetDeviceMode trims it locally; the object ID must match the normalized form,
	// keeping LWW and tombstone identity (recorded by the guard trimmed) consistent.
	payload.DeviceID = strings.TrimSpace(payload.DeviceID)
	if payload.ID != aiGrantModePrefix+payload.DeviceID || payload.DeviceID == "" {
		report.warnf(msg.T("AI device permission mode object ID %s is not supported"), payload.ID)
		return false, false
	}
	if !aiGrantModeValid(guard.Mode(payload.Mode)) {
		report.warnf(msg.T("AI device permission mode %s is not supported: %s"), payload.ID, payload.Mode)
		return false, false
	}
	if err := e.validateAIGrantTarget(ctx, payload.DeviceID); err != nil {
		report.warnf(msg.T("AI authorization target validation failed: %v"), err)
		return false, false
	}
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for AI device permission mode %s: %v"), payload.ID, err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	}
	key := guard.DevicePermissionSettingKeyForUser(ctx)
	value, revision, found, err := e.settingRow(ctx, key)
	if err != nil {
		report.warnf(msg.T("Unable to read the AI device permission modes: %v"), err)
		return false, false
	}
	modes := map[string]guard.Mode{}
	if found && value != "" {
		if err := json.Unmarshal([]byte(value), &modes); err != nil {
			report.warnf(msg.T("AI device permission mode data is corrupted: %v"), err)
			return false, false
		}
		if modes == nil {
			modes = map[string]guard.Mode{}
		}
	}
	clocks := e.deviceModeClocks(ctx)
	if local, exists := modes[payload.DeviceID]; exists {
		localPlaintext, err := marshalObject(aiGrantModeObject{ID: payload.ID, DeviceID: payload.DeviceID, Mode: string(local), UpdatedAt: modeClock(clocks, payload.DeviceID, revision)})
		if err != nil {
			return false, false
		}
		if bytes.Equal(plaintext, localPlaintext) {
			return false, true
		}
		// Each entry has its own clock (entries written before clocks existed fall back to the row revision), so a
		// change to one device's mode can never roll back a tightening of another's.
		if !remoteWins(payload.UpdatedAt, modeClock(clocks, payload.DeviceID, revision), plaintext, localPlaintext) {
			return false, false
		}
	}
	modes[payload.DeviceID] = guard.Mode(payload.Mode)
	clocks[payload.DeviceID] = payload.UpdatedAt
	if err := e.aiGrantSettingPut(ctx, key, modes, max(revision, payload.UpdatedAt)); err != nil {
		report.warnf(msg.T("Failed to apply the AI device permission mode: %v"), err)
		return false, false
	}
	if err := e.putDeviceModeClocks(ctx, clocks, max(revision, payload.UpdatedAt)); err != nil {
		report.warnf(msg.T("Failed to record the clock for the AI device permission mode: %v"), err)
		return false, false
	}
	if err := e.clearTombstone(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Failed to clear AI device permission mode deletion markers: %v"), err)
		return false, false
	}
	return true, false
}

func (e *Engine) applyAIGrantTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("AI authorization deletion markers require an account identity: %v"), err)
		return false, false
	}
	switch {
	case strings.HasPrefix(objectID, aiGrantDevicePrefix):
		return e.applyAIGrantDeviceTombstone(ctx, objectID, deletedAt, report)
	case strings.HasPrefix(objectID, aiGrantRulePrefix), strings.HasPrefix(objectID, aiGrantScopedRulePrefix):
		return e.applyAIGrantRuleTombstone(ctx, objectID, deletedAt, report)
	case strings.HasPrefix(objectID, aiGrantModePrefix):
		return e.applyAIGrantModeTombstone(ctx, objectID, deletedAt, report)
	default:
		report.warnf(msg.T("The ID of AI authorization deletion marker %s is not supported"), objectID)
		return false, false
	}
}

func (e *Engine) applyAIGrantDeviceTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("AI authorization deletion markers require an account identity: %v"), err)
		return false, false
	}
	if err := e.validateAIGrantTarget(ctx, strings.TrimPrefix(objectID, aiGrantDevicePrefix)); err != nil {
		report.warnf(msg.T("AI authorization target validation failed: %v"), err)
		return false, false
	}
	value, revision, _, err := e.settingRow(ctx, guard.DeviceGrantsSettingKeyForUser(ctx))
	if err != nil {
		report.warnf(msg.T("Unable to read the AI device authorizations: %v"), err)
		return false, false
	}
	grants, err := guard.DecodeDeviceGrants(value)
	if err != nil {
		report.warnf(msg.T("AI device authorization data is corrupted: %v"), err)
		return false, false
	}
	deviceID := strings.TrimPrefix(objectID, aiGrantDevicePrefix)
	local, exists := grants.Current[deviceID]
	if exists && local.UpdatedAt > deletedAt {
		return false, false
	}
	if err := e.syncTombstonePut(ctx, objectID, KindAIGrant, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record AI authorization deletion markers: %v"), err)
		return false, false
	}
	if exists {
		delete(grants.Current, deviceID)
		if err := e.aiGrantSettingPut(ctx, guard.DeviceGrantsSettingKeyForUser(ctx), grants, max(revision, deletedAt)); err != nil {
			report.warnf(msg.T("Failed to apply the deletion marker for AI device authorization: %v"), err)
			return false, false
		}
	}
	return true, false
}

func (e *Engine) applyAIGrantRuleTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("AI authorization rule deletion markers require an account identity: %v"), err)
		return false, false
	}
	value, revision, _, err := e.settingRow(ctx, guard.GrantRulesSettingKeyForUser(ctx))
	if err != nil {
		report.warnf(msg.T("Unable to read the AI authorization rules: %v"), err)
		return false, false
	}
	rules, err := guard.DecodeGrantRules(value)
	if err != nil {
		report.warnf(msg.T("AI authorization rule data is corrupted: %v"), err)
		return false, false
	}
	ruleID := ruleIDFromObjectID(objectID)
	var local guard.GrantRule
	index := -1
	for i, rule := range rules.Current {
		if rule.ID == ruleID {
			index, local = i, rule
			break
		}
	}
	exists := index >= 0
	if exists && guard.RuleSyncObjectID(local) != objectID {
		// rule/<id> never deletes a scoped rule and scoped-rule/<id> never deletes a plain one.
		return false, false
	}
	if exists && local.UpdatedAt > deletedAt {
		return false, false
	}
	if exists {
		if err := e.validateAIGrantTarget(ctx, local.DeviceID); err != nil {
			report.warnf(msg.T("AI authorization target validation failed: %v"), err)
			return false, false
		}
	}
	if err := e.syncTombstonePut(ctx, objectID, KindAIGrant, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record AI authorization rule deletion markers: %v"), err)
		return false, false
	}
	if exists {
		rules.Current = append(rules.Current[:index], rules.Current[index+1:]...)
		if err := e.aiGrantSettingPut(ctx, guard.GrantRulesSettingKeyForUser(ctx), rules, max(revision, deletedAt)); err != nil {
			report.warnf(msg.T("Failed to apply the deletion marker for AI authorization rules: %v"), err)
			return false, false
		}
	}
	return true, false
}

// keptHostMode tells the user that a mode removed on another device still applies here.
func (e *Engine) keptHostMode(ctx context.Context, deviceID string) string {
	name := deviceID
	if asset, err := e.store.AssetGet(ctx, deviceID); err == nil {
		name = asset.Name
	}
	return msg.Sprintf("The AI permission mode of host %s was removed on another device. This device keeps it, because its general mode allows more. Remove it here if the general mode should apply", name)
}

// keptHostModes repeats keptHostMode for as long as it holds: the round that kept a mode says so only once.
func (e *Engine) keptHostModes(ctx context.Context) []string {
	value, revision, found, err := e.settingRow(ctx, guard.DevicePermissionSettingKeyForUser(ctx))
	if err != nil || !found || value == "" {
		return nil
	}
	modes := map[string]guard.Mode{}
	if json.Unmarshal([]byte(value), &modes) != nil || len(modes) == 0 {
		return nil
	}
	general, err := e.generalAIMode(ctx)
	if err != nil {
		return nil
	}
	clocks, kept := e.deviceModeClocks(ctx), []string{}
	for _, deviceID := range slices.Sorted(maps.Keys(modes)) {
		if !general.LooserThan(modes[deviceID]) {
			continue
		}
		deletedAt, err := e.store.SyncTombstoneTime(ctx, aiGrantModePrefix+deviceID)
		if err == nil && deletedAt > 0 && deletedAt >= modeClock(clocks, deviceID, revision) {
			kept = append(kept, e.keptHostMode(ctx, deviceID))
		}
	}
	return kept
}

func (e *Engine) applyAIGrantModeTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("AI device permission mode deletion markers require an account identity: %v"), err)
		return false, false
	}
	if err := e.validateAIGrantTarget(ctx, strings.TrimPrefix(objectID, aiGrantModePrefix)); err != nil {
		report.warnf(msg.T("AI authorization target validation failed: %v"), err)
		return false, false
	}
	key := guard.DevicePermissionSettingKeyForUser(ctx)
	value, revision, found, err := e.settingRow(ctx, key)
	if err != nil {
		report.warnf(msg.T("Unable to read the AI device permission modes: %v"), err)
		return false, false
	}
	modes := map[string]guard.Mode{}
	if found && value != "" {
		if err := json.Unmarshal([]byte(value), &modes); err != nil {
			report.warnf(msg.T("AI device permission mode data is corrupted: %v"), err)
			return false, false
		}
	}
	deviceID := strings.TrimPrefix(objectID, aiGrantModePrefix)
	clocks := e.deviceModeClocks(ctx)
	if _, exists := modes[deviceID]; exists && modeClock(clocks, deviceID, revision) > deletedAt {
		return false, false
	}
	if err := e.syncTombstonePut(ctx, objectID, KindAIGrant, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record AI device permission mode deletion markers: %v"), err)
		return false, false
	}
	if mode, exists := modes[deviceID]; exists {
		general, err := e.generalAIMode(ctx)
		if err != nil {
			report.warnf(msg.T("Unable to read the AI permission settings: %v"), err)
			return false, false
		}
		if general.LooserThan(mode) {
			// The deletion is recorded and the mode stays here with its time, so this device sends nothing back.
			clocks[deviceID] = modeClock(clocks, deviceID, revision)
			if err := e.putDeviceModeClocks(ctx, clocks, max(revision, deletedAt)); err != nil {
				report.warnf(msg.T("Failed to record the clock for the AI device permission mode: %v"), err)
				return false, false
			}
			report.warnf("%s", e.keptHostMode(ctx, deviceID))
			return true, false
		}
		delete(modes, deviceID)
		delete(clocks, deviceID)
		if err := e.aiGrantSettingPut(ctx, key, modes, max(revision, deletedAt)); err != nil {
			report.warnf(msg.T("Failed to apply the deletion marker for the AI device permission mode: %v"), err)
			return false, false
		}
		if err := e.putDeviceModeClocks(ctx, clocks, max(revision, deletedAt)); err != nil {
			report.warnf(msg.T("Failed to record the clock for the AI device permission mode: %v"), err)
			return false, false
		}
	}
	return true, false
}

func (e *Engine) applyPreferenceObject(ctx context.Context, plaintext []byte, report *SyncReport, userID string) (bool, bool) {
	var payload preferenceObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("Preference data is corrupted: %v"), err)
		return false, false
	}
	if userID == "" {
		report.warnf("%s", msg.T("Preference sync requires an account identity"))
		return false, false
	}
	if payload.ID != preferenceObjectPrefix+payload.Key {
		report.warnf(msg.T("The preference object ID does not match the key: %s"), payload.ID)
		return false, false
	}
	if !account.PreferenceKeySynced(payload.Key) {
		// A key that releases before 2.0.0 synced and this build no longer syncs is ignored.
		return false, false
	}
	if account.PreferenceKeyMerged(payload.Key) {
		return e.applyMergedPreference(ctx, payload, userID, report)
	}
	normalized, err := account.NormalizePreferenceValue(payload.Key, payload.Value)
	if err != nil {
		report.warnf(msg.T("The data of preference %s is invalid: %v"), payload.Key, err)
		return false, false
	}
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for preference %s: %v"), payload.Key, err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	}
	key := account.PreferenceUserKeyPrefix(userID) + payload.Key
	updatedAt, found, err := e.settingRevision(ctx, key)
	if err != nil {
		report.warnf(msg.T("Unable to read preference %s: %v"), payload.Key, err)
		return false, false
	}
	if found {
		localValue, _, err := e.store.SettingGet(ctx, key)
		if err != nil {
			report.warnf(msg.T("Unable to read preference %s: %v"), payload.Key, err)
			return false, false
		}
		localNormalized, err := account.NormalizePreferenceValue(payload.Key, json.RawMessage(localValue))
		if err != nil {
			report.warnf(msg.T("Local preference %s has invalid data: %v"), payload.Key, err)
			return false, false
		}
		localPlaintext, err := marshalObject(preferenceObject{ID: payload.ID, Key: payload.Key, Value: json.RawMessage(localNormalized), UpdatedAt: updatedAt})
		if err != nil {
			return false, false
		}
		if bytes.Equal(plaintext, localPlaintext) {
			return false, true
		}
		if !remoteTakes(ctx, payload.UpdatedAt, updatedAt, plaintext, localPlaintext) {
			return false, false
		}
	}
	if err := e.settingPut(ctx, key, normalized, payload.UpdatedAt); err != nil {
		report.warnf(msg.T("Failed to apply preference %s: %v"), payload.Key, err)
		return false, false
	}
	if err := e.clearTombstone(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Failed to clear the deletion marker for preference %s: %v"), payload.ID, err)
		return false, false
	}
	return true, false
}

func (e *Engine) applyAIPermissionTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	if _, err := e.aiOwnerID(ctx); err != nil {
		report.warnf(msg.T("AI permission deletion markers require an account identity: %v"), err)
		return false, false
	}
	if objectID != "global" {
		report.warnf(msg.T("The ID of AI permission deletion marker %s is not supported"), objectID)
		return false, false
	}
	updatedAt, found, err := e.settingRevision(ctx, guard.PermissionSettingKeyForUser(ctx))
	if err != nil {
		report.warnf(msg.T("Unable to read the AI permission settings: %v"), err)
		return false, false
	}
	if found && updatedAt > deletedAt {
		return false, false
	}
	if err := e.syncTombstonePut(ctx, objectID, KindAIPermission, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record AI permission deletion markers: %v"), err)
		return false, false
	}
	if found {
		if err := e.settingDelete(ctx, guard.PermissionSettingKeyForUser(ctx)); err != nil {
			report.warnf(msg.T("Failed to delete the AI permission configuration: %v"), err)
			return false, false
		}
	}
	return true, false
}

func (e *Engine) applyPreferenceTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport, userID string) (bool, bool) {
	if userID == "" {
		report.warnf("%s", msg.T("Preference deletion markers require an account identity"))
		return false, false
	}
	preferenceKey := strings.TrimPrefix(objectID, preferenceObjectPrefix)
	if objectID != preferenceObjectPrefix+preferenceKey {
		report.warnf(msg.T("The ID of preference deletion marker %s is not supported"), objectID)
		return false, false
	}
	if !account.PreferenceKeySynced(preferenceKey) || account.PreferenceKeyMerged(preferenceKey) {
		// Deleting a key this build no longer syncs has nothing to delete.
		return false, false
	}
	key := account.PreferenceUserKeyPrefix(userID) + preferenceKey
	updatedAt, found, err := e.settingRevision(ctx, key)
	if err != nil {
		report.warnf(msg.T("Unable to read preference %s: %v"), objectID, err)
		return false, false
	}
	if found && updatedAt > deletedAt {
		return false, false
	}
	if err := e.syncTombstonePut(ctx, objectID, KindPreference, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record the deletion marker for preference %s: %v"), objectID, err)
		return false, false
	}
	if found {
		if err := e.settingDelete(ctx, key); err != nil {
			report.warnf(msg.T("Failed to delete preference %s: %v"), objectID, err)
			return false, false
		}
	}
	return true, false
}

func (e *Engine) settingRevision(ctx context.Context, key string) (int64, bool, error) {
	setting := e.store.Query().Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(key)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return row.UpdatedAt, true, nil
}

func (e *Engine) settingPut(ctx context.Context, key, value string, updatedAt int64) error {
	if err := e.store.GORM().WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&store.Setting{Key: key, Value: value, UpdatedAt: updatedAt}).Error; err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return nil
}

func (e *Engine) settingDelete(ctx context.Context, key string) error {
	setting := e.store.Query().Setting
	if _, err := setting.WithContext(ctx).Where(setting.Key.Eq(key)).Delete(); err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return nil
}

func (e *Engine) clearTombstone(ctx context.Context, id string) error {
	tombstone := e.store.Query().SyncTombstone
	if _, err := tombstone.WithContext(ctx).
		Where(tombstone.ID.Eq(id)).
		Where(ownerConditions(ctx, tombstone.TableName())...).
		Delete(); err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return nil
}

type PreferenceScopeView struct {
	Defaults  map[string]json.RawMessage `json:"defaults"`
	Overrides map[string]json.RawMessage `json:"overrides"`
	Effective map[string]json.RawMessage `json:"effective"`
}

type PreferenceUpdate struct {
	Set   map[string]json.RawMessage `json:"set"`
	Clear []string                   `json:"clear"`
}

func (s *Service) preferenceUserID(ctx context.Context) (string, error) {
	if userID, ok := UserIDFromContext(ctx); ok && userID != "" {
		return userID, nil
	}
	s.engine.sessionMu.Lock()
	var userID string
	if s.engine.session != nil {
		userID = s.engine.session.userID
	}
	s.engine.sessionMu.Unlock()
	// Before the session is restored (startup, offline) the preferences of the linked account stay in use, so
	// a change made then is saved to the account and synced instead of landing on a device-only copy.
	if userID == "" {
		userID = s.rememberedAccount(ctx)
	}
	if userID == "" {
		return "", ipc.NewError(ipc.CodeBadParam, msg.T("The sync account is not signed in"))
	}
	return userID, nil
}

// PreferenceAccount returns the account whose preferences PreferenceView serves for ctx: the request's account, or
// the linked sync account (also before its session is restored).
func (s *Service) PreferenceAccount(ctx context.Context) (string, error) {
	return s.preferenceUserID(ctx)
}

func (s *Service) preferenceView(ctx context.Context) (PreferenceScopeView, error) {
	userID, err := s.preferenceUserID(ctx)
	if err != nil {
		return PreferenceScopeView{}, err
	}
	preferences := account.NewPreferences(s.store)
	defaults, err := preferences.Defaults(ctx)
	if err != nil {
		return PreferenceScopeView{}, err
	}
	overrides, err := preferences.UserOverrides(ctx, userID)
	if err != nil {
		return PreferenceScopeView{}, err
	}
	return PreferenceScopeView{Defaults: defaults, Overrides: overrides, Effective: account.MergePreferences(defaults, overrides)}, nil
}

func (s *Service) PreferenceView(ctx context.Context) (PreferenceScopeView, error) {
	return s.preferenceView(ctx)
}

func (s *Service) PreferenceUpdate(ctx context.Context, update PreferenceUpdate) (PreferenceScopeView, error) {
	userID, err := s.preferenceUserID(ctx)
	if err != nil {
		return PreferenceScopeView{}, err
	}
	if _, err := account.NewPreferences(s.store).UpdateUserOverrides(ctx, userID, update.Set, update.Clear); err != nil {
		return PreferenceScopeView{}, err
	}
	return s.preferenceView(ctx)
}

type CollectAIPermission struct {
	ID          string   `json:"id"`
	Mode        string   `json:"mode"`
	DangerRules []string `json:"dangerRules"`
	UpdatedAt   int64    `json:"updatedAt"`
	Found       bool     `json:"found"`
}

// CollectAIGrant* carry the ai_grant payload fields one-to-one, so the browser can assemble payloads directly (same contract as CollectAIPermission).
type CollectAIGrantDevice struct {
	ID        string   `json:"id"`
	DeviceID  string   `json:"deviceId"`
	Kinds     []string `json:"kinds"`
	UpdatedAt int64    `json:"updatedAt"`
}

type CollectAIGrantRule struct {
	ID         string   `json:"id"`
	DeviceID   string   `json:"deviceId"`
	Action     string   `json:"action"`
	Path       string   `json:"path,omitempty"`
	Kinds      []string `json:"kinds,omitempty"`
	Programs   []string `json:"programs,omitempty"`
	Unattended bool     `json:"unattended,omitempty"`
	ExpiresAt  int64    `json:"expiresAt,omitempty"`
	CreatedAt  int64    `json:"createdAt"`
	UpdatedAt  int64    `json:"updatedAt"`
}

type CollectAIGrantMode struct {
	ID        string `json:"id"`
	DeviceID  string `json:"deviceId"`
	Mode      string `json:"mode"`
	UpdatedAt int64  `json:"updatedAt"`
}

type CollectAIGrants struct {
	Grants []CollectAIGrantDevice `json:"grants"`
	Rules  []CollectAIGrantRule   `json:"rules"`
	Modes  []CollectAIGrantMode   `json:"modes"`
}

type CollectPreference struct {
	ID        string          `json:"id"`
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	UpdatedAt int64           `json:"updatedAt"`
	// Warning says why content is missing from the result; such an entry carries nothing else.
	Warning string `json:"warning,omitempty"`
}

func (s *Service) CollectAIPermission(ctx context.Context) (CollectAIPermission, error) {
	objects := map[string]localObject{}
	if err := s.engine.collectAIPermission(ctx, objects); err != nil {
		return CollectAIPermission{}, err
	}
	object, found := objects["global"]
	if !found {
		return CollectAIPermission{}, nil
	}
	var payload aiPermissionObject
	if err := json.Unmarshal(object.plaintext, &payload); err != nil {
		return CollectAIPermission{}, err
	}
	return CollectAIPermission{ID: payload.ID, Mode: payload.Mode, DangerRules: payload.DangerRules, UpdatedAt: payload.UpdatedAt, Found: true}, nil
}

// CollectAIGrants lists device grants, grant rules, and per-device permission modes for the browser collect path; no secrets are involved.
func (s *Service) CollectAIGrants(ctx context.Context) (CollectAIGrants, error) {
	objects := map[string]localObject{}
	if err := s.engine.collectAIGrantObjects(ctx, objects); err != nil {
		return CollectAIGrants{}, err
	}
	result := CollectAIGrants{Grants: []CollectAIGrantDevice{}, Rules: []CollectAIGrantRule{}, Modes: []CollectAIGrantMode{}}
	for id, object := range objects {
		switch {
		case strings.HasPrefix(id, aiGrantDevicePrefix):
			var payload aiGrantDeviceObject
			if err := json.Unmarshal(object.plaintext, &payload); err != nil {
				return CollectAIGrants{}, err
			}
			result.Grants = append(result.Grants, CollectAIGrantDevice{ID: payload.ID, DeviceID: payload.DeviceID, Kinds: payload.Kinds, UpdatedAt: payload.UpdatedAt})
		case strings.HasPrefix(id, aiGrantRulePrefix), strings.HasPrefix(id, aiGrantScopedRulePrefix):
			var payload aiGrantRuleObject
			if err := json.Unmarshal(object.plaintext, &payload); err != nil {
				return CollectAIGrants{}, err
			}
			result.Rules = append(result.Rules, CollectAIGrantRule{
				ID: payload.ID, DeviceID: payload.DeviceID, Action: payload.Action, Path: payload.Path,
				Kinds: payload.Kinds, Programs: payload.Programs, Unattended: payload.Unattended,
				ExpiresAt: payload.ExpiresAt, CreatedAt: payload.CreatedAt, UpdatedAt: payload.UpdatedAt,
			})
		case strings.HasPrefix(id, aiGrantModePrefix):
			var payload aiGrantModeObject
			if err := json.Unmarshal(object.plaintext, &payload); err != nil {
				return CollectAIGrants{}, err
			}
			result.Modes = append(result.Modes, CollectAIGrantMode{ID: payload.ID, DeviceID: payload.DeviceID, Mode: payload.Mode, UpdatedAt: payload.UpdatedAt})
		}
	}
	sort.Slice(result.Grants, func(i, j int) bool { return result.Grants[i].ID < result.Grants[j].ID })
	sort.Slice(result.Rules, func(i, j int) bool { return result.Rules[i].ID < result.Rules[j].ID })
	sort.Slice(result.Modes, func(i, j int) bool { return result.Modes[i].ID < result.Modes[j].ID })
	return result, nil
}

func (s *Service) CollectPreferences(ctx context.Context) ([]CollectPreference, error) {
	userID, err := s.preferenceUserID(ctx)
	if err != nil {
		return nil, err
	}
	objects := map[string]localObject{}
	report := SyncReport{}
	if err := s.engine.collectPreferences(ctx, userID, objects, &report); err != nil {
		return nil, err
	}
	out := make([]CollectPreference, 0, len(objects)+len(report.Warnings))
	for _, object := range objects {
		var payload preferenceObject
		if err := json.Unmarshal(object.plaintext, &payload); err != nil {
			return nil, err
		}
		out = append(out, CollectPreference{ID: payload.ID, Key: payload.Key, Value: payload.Value, UpdatedAt: payload.UpdatedAt})
	}
	for _, warning := range report.Warnings {
		out = append(out, CollectPreference{Value: json.RawMessage("null"), Warning: warning})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ruleIDFromObjectID strips whichever rule family prefix the object ID carries.
func ruleIDFromObjectID(objectID string) string {
	if strings.HasPrefix(objectID, aiGrantScopedRulePrefix) {
		return strings.TrimPrefix(objectID, aiGrantScopedRulePrefix)
	}
	return strings.TrimPrefix(objectID, aiGrantRulePrefix)
}
