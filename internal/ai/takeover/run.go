package takeover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	aicontext "github.com/Hello-CTF/NexTerm/internal/ai/context"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/hitl"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

type runResult struct {
	answer string
	reason string
	status string
	steps  int
	err    error
}

type takeoverRuntime struct {
	runner     *adk.Runner
	input      []*schema.Message
	resume     *adk.ResumeParams
	permission guard.Config
	allowWrite bool
	answer     string
	reason     string
	status     string
	steps      int
}

func (m *Manager) runJob(state *runState) {
	result := runResult{}
	paused := false
	userPaused := false
	pauseEscalated := false
	defer func() {
		if recovered := recover(); recovered != nil {
			result.err = msg.Errorf("Takeover task internal error: %v", recovered)
			paused = false
			userPaused = false
			pauseEscalated = false
		}
		resumePaused := false
		state.pendingMu.Lock()
		if paused && state.ctx.Err() == nil && state.eino.resume != nil {
			resumePaused = true
			state.running = true
			state.installIterationLocked()
		}
		state.pendingMu.Unlock()
		m.hooks.afterResumeCheck()
		defer func() {
			if resumePaused {
				return
			}
			state.finalizeMu.Lock()
			state.pendingMu.Lock()
			if state.eino != nil && state.eino.resume != nil && !state.completed && state.ctx.Err() == nil {
				state.running = true
				state.installIterationLocked()
				state.pendingMu.Unlock()
				m.hooks.beforeResumeStart()
				state.pendingMu.Lock()
				if !state.completed {
					state.pendingMu.Unlock()
					go m.runJob(state)
				} else {
					state.running = false
					state.notifyLocked()
					state.pendingMu.Unlock()
				}
				state.finalizeMu.Unlock()
				return
			}
			state.running = false
			state.notifyLocked()
			state.pendingMu.Unlock()
			state.finalizeMu.Unlock()
		}()
		if resumePaused {
			go m.runJob(state)
			return
		}
		if paused && state.ctx.Err() != nil {
			paused = false
			result = controlledResult(state, result.steps)
		}
		if paused {
			// The run stopped for a confirmation: that is the safe point a
			// pending pause asked for, and confirming is the user's explicit
			// go-ahead, so the pause is settled here instead of timing out.
			state.pendingMu.Lock()
			if state.userPaused {
				state.userPaused = false
				state.pauseReady = false
				state.notifyLocked()
			}
			state.pendingMu.Unlock()
			return
		}
		if pauseEscalated {
			m.complete(state, runResult{err: msg.New("Pause timed out: the model did not respond within a safe point, and the task was stopped")})
			return
		}
		if userPaused && state.stopReason() == "" {
			state.pendingMu.Lock()
			outcomeCh := state.cancelOutcome
			state.pendingMu.Unlock()
			escalated := false
			if outcomeCh != nil {
				select {
				case outcome := <-outcomeCh:
					escalated = errors.Is(outcome, adk.ErrCancelTimeout)
				case <-time.After(3 * time.Second):
					escalated = true
				}
			}
			if escalated {
				m.complete(state, runResult{err: msg.New("Pause timed out: the model did not respond within a safe point, and the task was stopped")})
				return
			}
			// Paused before the first step completed: nothing ran, so there
			// is no checkpoint to resume from and a resume starts the
			// instruction afresh instead of ending the takeover.
			fresh := !m.checkpointExists(state) && state.eino != nil && state.eino.steps == 0 && state.eino.answer == ""
			if !fresh && !m.awaitCheckpoint(state) {
				result.err = msg.New("The takeover checkpoint could not be persisted; the pause cannot be resumed")
				m.complete(state, result)
				return
			}
			state.finalizeMu.Lock()
			defer state.finalizeMu.Unlock()
			if state.completed {
				return
			}
			if fresh {
				state.pendingMu.Lock()
				state.started = false
				state.pendingMu.Unlock()
			} else {
				m.persistRecovery(state)
			}
			emitCtx, cancel := context.WithTimeout(context.WithoutCancel(state.ctx), time.Second)
			defer cancel()
			_ = state.emit(emitCtx, agent.Event{Type: "paused", Reason: msg.T("Paused by user"), TabID: state.args.TabID})
			if !fresh {
				m.persistRecovery(state)
			}
			state.pendingMu.Lock()
			state.pauseReady = true
			state.notifyLocked()
			state.pendingMu.Unlock()
			return
		}
		if result.reason == "" {
			result.reason = state.stopReason()
		}
		if result.reason == "" {
			result.reason = msg.T("Task completed")
		}
		m.complete(state, result)
	}()
	state.pendingMu.Lock()
	iterCtx, iterCancel := state.iterCtx, state.iterCancel
	state.pendingMu.Unlock()
	defer iterCancel()
	result = m.run(iterCtx, state)
	if errors.Is(result.err, errRunPaused) {
		paused = true
		result.err = nil
	}
	if errors.Is(result.err, errRunUserPaused) {
		userPaused = true
		result.err = nil
	}
	if errors.Is(result.err, errPauseEscalated) {
		pauseEscalated = true
		result.err = nil
	}
}

