package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/hub"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

func TestResilientStreamKicksFullQueueWithoutFreezingRun(t *testing.T) {
	storage := restartStore(t)
	bus := hub.New(hub.Options{QueueFrames: 1})
	t.Cleanup(func() { _ = bus.Close() })
	chat := &fakeModel{steps: []fakeStep{{chunks: []*schema.Message{
		schema.AssistantMessage("第一段", nil),
		schema.AssistantMessage("第二段", nil),
		schema.AssistantMessage("第三段", nil),
	}}}}
	runner := durableRunner(t, storage, chat, tools.Dependencies{}, nil)
	response, err := runner.Start(context.Background(), ChatArgs{Message: "go", ChannelID: "channel", Scope: tools.Scope{SessionID: "session"}}, ResilientIPCStreamFactory(hub.StreamFactory{Hub: bus}))
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, storage, response.JobID, store.RunStatusCompleted)
	events := waitTerminalJournal(t, storage, response.JobID, "done")
	deltas := 0
	deltaText := ""
	for _, event := range events {
		if event.Type != "delta" {
			continue
		}
		deltas++
		var payload struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(event.PayloadJSON), &payload); err != nil {
			t.Fatal(err)
		}
		deltaText += payload.Text
	}
	if deltas != 1 || deltaText != "第一段第二段第三段" {
		t.Fatalf("journaled deltas = %d text %q, want merged window batch: %+v", deltas, deltaText, events)
	}
	if stats := bus.Stats(); stats.LiveChannels != 0 || stats.PendingChannels > 1 {
		t.Fatalf("kicked channel remains: %+v", stats)
	}
}

func TestResilientStreamKickKeepsJournalReplayable(t *testing.T) {
	storage := restartStore(t)
	bus := hub.New(hub.Options{QueueFrames: 1})
	t.Cleanup(func() { _ = bus.Close() })
	chat := &fakeModel{steps: []fakeStep{{chunks: []*schema.Message{
		schema.AssistantMessage("甲", nil),
		schema.AssistantMessage("乙", nil),
	}}}}
	runner := durableRunner(t, storage, chat, tools.Dependencies{}, nil)
	response, err := runner.Start(context.Background(), ChatArgs{Message: "go", ChannelID: "channel", Scope: tools.Scope{SessionID: "session"}}, ResilientIPCStreamFactory(hub.StreamFactory{Hub: bus}))
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, storage, response.JobID, store.RunStatusCompleted)
	events := waitTerminalJournal(t, storage, response.JobID, "done")
	replayed, err := runner.RunEvents(context.Background(), response.JobID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(replayed) != len(events) {
		t.Fatalf("replay has %d events, journal has %d", len(replayed), len(events))
	}
	after, err := runner.RunEvents(context.Background(), response.JobID, events[len(events)-1].Seq)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 0 {
		t.Fatalf("afterSeq replay returned %d events, want 0: %+v", len(after), after)
	}
}

func TestResilientStreamRedialsClosedChannel(t *testing.T) {
	bus := hub.New(hub.Options{})
	t.Cleanup(func() { _ = bus.Close() })
	stream, err := ResilientIPCStreamFactory(hub.StreamFactory{Hub: bus})(context.Background(), "channel", "job")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(context.Background(), Event{Type: "delta", Text: "before"}); err != nil {
		t.Fatal(err)
	}
	if err := bus.CloseChannel("channel"); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(context.Background(), Event{Type: "delta", Text: "resumed"}); err != nil {
		t.Fatalf("send after channel close = %v, want redial", err)
	}
	receiver, err := bus.Bind("channel")
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	event := nextHubEvent(t, receiver)
	if event["type"] != "delta" || event["text"] != "resumed" {
		t.Fatalf("redialed event = %v", event)
	}
}

func TestResilientStreamHubClosedReturnsError(t *testing.T) {
	bus := hub.New(hub.Options{})
	stream, err := ResilientIPCStreamFactory(hub.StreamFactory{Hub: bus})(context.Background(), "channel", "job")
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(context.Background(), Event{Type: "delta", Text: "x"}); !errors.Is(err, hub.ErrHubClosed) {
		t.Fatalf("send on closed hub = %v, want ErrHubClosed", err)
	}
}

