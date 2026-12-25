package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"gorm.io/gorm/clause"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

// A device whose clock is far ahead dates its changes in the future. Such an object would outrank every later edit or
// deletion under LWW, so a receiving device never stamps a pulled future version with the current time. Instead:
//   - Only the device that itself holds an object dated in the future redates it to the current time, once its clock
//     agrees with the sync server.
//   - A receiving device applies a pulled future version only when there is no local version at all (at a minimal
//     timestamp so any real edit or deletion still wins and nothing is pushed back), or when tightening an AI permission.
//   - In every other case the sanely dated local copy stays, the sync report names the object, and answering pushes are
//     rate-limited per object per day so resends or alternating future versions cannot loop.
//   - The server's Date header is used only to gate redating and warn about clock skew (naming both clocks); it never
//     shifts the future threshold or halts normal sync when the server's clock is behind.

const (
	// clockAgreement is how far the clocks of this device and the server may differ for this device to redate its own
	// future-dated objects.
	clockAgreement = time.Hour
	// futureAnswerLimit caps how many times this device pushes its sanely dated copy back over future-dated remote
	// versions of one object within futureAnswerWindow.
	futureAnswerLimit  = 2
	futureAnswerWindow = 24 * time.Hour
)

// clockReading compares the clock of this device with the one of the sync server.
type clockReading struct {
	known bool
	ahead time.Duration // positive when this device's clock is ahead of the server's
}

func (c clockReading) trusted() bool {
	return c.known && c.ahead.Abs() <= clockAgreement
}

func (c clockReading) skewed() bool {
	return c.known && c.ahead.Abs() > clockAgreement
}

type futureAnswer struct {
	windowStart time.Time
	count       int
}

// isFutureRevision reports whether an object's revision is more than remoteClockTolerance ahead of this device's clock.
func isFutureRevision(kind string, plaintext []byte, now time.Time) bool {
	return localRevision(kind, plaintext) > now.Add(remoteClockTolerance).UnixMilli()
}

func (report *SyncReport) holdForClock(id string) {
	report.markUnresolvedRef(id)
	if report.clock.skewed() {
		report.clockHeld++
	} else {
		report.futureSkipped++
	}
}

// allowFutureAnswer reports whether this device may push its sanely dated local copy back over a future-dated remote
// version of objectID. At most futureAnswerLimit answers are allowed per object per futureAnswerWindow regardless of
// how many distinct future hashes arrive, preventing loops when peers resend or alternate future versions.
func (e *Engine) allowFutureAnswer(userID, objectID string, now time.Time) bool {
	key := userID + "\x00" + objectID
	entry := e.futureAnswers[key]
	if entry.windowStart.IsZero() || now.Sub(entry.windowStart) >= futureAnswerWindow {
		entry = futureAnswer{windowStart: now}
	}
	if entry.count >= futureAnswerLimit {
		return false
	}
	entry.count++
	if e.futureAnswers == nil {
		e.futureAnswers = map[string]futureAnswer{}
	}
	e.futureAnswers[key] = entry
	return true
}

