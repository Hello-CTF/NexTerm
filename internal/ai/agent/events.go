package agent

import (
	"encoding/json"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/ai/provider"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

type Event struct {
	Type      string
	Seq       uint64
	Phase     string
	Detail    *string
	Turn      int
	Text      string
	Tool      string
	Chars     int
	ID        string
	Name      string
	Args      json.RawMessage
	Nonce     string
	Display   string
	OK        bool
	Summary   string
	Truncated bool
	ExitCode  int
	Panic     bool
	Risk      string
	Rendered  string
	Reason    string
	// ReasonDetail is the technical context of a confirmation's reason.
	ReasonDetail string
	Preview      *tools.Preview
	Question     *tools.Question
	Terminal     *tools.CreatedTerminal
	Commands     []string
	RulePattern  string
	// SessionScope describes what a session approval covers; empty hides the option.
	SessionScope string
	// PermanentScope describes what a permanent grant covers; empty hides the option.
	PermanentScope string
	RequestID      string
	Attempt        uint64
	// RequiredEnvironmentNames are the production environment names the
	// confirmation must type back, resolved from the real target asset.
	RequiredEnvironmentNames []string
	TabID                    string
	Path                     string
	Before                   string
	After                    string
	PromptTokens             uint64
	CompletionTokens         uint64
	CachedTokens             uint64
	CacheCreationTokens      uint64
	LatencyMS                int64
	ContextWindow            uint64
	Model                    string
	RunID                    string
	CallID                   string
	Channel                  string
	Items                    []tools.TodoItem
	Plan                     string
	Answer                   string
	Turns                    int
	TokensIn                 uint64
	TokensOut                uint64
	Message                  string
	Retryable                bool
	MaxIterations            bool
	ParentCallID             string
	SubagentID               string
	Depth                    int
	Status                   string
	// Decision is how an interaction was resolved: a confirm decision,
	// "answered" or "expired".
	Decision string
	// FileSessionID names the session a fileChange was written on.
	FileSessionID string
}

func (e Event) MarshalJSON() ([]byte, error) {
	payload := map[string]any{"type": e.Type, "seq": e.Seq}
	switch e.Type {
	case "status":
		payload["phase"], payload["detail"], payload["turn"] = e.Phase, e.Detail, e.Turn
	case "delta", "reasoning":
		payload["text"] = e.Text
	case "steered", "steerDropped":
		payload["text"] = e.Text
	case "toolArgs":
		payload["tool"], payload["chars"] = e.Tool, e.Chars
	case "toolCall":
		payload["id"], payload["name"], payload["display"] = e.ID, e.Name, e.Display
		payload["args"] = rawObject(e.Args)
	case "toolResult":
		payload["id"], payload["ok"], payload["summary"], payload["text"] = e.ID, e.OK, e.Summary, e.Text
		payload["truncated"], payload["exitCode"], payload["panic"] = e.Truncated, e.ExitCode, e.Panic
		if e.Terminal != nil {
			payload["terminal"] = e.Terminal
		}
	case "confirmRequired":
		payload["id"], payload["tool"], payload["args"], payload["risk"] = e.ID, e.Tool, rawObject(e.Args), e.Risk
		payload["rendered"], payload["reason"], payload["preview"] = e.Rendered, e.Reason, e.Preview
		if e.ReasonDetail != "" {
			payload["reasonDetail"] = e.ReasonDetail
		}
		if len(e.Commands) != 0 {
			payload["commands"] = e.Commands
		}
		if e.RulePattern != "" {
			payload["rulePattern"] = e.RulePattern
		}
		if e.SessionScope != "" {
			payload["sessionScope"] = e.SessionScope
		}
		if e.PermanentScope != "" {
			payload["permanentScope"] = e.PermanentScope
		}
		payload["confirmationNonce"] = e.Nonce
		payload["requestId"], payload["attempt"] = e.RequestID, e.Attempt
		if len(e.RequiredEnvironmentNames) != 0 {
			payload["requiredEnvironmentNames"] = e.RequiredEnvironmentNames
		}
	case "questionRequired":
		payload["id"], payload["question"], payload["confirmationNonce"] = e.ID, e.Question, e.Nonce
		payload["requestId"], payload["attempt"] = e.RequestID, e.Attempt
	case "interactionResolved":
		payload["callId"], payload["decision"] = e.CallID, e.Decision
	case "screen":
		payload["tabId"], payload["text"] = e.TabID, e.Text
	case "fileChange":
		payload["id"], payload["path"], payload["before"], payload["after"] = e.ID, e.Path, e.Before, e.After
		if e.FileSessionID != "" {
			payload["sessionId"] = e.FileSessionID
		}
	case "usage":
		payload["promptTokens"], payload["completionTokens"] = e.PromptTokens, e.CompletionTokens
		payload["cachedTokens"], payload["contextWindow"] = e.CachedTokens, e.ContextWindow
		if e.CacheCreationTokens != 0 {
			payload["cacheCreationTokens"] = e.CacheCreationTokens
		}
		if e.LatencyMS != 0 {
			payload["latencyMs"] = e.LatencyMS
		}
		if e.Model != "" {
			payload["model"] = e.Model
		}
		if e.RunID != "" {
			payload["runId"] = e.RunID
		}
		if e.CallID != "" {
			payload["callId"] = e.CallID
		}
		if e.Channel != "" {
			payload["channel"] = e.Channel
		}
	case "todos":
		if e.Items == nil {
			e.Items = []tools.TodoItem{}
		}
		payload["items"] = e.Items
	case "planSubmitted":
		payload["plan"] = e.Plan
	case "done":
		payload["answer"], payload["turns"], payload["tokensIn"], payload["tokensOut"] = e.Answer, e.Turns, e.TokensIn, e.TokensOut
		// A takeover's done says how it ended (completed, failed, incomplete
		// or stopped) and why; chat runs leave both empty.
		if e.Status != "" {
			payload["status"], payload["reason"] = e.Status, e.Reason
		}
	case "error":
		payload["message"], payload["retryable"] = e.Message, e.Retryable
		if e.MaxIterations {
			payload["maxIterations"] = true
		}
	case "canceled":
		payload["message"] = e.Message
	case "paused":
		payload["reason"], payload["tabId"] = e.Reason, e.TabID
	case "resumed":
		payload["tabId"] = e.TabID
	case "subagentDelta":
		payload["parentCallId"], payload["subagentId"], payload["depth"] = e.ParentCallID, e.SubagentID, e.Depth
		payload["text"] = e.Text
	case "subagentToolCall":
		payload["parentCallId"], payload["subagentId"], payload["depth"] = e.ParentCallID, e.SubagentID, e.Depth
		payload["id"], payload["name"] = e.ID, e.Name
	case "subagentToolResult":
		payload["parentCallId"], payload["subagentId"], payload["depth"] = e.ParentCallID, e.SubagentID, e.Depth
		payload["id"], payload["ok"], payload["summary"], payload["text"] = e.ID, e.OK, e.Summary, e.Text
		payload["truncated"], payload["exitCode"], payload["panic"] = e.Truncated, e.ExitCode, e.Panic
		if e.Terminal != nil {
			payload["terminal"] = e.Terminal
		}
	case "subagentDone":
		payload["parentCallId"], payload["subagentId"], payload["depth"] = e.ParentCallID, e.SubagentID, e.Depth
		payload["status"], payload["summary"], payload["error"] = e.Status, e.Summary, e.Message
	}
	return json.Marshal(payload)
}

func rawObject(raw json.RawMessage) any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return map[string]any{}
	}
	return value
}

