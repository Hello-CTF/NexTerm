package production

import (
	"context"
	"encoding/json"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// aiRunPreferences gives the AI runner the caller's account preferences: the request's account on the server, the
// linked sync account on the desktop (also before its session is restored). A server run without an owner has no
// account and never borrows one; it uses the server default.
type aiRunPreferences struct {
	store   *store.Store
	sync    *syncservice.Service
	desktop bool
}

func newAIRunPreferences(services *ProductionServices) agent.RunPreferences {
	if services == nil || services.Sync == nil || services.Store == nil {
		return nil
	}
	return aiRunPreferences{store: services.Store, sync: services.Sync, desktop: services.desktop}
}

func (p aiRunPreferences) RunPreferences(ctx context.Context) agent.RunPreferenceView {
	preferences := account.NewPreferences(p.store)
	defaults, err := preferences.Defaults(ctx)
	if err != nil {
		defaults = nil
	}
	view := agent.RunPreferenceView{State: agent.RunPreferencesNone, Defaults: defaults}
	accountID, ok := ipc.UserIDFromContext(ctx)
	if !ok || accountID == "" {
		if !p.desktop {
			return view
		}
		accountID, err = p.sync.PreferenceAccount(ctx)
		if err != nil {
			// A link that cannot be decoded (a locked vault) still names an account; a missing link, or one whose
			// account is not known yet, does not.
			if _, linkErr := p.sync.LinkGet(ctx); linkErr != nil {
				view.State = agent.RunPreferencesUnreadable
			}
			return view
		}
	}
	overrides, err := preferences.UserOverrides(ctx, accountID)
	if err != nil {
		view.State = agent.RunPreferencesUnreadable
		return view
	}
	view.State = agent.RunPreferencesAvailable
	view.AccountID = accountID
	view.Overrides = overrides
	return view
}

func (p aiRunPreferences) UpdateRunPreferences(ctx context.Context, accountID string, set map[string]json.RawMessage) error {
	_, err := account.NewPreferences(p.store).UpdateUserOverrides(ctx, accountID, set, nil)
	return err
}

func (p aiRunPreferences) ImportRunPreference(ctx context.Context, accountID, key string, value json.RawMessage, updatedAt int64) (bool, error) {
	return account.NewPreferences(p.store).ImportUserOverride(ctx, accountID, key, value, updatedAt)
}
