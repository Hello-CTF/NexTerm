package sync

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// forwardRulesSharedSettingKey remembers the rules as this device last shared them. Comparing it with the table shows
// what was edited or deleted here since.
const forwardRulesSharedSettingKey = "forward.rules_shared"

type sharedForwardRules struct {
	Account  string          `json:"account"`
	Revision int64           `json:"revision"`
	Items    []mergeset.Item `json:"items"`
	// Pending names the rules whose table row does not match yet: their host is not on this device or they are
	// running. They are tried again every round.
	Pending []string `json:"pending,omitempty"`
}

func forwardRulesSharedKey(ctx context.Context) string {
	if owner := ipc.OwnerID(ctx); owner != "" {
		return forwardRulesSharedSettingKey + ".user." + owner
	}
	return forwardRulesSharedSettingKey
}

func (e *Engine) loadSharedForwardRules(ctx context.Context) (sharedForwardRules, bool, error) {
	raw, found, err := e.store.SettingGet(ctx, forwardRulesSharedKey(ctx))
	if err != nil || !found {
		return sharedForwardRules{}, false, err
	}
	var shared sharedForwardRules
	if err := json.Unmarshal([]byte(raw), &shared); err != nil {
		return sharedForwardRules{}, false, err
	}
	return shared, true, nil
}

func (e *Engine) saveSharedForwardRules(ctx context.Context, shared sharedForwardRules) error {
	encoded, err := json.Marshal(shared)
	if err != nil {
		return err
	}
	return e.store.SettingSet(ctx, forwardRulesSharedKey(ctx), string(encoded))
}

func forwardRuleItem(row store.ForwardRuleRow) (mergeset.Item, error) {
	value, err := json.Marshal(account.SyncedForwardRule{
		AssetID: row.AssetID, Name: row.Name, ListenPort: row.ListenPort, TargetHost: row.TargetHost, TargetPort: row.TargetPort, CreatedAt: row.CreatedAt,
	})
	return mergeset.Item{ID: row.ID, At: max(row.UpdatedAt, 1), Value: value}, err
}

// forwardRulesLocked returns the shared rules brought up to date with the table.
func (e *Engine) forwardRulesLocked(ctx context.Context, userID string) (sharedForwardRules, bool, error) {
	shared, found, err := e.loadSharedForwardRules(ctx)
	if err != nil {
		return sharedForwardRules{}, false, err
	}
	if shared.Account != userID {
		// Rules shared with another account start over from the table, without that account's removals.
		shared, found = sharedForwardRules{Account: userID}, false
	}
	rows, err := e.store.ForwardRuleList(ctx)
	if err != nil {
		return sharedForwardRules{}, false, err
	}
	set := mergeset.New(shared.Items)
	pending := map[string]bool{}
	for _, id := range shared.Pending {
		pending[id] = true
	}
	present := map[string]bool{}
	var items []mergeset.Item
	for _, row := range rows {
		present[row.ID] = true
		item, err := forwardRuleItem(row)
		if err != nil {
			return sharedForwardRules{}, false, err
		}
		held, known := set.Get(row.ID)
		if known && (!held.Removed && string(held.Value) == string(item.Value) || pending[row.ID] && row.UpdatedAt <= held.At) {
			items = append(items, held)
			continue
		}
		// Edited here since it was shared.
		item.At = max(item.At, held.At+1)
		delete(pending, row.ID)
		items = append(items, item)
	}
	now := time.Now().UnixMilli()
	for _, held := range set.Items {
		if present[held.ID] {
			continue
		}
		if !held.Removed && !pending[held.ID] {
			held.Removed, held.Value, held.At = true, nil, max(now, held.At+1)
		}
		items = append(items, held)
	}
	next := mergeset.New(items)
	if !found && len(next.Items) == 0 {
		return shared, false, nil
	}
	left := make([]string, 0, len(pending))
	for id := range pending {
		left = append(left, id)
	}
	slices.Sort(left)
	if found && next.Equal(set) && slices.Equal(left, shared.Pending) {
		return shared, true, nil
	}
	if !found || !next.Equal(set) {
		shared.Revision = max(now, shared.Revision+1)
	}
	shared.Items, shared.Pending = next.Items, left
	return shared, true, e.saveSharedForwardRules(ctx, shared)
}

