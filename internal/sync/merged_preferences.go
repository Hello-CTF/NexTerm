package sync

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// collectElsewherePreferences adds the merged lists that their own features store. A list too large to travel is
// reported and left out; the rest of the round goes on.
func (e *Engine) collectElsewherePreferences(ctx context.Context, userID string, put func(key, value string, updatedAt int64) error) error {
	environments, revision, found, err := guard.SharedProductionEnvironments(ctx, e.store, userID)
	if err != nil {
		return err
	}
	if found && environments.Fits() {
		if err := put(account.ProductionEnvironmentsKey, environments.JSON(), revision); err != nil {
			return err
		}
	}
	rules, revision, found, err := e.sharedForwardRules(ctx, userID)
	if err != nil {
		return err
	}
	if found && rules.Fits() {
		return put(account.ForwardRulesKey, rules.JSON(), revision)
	}
	return nil
}

// applyMergedPreference merges a list instead of choosing one side of it. When the result holds more than the remote
// copy, it is stored with a newer revision, so the ordinary rules of the round send it.
func (e *Engine) applyMergedPreference(ctx context.Context, payload preferenceObject, userID string, report *SyncReport) (applied, identical bool) {
	remote, ok := account.ParseMergedPreference(payload.Key, payload.Value)
	if !ok {
		// A newer version may store entries this one cannot read: sending the local list would drop them.
		report.markUnresolvedRef(payload.ID)
		report.warnf(msg.T("%s was changed by a newer version of NexTerm. Update this app to sync it."), payload.Key)
		return false, false
	}
	var outcome mergeset.Outcome
	var err error
	switch payload.Key {
	case account.ProductionEnvironmentsKey:
		outcome, err = guard.ApplySharedProductionEnvironments(ctx, e.store, userID, remote, payload.UpdatedAt)
	case account.ForwardRulesKey:
		outcome, err = e.applySharedForwardRules(ctx, userID, remote, payload.UpdatedAt, report)
	default:
		outcome, err = account.NewPreferences(e.store).ApplyMergedPreference(ctx, userID, payload.Key, remote, payload.UpdatedAt)
	}
	if err != nil {
		report.markUnresolvedRef(payload.ID)
		report.warnf(msg.T("Failed to apply preference %s: %v"), payload.Key, err)
		return false, false
	}
	return outcome.Changed, outcome.Same
}
