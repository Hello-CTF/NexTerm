package sync

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// stateRuleObject is a session state rule. The owner's rule order is local:
// a rule another device adds follows this device's rules.
type stateRuleObject struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	AssetID   string `json:"assetId,omitempty"`
	Region    string `json:"region"`
	Lines     int32  `json:"lines,omitempty"`
	Pattern   string `json:"pattern"`
	State     string `json:"state"`
	Keys      string `json:"keys,omitempty"`
	Enabled   bool   `json:"enabled"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

// skillObject is a user override of a built-in AI skill or a custom skill;
// built-in skill content never syncs. The object ID is skill/<name>.
type skillObject struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
	Body        *string `json:"body,omitempty"`
	Disabled    bool    `json:"disabled,omitempty"`
	UpdatedAt   int64   `json:"updatedAt"`
}

func (p *stateRuleObject) payloadID() string { return p.ID }
func (p *skillObject) payloadID() string     { return p.ID }

func stateRulePayload(row store.StateRuleRow) stateRuleObject {
	return stateRuleObject{
		ID: row.ID, Name: row.Name, Scope: row.Scope, AssetID: row.AssetID, Region: row.Region,
		Lines: row.RegionLines, Pattern: row.Pattern, State: row.TargetState, Keys: row.KeySequence,
		Enabled: row.Enabled, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

func skillPayload(override skills.Override) skillObject {
	return skillObject{
		ID: skills.SyncObjectID(override.Name), Name: override.Name, Description: override.Description,
		Body: override.Body, Disabled: override.Disabled, UpdatedAt: override.UpdatedAt,
	}
}

// setSkills installs the skill manager synced overrides go through.
func (e *Engine) setSkills(manager *skills.Manager) {
	e.skillsMu.Lock()
	defer e.skillsMu.Unlock()
	e.skills = manager
}

// skillManager returns the installed skill manager, building one over the
// store when none was installed.
func (e *Engine) skillManager(ctx context.Context) (*skills.Manager, error) {
	e.skillsMu.Lock()
	defer e.skillsMu.Unlock()
	if e.skills != nil {
		return e.skills, nil
	}
	manager, err := skills.NewManager(ctx, e.store, skills.WithShared(e.aiShared))
	if err != nil {
		return nil, err
	}
	e.skills = manager
	return manager, nil
}

func (e *Engine) collectStateRuleObjects(ctx context.Context, c *localCollection) error {
	rows, err := e.store.StateRuleList(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		payload, err := marshalObject(stateRulePayload(row))
		if err != nil {
			return err
		}
		c.objects[row.ID] = localObject{KindStateRule, payload}
	}
	return nil
}

func (e *Engine) collectSkillObjects(ctx context.Context, c *localCollection) error {
	if !e.aiSharedAccess(ctx) {
		return nil
	}
	manager, err := e.skillManager(ctx)
	if err != nil {
		return err
	}
	overrides, err := manager.Overrides(ctx)
	if err != nil {
		return err
	}
	for _, override := range overrides {
		payload, err := marshalObject(skillPayload(override))
		if err != nil {
			return err
		}
		c.objects[skills.SyncObjectID(override.Name)] = localObject{KindSkill, payload}
	}
	return nil
}

// maxPendingRounds bounds how many rounds an object waiting for something
// outside its own payload (a host, room under a limit) stays unreconciled;
// after that it is recorded as reconciled with a warning.
const maxPendingRounds = 10

// holdPending keeps objectID unreconciled for this round unless it already
// waited maxPendingRounds rounds in this process; it reports whether it did.
func (e *Engine) holdPending(report *SyncReport, objectID string) bool {
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	if e.pendingRounds == nil {
		e.pendingRounds = map[string]int{}
	}
	e.pendingRounds[objectID]++
	if e.pendingRounds[objectID] > maxPendingRounds {
		delete(e.pendingRounds, objectID)
		return false
	}
	report.markUnresolvedRef(objectID)
	return true
}

func (e *Engine) pendingDone(objectID string) {
	e.pendingMu.Lock()
	defer e.pendingMu.Unlock()
	delete(e.pendingRounds, objectID)
}

// tombstoneWins reports whether the object's local tombstone is at least as
// new as revision, so an older live copy must not resurrect it.
func (e *Engine) tombstoneWins(ctx context.Context, objectID string, revision int64, report *SyncReport, what string) (bool, bool) {
	tombstone, found, err := e.syncTombstoneGet(ctx, objectID)
	if err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for %s %s: %v"), what, objectID, err)
		return false, false
	}
	return found && tombstone.DeletedAt >= revision, true
}

func (e *Engine) applyStateRuleObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	var payload stateRuleObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("The status rule data is corrupted: %v"), err)
		return false, false
	}
	local, exists, err := e.store.StateRuleGet(ctx, payload.ID)
	if err != nil {
		report.warnf(msg.T("Unable to check status rule %s: %v"), payload.ID, err)
		return false, false
	}
	if deleted, ok := e.tombstoneWins(ctx, payload.ID, payload.UpdatedAt, report, msg.T("Status rules")); !ok || deleted {
		return false, false
	}
	var expected *store.StateRuleRow
	if exists {
		localPayload, err := marshalObject(stateRulePayload(local))
		if err != nil {
			report.warnf(msg.T("Failed to encode the local data of status rule %s: %v"), payload.ID, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			return false, true
		}
		if !remoteWins(payload.UpdatedAt, local.UpdatedAt, plaintext, localPayload) {
			return false, false
		}
		expected = &local
	}
	_, err = e.store.StateRuleSyncPut(ctx, store.StateRuleInput{
		ID: payload.ID, Name: payload.Name, Scope: payload.Scope, AssetID: payload.AssetID, Region: payload.Region,
		Lines: payload.Lines, Pattern: payload.Pattern, State: payload.State, Keys: payload.Keys,
		Enabled: payload.Enabled, UpdatedAt: payload.UpdatedAt,
	}, payload.CreatedAt, expected)
	switch {
	case err == nil:
		e.pendingDone(payload.ID)
		return true, false
	case errors.Is(err, store.ErrStateRuleAssetDeleted):
		report.warnf(msg.T("Host %s of status rule %s has been deleted locally, so the rule was not applied"), payload.ID, payload.AssetID)
	case errors.Is(err, store.ErrStateRuleAssetMissing):
		if tombstone, found, tombstoneErr := e.syncTombstoneGet(ctx, payload.AssetID); tombstoneErr == nil && found && tombstone.Kind == KindAsset {
			report.warnf(msg.T("Host %s of status rule %s has been deleted, so the rule was not applied"), payload.ID, payload.AssetID)
			return false, false
		}
		// The host may arrive in a later round; stay unreconciled for a bounded number of rounds.
		if e.holdPending(report, payload.ID) {
			report.warnf(msg.T("Host %s of status rule %s has not been synced yet. Try again later."), payload.ID, payload.AssetID)
		} else {
			report.warnf(msg.T("Host %s of status rule %s still has not arrived after %d sync rounds, so the rule was skipped. Save the rule again after the host syncs."), payload.ID, payload.AssetID, maxPendingRounds)
		}
	case errors.Is(err, store.ErrStateRuleLimit):
		// Removing rules may make room; keep it pending and visible for a bounded number of rounds.
		if e.holdPending(report, payload.ID) {
			report.warnf(msg.T("Status rule %s exceeds the local rule limit. It will be retried after some rules are deleted: %v"), payload.ID, err)
		} else {
			report.warnf(msg.T("Status rule %s exceeds the local rule limit and was skipped after %d sync rounds. Save the rule again after freeing up space."), payload.ID, maxPendingRounds)
		}
	case errors.Is(err, store.ErrWriteConflict):
		report.markUnresolvedRef(payload.ID)
	default:
		report.warnf(msg.T("Failed to apply status rule %s: %v"), payload.ID, err)
	}
	return false, false
}

func (e *Engine) applyStateRuleTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	applied, err := e.store.StateRuleSyncDelete(ctx, objectID, deletedAt)
	if err != nil {
		report.warnf(msg.T("Failed to apply the deletion marker for status rule %s: %v"), objectID, err)
		return false, false
	}
	return applied, false
}

func (e *Engine) applySkillObject(ctx context.Context, objectID string, plaintext []byte, report *SyncReport) (bool, bool) {
	var payload skillObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("AI skill data is corrupted: %v"), err)
		return false, false
	}
	if objectID != skills.SyncObjectID(payload.Name) {
		report.warnf(msg.T("AI skill object %s does not match skill name %q"), objectID, payload.Name)
		return false, false
	}
	manager, err := e.skillManager(ctx)
	if err != nil {
		report.warnf(msg.T("AI skill %s cannot be applied: %v"), payload.Name, err)
		return false, false
	}
	override := skills.Override{
		Name: payload.Name, Description: payload.Description, Body: payload.Body,
		Disabled: payload.Disabled, UpdatedAt: payload.UpdatedAt,
	}
	if err := manager.ValidateSynced(override); err != nil {
		report.warnf(msg.T("AI skill %s was not applied: %v"), payload.Name, err)
		return false, false
	}
	if deleted, ok := e.tombstoneWins(ctx, objectID, payload.UpdatedAt, report, msg.T(" AI skills")); !ok || deleted {
		return false, false
	}
	overrides, err := manager.Overrides(ctx)
	if err != nil {
		report.warnf(msg.T("Unable to check AI skill %s: %v"), payload.Name, err)
		return false, false
	}
	var expected *skills.Override
	for index := range overrides {
		if overrides[index].Name != payload.Name {
			continue
		}
		local := overrides[index]
		localPayload, err := marshalObject(skillPayload(local))
		if err != nil {
			report.warnf(msg.T("Failed to encode local data for AI skill %s: %v"), payload.Name, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			return false, true
		}
		if !remoteWins(payload.UpdatedAt, local.UpdatedAt, plaintext, localPayload) {
			return false, false
		}
		expected = &local
	}
	err = manager.ApplySynced(ctx, override, expected)
	switch {
	case err == nil:
		if err := e.clearTombstone(ctx, objectID); err != nil {
			report.warnf(msg.T("Failed to clear the deletion marker for AI skill %s: %v"), payload.Name, err)
		}
		return true, false
	case errors.Is(err, skills.ErrSyncConflict):
		report.markUnresolvedRef(objectID)
	default:
		report.warnf(msg.T("Failed to apply AI skill %s: %v"), payload.Name, err)
	}
	return false, false
}

func (e *Engine) applySkillTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	name, ok := strings.CutPrefix(objectID, skills.SyncObjectPrefix)
	if !ok {
		report.warnf(msg.T("The ID of AI skill deletion marker %s is not supported"), objectID)
		return false, false
	}
	manager, err := e.skillManager(ctx)
	if err != nil {
		report.warnf(msg.T("Failed to apply the deletion marker for AI skill %s: %v"), name, err)
		return false, false
	}
	removed, err := manager.RemoveSynced(ctx, name, deletedAt)
	if err != nil {
		report.warnf(msg.T("Failed to apply the deletion marker for AI skill %s: %v"), name, err)
		return false, false
	}
	if !removed {
		return false, false
	}
	if err := e.syncTombstonePut(ctx, objectID, KindSkill, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record the deletion marker for AI skill %s: %v"), name, err)
		return false, false
	}
	return true, false
}
