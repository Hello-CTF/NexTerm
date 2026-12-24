package account

import (
	"context"
	"errors"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm"
)

// memoryUserTenant is the memory scope tenant of server accounts; the subject is the user ID.
const memoryUserTenant = "user"

// errUserDeleting refuses an administrator action on an account whose deletion has not finished purging.
var errUserDeleting = ipc.NewError(ipc.CodeBadParam, msg.T("This user is being deleted; the only option is to run the deletion again"))

// BeginDeleteUser is the first step of an administrator deleting an account: it checks the target exists
// and is not the last active superadmin, then disables it, marks it pending deletion and revokes its login
// sessions, so no new work can be admitted for the account while its live state is stopped and PurgeUser
// runs. The mark keeps the account from being re-enabled or reset and lets PendingDeletions resume a purge
// a crash or failure interrupted; PurgeUser removes the row and with it the mark. The blocked listeners run
// after the commit, while the account's device rows still exist.
func (a *Accounts) BeginDeleteUser(ctx context.Context, userID, actorID string) (*User, error) {
	if !ids.Valid(userID) {
		return nil, ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
	}
	var target *User
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := a.haltWorkspaceDeletion(ctx, tx, userID); err != nil {
			return err
		}
		appUser := a.q.AppUser
		row, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).Where(appUser.ID.Eq(userID)).First()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ipc.NewError(ipc.CodeNotFound, msg.T("The user does not exist"))
		}
		if err != nil {
			return dbError(err)
		}
		if row.Role == string(RoleSuperadmin) && row.State == string(StateActive) {
			others, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).Where(
				appUser.Role.Eq(string(RoleSuperadmin)),
				appUser.State.Eq(string(StateActive)),
				appUser.ID.Neq(userID),
			).Count()
			if err != nil {
				return dbError(err)
			}
			if others == 0 {
				return ipc.NewError(ipc.CodeBadParam, msg.T("You cannot delete the last active super administrator"))
			}
		}
		now := a.now()
		columns := map[string]any{"state": string(StateDisabled), "updated_at": now, "deleting_by": actorID}
		if row.DeletingAt == nil {
			columns["deleting_at"] = now
		}
		if _, err := store.QueryOn(a.db, tx, appUser.WithContext(ctx)).Where(appUser.ID.Eq(userID)).
			UpdateColumns(columns); err != nil {
			return dbError(err)
		}
		userSession := a.q.UserSession
		if _, err := store.QueryOn(a.db, tx, userSession.WithContext(ctx)).
			Where(userSession.UserID.Eq(userID), userSession.RevokedAt.IsNull()).
			UpdateColumns(map[string]any{"revoked_at": a.now()}); err != nil {
			return dbError(err)
		}
		target = userFromModel(row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.epochs.bump(userID)
	a.epochs.clearPending(userID)
	a.notifyUserBlocked(userID)
	return target, nil
}

// PendingDeletion is an account BeginDeleteUser marked whose purge has not completed.
type PendingDeletion struct {
	UserID string
	// ActorID is the administrator who last started the deletion.
	ActorID string
}

// PendingDeletions lists the accounts whose deletion has not completed, oldest first.
func (a *Accounts) PendingDeletions(ctx context.Context) ([]PendingDeletion, error) {
	appUser := a.q.AppUser
	rows, err := appUser.WithContext(ctx).Where(appUser.DeletingAt.IsNotNull()).Order(appUser.DeletingAt, appUser.ID).Find()
	if err != nil {
		return nil, dbError(err)
	}
	pending := make([]PendingDeletion, 0, len(rows))
	for _, row := range rows {
		entry := PendingDeletion{UserID: row.ID}
		if row.DeletingBy != nil {
			entry.ActorID = *row.DeletingBy
		}
		pending = append(pending, entry)
	}
	return pending, nil
}

// PurgeUserData removes every row PurgeUser removes except the account row itself, so the pending
// deletion mark survives until the caller has also removed the account's files and calls PurgeUser.
func (a *Accounts) PurgeUserData(ctx context.Context, userID string) error {
	return a.purgeUser(ctx, userID, true)
}

