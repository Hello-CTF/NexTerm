package production

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

// aiDurableWaitSettingKey is the per-user setting capping how long
// terminal_create waits for a Persistent terminal to become ready, in seconds.
const aiDurableWaitSettingKey = "ai.durable_wait_seconds"

const (
	aiDurableWaitDefault = 15 * time.Second
	aiDurableWaitMax     = 300 * time.Second
)

func aiDurableWaitSettingKeyForUser(ctx context.Context) string {
	return connectOptInSettingKeyForUser(ctx, aiDurableWaitSettingKey)
}

// aiDurableSettings is the slice of the settings store the durable adapter reads.
type aiDurableSettings interface {
	SettingGet(ctx context.Context, key string) (string, bool, error)
}

// aiDurableSessions is the slice of the session manager the durable adapter drives.
type aiDurableSessions interface {
	WaitDurable(ctx context.Context, sessionID string, timeout time.Duration) (session.DurableReadiness, error)
	CreateTabFor(ctx context.Context, options session.CreateTabOptions) (session.TabInfo, error)
}

// aiDurableTerminals adapts the session layer to tools.DurableTerminals.
type aiDurableTerminals struct {
	settings aiDurableSettings
	sessions aiDurableSessions
}

func newAIDurableTerminals(services *ProductionServices) tools.DurableTerminals {
	if services == nil || services.Sessions == nil || services.Store == nil {
		return nil
	}
	return &aiDurableTerminals{settings: services.Store, sessions: services.Sessions}
}

// WaitCap reads the per-user cap. An absent or unreadable setting keeps the
// default; an explicit 0 disables waiting.
func (a *aiDurableTerminals) WaitCap(ctx context.Context) time.Duration {
	return aiDurableWaitCap(ctx, a.settings)
}

// aiDurableWaitCap is the stored per-user cap, shared by the tool and the settings IPC so both report one value.
func aiDurableWaitCap(ctx context.Context, settings aiDurableSettings) time.Duration {
	raw, found, err := settings.SettingGet(ctx, aiDurableWaitSettingKeyForUser(ctx))
	if err != nil || !found {
		return aiDurableWaitDefault
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || seconds < 0 {
		return aiDurableWaitDefault
	}
	return min(time.Duration(seconds)*time.Second, aiDurableWaitMax)
}

func (a *aiDurableTerminals) WaitDurable(ctx context.Context, sessionID string, timeout time.Duration) (tools.DurableReadiness, error) {
	readiness, err := a.sessions.WaitDurable(tools.SessionRequestContext(ctx), sessionID, timeout)
	if err != nil {
		return tools.DurableReadiness{}, err
	}
	return tools.DurableReadiness{State: readiness.State, Reason: readiness.Reason}, nil
}

// CreateDurable asks the session layer for a durable tab with RequireDurable, so
// a missing durable terminal fails before any startup command is written.
func (a *aiDurableTerminals) CreateDurable(ctx context.Context, sessionID string, options tools.CreateTerminalOptions) (tools.CreatedTab, error) {
	return a.create(ctx, session.CreateTabOptions{SessionID: sessionID, Title: options.Title, Command: options.Command, RequireDurable: true})
}

func (a *aiDurableTerminals) CreateRegular(ctx context.Context, sessionID string, options tools.CreateTerminalOptions) (tools.CreatedTab, error) {
	return a.create(ctx, session.CreateTabOptions{SessionID: sessionID, Title: options.Title, Command: options.Command, ForceRegular: true})
}

func (a *aiDurableTerminals) create(ctx context.Context, options session.CreateTabOptions) (tools.CreatedTab, error) {
	info, err := a.sessions.CreateTabFor(tools.SessionRequestContext(ctx), options)
	if err != nil {
		return tools.CreatedTab{}, err
	}
	return tools.CreatedTab{TabID: info.ID, Title: info.Title, Durable: info.Durable}, nil
}

// aiAssetInventoryChanged tells clients to refresh the asset inventory after
// the assistant wrote an asset. The event carries the writer's owner so a
// multi-user server delivers it only to that account.
func aiAssetInventoryChanged(services *ProductionServices) func(context.Context) {
	return func(ctx context.Context) {
		_ = ipc.Emit(ctx, services.Events, ipc.TopicInventoryChanged, ipc.InventoryChangedEvent{Source: "ai"})
	}
}
