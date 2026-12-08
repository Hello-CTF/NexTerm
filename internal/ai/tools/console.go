package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
// 持久终端. A nil seam keeps the plain create path (no wait, no durable claim).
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
	// CreateDurable opens a tab that must be a 持久终端. When none can be provided
	// it returns an error wrapping session.ErrDurableUnavailable before any
	// startup command is written and leaves no tab behind.
	CreateDurable(ctx context.Context, sessionID string, options CreateTerminalOptions) (CreatedTab, error)
	// CreateRegular opens a tab that is guaranteed to be a regular 临时终端.
	CreateRegular(ctx context.Context, sessionID string, options CreateTerminalOptions) (CreatedTab, error)
}

// terminalKindName is the user-facing name of the terminal kind.
func terminalKindName(durable bool) string {
	if durable {
		return "持久终端"
	}
	return "临时终端"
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
			return durableCreation{}, errors.New("无法保证持久终端：持久终端服务未配置，未创建终端")
		}
		created, err := terminal.Create(ctx, sessionID, options)
		return durableCreation{created: created}, err
	}
	budget := durableWaitBudget(ctx, seam, requestedWaitMS)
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
		reason = "无法确认持久终端状态: " + err.Error()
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
		reason = "持久终端创建失败: " + createErr.Error()
	case readiness.State == DurableStateDisabled:
		reason = nonEmpty(readiness.Reason, "此资产或账号已选择临时终端，未启用持久终端")
	case readiness.State == DurableStatePreparing:
		reason = fmt.Sprintf("等待持久终端就绪超时（已等待 %d ms，上限 %d ms）", waited.Milliseconds(), budget.Milliseconds())
	default:
		reason = nonEmpty(readiness.Reason, "持久终端不可用")
	}
	if mode == DurableModeRequire {
		return durableCreation{}, fmt.Errorf("需要持久终端但无法提供，未创建终端: %s", reason)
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
	text := fmt.Sprintf("，durable=%t（%s），waited_ms=%d", result.created.Durable, terminalKindName(result.created.Durable), result.waited.Milliseconds())
	if result.fallbackReason != "" {
		text += "，fallback_reason=" + fmt.Sprintf("%q", result.fallbackReason)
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
		return "", invalid("durable 必须是 prefer、require 或 off")
	}
	if waitMS != nil && *waitMS < 0 {
		return "", invalid("durable_wait_ms 不能为负数")
	}
	return mode, nil
}

// checkTerminalCreateTarget enforces how terminal_create names its target: the
// console has no current host, so it needs exactly one of asset_id and
// session_id; a host-bound scope keeps its own session and may only repeat it.
func checkTerminalCreateTarget(scope Scope, assetID, sessionID string) error {
	if sessionID != "" && strings.TrimSpace(sessionID) != sessionID {
		return invalid("session_id 不能包含首尾空白")
	}
	if scope.Console() {
		switch {
		case assetID == "" && sessionID == "":
			return invalid("AI 控制台没有默认主机，必须指定 asset_id 或 session_id")
		case assetID != "" && sessionID != "":
			return invalid("asset_id 与 session_id 只能指定一个")
		}
		return nil
	}
	if sessionID != "" && sessionID != scope.SessionID {
		return errors.New("session_id 只在 AI 控制台中可以指向其他会话；当前对话请使用 asset_id（需要确认）")
	}
	return nil
}
