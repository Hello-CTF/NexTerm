package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/session"
)

// Durable terminal modes accepted by terminal_create.
const (
	DurableModePrefer  = "prefer"
	DurableModeRequire = "require"
	DurableModeOff     = "off"
)

// Durable readiness states reported by DurableTerminals.WaitDurable. They mirror
// the session layer's readiness constants.
const (
	DurableStateReady       = "ready"
	DurableStatePreparing   = "preparing"
	DurableStateUnavailable = "unavailable"
	DurableStateDisabled    = "disabled"
)

// DurableReadiness reports whether a new terminal on a session can be durable.
type DurableReadiness struct {
	State  string
	Reason string
}

// DurableTerminals is the seam terminal_create uses to prefer or require a
// Persistent terminal. A nil seam keeps the plain create path (no wait, no durable claim).
type DurableTerminals interface {
	// WaitCap is the per-user upper bound of the wait for durable readiness
	// (setting ai.durable_wait_seconds, default 15 s). Zero or negative means
	// never wait.
	WaitCap(ctx context.Context) time.Duration
	// WaitDurable waits until the session's durable terminal is ready, disabled
	// or unavailable, or the timeout expires; a timeout reports State
	// DurableStatePreparing. A zero timeout reports the current readiness
	// without waiting.
	WaitDurable(ctx context.Context, sessionID string, timeout time.Duration) (DurableReadiness, error)
	// CreateDurable opens a tab that must be a Persistent terminal. When none can be provided
	// it returns an error wrapping session.ErrDurableUnavailable before any
	// startup command is written and leaves no tab behind.
	CreateDurable(ctx context.Context, sessionID string, options CreateTerminalOptions) (CreatedTab, error)
	// CreateRegular opens a tab that is guaranteed to be a regular Temporary terminal.
	CreateRegular(ctx context.Context, sessionID string, options CreateTerminalOptions) (CreatedTab, error)
}

// terminalKindName is the user-facing name of the terminal kind.
func terminalKindName(durable bool) string {
	if durable {
		return msg.T("Persistent terminal")
	}
	return msg.T("Temporary terminal")
}

// durableCreation is the outcome of the durable-aware terminal creation.
type durableCreation struct {
	created        CreatedTab
	waited         time.Duration
	fallbackReason string
	// reported is false when no durable-aware seam took part, so the result keeps
	// its legacy wording.
	reported bool
}

func durableWaitBudget(ctx context.Context, seam DurableTerminals, requestedMS *int) time.Duration {
	capped := seam.WaitCap(ctx)
	if capped < 0 {
		capped = 0
	}
	if requestedMS == nil {
		return capped
	}
	requested := time.Duration(*requestedMS) * time.Millisecond
	if requested < capped {
		return requested
	}
	return capped
}

const (
	// unattendedLocalWait bounds the wait of a run nobody watches for the
	// persistent terminal component of this computer; a temporary terminal
	// serves such a run as well.
	unattendedLocalWait = 3 * time.Second
	// unattendedWaitShare is the part of the time a run has left that the
	// wait may take, so a run with a short limit still does its work.
	unattendedWaitShare = 10
)

// limitUnattendedWait shortens the wait of a scheduled, event-triggered or
// subagent run on a local session.
func (r *Registry) limitUnattendedWait(ctx context.Context, sessionID string, budget time.Duration) time.Duration {
	deadline, limited := guard.RunDeadline(ctx)
	if !limited && !guard.UnattendedFrom(ctx) {
		return budget
	}
	terminal, ok := r.deps.Terminal.(AssetKindTerminal)
	if !ok {
		return budget
	}
	if kind, err := terminal.SessionAssetKind(ctx, sessionID); err != nil || kind != session.KindLocal {
		return budget
	}
	budget = min(budget, unattendedLocalWait)
	if limited {
		budget = min(budget, max(0, deadline.Sub(r.deps.now()))/unattendedWaitShare)
	}
	return budget
}