func TestResilientStreamFallsBackToBlockingSend(t *testing.T) {
	wire := &recordedSequenceWire{}
	factory := ipc.StreamFactoryFuncs{JSON: func(context.Context, ipc.ChannelRef) (ipc.JSONStream, error) {
		return wire, nil
	}}
	stream, err := ResilientIPCStreamFactory(factory)(context.Background(), "channel", "job")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := stream.Send(context.Background(), Event{Type: "delta", Text: "same"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(wire.frames) != 2 {
		t.Fatalf("wire frames = %d, want 2", len(wire.frames))
	}
}

func TestUserCancelJournalsCanceledTerminal(t *testing.T) {
	storage := restartStore(t)
	bus := hub.New(hub.Options{})
	t.Cleanup(func() { _ = bus.Close() })
	chat := &fakeModel{stream: func(ctx context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	runner := durableRunner(t, storage, chat, tools.Dependencies{}, nil)
	response, err := runner.Start(context.Background(), ChatArgs{Message: "go", ChannelID: "channel", Scope: tools.Scope{SessionID: "session"}}, ResilientIPCStreamFactory(hub.StreamFactory{Hub: bus}))
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Cancel(response.JobID); err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, storage, response.JobID, store.RunStatusCanceled)
	events := waitTerminalJournal(t, storage, response.JobID, "canceled")
	last := events[len(events)-1]
	if strings.Contains(last.PayloadJSON, "retryable") {
		t.Fatalf("canceled event must not carry retryable: %s", last.PayloadJSON)
	}
}

func TestCancellationClassification(t *testing.T) {
	if !isCancellation(context.Canceled) || !isCancellation(context.DeadlineExceeded) || !isCancellation(&adk.CancelError{}) || !isCancellation(adk.ErrStreamCanceled) || !isCancellation(fmt.Errorf("stream: %w", adk.ErrStreamCanceled)) {
		t.Fatal("cancellation shapes not classified as user cancel")
	}
	if isCancellation(errors.New("boom")) || isCancellation(nil) {
		t.Fatal("non-cancellation misclassified")
	}
}

func TestStreamCanceledErrorJournalsCanceledTerminal(t *testing.T) {
	storage := restartStore(t)
	bus := hub.New(hub.Options{})
	t.Cleanup(func() { _ = bus.Close() })
	chat := &fakeModel{stream: func(ctx context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
		<-ctx.Done()
		return nil, adk.ErrStreamCanceled
	}}
	runner := durableRunner(t, storage, chat, tools.Dependencies{}, nil)
	response, err := runner.Start(context.Background(), ChatArgs{Message: "go", ChannelID: "channel", Scope: tools.Scope{SessionID: "session"}}, ResilientIPCStreamFactory(hub.StreamFactory{Hub: bus}))
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Cancel(response.JobID); err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, storage, response.JobID, store.RunStatusCanceled)
	events := waitTerminalJournal(t, storage, response.JobID, "canceled")
	last := events[len(events)-1]
	if strings.Contains(last.PayloadJSON, "retryable") {
		t.Fatalf("canceled event must not carry retryable: %s", last.PayloadJSON)
	}
}

func TestRestartCanceledRestoredRunJournalsCanceledTerminal(t *testing.T) {
	storage := restartStore(t)
	deps := tools.Dependencies{DockerAct: func(context.Context, string, string, string) error { return nil }}
	runner := durableRunner(t, storage, dockerConfirmChat(), deps, nil)
	stream := &SliceStream{}
	response := startTestJob(t, runner, stream, "go")
	_ = waitEvent(t, stream, "confirmRequired")

	restarted := durableRunner(t, storage, sequenceModel(schema.AssistantMessage("done", nil)), deps, nil)
	if err := restarted.RecoverRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Cancel(response.JobID); err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, storage, response.JobID, store.RunStatusCanceled)
	waitTerminalJournal(t, storage, response.JobID, "canceled")
}

type replacedPageWire struct{}

func (replacedPageWire) SendJSON(context.Context, json.RawMessage) error { return ipc.ErrPageReplaced }
func (replacedPageWire) Close() error                                    { return nil }

func TestRunGoesOnWhenItsPageWasReplaced(t *testing.T) {
	storage := restartStore(t)
	chat := &fakeModel{steps: []fakeStep{{chunks: []*schema.Message{schema.AssistantMessage("answer", nil)}}}}
	runner := durableRunner(t, storage, chat, tools.Dependencies{}, nil)
	factory := ipc.StreamFactoryFuncs{JSON: func(context.Context, ipc.ChannelRef) (ipc.JSONStream, error) { return replacedPageWire{}, nil }}
	response, err := runner.Start(context.Background(), ChatArgs{Message: "go", ChannelID: "channel", Scope: tools.Scope{SessionID: "session"}}, ResilientIPCStreamFactory(factory))
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, storage, response.JobID, store.RunStatusCompleted)
	waitTerminalJournal(t, storage, response.JobID, "done")

	// The terminal takeover uses the plain stream.
	stream, err := IPCStreamFactory(factory)(context.Background(), "channel", "job")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(context.Background(), Event{Type: "delta"}); err != nil {
		t.Fatalf("send = %v, want the event dropped", err)
	}
}
