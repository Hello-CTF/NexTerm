package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
)

const (
	SessionSlidingTTL   = 12 * time.Hour
	SessionAbsoluteTTL  = 7 * 24 * time.Hour
	sessionSlidePersist = 5 * time.Minute
	sessionTokenBytes   = 32
)

type Session struct {
	ID         string
	UserID     string
	DeviceID   string
	ClientName string
	Origin     string
	CreatedAt  int64
	TouchedAt  int64
	ExpiresAt  int64
	RevokedAt  int64
	NativeApp  bool
	Platform   string
}

type SessionMetadata struct {
	ClientName string
	Origin     string
	// NativeApp is the client's own statement at sign-in, not proof. It keeps the features that only native apps may
	// use on an encrypted account out of the shipped web page; it does not stop a client that lies.
	NativeApp bool
	// Platform is what SessionPlatform made of the app's own statement.
	Platform string
}

// SessionPlatform returns the operating system a native app named at sign-in, as Go calls it, or "" for one that is not
// known. Nothing proves it: it helps the user to tell their devices apart and must not decide anything.
func SessionPlatform(name string) string {
	switch name = strings.ToLower(strings.TrimSpace(name)); name {
	case "windows", "darwin", "linux", "android", "ios":
		return name
	}
	return ""
}

type SessionInfo struct {
	ID         string
	DeviceID   string
	DeviceName string
	ClientName string
	Origin     string
	CreatedAt  int64
	LastSeenAt int64
	ExpiresAt  int64
	// NativeApp is the session's SessionMetadata.NativeApp.
	NativeApp bool
	// Platform is the session's SessionMetadata.Platform.
	Platform string
	// E2EEMember is the member of the encrypted account the session is linked to, or empty; no proof.
	E2EEMember string
}

type Identity struct {
	UserID     string
	SessionID  string
	Role       Role
	State      State
	DeviceID   string
	MFAEnabled bool
	// NativeApp is the session's SessionMetadata.NativeApp.
	NativeApp bool
}

func sessionTokenHash(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func (a *Accounts) IssueSession(ctx context.Context, userID, deviceID string) (string, *Session, error) {
	return a.IssueSessionWithMetadata(ctx, userID, deviceID, SessionMetadata{})
}

func (a *Accounts) IssueSessionWithMetadata(ctx context.Context, userID, deviceID string, metadata SessionMetadata) (string, *Session, error) {
	raw := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, ipc.WrapError(ipc.CodeCrypto, msg.T("Encryption error: failed to generate the session token"), err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := a.now()
	session := &Session{
		ID: ids.New(), UserID: userID, DeviceID: deviceID, ClientName: metadata.ClientName, Origin: metadata.Origin, NativeApp: metadata.NativeApp, Platform: metadata.Platform, CreatedAt: now, TouchedAt: now,
		ExpiresAt: now + SessionSlidingTTL.Milliseconds(),
	}
	err := a.withBusyRetry(ctx, func() error {
		return a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			appUser := a.q.AppUser
			user, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).Where(appUser.ID.Eq(userID)).First()
			if err == gorm.ErrRecordNotFound {
				return ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
			}
			if err != nil {
				return dbError(err)
			}
			if user.State == string(StateDisabled) {
				return ipc.NewError(ipc.CodeForbidden, msg.T("The account is disabled"))
			}
			if deviceID != "" {
				userDevice := a.q.UserDevice
				device, err := store.QueryOn(a.db, tx, userDevice.WithContext(ctx)).Where(userDevice.ID.Eq(deviceID)).First()
				if err == gorm.ErrRecordNotFound {
					return ipc.NewError(ipc.CodeNotFound, msg.T("The device does not exist"))
				}
				if err != nil {
					return dbError(err)
				}
				if device.UserID != userID {
					return ipc.NewError(ipc.CodeForbidden, msg.T("The device does not belong to this user"))
				}
				if device.RevokedAt != nil {
					return ipc.NewError(ipc.CodeForbidden, msg.T("The device has been revoked"))
				}
			}
			row := store.UserSession{
				ID: session.ID, UserID: session.UserID, TokenHash: sessionTokenHash(token),
				ClientName: session.ClientName, Origin: session.Origin, NativeApp: session.NativeApp, Platform: session.Platform,
				CreatedAt: session.CreatedAt, TouchedAt: session.TouchedAt, ExpiresAt: session.ExpiresAt,
			}
			if session.DeviceID != "" {
				row.DeviceID = &session.DeviceID
			}
			if err := store.QueryOn(a.db, tx, a.q.UserSession.WithContext(ctx)).Create(&row); err != nil {
				return err
			}
			if session.DeviceID != "" {
				return a.touchDeviceAt(ctx, tx, session.DeviceID, now)
			}
			return nil
		})
	})
	if err != nil {
		return "", nil, dbError(err)
	}
	return token, session, nil
}