func (e *Engine) sharedForwardRules(ctx context.Context, userID string) (mergeset.Set, int64, bool, error) {
	e.forwardRulesMu.Lock()
	defer e.forwardRulesMu.Unlock()
	shared, found, err := e.forwardRulesLocked(ctx, userID)
	if err != nil || !found {
		return mergeset.Set{}, 0, false, err
	}
	if len(shared.Pending) > 0 {
		left := e.putForwardRules(ctx, mergeset.New(shared.Items), shared.Pending, nil)
		if !slices.Equal(left, shared.Pending) {
			shared.Pending = left
			if err := e.saveSharedForwardRules(ctx, shared); err != nil {
				return mergeset.Set{}, 0, false, err
			}
		}
	}
	return mergeset.New(shared.Items), shared.Revision, true, nil
}

func (e *Engine) applySharedForwardRules(ctx context.Context, userID string, remote mergeset.Set, revision int64, report *SyncReport) (mergeset.Outcome, error) {
	e.forwardRulesMu.Lock()
	defer e.forwardRulesMu.Unlock()
	shared, _, err := e.forwardRulesLocked(ctx, userID)
	if err != nil {
		return mergeset.Outcome{}, err
	}
	local := mergeset.New(shared.Items)
	outcome := mergeset.Reconcile(local, shared.Revision, remote, revision)
	if !outcome.Set.Fits() {
		return mergeset.Outcome{}, msg.New("Too many saved forwarding rules to sync; nothing was changed")
	}
	if !outcome.Write {
		return outcome, nil
	}
	todo := slices.Clone(shared.Pending)
	for _, item := range outcome.Set.Items {
		held, known := local.Get(item.ID)
		if known && held.At == item.At && held.Removed == item.Removed && string(held.Value) == string(item.Value) {
			continue
		}
		if !slices.Contains(todo, item.ID) {
			todo = append(todo, item.ID)
		}
	}
	left := e.putForwardRules(ctx, outcome.Set, todo, report)
	return outcome, e.saveSharedForwardRules(ctx, sharedForwardRules{Account: userID, Revision: outcome.Revision, Items: outcome.Set.Items, Pending: left})
}

// putForwardRules writes the named rules to the table and returns those that have to wait.
func (e *Engine) putForwardRules(ctx context.Context, set mergeset.Set, names []string, report *SyncReport) []string {
	left := []string{}
	for _, id := range names {
		item, found := set.Get(id)
		if !found {
			continue
		}
		if e.forwardRuleBusy != nil && e.forwardRuleBusy(id) {
			left = append(left, id)
			continue
		}
		if item.Removed {
			if err := e.store.ForwardRuleDelete(ctx, id); err != nil && ipc.NormalizeError(err).Code != ipc.CodeNotFound {
				left = append(left, id)
			}
			continue
		}
		var rule account.SyncedForwardRule
		if json.Unmarshal(item.Value, &rule) != nil {
			continue
		}
		if err := e.store.ForwardRulePutSynced(ctx, store.ForwardRuleRow{
			ID: id, AssetID: rule.AssetID, Name: rule.Name, ListenPort: rule.ListenPort, TargetHost: rule.TargetHost,
			TargetPort: rule.TargetPort, CreatedAt: rule.CreatedAt, UpdatedAt: item.At,
		}); err != nil {
			left = append(left, id)
			if report != nil && ipc.NormalizeError(err).Code == ipc.CodeDB {
				report.warnf(msg.T("Failed to apply preference %s: %v"), account.ForwardRulesKey, err)
			}
		}
	}
	slices.SortFunc(left, func(a, b string) int { return cmp.Compare(a, b) })
	return left
}

// SetForwardRuleBusy tells sync which saved rules are running: those keep their definition until they stop.
func (s *Service) SetForwardRuleBusy(busy func(id string) bool) { s.engine.forwardRuleBusy = busy }