func (m *Manager) run(iterCtx context.Context, state *runState) runResult {
	if state.eino == nil {
		if err := m.initializeEino(state); err != nil {
			return runResult{err: err}
		}
	}
	runtime := state.eino
	cancelOption, cancelFn := adk.WithCancel()
	state.pendingMu.Lock()
	state.cancelFn = cancelFn
	state.cancelOutcome = make(chan error, 1)
	paused := state.userPaused
	state.pendingMu.Unlock()
	if paused {
		m.cancelIteration(cancelFn, state, true)
	}
	options := []adk.AgentRunOption{cancelOption, adk.WithCheckPointID(state.id)}
	var iterator *adk.AsyncIterator[*adk.AgentEvent]
	var err error
	state.pendingMu.Lock()
	started := state.started
	state.started = true
	resume := runtime.resume
	runtime.resume = nil
	state.pendingMu.Unlock()
	switch {
	case resume != nil:
		iterator, err = runtime.runner.ResumeWithParams(iterCtx, state.id, resume, options...)
	case started:
		iterator, err = runtime.runner.Resume(iterCtx, state.id, options...)
	default:
		iterator = runtime.runner.Run(iterCtx, runtime.input, options...)
	}
	if err == nil {
		result := m.consume(iterCtx, state, iterator)
		if result.err != nil && isCancelKind(result.err) {
			state.pendingMu.Lock()
			userPaused := state.userPaused
			state.pendingMu.Unlock()
			if userPaused && state.ctx.Err() == nil {
				if isTimeoutEscalation(result.err) {
					return runResult{err: errPauseEscalated}
				}
				return runResult{err: errRunUserPaused}
			}
			return controlledResult(state, runtime.steps)
		}
		return result
	}
	if isCancelKind(err) {
		state.pendingMu.Lock()
		userPaused := state.userPaused
		state.pendingMu.Unlock()
		if userPaused && state.ctx.Err() == nil {
			if isTimeoutEscalation(err) {
				return runResult{err: errPauseEscalated}
			}
			return runResult{err: errRunUserPaused}
		}
		return controlledResult(state, runtime.steps)
	}
	return runResult{err: err}
}

func isCancelKind(err error) bool {
	var cancelErr *adk.CancelError
	return errors.Is(err, context.Canceled) || errors.Is(err, adk.ErrStreamCanceled) || errors.As(err, &cancelErr)
}

func isTimeoutEscalation(err error) bool {
	var cancelErr *adk.CancelError
	return errors.As(err, &cancelErr) && cancelErr.Info != nil && cancelErr.Info.Escalated && cancelErr.Info.Timeout
}