func (a *Accounts) ListUserSessions(ctx context.Context, userID string) ([]SessionInfo, error) {
	now := a.now()
	userSession := a.q.UserSession
	rows := []store.UserSession{}
	if err := userSession.WithContext(ctx).
		Where(userSession.UserID.Eq(userID), userSession.RevokedAt.IsNull(),
			userSession.ExpiresAt.Gt(now), userSession.CreatedAt.Gt(now-SessionAbsoluteTTL.Milliseconds())).
		Order(userSession.TouchedAt.Desc(), userSession.ID).
		Scan(&rows); err != nil {
		return nil, dbError(err)
	}
	devices, err := a.ListDevices(ctx, userID)
	if err != nil {
		return nil, err
	}
	deviceNames := make(map[string]string, len(devices))
	for _, device := range devices {
		deviceNames[device.ID] = device.Name
	}
	result := make([]SessionInfo, 0, len(rows))
	for _, row := range rows {
		info := SessionInfo{
			ID: row.ID, ClientName: row.ClientName, Origin: row.Origin,
			CreatedAt: row.CreatedAt, LastSeenAt: row.TouchedAt, ExpiresAt: row.ExpiresAt, NativeApp: row.NativeApp, Platform: row.Platform, E2EEMember: row.E2EEMember,
		}
		if row.DeviceID != nil {
			info.DeviceID = *row.DeviceID
			info.DeviceName = deviceNames[info.DeviceID]
		}
		result = append(result, info)
	}
	return result, nil
}

// ValidateSession authenticates a session token and slides its expiry.
func (a *Accounts) ValidateSession(ctx context.Context, token string) (*Identity, error) {
	session, user, now, err := a.checkSessionState(ctx, token)
	if err != nil {
		return nil, err
	}
	userSession := a.q.UserSession
	if now-session.TouchedAt >= sessionSlidePersist.Milliseconds() {
		expiresAt := now + SessionSlidingTTL.Milliseconds()
		if absolute := session.CreatedAt + SessionAbsoluteTTL.Milliseconds(); expiresAt > absolute {
			expiresAt = absolute
		}
		updated, err := userSession.WithContext(ctx).
			Where(userSession.ID.Eq(session.ID), userSession.RevokedAt.IsNull(),
				userSession.TouchedAt.Lte(now-sessionSlidePersist.Milliseconds())).
			UpdateColumns(map[string]any{
				"touched_at": now, "expires_at": expiresAt,
			})
		if err != nil {
			return nil, dbError(err)
		}
		if updated.RowsAffected > 0 && session.DeviceID != "" {
			if err := a.touchDeviceAt(ctx, a.db, session.DeviceID, now); err != nil {
				return nil, err
			}
		}
	}
	return a.sessionIdentity(ctx, session, user)
}

// CheckSession applies the same validity rules as ValidateSession without
// writing: it never slides the session, so a periodic recheck cannot keep an
// otherwise idle session alive.
func (a *Accounts) CheckSession(ctx context.Context, token string) (*Identity, error) {
	session, user, _, err := a.checkSessionState(ctx, token)
	if err != nil {
		return nil, err
	}
	return a.sessionIdentity(ctx, session, user)
}

