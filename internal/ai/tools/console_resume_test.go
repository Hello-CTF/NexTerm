package tools

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/hitl"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

// confirmAndResume drives one call through the real interrupt, the stored
// confirmation and the resume with the given decision. beforeResume runs after
// the confirmation card was produced and before the user's answer is applied,
// the window in which the world can change under the confirmation.
func confirmAndResume(t *testing.T, execution *Execution, name, arguments string, decision hitl.Decision, beforeResume func()) {
	t.Helper()
	available, err := execution.Tools()
	if err != nil {
		t.Fatal(err)
	}
	chatModel := &recoveryModel{steps: []*schema.Message{
		schema.AssistantMessage("", []schema.ToolCall{{ID: "call-1", Type: "function", Function: schema.FunctionCall{Name: name, Arguments: arguments}}}),
		schema.AssistantMessage("finished", nil),
	}}
	chatAgent, err := adk.NewChatModelAgent(context.Background(), &adk.ChatModelAgentConfig{
		Name: "console", Description: "console", Instruction: "Use the tool", Model: chatModel, MaxIterations: 3,
		ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: available, ExecuteSequentially: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkpoints := newRecoveryCheckpoints()
	runner := adk.NewRunner(context.Background(), adk.RunnerConfig{Agent: chatAgent, CheckPointStore: checkpoints})
	manager, err := hitl.NewManager(hitl.Config{Checkpoints: checkpoints, TTL: time.Hour, NewNonce: func() (string, error) { return "nonce", nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if _, err := manager.RegisterRun(context.Background(), "run", "checkpoint"); err != nil {
		t.Fatal(err)
	}
	iterator := runner.Run(context.Background(), []adk.Message{schema.UserMessage("go")}, adk.WithCheckPointID("checkpoint"))
	var interruptContext *adk.InterruptCtx
	for {
		event, ok := iterator.Next()
		if !ok {
			break
		}
		if event.Err != nil {
			t.Fatal(event.Err)
		}
		if event.Action != nil && event.Action.Interrupted != nil {
			for _, candidate := range event.Action.Interrupted.InterruptContexts {
				if candidate.IsRootCause {
					interruptContext = candidate
				}
			}
		}
	}
	if interruptContext == nil {
		t.Fatalf("%s did not interrupt for confirmation", name)
	}
	request, err := manager.Interrupt(context.Background(), interruptContext, hitl.InterruptInput{
		RunID: "run", CheckpointID: "checkpoint", CallID: "call-1", Tool: name, Kind: hitl.KindConfirm, Parameters: []byte(arguments),
	})
	if err != nil {
		t.Fatal(err)
	}
	if beforeResume != nil {
		beforeResume()
	}
	_, resumed, err := manager.Resume(context.Background(), runner, hitl.Answer{
		ID: "answer", RunID: request.RunID, RequestID: request.ID, CheckpointID: request.CheckpointID,
		TargetID: request.TargetID, CallID: request.CallID, Nonce: request.Nonce,
		Parameters: request.Parameters, Decision: decision,
	})
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, ok := resumed.Next(); !ok {
			break
		}
	}
}

func TestAssetUpdateConfirmedOnceWritesOnce(t *testing.T) {
	h := newConsoleHarness(t, guard.FullAccess)
	confirmAndResume(t, h.execution, "asset_update", `{"asset_id":"a1","expected_version":7,"name":"renamed"}`, hitl.DecisionAllow, nil)
	if h.assets.updates != 1 || h.assets.assets["a1"].detail.Name != "renamed" {
		t.Fatalf("confirmed update not applied: updates=%d %+v", h.assets.updates, h.assets.assets["a1"].detail)
	}
	// The approval did not carry over: the next write asks again.
	if _, err := h.invoke("again", "asset_update", `{"asset_id":"a1","expected_version":8,"name":"again"}`); !isInterrupt(err) {
		t.Fatalf("a second asset write after a confirmation did not ask: %v", err)
	}
}

func TestAssetUpdateConfirmationDoesNotSurviveAConcurrentEdit(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	confirmAndResume(t, h.execution, "asset_update", `{"asset_id":"a1","expected_version":7,"name":"renamed"}`, hitl.DecisionAllow, func() {
		h.assets.bump("a1")
	})
	if h.assets.updates != 0 || h.assets.assets["a1"].detail.Name != "web" {
		t.Fatalf("an edit made after the confirmation was overwritten: updates=%d %+v", h.assets.updates, h.assets.assets["a1"].detail)
	}
}

func TestAssetWritesRefuseSessionAndPersistentApprovals(t *testing.T) {
	for _, decision := range []hitl.Decision{hitl.DecisionAllowSession, hitl.DecisionAllowPersist} {
		h := newConsoleHarness(t, guard.ReadWrite)
		confirmAndResume(t, h.execution, "asset_create", `{"kind":"ssh","name":"n"}`, decision, nil)
		if len(h.assets.assets) != 1 {
			t.Errorf("%s created an asset", decision)
		}
		if h.execution.Memory.Contains(guard.KindAssetWrite) {
			t.Errorf("%s was remembered", decision)
		}
	}
}

func TestConsoleTerminalCreateConfirmThenCreates(t *testing.T) {
	h := newConsoleHarness(t, guard.ReadWrite)
	confirmAndResume(t, h.execution, "terminal_create", `{"session_id":"s2"}`, hitl.DecisionAllow, nil)
	if h.durable.creates != 1 {
		t.Fatalf("confirmed console terminal_create created %d durable tabs", h.durable.creates)
	}
	// Persistent grants never apply to an explicit console target.
	h2 := newConsoleHarness(t, guard.ReadWrite)
	confirmAndResume(t, h2.execution, "terminal_create", `{"session_id":"s2"}`, hitl.DecisionAllowPersist, nil)
	if h2.durable.creates != 0 || len(h2.terminal.created) != 0 {
		t.Fatal("a persistent approval created a console terminal")
	}
}
