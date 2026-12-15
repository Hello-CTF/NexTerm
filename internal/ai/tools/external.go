package tools

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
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