// checkSessionState loads the session and rejects it when revoked, expired,
// bound to a revoked device or owned by a disabled user. It is read-only.
func (a *Accounts) checkSessionState(ctx context.Context, token string) (Session, *store.AppUser, int64, error) {
	userSession := a.q.UserSession
	row, err := userSession.WithContext(ctx).Where(userSession.TokenHash.Eq(sessionTokenHash(token))).First()
	if err == gorm.ErrRecordNotFound {
		return Session{}, nil, 0, ipc.NewError(ipc.CodeForbidden, msg.T("The session is invalid; sign in again"))
	}
	if err != nil {
		return Session{}, nil, 0, dbError(err)
	}
	session := Session{
		ID: row.ID, UserID: row.UserID, CreatedAt: row.CreatedAt, TouchedAt: row.TouchedAt, ExpiresAt: row.ExpiresAt, NativeApp: row.NativeApp,
	}
	if row.DeviceID != nil {
		session.DeviceID = *row.DeviceID
	}
	if row.RevokedAt != nil {
		session.RevokedAt = *row.RevokedAt
	}
	appUser := a.q.AppUser
	user, err := appUser.WithContext(ctx).Where(appUser.ID.Eq(session.UserID)).First()
	if err != nil {
		return Session{}, nil, 0, dbError(err)
	}
	deviceRevoked := false
	if session.DeviceID != "" {
		userDevice := a.q.UserDevice
		device, err := userDevice.WithContext(ctx).Where(userDevice.ID.Eq(session.DeviceID)).First()
		if err != nil {
			return Session{}, nil, 0, dbError(err)
		}
		deviceRevoked = device.RevokedAt != nil
	}
	now := a.now()
	switch {
	case session.RevokedAt != 0:
		return Session{}, nil, 0, ipc.NewError(ipc.CodeForbidden, msg.T("The session has been revoked; sign in again"))
	case deviceRevoked:
		return Session{}, nil, 0, ipc.NewError(ipc.CodeForbidden, msg.T("The device has been revoked"))
	case now >= session.ExpiresAt:
		return Session{}, nil, 0, ipc.NewError(ipc.CodeForbidden, msg.T("The session has expired; sign in again"))
	case now >= session.CreatedAt+SessionAbsoluteTTL.Milliseconds():
		return Session{}, nil, 0, ipc.NewError(ipc.CodeForbidden, msg.T("The session has expired; sign in again"))
	case user.State == string(StateDisabled):
		return Session{}, nil, 0, ipc.NewError(ipc.CodeForbidden, msg.T("The account is disabled"))
	}
	return session, user, now, nil
}

func (a *Accounts) sessionIdentity(ctx context.Context, session Session, user *store.AppUser) (*Identity, error) {
	mfaEnabled := false
	userTOTP := a.q.UserTOTP
	if _, err := userTOTP.WithContext(ctx).Where(userTOTP.UserID.Eq(session.UserID), userTOTP.SecretEnvelope.IsNotNull()).First(); err == nil {
		mfaEnabled = true
	} else if err != gorm.ErrRecordNotFound {
		return nil, dbError(err)
	}
	return &Identity{
		UserID: session.UserID, SessionID: session.ID, Role: Role(user.Role), State: State(user.State),
		DeviceID: session.DeviceID, MFAEnabled: mfaEnabled, NativeApp: session.NativeApp,
	}, nil
}

// accountSessionOwnerRead resolves the session's owner before revocation; tests
// replace it to inject owner-read failures.
var accountSessionOwnerRead = func(ctx context.Context, a *Accounts, sessionID string) (string, error) {
	userSession := a.q.UserSession
	row, err := userSession.WithContext(ctx).Where(userSession.ID.Eq(sessionID)).First()
	if err != nil {
		return "", err
	}
	return row.UserID, nil
}