// PurgeUser irreversibly removes the account row and every row owned by, shared with, or keyed by the
// user in one transaction. It is idempotent so a caller can sweep again after late writers settle; audit
// records the user owns go with the account, while records other accounts own (an administrator's
// record of this deletion) stay. User IDs are random ULIDs, so a recreated username never matches them.
func (a *Accounts) PurgeUser(ctx context.Context, userID string) error {
	return a.purgeUser(ctx, userID, false)
}

func (a *Accounts) purgeUser(ctx context.Context, userID string, keepAccount bool) error {
	// Every account ID is a ULID; anything else could match unrelated setting key segments (".user.").
	if !ids.Valid(userID) {
		return ipc.NewError(ipc.CodeBadParam, msg.T("Invalid parameter: the user ID is invalid"))
	}
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return a.purgeUserRows(ctx, tx, userID, keepAccount)
	})
	if err != nil {
		return dbError(err)
	}
	a.epochs.bump(userID)
	a.epochs.clearPending(userID)
	return nil
}

func (a *Accounts) purgeUserRows(ctx context.Context, tx *gorm.DB, userID string, keepAccount bool) error {
	q := a.q

	// Rows keyed only by a device ID: resolve the user's devices before their rows go.
	var deviceIDs []string
	if err := store.QueryOn(a.db, tx, q.UserDevice.WithContext(ctx)).Where(q.UserDevice.UserID.Eq(userID)).Pluck(q.UserDevice.ID, &deviceIDs); err != nil {
		return err
	}
	if len(deviceIDs) > 0 {
		steps := []func() error{
			func() error {
				_, err := store.QueryOn(a.db, tx, q.DeviceAgent.WithContext(ctx)).Where(q.DeviceAgent.DeviceID.In(deviceIDs...)).Delete()
				return err
			},
			func() error {
				_, err := store.QueryOn(a.db, tx, q.DeviceP2PKey.WithContext(ctx)).Where(q.DeviceP2PKey.DeviceID.In(deviceIDs...)).Delete()
				return err
			},
			func() error {
				_, err := store.QueryOn(a.db, tx, q.DeviceMetrics.WithContext(ctx)).Where(q.DeviceMetrics.DeviceID.In(deviceIDs...)).Delete()
				return err
			},
			func() error {
				_, err := store.QueryOn(a.db, tx, q.DeviceMetricsHourly.WithContext(ctx)).Where(q.DeviceMetricsHourly.DeviceID.In(deviceIDs...)).Delete()
				return err
			},
			func() error {
				_, err := store.QueryOn(a.db, tx, q.HostShare.WithContext(ctx)).Where(q.HostShare.DeviceID.In(deviceIDs...)).Delete()
				return err
			},
			func() error {
				_, err := store.QueryOn(a.db, tx, q.DeviceAlertSettings.WithContext(ctx)).Where(q.DeviceAlertSettings.DeviceID.In(deviceIDs...)).Delete()
				return err
			},
			func() error {
				_, err := store.QueryOn(a.db, tx, q.DeviceAlertState.WithContext(ctx)).Where(q.DeviceAlertState.DeviceID.In(deviceIDs...)).Delete()
				return err
			},
			func() error {
				_, err := store.QueryOn(a.db, tx, q.DeviceAlertEvent.WithContext(ctx)).Where(q.DeviceAlertEvent.DeviceID.In(deviceIDs...)).Delete()
				return err
			},
		}
		for _, step := range steps {
			if err := step(); err != nil {
				return err
			}
		}
	}

	// Per-user settings live in the global key/value table under keys that embed the user ID.
	var keys []string
	if err := store.QueryOn(a.db, tx, q.Setting.WithContext(ctx)).Where(q.Setting.Key.Like("%"+userID+"%")).Pluck(q.Setting.Key, &keys); err != nil {
		return err
	}
	owned := keys[:0]
	for _, key := range keys {
		if SettingKeyNamesUser(key, userID) {
			owned = append(owned, key)
		}
	}
	if len(owned) > 0 {
		if _, err := store.QueryOn(a.db, tx, q.Setting.WithContext(ctx)).Where(q.Setting.Key.In(owned...)).Delete(); err != nil {
			return err
		}
	}

	steps := []func() error{
		// Account, credentials and sync state.
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserSession.WithContext(ctx)).Where(q.UserSession.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserDevice.WithContext(ctx)).Where(q.UserDevice.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.SyncCredential.WithContext(ctx)).Where(q.SyncCredential.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.DeviceEnrollCode.WithContext(ctx)).Where(q.DeviceEnrollCode.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserDEK.WithContext(ctx)).Where(q.UserDEK.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserTOTP.WithContext(ctx)).Where(q.UserTOTP.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserTOTPRecoveryCode.WithContext(ctx)).Where(q.UserTOTPRecoveryCode.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserSetting.WithContext(ctx)).Where(q.UserSetting.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserSyncObject.WithContext(ctx)).Where(q.UserSyncObject.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserSyncHead.WithContext(ctx)).Where(q.UserSyncHead.UserID.Eq(userID)).Delete()
			return err
		},
		// End-to-end encryption. The state row goes first: every write of the other rows holds its lock, so a commit
		// either finishes before the rows below are deleted or finds no account to write to.
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserE2EE.WithContext(ctx)).Where(q.UserE2EE.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserE2EERequest.WithContext(ctx)).Where(q.UserE2EERequest.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserE2EEWorkspace.WithContext(ctx)).Where(q.UserE2EEWorkspace.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserE2EEWorkspaceItem.WithContext(ctx)).Where(q.UserE2EEWorkspaceItem.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserE2EEObject.WithContext(ctx)).Where(q.UserE2EEObject.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserE2EELog.WithContext(ctx)).Where(q.UserE2EELog.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.UserE2EEManifest.WithContext(ctx)).Where(q.UserE2EEManifest.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.SyncState.WithContext(ctx)).Where(q.SyncState.UserID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.CredentialTombstone.WithContext(ctx)).Where(q.CredentialTombstone.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.SyncTombstone.WithContext(ctx)).Where(q.SyncTombstone.OwnerID.Eq(userID)).Delete()
			return err
		},
		// MCP client tokens: deleting the account ends them, unlike signing out everywhere.
		func() error {
			_, err := store.QueryOn(a.db, tx, q.MCPToken.WithContext(ctx)).Where(q.MCPToken.OwnerID.Eq(userID)).Delete()
			return err
		},
		// Assets and workspace data.
		func() error {
			_, err := store.QueryOn(a.db, tx, q.AssetRow.WithContext(ctx)).Where(q.AssetRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.AssetGroupRow.WithContext(ctx)).Where(q.AssetGroupRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.CredentialRow.WithContext(ctx)).Where(q.CredentialRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.SnippetRow.WithContext(ctx)).Where(q.SnippetRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.KnownHostRow.WithContext(ctx)).Where(q.KnownHostRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.ForwardRuleRow.WithContext(ctx)).Where(q.ForwardRuleRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.StateRuleRow.WithContext(ctx)).Where(q.StateRuleRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.ConnectionTrust.WithContext(ctx)).Where(q.ConnectionTrust.OwnerID.Eq(userID)).Delete()
			return err
		},
		// Terminal history: audit records, recordings, transcripts and the command log.
		func() error {
			_, err := store.QueryOn(a.db, tx, q.AuditRow.WithContext(ctx)).Where(q.AuditRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.RecordingRow.WithContext(ctx)).Where(q.RecordingRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.TranscriptRow.WithContext(ctx)).Where(q.TranscriptRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.TranscriptChunkRow.WithContext(ctx)).Where(q.TranscriptChunkRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.TranscriptChunkTS.WithContext(ctx)).Where(q.TranscriptChunkTS.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.TranscriptTSIndex.WithContext(ctx)).Where(q.TranscriptTSIndex.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.TranscriptKeyframe.WithContext(ctx)).Where(q.TranscriptKeyframe.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.CommandLog.WithContext(ctx)).Where(q.CommandLog.UserID.Eq(userID)).Delete()
			return err
		},
		// Sharing, in both directions.
		func() error {
			_, err := store.QueryOn(a.db, tx, q.HostShare.WithContext(ctx)).Where(q.HostShare.OwnerID.Eq(userID)).Or(q.HostShare.RecipientID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.SharePreviewLink.WithContext(ctx)).Where(q.SharePreviewLink.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.ShareTranscriptLink.WithContext(ctx)).Where(q.ShareTranscriptLink.OwnerID.Eq(userID)).Delete()
			return err
		},
		// Batch execution.
		func() error {
			_, err := store.QueryOn(a.db, tx, q.ExecBatchRow.WithContext(ctx)).Where(q.ExecBatchRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.ExecBatchResultRow.WithContext(ctx)).Where(q.ExecBatchResultRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.ExecTargetSetRow.WithContext(ctx)).Where(q.ExecTargetSetRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.ExecTargetSetItemRow.WithContext(ctx)).Where(q.ExecTargetSetItemRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		// AI assistant: conversations, runs, scheduled jobs, memory, watches and agent state.
		func() error {
			_, err := store.QueryOn(a.db, tx, q.ConversationRow.WithContext(ctx)).Where(q.ConversationRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.MessageRow.WithContext(ctx)).Where(q.MessageRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.RunRow.WithContext(ctx)).Where(q.RunRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.RunEventRow.WithContext(ctx)).Where(q.RunEventRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.HitlRunRow.WithContext(ctx)).Where(q.HitlRunRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.CheckpointRow.WithContext(ctx)).Where(q.CheckpointRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.OutcomeRecord.WithContext(ctx)).Where(q.OutcomeRecord.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.CronJob.WithContext(ctx)).Where(q.CronJob.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.MemoryEntry.WithContext(ctx)).Where(q.MemoryEntry.Tenant.Eq(memoryUserTenant), q.MemoryEntry.Subject.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.MemorySettings.WithContext(ctx)).Where(q.MemorySettings.Tenant.Eq(memoryUserTenant), q.MemorySettings.Subject.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.AgentWatchRow.WithContext(ctx)).Where(q.AgentWatchRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.AgentWatchOutboxRow.WithContext(ctx)).Where(q.AgentWatchOutboxRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.AgentWatchTargetRow.WithContext(ctx)).Where(q.AgentWatchTargetRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.AgentOutcomeRow.WithContext(ctx)).Where(q.AgentOutcomeRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.AgentEvidenceKeyRow.WithContext(ctx)).Where(q.AgentEvidenceKeyRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.AgentEvidenceAnchorRow.WithContext(ctx)).Where(q.AgentEvidenceAnchorRow.OwnerID.Eq(userID)).Delete()
			return err
		},
		// Device alerting owned by the user.
		func() error {
			_, err := store.QueryOn(a.db, tx, q.DeviceAlertSettings.WithContext(ctx)).Where(q.DeviceAlertSettings.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.DeviceAlertState.WithContext(ctx)).Where(q.DeviceAlertState.OwnerID.Eq(userID)).Delete()
			return err
		},
		func() error {
			_, err := store.QueryOn(a.db, tx, q.DeviceAlertEvent.WithContext(ctx)).Where(q.DeviceAlertEvent.OwnerID.Eq(userID)).Delete()
			return err
		},
		// The account itself goes last.
		func() error {
			if keepAccount {
				return nil
			}
			_, err := store.QueryOn(a.db, tx, q.AppUser.WithContext(ctx)).Where(q.AppUser.ID.Eq(userID)).Delete()
			return err
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// SettingKeyNamesUser reports whether a setting key embeds userID as a whole key segment (".user.<id>",
// "user.layout.<id>", "sync.cursor.<id>", "sync.kh_tombstone.<id>.<host>"), not as part of a longer token.
func SettingKeyNamesUser(key, userID string) bool {
	if userID == "" {
		return false
	}
	for offset := 0; ; {
		index := strings.Index(key[offset:], userID)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(userID)
		if (start == 0 || !isIDChar(key[start-1])) && (end == len(key) || !isIDChar(key[end])) {
			return true
		}
		offset = start + 1
	}
}

func isIDChar(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}
