package production

import (
	"context"
	"encoding/json"

	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

// aiRunPreferences gives the AI runner the caller's account preferences: the request's account on the server, the
// linked sync account on the desktop (also before its session is restored). Without an account the runner keeps
// the run settings on this installation.
type aiRunPreferences struct {
	sync *syncservice.Service
}

func newAIRunPreferences(services *ProductionServices) agent.RunPreferences {
	if services == nil || services.Sync == nil {
		return nil
	}
	return aiRunPreferences{sync: services.Sync}
}

func (p aiRunPreferences) RunPreferences(ctx context.Context) (map[string]json.RawMessage, map[string]json.RawMessage, bool) {
	view, err := p.sync.PreferenceView(ctx)
	if err != nil {
		return nil, nil, false
	}
	return view.Defaults, view.Overrides, true
}

func (p aiRunPreferences) UpdateRunPreferences(ctx context.Context, set map[string]json.RawMessage) error {
	_, err := p.sync.PreferenceUpdate(ctx, syncservice.PreferenceUpdate{Set: set})
	return err
}