func (a *Accounts) RevokeSession(ctx context.Context, sessionID string) error {
	// Read the owner before revoking: a failed lookup aborts the revocation
	// (the session stays active and the caller retries) instead of silently
	// skipping the epoch bump after the revoke already committed.
	ownerID, err := accountSessionOwnerRead(ctx, a, sessionID)
	if err == gorm.ErrRecordNotFound {
		return ipc.NewError(ipc.CodeNotFound, msg.T("The session does not exist"))
	}
	if err != nil {
		return dbError(err)
	}
	userSession := a.q.UserSession
	info, err := userSession.WithContext(ctx).
		Where(userSession.ID.Eq(sessionID), userSession.RevokedAt.IsNull()).
		UpdateColumns(map[string]any{"revoked_at": a.now()})
	if err != nil {
		return dbError(err)
	}
	if info.RowsAffected == 0 {
		return ipc.NewError(ipc.CodeNotFound, msg.T("The session does not exist"))
	}
	a.epochs.bump(ownerID)
	return nil
}

func (a *Accounts) RevokeUserSession(ctx context.Context, userID, sessionID string) error {
	userSession := a.q.UserSession
	info, err := userSession.WithContext(ctx).
		Where(userSession.ID.Eq(sessionID), userSession.UserID.Eq(userID), userSession.RevokedAt.IsNull()).
		UpdateColumns(map[string]any{"revoked_at": a.now()})
	if err != nil {
		return dbError(err)
	}
	if info.RowsAffected == 0 {
		return ipc.NewError(ipc.CodeNotFound, msg.T("The session does not exist or has been revoked"))
	}
	a.epochs.bump(userID)
	return nil
}

func (a *Accounts) RevokeUserSessions(ctx context.Context, userID, exceptSessionID string) (int64, error) {
	sessionIDs, err := a.RevokeUserSessionsWithIDs(ctx, userID, exceptSessionID)
	return int64(len(sessionIDs)), err
}

// RevokeUserSessionsWithIDs revokes and returns the exact session set in one account write transaction.
func (a *Accounts) RevokeUserSessionsWithIDs(ctx context.Context, userID, exceptSessionID string, beforeCommit ...func() error) ([]string, error) {
	var sessionIDs []string
	err := a.withBusyRetry(ctx, func() error {
		sessionIDs = nil
		return a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			userSession := a.q.UserSession
			q := store.QueryOn(a.db, tx, userSession.WithContext(ctx)).Where(userSession.UserID.Eq(userID), userSession.RevokedAt.IsNull())
			if exceptSessionID != "" {
				q = q.Where(userSession.ID.Neq(exceptSessionID))
			}
			var rows []store.UserSession
			if err := q.Select(userSession.ID).Scan(&rows); err != nil {
				return dbError(err)
			}
			ids := make([]string, 0, len(rows))
			for _, row := range rows {
				ids = append(ids, row.ID)
			}
			if len(ids) == 0 {
				return nil
			}
			for _, prepare := range beforeCommit {
				if prepare != nil {
					if err := prepare(); err != nil {
						return err
					}
				}
			}
			updateQ := store.QueryOn(a.db, tx, userSession.WithContext(ctx)).Where(userSession.UserID.Eq(userID), userSession.RevokedAt.IsNull())
			if exceptSessionID != "" {
				updateQ = updateQ.Where(userSession.ID.Neq(exceptSessionID))
			}
			info, err := updateQ.UpdateColumns(map[string]any{"revoked_at": a.now()})
			if err != nil {
				return dbError(err)
			}
			if info.RowsAffected != int64(len(ids)) {
				return dbError(fmt.Errorf("session revocation set changed during transaction"))
			}
			sessionIDs = ids
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if len(sessionIDs) > 0 {
		a.epochs.bump(userID)
	}
	return sessionIDs, nil
}

// SessionsEnded has to follow a revocation that another service made in its own transaction, so that sign-ins and
// uploads in flight notice it.
func (a *Accounts) SessionsEnded(userID string) { a.epochs.bump(userID) }