// restampPayload returns the payload with another revision timestamp.
func restampPayload(id string, object localObject, at int64) ([]byte, error) {
	spec, ok := lookupKind(object.kind)
	if !ok {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("Unsupported sync object kind"))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(object.plaintext, &fields); err != nil {
		return nil, err
	}
	stamp, err := json.Marshal(at)
	if err != nil {
		return nil, err
	}
	switch spec.revision {
	case revisionAdded:
		fields["addedAt"] = stamp
	case revisionDeleted:
		fields["deletedAt"] = stamp
	default:
		fields["updatedAt"] = stamp
		if deleted, found := fields["deletedAt"]; found && string(deleted) != "null" {
			fields["deletedAt"] = stamp
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	payload, err := spec.newPayload(id)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, payload); err != nil {
		return nil, err
	}
	return marshalObject(payload)
}

// sameButTime reports whether two forms of an object differ at most in their revision timestamp.
func sameButTime(id string, a, b localObject) bool {
	if a.kind != b.kind {
		return false
	}
	first, err := restampPayload(id, a, 1)
	if err != nil {
		return false
	}
	second, err := restampPayload(id, b, 1)
	return err == nil && string(first) == string(second)
}

func clockObjectName(id string, local, remote localObject, hasLocal bool) string {
	if hasLocal && local.kind != KindTombstone {
		return compareName(id, local.kind, local.plaintext)
	}
	return compareName(id, remote.kind, remote.plaintext)
}

// localForClock returns the object as this device holds it. The copies are read once a round, for the few objects that
// need them.
func (e *Engine) localForClock(ctx context.Context, id, userID string, report *SyncReport, optIn kindOptIn) (localObject, bool, error) {
	if report.locals == nil {
		locals, err := e.collectLocalObjects(ctx, &SyncReport{}, optIn, userID)
		if err != nil {
			return localObject{}, false, err
		}
		report.locals = locals
	}
	local, found := report.locals[id]
	return local, found, nil
}

// futureObject decides how to handle a pulled object whose revision is more than remoteClockTolerance ahead of this
// device's clock. When handled is true, the caller skips normal apply because futureObject has already updated sync
// state or held the object. When handled is false, redated carries a sanely dated payload to apply normally.
func (e *Engine) futureObject(ctx context.Context, userID string, object WireObjectSeq, remote localObject, report *SyncReport, optIn kindOptIn) (redated []byte, handled bool, err error) {
	now := time.Now()
	local, exists, err := e.localForClock(ctx, object.ID, userID, report, optIn)
	if err != nil {
		return nil, false, err
	}
	// Identical bytes are already converged locally; if the local copy is itself future-dated and this device's clock
	// agrees with the server, redateLocal will heal it later in this round.
	if exists && bytes.Equal(local.plaintext, remote.plaintext) {
		payloadHash := e.localPayloadHash(ctx, object.ID, local)
		return nil, true, e.syncStatePut(ctx, userID, object.ID, &payloadHash, hashBlob(object.Blob), nil)
	}
	// Grants and immutable transcripts are never restamped on pull.
	if remote.kind == KindAIGrant || remote.kind == KindTranscript {
		report.holdForClock(object.ID)
		return nil, true, nil
	}
	// When this device's clock disagrees with the server (or the server gave no time), hold the object back so a slow
	// device never overwrites or corrupts valid server objects.
	if !report.clock.trusted() {
		report.holdForClock(object.ID)
		return nil, true, nil
	}
	// When in doubt, the stricter AI permission stays.
	if remote.kind == KindAIPermission {
		return e.futureAIPermission(ctx, userID, object, local, exists, remote, report, now)
	}
	// Fresh device (no local copy and no local tombstone): take the object at a minimal timestamp (1) so it is visible
	// immediately, never stamped "now", never pushed back, and cleanly beaten by any real edit or deletion.
	if !exists {
		minimal, err := restampPayload(object.ID, remote, 1)
		if err != nil {
			return nil, false, err
		}
		return minimal, false, nil
	}
	// Local copy or tombstone exists. If local is also dated in the future, keep it and let redateLocal heal it.
	if isFutureRevision(local.kind, local.plaintext, now) {
		if !sameButTime(object.ID, local, remote) {
			report.notef(msg.T("%s from another device is dated more than 24 hours ahead. The copy on this device was kept."), clockObjectName(object.ID, local, remote, true))
		}
		return nil, true, e.syncStatePut(ctx, userID, object.ID, nil, hashBlob(object.Blob), nil)
	}
	// Sanely dated local copy or deletion stays; never stamp the pulled future version "now".
	report.notef(msg.T("%s from another device is dated more than 24 hours ahead. The copy on this device was kept."), clockObjectName(object.ID, local, remote, true))
	return nil, true, e.keepSanelyDatedLocal(ctx, userID, object, local, now)
}

// keepSanelyDatedLocal records sync state when a sanely dated local copy stays over a pulled future object. An unsent
// local edit is always allowed to push; an already-synced copy answers at most futureAnswerLimit times per day so
// resends or alternating future versions cannot loop.
func (e *Engine) keepSanelyDatedLocal(ctx context.Context, userID string, object WireObjectSeq, local localObject, now time.Time) error {
	localHash := e.localPayloadHash(ctx, object.ID, local)
	prevPayloadHash, _, found, err := e.syncStateGet(ctx, userID, object.ID)
	if err != nil {
		return err
	}
	if !found || prevPayloadHash != localHash {
		// Unsent local edit or deletion: leave payload_hash unchanged (or nil) so it pushes once.
		var keep *string
		if found && prevPayloadHash != "" {
			keep = &prevPayloadHash
		}
		return e.syncStatePut(ctx, userID, object.ID, keep, hashBlob(object.Blob), nil)
	}
	if e.allowFutureAnswer(userID, object.ID, now) {
		return e.syncStatePut(ctx, userID, object.ID, nil, hashBlob(object.Blob), nil)
	}
	return e.syncStatePut(ctx, userID, object.ID, &localHash, hashBlob(object.Blob), nil)
}

func aiModeStrictness(mode guard.Mode) int {
	switch mode {
	case guard.Unattended:
		return 5
	case guard.ReadOnly:
		return 4
	case guard.ReadWrite:
		return 3
	case guard.Silent:
		return 2
	case guard.FullAccess:
		return 1
	default:
		return 3
	}
}

func stricterAIPermission(a, b guard.Config) guard.Config {
	a = a.Normalized()
	b = b.Normalized()
	mode := a.Mode
	if aiModeStrictness(b.Mode) > aiModeStrictness(a.Mode) {
		mode = b.Mode
	}
	seen := make(map[string]bool, len(a.DangerRules)+len(b.DangerRules))
	rules := make([]string, 0, len(a.DangerRules)+len(b.DangerRules))
	for _, rule := range append(slices.Clone(a.DangerRules), b.DangerRules...) {
		if !seen[rule] {
			seen[rule] = true
			rules = append(rules, rule)
		}
	}
	slices.Sort(rules)
	return guard.Config{Mode: mode, DangerRules: rules}.Normalized()
}

func aiPermissionEqual(a, b guard.Config) bool {
	a = a.Normalized()
	b = b.Normalized()
	if a.Mode != b.Mode {
		return false
	}
	ar := slices.Clone(a.DangerRules)
	br := slices.Clone(b.DangerRules)
	slices.Sort(ar)
	slices.Sort(br)
	return slices.Equal(ar, br)
}

func (e *Engine) futureAIPermission(ctx context.Context, userID string, object WireObjectSeq, local localObject, exists bool, remote localObject, report *SyncReport, now time.Time) ([]byte, bool, error) {
	var remoteObj aiPermissionObject
	if err := unmarshalObject(remote.plaintext, &remoteObj); err != nil {
		report.warnf(msg.T("AI permission data is corrupted: %v"), err)
		return nil, true, nil
	}
	remoteCfg := guard.Config{Mode: guard.Mode(remoteObj.Mode), DangerRules: remoteObj.DangerRules}.Normalized()

	localCfg := guard.Config{Mode: guard.ReadWrite}.Normalized()
	var localRev int64
	if exists && local.kind == KindAIPermission {
		var localObj aiPermissionObject
		if err := unmarshalObject(local.plaintext, &localObj); err == nil {
			localCfg = guard.Config{Mode: guard.Mode(localObj.Mode), DangerRules: localObj.DangerRules}.Normalized()
			localRev = localObj.UpdatedAt
		}
	}

	stricter := stricterAIPermission(localCfg, remoteCfg)
	name := compareName(object.ID, KindAIPermission, remote.plaintext)

	if aiPermissionEqual(stricter, localCfg) {
		report.notef(msg.T("%s from another device is dated more than 24 hours ahead. The stricter AI permission was kept."), name)
		if !exists {
			return nil, true, e.syncStatePut(ctx, userID, object.ID, nil, hashBlob(object.Blob), nil)
		}
		if isFutureRevision(local.kind, local.plaintext, now) {
			return nil, true, e.syncStatePut(ctx, userID, object.ID, nil, hashBlob(object.Blob), nil)
		}
		return nil, true, e.keepSanelyDatedLocal(ctx, userID, object, local, now)
	}

	// Remote is strictly stricter (tighter mode or additional danger rules): adopt the stricter permission with a sane
	// timestamp so it takes effect immediately without stamping it as future.
	report.notef(msg.T("%s from another device is dated more than 24 hours ahead. The stricter AI permission was kept."), name)
	at := int64(1)
	if exists {
		if isFutureRevision(local.kind, local.plaintext, now) {
			at = now.UnixMilli()
			if _, err := e.restampLocal(ctx, userID, object.ID, local, at-1); err != nil {
				return nil, false, err
			}
		} else {
			at = max(localRev+1, 1)
		}
	}
	payload, err := marshalObject(aiPermissionObject{
		ID:          remoteObj.ID,
		Mode:        string(stricter.Mode),
		DangerRules: stricter.DangerRules,
		UpdatedAt:   at,
	})
	if err != nil {
		return nil, false, err
	}
	return payload, false, nil
}

// yieldFuture is asked after the local copy won against a sanely dated pulled object. A local copy that won only
// through a date in the future, and that did not change since it was last sent (or has the same content), gives way.
func (e *Engine) yieldFuture(ctx context.Context, userID string, id string, remote localObject, report *SyncReport, optIn kindOptIn) (bool, error) {
	now := time.Now()
	local, exists, err := e.localForClock(ctx, id, userID, report, optIn)
	if err != nil || !exists || !isFutureRevision(local.kind, local.plaintext, now) {
		return false, err
	}
	if !report.clock.trusted() {
		report.holdForClock(id)
		return false, nil
	}
	prevPayloadHash, _, _, err := e.syncStateGet(ctx, userID, id)
	if err != nil {
		return false, err
	}
	if prevPayloadHash != e.localPayloadHash(ctx, id, local) && !sameButTime(id, local, remote) {
		return false, nil
	}
	return e.restampLocal(ctx, userID, id, local, localRevision(remote.kind, remote.plaintext)-1)
}

// redateLocal gives the objects of this device that are dated in the future the current time, once this device's clock
// agrees with the sync server. It reports whether any changed.
func (e *Engine) redateLocal(ctx context.Context, userID string, objects map[string]localObject, report *SyncReport) (bool, error) {
	if !report.clock.trusted() {
		return false, nil
	}
	now := time.Now()
	at := now.UnixMilli()
	changed := false
	for id, object := range objects {
		if object.kind == KindTranscript || object.kind == KindAIGrant || !isFutureRevision(object.kind, object.plaintext, now) || report.hasUnresolvedRef(id) {
			continue
		}
		restamped, err := e.restampLocal(ctx, userID, id, object, at)
		if err != nil {
			return false, err
		}
		if restamped {
			changed = true
			report.redated++
			report.markChanged(object.kind)
		}
	}
	return changed, nil
}

// restampLocal changes the time of a local object, bound to the time it was read with. It reports false for an object
// that changed meanwhile, for the steps of a snippet, which follow the snippet, and for AI grants, which are never
// dated anew.
func (e *Engine) restampLocal(ctx context.Context, userID, id string, object localObject, at int64) (bool, error) {
	var payload struct {
		Key        string `json:"key"`
		TargetKind string `json:"targetKind"`
		UpdatedAt  int64  `json:"updatedAt"`
		AddedAt    int64  `json:"addedAt"`
		DeletedAt  *int64 `json:"deletedAt"`
	}
	if err := json.Unmarshal(object.plaintext, &payload); err != nil {
		return false, err
	}
	table, key, column, old := "", "id", "updated_at", payload.UpdatedAt
	switch object.kind {
	case KindGroup:
		table = "asset_group"
	case KindAsset:
		table = "asset"
	case KindCredential:
		table = "credential"
	case KindSnippet:
		table = "snippet"
	case KindStateRule:
		table = "state_rule"
	case KindMemory:
		table = "memory_entry"
	case KindCron:
		table, column = "cron_job", "config_updated_at"
	case KindKnownHost:
		table, column, old = "known_host", "added_at", payload.AddedAt
	case KindTombstone:
		table, column = "sync_tombstone", "deleted_at"
		if payload.TargetKind == KindCredential {
			table = "credential_tombstone"
		}
		if payload.DeletedAt != nil {
			old = *payload.DeletedAt
		}
	case KindAIPermission:
		table, key, id = "setting", "key", guard.PermissionSettingKeyForUser(ctx)
	case KindPreference:
		if account.PreferenceKeyMerged(payload.Key) {
			return false, nil
		}
		table, key, id = "setting", "key", account.PreferenceUserKeyPrefix(userID)+payload.Key
	case KindAIProfile:
		return e.restampAIProfile(ctx, id, old, at)
	case KindSkill:
		return e.restampSkill(ctx, id, old, at)
	case KindVoiceProfile, KindVoicePreferences:
		return e.restampVoice(ctx, id, old, at)
	default:
		return false, nil
	}
	values := map[string]any{column: at}
	if object.kind == KindAsset && payload.DeletedAt != nil {
		values["deleted_at"] = at
	}
	statement := e.store.GORM().WithContext(ctx).Table(table).
		Where(clause.Eq{Column: workspaceColumn(key), Value: id}, clause.Eq{Column: workspaceColumn(column), Value: old})
	if owner := ipc.OwnerID(ctx); owner != "" && key == "id" && object.kind != KindMemory {
		statement = statement.Where(clause.Eq{Column: workspaceColumn("owner_id"), Value: owner})
	}
	result := statement.UpdateColumns(values)
	if result.Error != nil {
		return false, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", result.Error.Error()), result.Error)
	}
	return result.RowsAffected > 0, nil
}

func (e *Engine) restampAIProfile(ctx context.Context, id string, old, at int64) (bool, error) {
	state, revision, _, err := e.aiProfilesLoad(ctx)
	if err != nil {
		return false, err
	}
	for index := range state.Profiles {
		if record := &state.Profiles[index]; record.ID == id && record.revision(revision) == old {
			record.UpdatedAt = at
			return true, e.aiProfilesSave(ctx, state, revision, "")
		}
	}
	return false, nil
}

func (e *Engine) restampSkill(ctx context.Context, id string, old, at int64) (bool, error) {
	manager, err := e.skillManager(ctx)
	if err != nil {
		return false, err
	}
	overrides, err := manager.Overrides(ctx)
	if err != nil {
		return false, err
	}
	for _, override := range overrides {
		if skills.SyncObjectID(override.Name) == id && override.UpdatedAt == old {
			next := override
			next.UpdatedAt = at
			return true, manager.ApplySynced(ctx, next, &override)
		}
	}
	return false, nil
}

func (e *Engine) restampVoice(ctx context.Context, id string, old, at int64) (bool, error) {
	owner, err := e.aiOwnerID(ctx)
	if err != nil {
		return false, err
	}
	unlock := voice.LockWrites()
	defer unlock()
	if id == voicePreferencesObjectID {
		prefs, found, err := e.voicePreferencesLoad(ctx, owner)
		if err != nil || !found || prefs.UpdatedAt != old {
			return false, err
		}
		prefs.UpdatedAt = at
		encoded, err := voice.EncodePreferences(prefs)
		if err != nil {
			return false, err
		}
		return true, e.voiceRowSave(ctx, voice.PreferencesKeyForUser(owner), encoded, "")
	}
	profiles, err := e.voiceProfilesLoad(ctx, owner)
	if err != nil {
		return false, err
	}
	for index := range profiles {
		if profiles[index].ID == id && profiles[index].UpdatedAt == old {
			profiles[index].UpdatedAt = at
			encoded, err := voice.EncodeProfiles(profiles)
			if err != nil {
				return false, err
			}
			return true, e.voiceRowSave(ctx, voice.ProfilesKeyForUser(owner), encoded, "")
		}
	}
	return false, nil
}
