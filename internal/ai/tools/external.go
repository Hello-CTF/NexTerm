package tools

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/Hello-CTF/NexTerm/internal/ai/hitl"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

// externalExcluded names the tools never offered to external clients such as MCP: they only work inside an
// assistant conversation (asking the user, the todo list, plan mode, reminders, scheduled jobs and terminal
// subscriptions that deliver into a conversation) or read the conversation's operation ledger.
var externalExcluded = map[string]bool{
	"ask_user": true, "todo_write": true, "exit_plan_mode": true, "operation_result": true,
	ReminderTool: true, ScheduleJobTool: true, ListScheduledJobsTool: true, CancelScheduledJobTool: true, SubscribeTool: true,
}

// ExternalToolExcluded reports whether name is a conversation-only tool that external clients never see.
func ExternalToolExcluded(name string) bool { return externalExcluded[name] }

// ExternalTarget is the argument through which an external client names the host, connection or tab a host-bound
// tool acts on. The assistant gets that target from the conversation it is bound to; an external client has no
// such binding, so every call carries it.
type ExternalTarget string

const (
	ExternalTargetSession    ExternalTarget = "session_id"
	ExternalTargetConnection ExternalTarget = "conn_id"
	ExternalTargetTab        ExternalTarget = "tab_id"
)

var externalTargets = map[string]ExternalTarget{
	"exec_commands": ExternalTargetSession, "read_file": ExternalTargetSession, "write_file": ExternalTargetSession,
	"list_dir": ExternalTargetSession, FindFilesTool: ExternalTargetSession, GrepFilesTool: ExternalTargetSession,
	"edit_file": ExternalTargetSession, "docker_ps": ExternalTargetSession, "docker_logs": ExternalTargetSession,
	"docker_exec": ExternalTargetSession, "docker_control": ExternalTargetSession,
	"db_list_tables": ExternalTargetConnection, "db_describe": ExternalTargetConnection, "db_query": ExternalTargetConnection,
	"redis_scan": ExternalTargetConnection, "terminal_rename": ExternalTargetTab,
}

var externalTargetDescriptions = map[ExternalTarget]string{
	ExternalTargetSession:    "Connected session to run on: a session id from terminal_list",
	ExternalTargetConnection: "Open database connection to use: a conn_id from database_connections",
	ExternalTargetTab:        "Terminal tab handle from terminal_list or terminal_create",
}

// ExternalTargetOf reports the target argument a host-bound tool needs from an external client.
func ExternalTargetOf(name string) (ExternalTarget, bool) {
	target, ok := externalTargets[name]
	return target, ok
}

// ExternalTargetScope returns the scope a host-bound call runs in. A session or connection target is taken out of
// the arguments, which the tool itself does not accept; a tab target is also the tool's own argument and stays.
func ExternalTargetScope(name string, args json.RawMessage) (Scope, json.RawMessage, error) {
	target, ok := externalTargets[name]
	if !ok {
		return Scope{}, args, errors.New("tool has no external target")
	}
	fields := map[string]json.RawMessage{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &fields); err != nil {
			return Scope{}, nil, invalid("%s", msg.T("The tool arguments must be a JSON object"))
		}
	}
	var value string
	if raw, ok := fields[string(target)]; ok {
		_ = json.Unmarshal(raw, &value)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return Scope{}, nil, invalid(msg.T("%s is required"), string(target))
	}
	var scope Scope
	switch target {
	case ExternalTargetSession:
		scope.SessionID = value
		delete(fields, string(target))
	case ExternalTargetConnection:
		scope.ConnID = value
		delete(fields, string(target))
	case ExternalTargetTab:
		tabID := value
		if strings.HasPrefix(tabID, "t/") {
			handle, err := ParseTerminalHandle(tabID)
			if err != nil {
				return Scope{}, nil, err
			}
			tabID = handle.TabID
		}
		scope.TabID = tabID
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return Scope{}, nil, err
	}
	return scope, encoded, nil
}

