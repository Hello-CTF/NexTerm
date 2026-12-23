package account

import (
	"context"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const registrationSettingKey = "auth.registration_open"

// mcpEnabledSettingKey holds the administrator's switch for the server's MCP endpoint; it is off until turned on.
const mcpEnabledSettingKey = "auth.mcp_enabled"

// e2eeForbiddenSettingKey holds the administrator's veto on turning on end-to-end encryption; without it every account
// decides for itself.
const e2eeForbiddenSettingKey = "auth.e2ee_forbidden"

func (a *Accounts) CountUsers(ctx context.Context) (int, error) {
	appUser := a.q.AppUser
	count, err := appUser.WithContext(ctx).Count()
	if err != nil {
		return 0, dbError(err)
	}
	return int(count), nil
}

func (a *Accounts) ListUsers(ctx context.Context) ([]*User, error) {
	appUser := a.q.AppUser
	rows := []store.AppUser{}
	if err := appUser.WithContext(ctx).Order(appUser.CreatedAt, appUser.ID).Scan(&rows); err != nil {
		return nil, dbError(err)
	}
	users := make([]*User, 0, len(rows))
	for _, row := range rows {
		users = append(users, userFromModel(&row))
	}
	return users, nil
}

func (a *Accounts) SetUserDisabled(ctx context.Context, userID string, disabled bool) error {
	target := StateActive
	if disabled {
		target = StateDisabled
	}
	var reenabled *User
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if disabled {
			if err := a.haltWorkspaceDeletion(ctx, tx, userID); err != nil {
				return err
			}
		}
		appUser := a.q.AppUser
		current, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).Where(appUser.ID.Eq(userID)).First()
		if err == gorm.ErrRecordNotFound {
			return ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
		}
		if err != nil {
			return dbError(err)
		}
		if current.DeletingAt != nil {
			return errUserDeleting
		}
		next := target
		if !disabled && current.MustChangePassword {
			next = StateResetRequired
		}
		info, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).
			Where(appUser.ID.Eq(userID)).
			UpdateColumns(map[string]any{"state": string(next), "updated_at": a.now()})
		if err != nil {
			return dbError(err)
		}
		if info.RowsAffected == 0 {
			return ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
		}
		if !disabled && current.Role == string(RoleSuperadmin) && current.State == string(StateDisabled) {
			reenabled = &User{Role: RoleSuperadmin, State: next}
		}
		if disabled {
			userSession := a.q.UserSession
			if _, err := store.QueryOn(a.db, tx, userSession.WithContext(ctx)).
				Where(userSession.UserID.Eq(userID), userSession.RevokedAt.IsNull()).
				UpdateColumns(map[string]any{"revoked_at": a.now()}); err != nil {
				return dbError(err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if disabled {
		a.epochs.bump(userID)
		a.notifyUserBlocked(userID)
	}
	a.notifyActiveSuperadmin(ctx, reenabled)
	return nil
}

func (a *Accounts) RegistrationEnabled(ctx context.Context) (bool, error) {
	setting := a.q.Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(registrationSettingKey)).First()
	if err == gorm.ErrRecordNotFound {
		return false, nil
	}
	if err != nil {
		return false, dbError(err)
	}
	return row.Value == "true", nil
}

func (a *Accounts) SetRegistrationEnabled(ctx context.Context, enabled bool) error {
	value := "false"
	if enabled {
		value = "true"
	}
	if err := a.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&store.Setting{Key: registrationSettingKey, Value: value, UpdatedAt: a.now()}).Error; err != nil {
		return dbError(err)
	}
	return nil
}

// MCPEnabled reports whether the administrator turned on the server's MCP endpoint.
func (a *Accounts) MCPEnabled(ctx context.Context) (bool, error) {
	return a.boolSetting(ctx, mcpEnabledSettingKey)
}

func (a *Accounts) SetMCPEnabled(ctx context.Context, enabled bool) error {
	return a.setBoolSetting(ctx, mcpEnabledSettingKey, enabled)
}

func (a *Accounts) boolSetting(ctx context.Context, key string) (bool, error) {
	value, err := a.stringSetting(ctx, key)
	return value == "true", err
}

func (a *Accounts) stringSetting(ctx context.Context, key string) (string, error) {
	setting := a.q.Setting
	row, err := setting.WithContext(ctx).Where(setting.Key.Eq(key)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", dbError(err)
	}
	return row.Value, nil
}

func (a *Accounts) setBoolSetting(ctx context.Context, key string, enabled bool) error {
	value := "false"
	if enabled {
		value = "true"
	}
	return a.setStringSetting(ctx, key, value)
}

func (a *Accounts) setStringSetting(ctx context.Context, key, value string) error {
	if err := a.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&store.Setting{Key: key, Value: value, UpdatedAt: a.now()}).Error; err != nil {
		return dbError(err)
	}
	return nil
}

// E2EEForbidden reports whether the administrator forbids turning on end-to-end encryption. Accounts that have it keep it
// and may turn it off.
func (a *Accounts) E2EEForbidden(ctx context.Context) (bool, error) {
	return a.boolSetting(ctx, e2eeForbiddenSettingKey)
}

func (a *Accounts) SetE2EEForbidden(ctx context.Context, forbidden bool) error {
	return a.setBoolSetting(ctx, e2eeForbiddenSettingKey, forbidden)
}

// haltWorkspaceDeletion ends a running deletion of the readable data of an encrypted account, so that it does not go on
// by itself when the account can be used again. Call it before the first write of the transaction.
func (a *Accounts) haltWorkspaceDeletion(ctx context.Context, tx *gorm.DB, userID string) error {
	if _, err := a.lockE2EE(ctx, tx, userID); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return dbError(err)
	}
	if err := store.HaltE2EEWorkspaceDeletion(ctx, a.db, tx, a.q, userID); err != nil {
		return dbError(err)
	}
	return nil
}