func statusEvent(phase string, turn int) Event {
	return Event{Type: "status", Phase: phase, Turn: turn}
}

func doneEvent(answer string, turns int, tokensIn, tokensOut uint64) Event {
	return Event{Type: "done", Answer: answer, Turns: turns, TokensIn: tokensIn, TokensOut: tokensOut}
}

func errorEvent(err error, retryable bool) Event {
	return Event{Type: "error", Message: terminalErrorMessage(err), Retryable: retryable}
}

func terminalErrorMessage(err error) string {
	if err == nil {
		return msg.T("The operation failed (reason not recorded); try again")
	}
	if errors.Is(err, provider.ErrCircuitOpen) {
		return msg.T("The AI service failed repeatedly and requests are paused; try again later")
	}
	switch provider.ClassifyError(err) {
	case provider.ErrorClassRateLimit:
		return withProviderDetail(msg.T("Too many requests to the AI service; try again later"), err)
	case provider.ErrorClassServer:
		return withProviderDetail(msg.T("The AI service is temporarily unavailable (server error); try again later"), err)
	case provider.ErrorClassClient:
		return withProviderDetail(msg.T("The AI service rejected the request; check the key and model settings in the model profile"), err)
	case provider.ErrorClassTransport:
		return msg.T("Unable to connect to the AI service. Check your network or proxy settings and try again.")
	case provider.ErrorClassProtocol:
		return msg.T("The AI service returned a response that could not be parsed; try again later or switch models")
	}
	return tools.RedactText(err.Error())
}

// withProviderDetail keeps the actionable summary and adds the HTTP status and the provider's own explanation, so a
// rejected request (an invalid model name, a malformed history) can be told apart from a bad key.
func withProviderDetail(summary string, err error) string {
	status, detail := provider.ErrorDetail(err)
	if status == 0 {
		return summary
	}
	if detail == "" {
		return msg.Sprintf("%s (the service returned HTTP %d)", summary, status)
	}
	return msg.Sprintf("%s (the service returned HTTP %d: %s)", summary, status, tools.RedactText(detail))
}