func (m *Manager) initializeEino(state *runState) error {
	permission, err := m.deps.Permission(state.ctx)
	if err != nil {
		return err
	}
	permission = permission.Normalized()
	// The guard mode bound to the real target asset outranks the global
	// mode; an unresolvable binding fails the run closed instead of
	// silently falling back to the global mode.
	if m.deps.DeviceMode != nil && state.assetID != "" {
		permission, err = m.deps.DeviceMode(state.ctx, permission, state.assetID)
		if err != nil {
			return err
		}
	}
	chatModel, _, err := m.deps.Model(state.ctx)
	if err != nil {
		return err
	}
	runtime := &takeoverRuntime{
		input: []*schema.Message{
			schema.SystemMessage("You are the terminal takeover assistant of NexTerm. Complete the user's instruction step by step based on the current screen. You may only use read_screen, send_keys, wait_for, and done. Commands are really written into the terminal; when the task is complete or cannot continue, you must call done and report success truthfully. The user can pause you or take the terminal back at any time; after a resume, act on the fresh screen. " + aicontext.ReplyLanguageRule(state.args.Locale)),
			schema.UserMessage(state.args.Instruction),
		},
		permission: permission, allowWrite: state.args.AllowWrite == nil || *state.args.AllowWrite,
	}
	execution := &actionExecution{manager: m, state: state, runtime: runtime}
	einoTools, err := execution.tools()
	if err != nil {
		return err
	}
	toolNames, err := tools.ToolNames(state.ctx, einoTools)
	if err != nil {
		return err
	}
	toolSafety, unknownTool := tools.NewToolSafety(toolNames, ErrResumeMismatch, ErrStaleOwnership)
	chatAgent, err := adk.NewChatModelAgent(state.ctx, &adk.ChatModelAgentConfig{
		Name: "nexterm-takeover", Description: "Terminal takeover assistant",
		Instruction: "Act on the fresh terminal screen provided before each model call; do not repeat stale screens back.",
		Model:       chatModel, MaxIterations: state.args.MaxSteps,
		ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: einoTools, ExecuteSequentially: true, UnknownToolsHandler: unknownTool}, ReturnDirectly: map[string]bool{"done": true}},
		Handlers:    []adk.ChatModelAgentMiddleware{&screenHandler{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, manager: m, state: state}, toolSafety},
	})
	if err != nil {
		return err
	}
	runtime.runner = adk.NewRunner(state.ctx, adk.RunnerConfig{Agent: chatAgent, EnableStreaming: true, CheckPointStore: m.checkpoints})
	state.eino = runtime
	return nil
}

const screenMarker = "[Current Terminal]"

// resumeNote reaches the model through the screen message, never the
// terminal, on the first call after the user resumes a paused takeover.
const resumeNote = "Note: the user paused this takeover and has now resumed it. They may have typed in the terminal meanwhile, so check this screen before continuing."

// screenHandler puts the fresh terminal screen in front of each model call.
// It replaces the previous screen message so checkpointed state keeps exactly
// one, the latest.
type screenHandler struct {
	*adk.BaseChatModelAgentMiddleware
	manager *Manager
	state   *runState
}

func (h *screenHandler) BeforeModelRewriteState(ctx context.Context, agentState *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	h.manager.waitIdle(ctx, h.state.args.TabID)
	screen, err := h.manager.deps.Snapshot(ctx, h.state.args.TabID)
	if err != nil {
		return ctx, nil, err
	}
	if err := h.state.emit(ctx, agent.Event{Type: "screen", TabID: h.state.args.TabID, Text: screen.Text}); err != nil {
		return ctx, nil, err
	}
	next := *agentState
	next.Messages = make([]*schema.Message, 0, len(agentState.Messages)+1)
	for _, message := range agentState.Messages {
		if message.Role == schema.User && strings.HasPrefix(message.Content, screenMarker+"\n") {
			continue
		}
		next.Messages = append(next.Messages, message)
	}
	h.state.pendingMu.Lock()
	resumed := h.state.resumeNote
	h.state.resumeNote = false
	h.state.pendingMu.Unlock()
	note := ""
	if resumed {
		note = resumeNote + "\n"
	}
	next.Messages = append(next.Messages, schema.UserMessage(fmt.Sprintf(screenMarker+"\n%sCursor (%d,%d), idle %dms\n%s", note, screen.CursorRow, screen.CursorCol, screen.IdleMS, screen.Text)))
	return ctx, &next, nil
}

func (m *Manager) consume(iterCtx context.Context, state *runState, iterator *adk.AsyncIterator[*adk.AgentEvent]) runResult {
	runtime := state.eino
	for {
		event, ok := iterator.Next()
		if !ok {
			reason, status := runtime.reason, runtime.status
			if reason == "" {
				reason, status = msg.T("Model stopped"), EndIncomplete
			}
			return runResult{answer: runtime.answer, reason: reason, status: status, steps: runtime.steps}
		}
		if event.Err != nil {
			if errors.Is(event.Err, adk.ErrExceedMaxIterations) {
				return runResult{answer: msg.Sprintf("Reached the takeover limit of %d steps", state.args.MaxSteps), reason: msg.T("Reached the maximum number of steps"), status: EndIncomplete, steps: state.args.MaxSteps}
			}
			return runResult{err: event.Err}
		}
		if event.Action != nil && event.Action.Interrupted != nil {
			if err := m.handleInterrupt(iterCtx, state, event.Action.Interrupted.InterruptContexts); err != nil {
				return runResult{err: err}
			}
			return runResult{err: errRunPaused}
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}
		variant := event.Output.MessageOutput
		message, err := m.consumeMessageVariant(iterCtx, state, variant)
		if err != nil {
			if isCancelKind(err) {
				continue
			}
			return runResult{err: err}
		}
		if message == nil {
			continue
		}
		switch variant.Role {
		case schema.Assistant:
			runtime.steps++
			runtime.answer = message.Content
			if !variant.IsStreaming {
				if err := emitText(iterCtx, state, message); err != nil {
					return runResult{err: err}
				}
			}
			if err := m.emitToolCalls(iterCtx, state, message.ToolCalls); err != nil {
				return runResult{err: err}
			}
		case schema.Tool:
			if err := m.emitToolResult(iterCtx, state, message); err != nil {
				return runResult{err: err}
			}
		}
	}
}