// ExternalTargetedSchemas lists the host-bound tools an external client reaches with a target argument. The
// execution's scope must name a placeholder session, connection and tab so every host-bound tool is enabled.
func (e *Execution) ExternalTargetedSchemas(ctx context.Context) ([]Schema, error) {
	all, err := e.ExternalSchemas(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]Schema, 0, len(externalTargets))
	for _, current := range all {
		target, ok := externalTargets[current.Name]
		if !ok {
			continue
		}
		properties, _ := current.Parameters["properties"].(map[string]any)
		copied := make(map[string]any, len(properties)+1)
		for key, value := range properties {
			copied[key] = value
		}
		copied[string(target)] = map[string]any{"type": "string", "description": externalTargetDescriptions[target]}
		parameters := make(map[string]any, len(current.Parameters))
		for key, value := range current.Parameters {
			parameters[key] = value
		}
		parameters["properties"] = copied
		required := []string{string(target)}
		switch existing := current.Parameters["required"].(type) {
		case []any:
			for _, name := range existing {
				if text, ok := name.(string); ok && text != string(target) {
					required = append(required, text)
				}
			}
		case []string:
			for _, name := range existing {
				if name != string(target) {
					required = append(required, name)
				}
			}
		}
		parameters["required"] = required
		current.Parameters = parameters
		result = append(result, current)
	}
	return result, nil
}

// ExternalSchemas lists the tools this execution offers an external client: the assistant's own tools for the
// execution's scope, without the conversation-only ones. Parameters is the JSON schema of the arguments.
func (e *Execution) ExternalSchemas(ctx context.Context) ([]Schema, error) {
	available, err := e.Tools()
	if err != nil {
		return nil, err
	}
	result := make([]Schema, 0, len(available))
	for _, current := range available {
		info, err := current.Info(ctx)
		if err != nil {
			return nil, err
		}
		if externalExcluded[info.Name] {
			continue
		}
		parameters := map[string]any{}
		if info.ParamsOneOf != nil {
			converted, err := info.ParamsOneOf.ToJSONSchema()
			if err != nil {
				return nil, err
			}
			encoded, err := json.Marshal(converted)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(encoded, &parameters); err != nil {
				return nil, err
			}
		}
		if parameters == nil {
			parameters = map[string]any{}
		}
		if _, ok := parameters["type"]; !ok {
			parameters["type"] = "object"
		}
		if _, ok := parameters["properties"]; !ok {
			parameters["properties"] = map[string]any{}
		}
		result = append(result, Schema{Name: info.Name, Description: info.Desc, Parameters: parameters})
	}
	return result, nil
}

// ExternalDecide answers one confirmation an external call needs. It returns the user's decision (allow or deny,
// with the environment names the user typed for a production target); an error ends the call without running it.
type ExternalDecide func(ctx context.Context, info Interaction) (hitl.ResumeValue, error)

// maxExternalConfirmations bounds the confirmations one call may ask for: the ordinary one and a production
// challenge raised by the execution itself.
const maxExternalConfirmations = 3

