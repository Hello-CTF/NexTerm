package guard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// productionSharedSettingKey holds the names shared with the other devices of an account, with the time of each. The
// row exists once the names have synced. A name in either this set or the plain list counts as production, so losing
// or downgrading one of them never makes a device less strict.
const productionSharedSettingKey = "ai.production_environments_shared"

// ProductionEnvironmentMaxLength bounds one name.
const ProductionEnvironmentMaxLength = 64

// ErrProductionListDamaged reports stored names that cannot be read.
var ErrProductionListDamaged = errors.New("production environment names are damaged")

// productionSetMu makes a change of the shared names and the list one step.
var productionSetMu sync.Mutex

type sharedProduction struct {
	Account  string          `json:"account"`
	Revision int64           `json:"revision"`
	Items    []mergeset.Item `json:"items"`
}

func (s sharedProduction) set() mergeset.Set { return mergeset.New(s.Items) }

func productionSharedSettingKeyForUser(ctx context.Context) string {
	if userID, ok := ipc.UserIDFromContext(ctx); ok {
		return productionSharedSettingKey + ".user." + userID
	}
	return productionSharedSettingKey
}

// NormalizeProductionItem accepts the entries of a shared set: the name is the ID, in its normalized form.
func NormalizeProductionItem(id string, value json.RawMessage) (json.RawMessage, bool) {
	return nil, len(value) == 0 && len(id) <= ProductionEnvironmentMaxLength && id == strings.ToLower(strings.TrimSpace(id))
}

func loadSharedProduction(ctx context.Context, settings Settings) (sharedProduction, bool, error) {
	raw, found, err := settings.SettingGet(ctx, productionSharedSettingKeyForUser(ctx))
	if err != nil || !found || raw == "" {
		return sharedProduction{}, false, err
	}
	var shared sharedProduction
	if err := json.Unmarshal([]byte(raw), &shared); err != nil {
		return sharedProduction{}, false, fmt.Errorf("%w: %w", ErrProductionListDamaged, err)
	}
	return shared, true, nil
}

func saveSharedProduction(ctx context.Context, settings Settings, shared sharedProduction) error {
	encoded, err := json.Marshal(shared)
	if err != nil {
		return err
	}
	return settings.SettingSet(ctx, productionSharedSettingKeyForUser(ctx), string(encoded))
}

func listProductionEnvironments(ctx context.Context, settings Settings) ([]string, error) {
	raw, found, err := settings.SettingGet(ctx, ProductionEnvironmentsSettingKeyForUser(ctx))
	if err != nil || !found || raw == "" {
		return nil, err
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrProductionListDamaged, err)
	}
	return NormalizeProductionEnvironments(values), nil
}

func putProductionList(ctx context.Context, settings Settings, names []string) error {
	encoded, err := json.Marshal(names)
	if err != nil {
		return err
	}
	return settings.SettingSet(ctx, ProductionEnvironmentsSettingKeyForUser(ctx), string(encoded))
}

func appendLiveNames(names []string, set mergeset.Set) []string {
	for _, item := range set.Live() {
		if !slices.Contains(names, item.ID) {
			names = append(names, item.ID)
		}
	}
	return names
}

func setProductionEnvironments(ctx context.Context, settings Settings, names []string) error {
	productionSetMu.Lock()
	defer productionSetMu.Unlock()
	shared, found, err := loadSharedProduction(ctx, settings)
	if err != nil {
		return err
	}
	if found {
		// Removing a name removes it from every device of the account, so it is recorded with its time.
		now := time.Now().UnixMilli()
		set := shared.set()
		items := make([]mergeset.Item, 0, len(set.Items)+len(names))
		for _, item := range set.Items {
			if live := slices.Contains(names, item.ID); live == item.Removed {
				item.Removed, item.At = !live, max(now, item.At+1)
			}
			items = append(items, item)
		}
		for _, name := range names {
			if _, known := set.Get(name); !known {
				items = append(items, mergeset.Item{ID: name, At: now})
			}
		}
		if next := mergeset.New(items); !next.Equal(set) {
			shared.Items, shared.Revision = next.Items, max(now, shared.Revision+1)
			if err := saveSharedProduction(ctx, settings, shared); err != nil {
				return err
			}
		}
	}
	return putProductionList(ctx, settings, names)
}

// sharedForAccountLocked returns the set shared with account, starting one from this device's names. Names the set
// does not know enter it as added now and removals made for another account are dropped, so joining an account can
// only add names to it.
func sharedForAccountLocked(ctx context.Context, settings Settings, account string) (sharedProduction, bool, error) {
	shared, found, err := loadSharedProduction(ctx, settings)
	if err != nil {
		return sharedProduction{}, false, err
	}
	names, err := listProductionEnvironments(ctx, settings)
	if err != nil {
		return sharedProduction{}, false, err
	}
	set := shared.set()
	now := time.Now().UnixMilli()
	sameAccount := found && shared.Account == account
	if !sameAccount {
		names = appendLiveNames(names, set)
		set = mergeset.Set{}
	}
	items := set.Items
	for _, name := range names {
		held, known := set.Get(name)
		if !known || held.Removed {
			items = append(slices.Clone(items), mergeset.Item{ID: name, At: max(now, held.At+1)})
		}
	}
	next := mergeset.New(items)
	if sameAccount && next.Equal(set) {
		return shared, true, nil
	}
	if !sameAccount && len(next.Items) == 0 {
		return sharedProduction{Account: account}, false, nil
	}
	shared = sharedProduction{Account: account, Revision: max(now, shared.Revision+1), Items: next.Items}
	return shared, true, saveSharedProduction(ctx, settings, shared)
}

// SharedProductionEnvironments returns the names this device shares with account and their revision; found is false
// when there is nothing to share.
func SharedProductionEnvironments(ctx context.Context, settings Settings, account string) (set mergeset.Set, revision int64, found bool, err error) {
	productionSetMu.Lock()
	defer productionSetMu.Unlock()
	shared, found, err := sharedForAccountLocked(ctx, settings, account)
	return shared.set(), shared.Revision, found, err
}

// ApplySharedProductionEnvironments merges the names another device of account shared. A name leaves this device only
// when a person removed it on a device of the account after it was last added.
func ApplySharedProductionEnvironments(ctx context.Context, settings Settings, account string, remote mergeset.Set, revision int64) (mergeset.Outcome, error) {
	productionSetMu.Lock()
	defer productionSetMu.Unlock()
	shared, _, err := sharedForAccountLocked(ctx, settings, account)
	if _, _, loadErr := loadSharedProduction(ctx, settings); errors.Is(loadErr, ErrProductionListDamaged) {
		// The account's copy is at hand: start over from the names of this device, which can only add some to it.
		if err = saveSharedProduction(ctx, settings, sharedProduction{}); err == nil {
			shared, _, err = sharedForAccountLocked(ctx, settings, account)
		}
	}
	if err != nil {
		return mergeset.Outcome{}, err
	}
	outcome := mergeset.Reconcile(shared.set(), shared.Revision, remote, revision)
	if !outcome.Set.Fits() {
		return mergeset.Outcome{}, msg.New("Too many production environment names; nothing was changed")
	}
	if !outcome.Write {
		return outcome, nil
	}
	if err := saveSharedProduction(ctx, settings, sharedProduction{Account: account, Revision: outcome.Revision, Items: outcome.Set.Items}); err != nil {
		return mergeset.Outcome{}, err
	}
	return outcome, putProductionList(ctx, settings, appendLiveNames([]string{}, outcome.Set))
}