func controlledResult(state *runState, steps int) runResult {
	reason := state.stopReason()
	if reason == "" {
		reason = msg.T("Canceled by user")
	}
	return runResult{answer: reason, reason: reason, status: EndStopped, steps: steps}
}

func (m *Manager) waitIdle(ctx context.Context, tabID string) {
	deadline, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(m.deps.PollInterval)
	defer ticker.Stop()
	for {
		screen, err := m.deps.Snapshot(deadline, tabID)
		if err == nil && screen.IdleMS >= 300 {
			return
		}
		select {
		case <-deadline.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *Manager) consumeMessageVariant(iterCtx context.Context, state *runState, variant *adk.MessageVariant) (*schema.Message, error) {
	if !variant.IsStreaming {
		return variant.Message, nil
	}
	defer variant.MessageStream.Close()
	var frames []*schema.Message
	progress := make(map[string]int)
	lastProgress := time.Time{}
	for {
		frame, err := variant.MessageStream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		frames = append(frames, frame)
		if err := emitText(iterCtx, state, frame); err != nil {
			return nil, err
		}
		for _, call := range frame.ToolCalls {
			key := call.ID
			if key == "" && call.Index != nil {
				key = fmt.Sprintf("index-%d", *call.Index)
			}
			progress[key] += len(call.Function.Arguments)
			now := time.Now()
			if !lastProgress.IsZero() && now.Sub(lastProgress) < 120*time.Millisecond {
				continue
			}
			lastProgress = now
			if err := state.emit(iterCtx, agent.Event{Type: "toolArgs", Tool: call.Function.Name, Chars: progress[key]}); err != nil {
				return nil, err
			}
		}
	}
	if len(frames) == 0 {
		return nil, nil
	}
	return schema.ConcatMessages(frames)
}

func emitText(iterCtx context.Context, state *runState, message *schema.Message) error {
	if message.ReasoningContent != "" {
		if err := state.emit(iterCtx, agent.Event{Type: "reasoning", Text: message.ReasoningContent}); err != nil {
			return err
		}
	}
	if message.Content != "" {
		if err := state.emit(iterCtx, agent.Event{Type: "delta", Text: message.Content}); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) emitToolCalls(iterCtx context.Context, state *runState, calls []schema.ToolCall) error {
	for _, call := range calls {
		if call.Function.Name == "read_screen" {
			continue
		}
		toolCall := tools.Call{ID: call.ID, Name: call.Function.Name, Args: json.RawMessage(call.Function.Arguments)}
		if toolCall.ID == "" {
			return msg.New("The model returned an empty tool call ID")
		}
		if err := state.emit(iterCtx, agent.Event{Type: "toolCall", ID: toolCall.ID, Name: toolCall.Name, Args: toolCall.Args, Display: tools.DisplayCall(toolCall)}); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) emitToolResult(iterCtx context.Context, state *runState, message *schema.Message) error {
	if message.ToolName == "read_screen" {
		return nil
	}
	var result tools.Output
	if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
		return msg.Errorf("Failed to parse the result of take-over tool %s: %w", message.ToolName, err)
	}
	if message.ToolName == "done" {
		state.eino.answer = result.Text
		if result.OK {
			state.eino.reason, state.eino.status = msg.T("Task completed"), EndCompleted
		} else {
			state.eino.reason, state.eino.status = msg.T("Task failed"), EndFailed
		}
	}
	text, cut := takeoverPrefix(result.Text, 64<<10)
	result.Truncated = result.Truncated || cut
	summary, _ := takeoverPrefix(result.Text, 400)
	return state.emit(iterCtx, agent.Event{Type: "toolResult", ID: message.ToolCallID, OK: result.OK, Summary: summary, Text: text, Truncated: result.Truncated, ExitCode: result.ExitCode, Panic: result.Panic})
}

func (m *Manager) handleInterrupt(iterCtx context.Context, state *runState, contexts []*adk.InterruptCtx) error {
	for i := len(contexts) - 1; i >= 0; i-- {
		context := contexts[i]
		var interaction tools.Interaction
		switch value := context.Info.(type) {
		case tools.Interaction:
			interaction = value
		case *tools.Interaction:
			if value != nil {
				interaction = *value
			}
		default:
			continue
		}
		if interaction.Kind != "confirm" {
			return msg.Errorf("Unknown take-over HITL type %s", interaction.Kind)
		}
		state.pendingMu.Lock()
		state.pending = &pending{callID: interaction.CallID, nonce: context.ID}
		state.pendingMu.Unlock()
		args := hitl.WithNonce(json.RawMessage(interaction.Args), context.ID)
		return state.emit(iterCtx, agent.Event{Type: "confirmRequired", ID: interaction.CallID, Tool: interaction.Tool, Args: args, Nonce: context.ID, Risk: interaction.Risk, Rendered: interaction.Rendered, Reason: interaction.Reason, Preview: interaction.Preview, SessionScope: interaction.SessionScope})
	}
	return msg.New("Received an unrecognized takeover interrupt")
}

func takeoverPrefix(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	for limit > 0 && !utf8.ValidString(value[:limit]) {
		limit--
	}
	return value[:limit], true
}

type actionExecution struct {
	manager *Manager
	state   *runState
	runtime *takeoverRuntime
}

type TakeoverDoneArgs struct {
	Summary string `json:"summary" jsonschema:"required" jsonschema_description:"What was done and the final state, for the user"`
	Success bool   `json:"success" jsonschema:"required" jsonschema_description:"True when the task was completed"`
}

type takeoverSendKeysArgs struct {
	Keys  string `json:"keys" jsonschema:"required" jsonschema_description:"Text to type; may include key tags such as <enter> and <ctrl+c>"`
	Enter bool   `json:"enter,omitempty" jsonschema_description:"Press Enter after the keys"`
	TabID string `json:"tab_id,omitempty" jsonschema_description:"Leave empty; keys always go to the taken-over terminal and a tab_id is rejected"`
}

type takeoverWaitForArgs struct {
	Pattern   string `json:"pattern" jsonschema:"required" jsonschema_description:"Regular expression to match against the recent terminal output"`
	TimeoutMS int64  `json:"timeout_ms,omitempty" jsonschema_description:"Maximum wait in milliseconds (1-60000; default 10000)"`
}

func (e *actionExecution) tools() ([]tool.BaseTool, error) {
	readScreen, err := utils.InferTool("read_screen", "Read the latest terminal screen at the moment of acting.", func(ctx context.Context, _ tools.EmptyArgs) (tools.Output, error) {
		return tools.Guarded(ctx, "read_screen", func() (tools.Output, error) {
			return e.readScreen(ctx)
		})
	})
	if err != nil {
		return nil, err
	}
	sendKeys, err := utils.InferTool("send_keys", "Send keys; enter or <enter> really submits the command. "+tools.SendKeysTagHelp, func(ctx context.Context, input takeoverSendKeysArgs) (tools.Output, error) {
		return tools.Guarded(ctx, "send_keys", func() (tools.Output, error) {
			return e.sendKeys(ctx, input)
		})
	})
	if err != nil {
		return nil, err
	}
	waitFor, err := utils.InferTool("wait_for", "Wait for the terminal's recent output to match a regex; ^ and $ match at line boundaries.", func(ctx context.Context, input takeoverWaitForArgs) (tools.Output, error) {
		return tools.Guarded(ctx, "wait_for", func() (tools.Output, error) {
			output, err := e.manager.waitFor(ctx, e.state.args.TabID, input.Pattern, input.TimeoutMS)
			return output, err
		})
	})
	if err != nil {
		return nil, err
	}
	done, err := utils.InferTool("done", "End the takeover and report whether the task succeeded.", func(ctx context.Context, input TakeoverDoneArgs) (tools.Output, error) {
		return tools.Guarded(ctx, "done", func() (tools.Output, error) {
			return tools.Output{OK: input.Success, Text: input.Summary, ExitCode: 0, Plan: input.Summary}, nil
		})
	})
	if err != nil {
		return nil, err
	}
	return []tool.BaseTool{readScreen, sendKeys, waitFor, done}, nil
}

func (e *actionExecution) readScreen(ctx context.Context) (tools.Output, error) {
	screen, err := e.manager.deps.Snapshot(ctx, e.state.args.TabID)
	if err != nil {
		return tools.Fail(err), nil
	}
	return tools.OK(msg.Sprintf("Cursor (%d, %d), idle %dms\n%s", screen.CursorRow, screen.CursorCol, screen.IdleMS, screen.Text)), nil
}

func (e *actionExecution) decide(ctx context.Context, ruling guard.Ruling) guard.Decision {
	if e.manager.deps.Grants != nil {
		return e.manager.deps.Grants.EvaluateResource(ctx, e.runtime.permission, ruling, e.state.memory, e.state.assetID, "send_keys", e.state.id, guard.Resource{Action: "send_keys"})
	}
	return guard.Decide(e.runtime.permission, ruling, e.state.memory)
}

// persistPermanentGrant turns an "always allow" decision into a persistent send_keys rule;
// any step that cannot safely determine the scope is rejected, and the caller treats it as fail-closed.
func (e *actionExecution) persistPermanentGrant(ctx context.Context, state tools.InteractionState) error {
	if state.Info.Risk != "needs_confirm" || state.Info.PermanentScope == "" {
		return msg.New("This operation does not support permanent authorization")
	}
	if e.manager.deps.Grants == nil {
		return msg.New("Permanent authorization is not configured")
	}
	if e.state.assetID == "" {
		return msg.New("Unable to determine the device identity; the permanent authorization cannot be saved")
	}
	_, err := e.manager.deps.Grants.AddRule(ctx, e.state.assetID, "send_keys", "", tools.PersistentRuleScope(state), time.Time{})
	return err
}

func (e *actionExecution) sendKeys(ctx context.Context, input takeoverSendKeysArgs) (tools.Output, error) {
	if input.TabID != "" {
		return tools.Fail(msg.New("Terminal take-over can only send keys to the terminal currently being taken over")), nil
	}
	callID := compose.GetToolCallID(ctx)
	if callID == "" {
		return tools.Output{}, errors.New("Eino tool call id is empty")
	}
	encodedArgs, _ := json.Marshal(input)
	if wasInterrupted, _, state := tool.GetInterruptState[tools.InteractionState](ctx); wasInterrupted {
		target, hasData, decision := tool.GetResumeContext[string](ctx)
		if !target || !hasData {
			return tools.Output{}, tool.StatefulInterrupt(ctx, state.Info, state)
		}
		if decision == "deny" {
			return tools.Fail(msg.New("The user rejected this operation")), nil
		}
		if decision != "allow" && decision != "allow_session" && decision != "allow_persistent" {
			return tools.Fail(msg.New("The confirmation result is invalid; the operation was not run")), nil
		}
		screen, err := e.manager.deps.Snapshot(ctx, e.state.args.TabID)
		if err != nil {
			return tools.Fail(err), nil
		}
		buffered, cursor := tools.TerminalInputCursor(screen)
		if buffered != state.TerminalInput || cursor != state.TerminalCursor {
			return tools.Fail(tools.ErrTerminalInputChanged), nil
		}
		if decision == "allow_session" {
			e.state.memory.Remember(state.SessionRuling())
		}
		if decision == "allow_persistent" {
			if err := e.persistPermanentGrant(ctx, state); err != nil {
				return tools.Fail(err), nil
			}
		}
		return e.writeKeys(ctx, callID, input)
	}
	if !e.runtime.allowWrite {
		return tools.Fail(ErrWriteDisabled), nil
	}
	if _, err := tools.EncodeKeys(input.Keys, input.Enter); err != nil {
		return tools.Fail(err), nil
	}
	screen, err := e.manager.deps.Snapshot(ctx, e.state.args.TabID)
	if err != nil {
		return tools.Fail(err), nil
	}
	terminalInput, cursor := tools.TerminalInputCursor(screen)
	ruling := e.runtime.permission.WithoutLostRules(guard.ClassifySendKeysWithCursor(input.Keys, terminalInput, cursor, input.Enter, e.runtime.permission.DangerRules))
	decision := e.decide(ctx, ruling)
	if decision.Action == guard.ActionDeny {
		return tools.Fail(errors.New(msg.Sprintf("Denied by permission policy: %s", ruling.Reason))), nil
	}
	if decision.Action == guard.ActionAsk {
		info := tools.Interaction{Kind: "confirm", CallID: callID, Tool: "send_keys", Args: string(encodedArgs), Risk: ruling.Risk.String(), Rendered: tools.DisplaySendKeys(tools.Call{ID: callID, Name: "send_keys", Args: encodedArgs}, terminalInput, cursor), Reason: ruling.Reason}
		if !decision.Production {
			info.SessionScope = tools.SessionScope(ruling, guard.Resource{Action: "send_keys"})
			if e.state.assetID != "" && e.manager.deps.Grants != nil {
				info.PermanentScope = guard.PermanentScope(ruling, guard.Resource{Action: "send_keys"})
			}
		}
		state := tools.InteractionState{Kind: "confirm", CallID: callID, MemoryKind: ruling.Kind, MemoryKinds: ruling.ApprovalKinds(), MemoryPrograms: ruling.Programs, TerminalInput: terminalInput, TerminalCursor: cursor, Info: info}
		return tools.Output{}, tool.StatefulInterrupt(ctx, info, state)
	}
	return e.writeKeys(ctx, callID, input)
}

func (e *actionExecution) writeKeys(ctx context.Context, callID string, input takeoverSendKeysArgs) (tools.Output, error) {
	encoded, err := tools.EncodeKeys(input.Keys, input.Enter)
	if err != nil {
		return tools.Fail(err), nil
	}
	lock := e.manager.tabLock(e.state.args.TabID)
	lock.Lock()
	defer lock.Unlock()
	e.manager.mu.Lock()
	current := e.manager.owners[e.state.args.TabID] == e.state.owner
	e.manager.mu.Unlock()
	if !current {
		return tools.Output{}, ErrStaleOwnership
	}
	if err := e.manager.verifyJobAsset(ctx, e.state); err != nil {
		if errors.Is(err, ErrResumeMismatch) {
			return tools.Output{}, err
		}
		return tools.Output{}, fmt.Errorf("%w: %w", ErrResumeMismatch, err)
	}
	records, err := e.manager.loadExecRecords(ctx, e.state.id)
	if err != nil {
		return tools.Fail(err), nil
	}
	if recorded, ok := records[callID]; ok {
		e.auditWrite(ctx, callID, input, len(encoded), true)
		if recorded.State == execStateDone {
			return recorded.Output, nil
		}
		return tools.Fail(msg.New("The call was run but its result is unknown, so it was not sent again. Read the screen to confirm the terminal state.")), nil
	}
	records[callID] = execRecord{State: execStateAttempt}
	if err := e.manager.saveExecRecords(ctx, e.state.id, records); err != nil {
		return tools.Fail(msg.Errorf("Unable to record the execution attempt; nothing was written to the terminal: %w", err)), nil
	}
	if err := e.manager.deps.WriteAI(ctx, e.state.args.TabID, encoded); err != nil {
		return tools.Fail(err), nil
	}
	records[callID] = execRecord{State: execStateDone, Output: tools.OK(msg.T("Sent"))}
	if err := e.manager.saveExecRecords(ctx, e.state.id, records); err != nil {
		return tools.Fail(msg.Errorf("Written to the terminal, but recording the result failed; read the screen to confirm: %w", err)), nil
	}
	e.auditWrite(ctx, callID, input, len(encoded), false)
	return tools.OK(msg.T("Sent")), nil
}

func (e *actionExecution) auditWrite(ctx context.Context, callID string, input takeoverSendKeysArgs, keyBytes int, replay bool) {
	if e.manager.deps.Audit == nil {
		return
	}
	entry := tools.AuditEntry{AssetID: e.state.assetID, Kind: "takeover", Payload: map[string]any{
		"tool": "send_keys", "keys": fmt.Sprintf("<redacted:%d bytes>", keyBytes), "enter": input.Enter,
		"tab": e.state.args.TabID, "call_id": callID, "run_id": e.state.id, "replay": replay,
	}}
	if e.manager.deps.TabSession != nil {
		entry.SessionID = e.manager.deps.TabSession(e.state.args.TabID)
	}
	_ = e.manager.deps.Audit(context.WithoutCancel(ctx), entry)
}
