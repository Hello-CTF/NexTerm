package sync

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// keepRestriction leaves a mark in place of settings that were stricter than the default, see package restricted, and of
// what a deletion in the synced list must not lose. It belongs to the deletion of the item: the caller runs both in one transaction, so the loose default never applies. What
// it leaves has no content of the user: it says only that the server starts strict, or that a deletion is not sent.
func keepRestriction(ctx context.Context, tx *gorm.DB, userID string, item *workspaceItem) error {
	var area restricted.Area
	// ruled: the item held the setting that counts instead of a mark, so an earlier mark has no say any more.
	ruled, strict, mark := false, false, restricted.Mark
	values := map[string]string{}
	if len(item.settings) > 0 {
		var rows []store.Setting
		if err := tx.WithContext(ctx).Where(clause.IN{Column: workspaceColumn("key"), Values: anyValues(item.settings)}).Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			values[row.Key] = row.Value
		}
	}
	switch item.kind.name {
	case "ai_permissions":
		area = restricted.Permission
		of := ipc.WithUserID(ctx, userID)
		var general string
		general, ruled = values[guard.PermissionSettingKeyForUser(of)]
		mark = guard.Restriction(general, values[guard.DevicePermissionSettingKeyForUser(of)])
		strict = mark != ""
		// The parts of an earlier mark that count on beside a setting from an app hold through another deletion.
		earlier, marked, err := restricted.For(ctx, settingsOf{tx}, area, userID)
		if err != nil {
			return err
		}
		if marked && earlier != restricted.Mark {
			rules, host, known := restricted.Parts(earlier)
			if !known {
				return nil
			}
			if strict {
				rulesNow, hostNow, _ := restricted.Parts(mark)
				rules, host = rules || rulesNow, host || hostNow
			}
			strict, mark = true, restricted.Of(rules, host)
		}
	case "ai_privacy_settings":
		area, ruled = restricted.Privacy, true
		for _, value := range values {
			var saved struct {
				Enabled bool `json:"enabled"`
			}
			strict = strict || json.Unmarshal([]byte(value), &saved) != nil || saved.Enabled
		}
	case "ai_memory_settings":
		area, ruled = restricted.Memory, true
		var rows []model.MemorySettings
		if err := workspaceOwned(tx.WithContext(ctx), "memory_settings", userID).Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			strict = strict || !row.InjectionEnabled || !row.ToolsEnabled
		}
	case "replaced_host_keys":
		of := ipc.WithUserID(ctx, userID)
		for key := range values {
			mark := store.Setting{Key: knownHostSilentPrefixForUser(of) + strings.TrimPrefix(key, knownHostTombstoneMetaPrefixForUser(of)), Value: restricted.Mark, UpdatedAt: 1}
			if err := tx.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&mark).Error; err != nil {
				return err
			}
		}
		return nil
	default:
		return nil
	}
	key := restricted.Key(area, userID)
	if strict {
		// A fixed time, which is not one of the user. GORM would replace 0 by now.
		return tx.WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{workspaceColumn("key")}, DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"})}).
			Create(&store.Setting{Key: key, Value: mark, UpdatedAt: 1}).Error
	}
	if ruled {
		return tx.WithContext(ctx).Where(clause.Eq{Column: workspaceColumn("key"), Value: key}).Delete(&store.Setting{}).Error
	}
	return nil
}

// settingsOf reads single settings inside a transaction.
type settingsOf struct{ tx *gorm.DB }

func (s settingsOf) SettingGet(ctx context.Context, key string) (string, bool, error) {
	var rows []store.Setting
	err := s.tx.WithContext(ctx).Where(clause.Eq{Column: workspaceColumn("key"), Value: key}).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return "", false, err
	}
	return rows[0].Value, true, nil
}

func anyValues(texts []string) []any {
	values := make([]any, len(texts))
	for index, text := range texts {
		values[index] = text
	}
	return values
}
