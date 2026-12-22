package sync

import (
	"context"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

var errSharedListDamaged = errors.New("shared list is damaged")

// collectElsewherePreferences adds the merged lists that their own features store. A list that is damaged or too large
// to travel is reported and left out; the rest of the round goes on.
func (e *Engine) collectElsewherePreferences(ctx context.Context, userID string, report *SyncReport, put func(key, value string, updatedAt int64) error) error {
	add := func(key string, set mergeset.Set, revision int64, found bool, err error) error {
		switch {
		case errors.Is(err, errSharedListDamaged), errors.Is(err, guard.ErrProductionListDamaged):
			return e.skipDamagedList(ctx, userID, key, report)
		case err != nil || !found:
			return err
		case !set.Fits():
			report.warnf(msg.T("%s holds too many entries to sync, so this device did not send it. Remove entries you no longer need."), key)
			return nil
		}
		return put(key, set.JSON(), revision)
	}
	environments, revision, found, err := guard.SharedProductionEnvironments(ctx, e.store, userID)
	if err := add(account.ProductionEnvironmentsKey, environments, revision, found, err); err != nil {
		return err
	}
	rules, revision, found, err := e.sharedForwardRules(ctx, userID)
	return add(account.ForwardRulesKey, rules, revision, found, err)
}

// skipDamagedList leaves a list that cannot be read out of the round and has the next one fetch the account's copy,
// which then replaces it: nothing is sent before the two were merged.
func (e *Engine) skipDamagedList(ctx context.Context, userID, key string, report *SyncReport) error {
	report.warnf(msg.T("%s is damaged on this device and was not sent. The next sync restores it from your account."), key)
	id := preferenceObjectPrefix + key
	report.markUnresolvedRef(id)
	return e.syncStateForget(ctx, userID, id)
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