// InvokeExternal runs one call of an external client through the same tools node, guard and confirmation flow as
// the assistant: a call that needs the user's confirmation interrupts, decide asks the user, and the call resumes
// from its checkpoint with the answer, so every check of the resume path applies unchanged. A call to a tool the
// execution does not offer, or to a conversation-only tool, fails without running.
func (e *Execution) InvokeExternal(ctx context.Context, callID, name string, args json.RawMessage, decide ExternalDecide) (Output, error) {
	if callID == "" {
		return Output{}, errors.New("external tool call id is empty")
	}
	if externalExcluded[name] {
		return Fail(msg.Errorf("Unknown tool %s", name)), nil
	}
	available, err := e.Tools()
	if err != nil {
		return Output{}, err
	}
	known := false
	for _, current := range available {
		info, err := current.Info(ctx)
		if err != nil {
			return Output{}, err
		}
		if info.Name == name {
			known = true
			break
		}
	}
	if !known {
		return Fail(msg.Errorf("Unknown tool %s", name)), nil
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	node, err := compose.NewToolNode(ctx, &compose.ToolsNodeConfig{Tools: available, ExecuteSequentially: true})
	if err != nil {
		return Output{}, err
	}
	checkpoints := &externalCheckpoints{values: map[string][]byte{}}
	chain := compose.NewChain[*schema.Message, []*schema.Message]()
	chain.AppendToolsNode(node)
	runnable, err := chain.Compile(ctx, compose.WithCheckPointStore(checkpoints), compose.WithSerializer(externalGob{}))
	if err != nil {
		return Output{}, err
	}
	message := schema.AssistantMessage("", []schema.ToolCall{{ID: callID, Type: "function", Function: schema.FunctionCall{Name: name, Arguments: string(args)}}})
	runCtx := ctx
	for attempt := 0; ; attempt++ {
		messages, err := runnable.Invoke(runCtx, message, compose.WithCheckPointID(callID))
		if err == nil {
			return externalOutput(messages)
		}
		info, interrupted := compose.ExtractInterruptInfo(err)
		if !interrupted {
			return Output{}, err
		}
		if attempt >= maxExternalConfirmations {
			return Fail(msg.New("The confirmation result is invalid; the operation was not run")), nil
		}
		target, interaction, ok := externalInterrupt(info)
		if !ok {
			return Output{}, err
		}
		if interaction.Kind != "confirm" {
			return Fail(msg.New("This operation asks the user a question, which external clients cannot answer; it was not run")), nil
		}
		answer, err := decide(ctx, interaction)
		if err != nil {
			return Fail(err), nil
		}
		// Only one-time decisions reach the resume: a session or permanent grant would outlive the external call.
		if answer.Decision != string(hitl.DecisionAllow) {
			answer.Decision = string(hitl.DecisionDeny)
		}
		encoded, err := json.Marshal(answer)
		if err != nil {
			return Output{}, err
		}
		runCtx = compose.ResumeWithData(ctx, target, string(encoded))
	}
}

func externalInterrupt(info *compose.InterruptInfo) (string, Interaction, bool) {
	if info == nil {
		return "", Interaction{}, false
	}
	for _, candidate := range info.InterruptContexts {
		if candidate == nil || !candidate.IsRootCause {
			continue
		}
		switch value := candidate.Info.(type) {
		case Interaction:
			return candidate.ID, value, true
		case *Interaction:
			if value != nil {
				return candidate.ID, *value, true
			}
		}
	}
	return "", Interaction{}, false
}

func externalOutput(messages []*schema.Message) (Output, error) {
	if len(messages) != 1 || messages[0] == nil {
		return Output{}, errors.New("external tool call returned no result")
	}
	var output Output
	if err := json.Unmarshal([]byte(messages[0].Content), &output); err != nil {
		return Output{OK: true, Text: messages[0].Content}, nil
	}
	return output, nil
}

// externalCheckpoints keeps one external call's checkpoint in memory for the time the call waits for the user.
type externalCheckpoints struct {
	mu     sync.Mutex
	values map[string][]byte
}

func (s *externalCheckpoints) Get(_ context.Context, id string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[id]
	return append([]byte(nil), value...), ok, nil
}

func (s *externalCheckpoints) Set(_ context.Context, id string, value []byte) error {
	s.mu.Lock()
	s.values[id] = append([]byte(nil), value...)
	s.mu.Unlock()
	return nil
}

// externalGob encodes the checkpoint like the assistant's runner does, so the interaction state registered with gob
// survives the interrupt.
type externalGob struct{}

func (externalGob) Marshal(v any) ([]byte, error) {
	var buffer bytes.Buffer
	if err := gob.NewEncoder(&buffer).Encode(v); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func (externalGob) Unmarshal(data []byte, v any) error {
	return gob.NewDecoder(bytes.NewReader(data)).Decode(v)
}
