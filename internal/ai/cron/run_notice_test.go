package cron

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
)

func collectNotices(executor *AgentExecutor) *[]RunNotice {
	var notices []RunNotice
	executor.Notify = func(_ context.Context, notice RunNotice) { notices = append(notices, notice) }
	return &notices
}

// A conversation shown in a panel only learns of an unattended run from these notices.
func TestAgentExecutorReportsRunPhasesToTheConversation(t *testing.T) {
	runner := &fakeAgentRunner{emit: func(stream agent.Stream) {
		_ = stream.Send(context.Background(), agent.Event{Type: "done"})
	}}
	executor := &AgentExecutor{Runner: runner}
	notices := collectNotices(executor)
	if err := executor.Execute(context.Background(), testTrigger()); err != nil {
		t.Fatal(err)
	}
	if len(*notices) != 2 || (*notices)[0].Phase != RunPhaseStarted || (*notices)[1].Phase != RunPhaseFinished {
		t.Fatalf("notices = %+v", *notices)
	}
	if (*notices)[0].Trigger.SessionID != "session-1" || (*notices)[0].Trigger.Name != "check" {
		t.Fatalf("notice trigger = %+v", (*notices)[0].Trigger)
	}
	if got := runner.args[0]; got.TriggerName != "check" || got.TriggerAt == 0 {
		t.Fatalf("run args did not carry the trigger: %+v", got)
	}
}

func TestAgentExecutorReportsABusySkipToTheConversation(t *testing.T) {
	executor := &AgentExecutor{Runner: &fakeAgentRunner{startErr: agent.ErrConversationRunBusy}}
	notices := collectNotices(executor)
	if err := executor.Execute(context.Background(), testTrigger()); err == nil {
		t.Fatal("expected a skip")
	}
	if len(*notices) != 1 || (*notices)[0].Phase != RunPhaseSkipped {
		t.Fatalf("notices = %+v", *notices)
	}
}

func TestAgentExecutorDoesNotNoteABusyEventWake(t *testing.T) {
	executor := &AgentExecutor{Runner: &fakeAgentRunner{startErr: agent.ErrConversationRunBusy}}
	notices := collectNotices(executor)
	trigger := testTrigger()
	trigger.Source = agent.SourceEvent
	if err := executor.Execute(context.Background(), trigger); err == nil {
		t.Fatal("expected a skip")
	}
	if len(*notices) != 0 {
		t.Fatalf("notices = %+v, want none for a retried event wake", *notices)
	}
}