// createWithDurable creates the terminal tab according to the durable mode:
// off creates a regular terminal; prefer waits for durable readiness (at most
// the per-user cap) and otherwise falls back to a regular terminal with a
// visible reason; require fails instead of falling back. Nothing degrades
// silently: every fallback names its reason.
func (r *Registry) createWithDurable(ctx context.Context, terminal CreateTerminal, sessionID string, options CreateTerminalOptions, mode string, requestedWaitMS *int) (durableCreation, error) {
	seam := r.deps.DurableTerminals
	regular := func(reason string, waited time.Duration) (durableCreation, error) {
		var created CreatedTab
		var err error
		if seam != nil {
			created, err = seam.CreateRegular(ctx, sessionID, options)
		} else {
			created, err = terminal.Create(ctx, sessionID, options)
		}
		if err != nil {
			return durableCreation{}, err
		}
		result := durableCreation{created: created, waited: waited, reported: true}
		if !created.Durable {
			result.fallbackReason = reason
		}
		return result, nil
	}
	if mode == DurableModeOff {
		return regular("", 0)
	}
	if seam == nil {
		if mode == DurableModeRequire {
			return durableCreation{}, msg.New("Cannot guarantee a persistent terminal: the persistent terminal service is not configured, no terminal was created")
		}
		created, err := terminal.Create(ctx, sessionID, options)
		return durableCreation{created: created}, err
	}
	budget := durableWaitBudget(ctx, seam, requestedWaitMS)
	if mode == DurableModePrefer {
		budget = r.limitUnattendedWait(ctx, sessionID, budget)
	}
	started := r.deps.now()
	readiness, err := seam.WaitDurable(ctx, sessionID, budget)
	waited := r.deps.now().Sub(started)
	if waited < 0 {
		waited = 0
	}
	if ctx.Err() != nil {
		return durableCreation{}, ctx.Err()
	}
	reason := ""
	switch {
	case err != nil:
		reason = msg.Sprintf("Cannot confirm the persistent terminal status: %s", err.Error())
	case readiness.State == DurableStateReady:
		created, createErr := seam.CreateDurable(ctx, sessionID, options)
		if createErr == nil {
			return durableCreation{created: created, waited: waited, reported: true}, nil
		}
		if !errors.Is(createErr, session.ErrDurableUnavailable) {
			// The create may already have started the shell or written the startup
			// command, so a regular retry could run it twice: report the failure.
			return durableCreation{}, createErr
		}
		reason = msg.Sprintf("Persistent terminal creation failed: %s", createErr.Error())
	case readiness.State == DurableStateDisabled:
		reason = nonEmpty(readiness.Reason, msg.T("This asset or account uses a temporary terminal; persistent terminal is not enabled"))
	case readiness.State == DurableStatePreparing:
		reason = msg.Sprintf("Timed out waiting for the persistent terminal to be ready (waited %d ms, limit %d ms)", waited.Milliseconds(), budget.Milliseconds())
	default:
		reason = nonEmpty(readiness.Reason, msg.T("Persistent terminal is unavailable"))
	}
	if mode == DurableModeRequire {
		return durableCreation{}, msg.Errorf("A persistent terminal is required but cannot be provided, no terminal was created: %s", reason)
	}
	return regular(reason, waited)
}

func nonEmpty(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// durableSummary renders the durable facts of a created terminal for the tool
// result text, which the recorded outcome and operation_result replay keep.
func durableSummary(result durableCreation) string {
	if !result.reported {
		return ""
	}
	text := fmt.Sprintf(", durable=%t (%s), waited_ms=%d", result.created.Durable, terminalKindName(result.created.Durable), result.waited.Milliseconds())
	if result.fallbackReason != "" {
		text += ", fallback_reason=" + fmt.Sprintf("%q", result.fallbackReason)
	}
	return text
}

// normalizeDurableMode validates the durable arguments of terminal_create.
func normalizeDurableMode(mode string, waitMS *int) (string, error) {
	switch mode {
	case "":
		mode = DurableModePrefer
	case DurableModePrefer, DurableModeRequire, DurableModeOff:
	default:
		return "", invalid("%s", msg.T("durable must be prefer, require or off"))
	}
	if waitMS != nil && *waitMS < 0 {
		return "", invalid("%s", msg.T("durable_wait_ms cannot be negative"))
	}
	return mode, nil
}

// checkTerminalCreateTarget enforces how terminal_create names its target: the
// console has no current host, so it needs exactly one of asset_id and
// session_id; a host-bound scope keeps its own session and may only repeat it.
func checkTerminalCreateTarget(scope Scope, assetID, sessionID string) error {
	if sessionID != "" && strings.TrimSpace(sessionID) != sessionID {
		return invalid("%s", msg.T("session_id cannot have leading or trailing whitespace"))
	}
	if scope.Console() {
		switch {
		case assetID == "" && sessionID == "":
			return invalid("%s", msg.T("The AI console has no default host; specify asset_id or session_id"))
		case assetID != "" && sessionID != "":
			return invalid("%s", msg.T("Specify only one of asset_id and session_id"))
		}
		return nil
	}
	if sessionID != "" && sessionID != scope.SessionID {
		return msg.New("session_id can point to another session only in the AI console; in the current conversation use asset_id (confirmation required)")
	}
	return nil
}
