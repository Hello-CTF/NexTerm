package production

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

// aiDurableWaitSettingKey is the per-user setting capping how long
// terminal_create waits for a 持久终端 to become ready, in seconds.
const aiDurableWaitSettingKey = "ai.durable_wait_seconds"

const (
	aiDurableWaitDefault = 15 * time.Second
	aiDurableWaitMax     = 300 * time.Second
	aiDurablePollEvery   = 200 * time.Millisecond
)

func aiDurableWaitSettingKeyForUser(ctx context.Context) string {
	return connectOptInSettingKeyForUser(ctx, aiDurableWaitSettingKey)
}

// aiDurableSettings is the slice of the settings store the durable adapter reads.
type aiDurableSettings interface {
	SettingGet(ctx context.Context, key string) (string, bool, error)
}

// aiDurableSessions is the slice of the session manager the durable adapter
// drives. PrepareDurable reports readiness without waiting.
type aiDurableSessions interface {
	PrepareDurable(ctx context.Context, sessionID string) (session.DurableReadiness, error)
	CreateTabFor(ctx context.Context, options session.CreateTabOptions) (session.TabInfo, error)
	CloseTabFor(ctx context.Context, tabID string) error
}

// aiDurableTerminals adapts the session layer to tools.DurableTerminals.
//
// TODO(integrator): once session.Manager.WaitDurable and
// session.CreateTabOptions.RequireDurable land, call them here:
//   - WaitDurable: replace the PrepareDurable polling loop with
//     Sessions.WaitDurable(ctx, sessionID, timeout), mapping its State
//     (session.DurableReady/Preparing/Unavailable/Disabled) one to one.
//   - CreateDurable: set RequireDurable: true in CreateTabOptions and drop the
//     create-then-close check below, so a missing durable terminal never
//     creates a tab at all.
type aiDurableTerminals struct {
	settings aiDurableSettings
	sessions aiDurableSessions
	// poll is the readiness polling interval; zero uses aiDurablePollEvery.
	poll time.Duration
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
	raw, found, err := a.settings.SettingGet(ctx, aiDurableWaitSettingKeyForUser(ctx))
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
	requestCtx := tools.SessionRequestContext(ctx)
	interval := a.poll
	if interval <= 0 {
		interval = aiDurablePollEvery
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		readiness, err := a.sessions.PrepareDurable(requestCtx, sessionID)
		if err != nil {
			return tools.DurableReadiness{}, err
		}
		if readiness.State != session.DurablePreparing || timeout <= 0 {
			return tools.DurableReadiness{State: readiness.State, Reason: readiness.Reason}, nil
		}
		wake := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			wake.Stop()
			return tools.DurableReadiness{}, ctx.Err()
		case <-deadline.C:
			wake.Stop()
			return tools.DurableReadiness{State: session.DurablePreparing}, nil
		case <-wake.C:
		}
	}
}

func (a *aiDurableTerminals) CreateDurable(ctx context.Context, sessionID string, options tools.CreateTerminalOptions) (tools.CreatedTab, error) {
	requestCtx := tools.SessionRequestContext(ctx)
	info, err := a.sessions.CreateTabFor(requestCtx, session.CreateTabOptions{SessionID: sessionID, Title: options.Title, Command: options.Command})
	if err != nil {
		return tools.CreatedTab{}, err
	}
	if !info.Durable {
		// The session layer fell back to a regular terminal: never report it as
		// durable, and leave no tab behind for a require-style caller.
		if closeErr := a.sessions.CloseTabFor(requestCtx, info.ID); closeErr != nil {
			return tools.CreatedTab{}, fmt.Errorf("会话层创建了临时终端而不是持久终端，且关闭它失败（tab_id=%s）: %w", info.ID, closeErr)
		}
		return tools.CreatedTab{}, errors.New("会话层没有创建持久终端")
	}
	return tools.CreatedTab{TabID: info.ID, Title: info.Title, Durable: true}, nil
}

// aiAssetInventoryChanged tells clients to refresh the asset inventory after
// the assistant wrote an asset. The event carries the writer's owner so a
// multi-user server delivers it only to that account.
func aiAssetInventoryChanged(services *ProductionServices) func(context.Context) {
	return func(ctx context.Context) {
		_ = ipc.Emit(ctx, services.Events, ipc.TopicInventoryChanged, ipc.InventoryChangedEvent{Source: "ai"})
	}
}
