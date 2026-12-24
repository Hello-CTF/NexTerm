package guard

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// Sync object ID prefixes shared with internal/sync: device grants, grant rules, and per-device permission modes
// occupy one object per entity under the ai_grant kind.
const (
	AIGrantSyncDevicePrefix = "device/"
	AIGrantSyncRulePrefix   = "rule/"
	AIGrantSyncModePrefix   = "mode/"
	// AIGrantSyncScopedRulePrefix carries rules with kinds, programs or unattended scope. It must not start with
	// "rule/": releases before the scope fields decode leniently by that prefix, drop the new fields and push the
	// result back as a whole-device rule, so they have to see an unknown prefix (warn and skip) instead.
	AIGrantSyncScopedRulePrefix = "scoped-rule/"
)

// RuleSyncObjectID is the sync object (and tombstone) ID of a rule. The prefix is decided by fields that never
// change for a rule ID: AddRule treats a different kinds, programs or unattended value as a new rule, so a rule
// never migrates between prefixes and the two prefixes never carry the same ID.
func RuleSyncObjectID(rule GrantRule) string {
	if len(rule.Kinds) > 0 || len(rule.Programs) > 0 || rule.Unattended {
		return AIGrantSyncScopedRulePrefix + rule.ID
	}
	return AIGrantSyncRulePrefix + rule.ID
}

// syncUserSource is implemented by the store: names the account a request syncs with. On a desktop, whose requests carry no
// identity, that is the linked one.
type syncUserSource interface {
	SyncUser(ctx context.Context) (string, bool)
}

// aiGrantTombstoneReader is implemented by the store: tells when a grant was revoked, or 0.
type aiGrantTombstoneReader interface {
	SyncTombstoneTime(ctx context.Context, id string) (int64, error)
}

// nextGrantTime dates a change of a grant or a mode now, but later than the version it replaces and than an earlier
// revocation under the same id. Another computer with a clock that is ahead may have dated either one, and the newer one
// wins on every device.
func nextGrantTime(ctx context.Context, settings Settings, id string, now, previous int64) (int64, error) {
	if reader, ok := settings.(aiGrantTombstoneReader); ok {
		revoked, err := reader.SyncTombstoneTime(ctx, id)
		if err != nil {
			return 0, err
		}
		previous = max(previous, revoked)
	}
	return max(now, previous+1), nil
}

// aiGrantSyncOptInReader is implemented by the store: reads the AI grant sync opt-in (default on) for the account user.
type aiGrantSyncOptInReader interface {
	AIGrantSyncOptIn(ctx context.Context, userID string) (bool, error)
}

// aiGrantSyncTombstoneRecorder is implemented by the store: records sync tombstones produced by user-initiated revocations.
type aiGrantSyncTombstoneRecorder interface {
	SyncTombstoneRecord(ctx context.Context, id, kind string, deletedAt int64) error
}

// recordAIGrantTombstone records the user revocation tombstone after the revocation is persisted, keyed by the opt-in:
// no tombstone when there is no account (neither a signed-in user nor a linked one) or opt-in is off;
// revoking a never-synced or sync-disabled grant must not delete the remote copy (same semantics as profile deletes).
// changedAt is the time of the revoked version, which the tombstone has to follow.
func recordAIGrantTombstone(ctx context.Context, settings Settings, id string, changedAt int64) error {
	userID, ok := ipc.UserIDFromContext(ctx)
	if source, linked := settings.(syncUserSource); linked {
		userID, ok = source.SyncUser(ctx)
	}
	if !ok {
		return nil
	}
	reader, ok := settings.(aiGrantSyncOptInReader)
	if !ok {
		return nil
	}
	enabled, err := reader.AIGrantSyncOptIn(ctx, userID)
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	recorder, ok := settings.(aiGrantSyncTombstoneRecorder)
	if !ok {
		return nil
	}
	return recorder.SyncTombstoneRecord(ctx, id, store.SyncTombstoneKindAIGrant, max(ids.NowMS(), changedAt+1))
}
