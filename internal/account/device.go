package account

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gen/field"
	"gorm.io/gorm"
)

const (
	maxDeviceNameLength = 128
	maxDeviceKindLength = 32
)

type Device struct {
	ID         string
	UserID     string
	Name       string
	Kind       string
	CreatedAt  int64
	LastSeenAt int64
	RevokedAt  int64
}

func (a *Accounts) RegisterDevice(ctx context.Context, userID, name, kind string) (*Device, error) {
	if name == "" || len(name) > maxDeviceNameLength {
		return nil, ipc.BadParam(msg.Errorf("The device name must be 1-%d characters long", maxDeviceNameLength))
	}
	if kind == "" || len(kind) > maxDeviceKindLength {
		return nil, ipc.BadParam(msg.Errorf("The device type must be 1-%d characters long", maxDeviceKindLength))
	}
	if _, err := a.GetUser(ctx, userID); err != nil {
		return nil, err
	}
	device := &Device{ID: ids.New(), UserID: userID, Name: name, Kind: kind, CreatedAt: a.now()}
	row := store.UserDevice{ID: device.ID, UserID: device.UserID, Name: device.Name, Kind: device.Kind, CreatedAt: device.CreatedAt}
	if err := a.q.UserDevice.WithContext(ctx).Create(&row); err != nil {
		return nil, dbError(err)
	}
	return device, nil
}

func (a *Accounts) GetDevice(ctx context.Context, deviceID string) (*Device, error) {
	userDevice := a.q.UserDevice
	row, err := userDevice.WithContext(ctx).Where(userDevice.ID.Eq(deviceID)).First()
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, ipc.NewError(ipc.CodeNotFound, msg.T("The device does not exist"))
		}
		return nil, dbError(err)
	}
	return deviceFromModel(row), nil
}

func (a *Accounts) ListDevices(ctx context.Context, userID string) ([]*Device, error) {
	userDevice := a.q.UserDevice
	rows := []store.UserDevice{}
	if err := userDevice.WithContext(ctx).
		Where(userDevice.UserID.Eq(userID)).
		Order(userDevice.CreatedAt, userDevice.ID).
		Scan(&rows); err != nil {
		return nil, dbError(err)
	}
	devices := make([]*Device, 0, len(rows))
	for _, row := range rows {
		devices = append(devices, deviceFromModel(&row))
	}
	return devices, nil
}

func (a *Accounts) TouchDevice(ctx context.Context, deviceID string) error {
	return a.touchDeviceAt(ctx, a.db, deviceID, a.now())
}

func (a *Accounts) touchDeviceAt(ctx context.Context, db *gorm.DB, deviceID string, now int64) error {
	userDevice := a.q.UserDevice
	_, err := store.QueryOn(a.db, db, userDevice.WithContext(ctx)).
		Where(userDevice.ID.Eq(deviceID), userDevice.RevokedAt.IsNull()).
		Where(field.Or(userDevice.LastSeenAt.IsNull(), userDevice.LastSeenAt.Lt(now))).
		UpdateColumns(map[string]any{"last_seen_at": now})
	if err != nil {
		return dbError(err)
	}
	return nil
}

func (a *Accounts) RevokeDevice(ctx context.Context, userID, deviceID string) error {
	err := a.withBusyRetry(ctx, func() error {
		return a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			userDevice := a.q.UserDevice
			row, err := store.QueryOn(a.db, tx, userDevice.WithContext(ctx)).Where(userDevice.ID.Eq(deviceID)).First()
			if err == gorm.ErrRecordNotFound {
				return ipc.NewError(ipc.CodeNotFound, msg.T("The device does not exist"))
			}
			if err != nil {
				return dbError(err)
			}
			if row.UserID != userID {
				return ipc.NewError(ipc.CodeForbidden, msg.T("The device does not belong to this user"))
			}
			if row.RevokedAt != nil {
				return ipc.NewError(ipc.CodeForbidden, msg.T("The device has been revoked"))
			}
			now := a.now()
			info, err := store.QueryOn(a.db, tx, userDevice.WithContext(ctx)).
				Where(userDevice.ID.Eq(deviceID), userDevice.RevokedAt.IsNull()).
				UpdateColumns(map[string]any{"revoked_at": now})
			if err != nil {
				return dbError(err)
			}
			if info.RowsAffected == 0 {
				return ipc.NewError(ipc.CodeForbidden, msg.T("The device has been revoked"))
			}
			userSession := a.q.UserSession
			if _, err := store.QueryOn(a.db, tx, userSession.WithContext(ctx)).
				Where(userSession.DeviceID.Eq(deviceID), userSession.RevokedAt.IsNull()).
				UpdateColumns(map[string]any{"revoked_at": now}); err != nil {
				return dbError(err)
			}
			syncCredential := a.q.SyncCredential
			if _, err := store.QueryOn(a.db, tx, syncCredential.WithContext(ctx)).
				Where(syncCredential.DeviceID.Eq(deviceID), syncCredential.RevokedAt.IsNull()).
				UpdateColumns(map[string]any{"revoked_at": now}); err != nil {
				return dbError(err)
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	a.epochs.bump(userID)
	return nil
}

func deviceFromModel(row *store.UserDevice) *Device {
	device := &Device{ID: row.ID, UserID: row.UserID, Name: row.Name, Kind: row.Kind, CreatedAt: row.CreatedAt}
	if row.LastSeenAt != nil {
		device.LastSeenAt = *row.LastSeenAt
	}
	if row.RevokedAt != nil {
		device.RevokedAt = *row.RevokedAt
	}
	return device
}
