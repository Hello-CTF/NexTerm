package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

type recordingJSONStream struct {
	mu     sync.Mutex
	events []map[string]any
	closed chan struct{}
	once   sync.Once
}

func newRecordingJSONStream() *recordingJSONStream {
	return &recordingJSONStream{closed: make(chan struct{})}
}

func (s *recordingJSONStream) SendJSON(_ context.Context, raw json.RawMessage) error {
	var event map[string]any
	if err := json.Unmarshal(raw, &event); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.closed:
		return errors.New("closed")
	default:
	}
	s.events = append(s.events, event)
	return nil
}

func (s *recordingJSONStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func TestChatIPCUsesSharedDispatcherAndChannel(t *testing.T) {
	storage, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	chat := sequenceModel(schema.AssistantMessage("ok", nil))
	runner := NewRunner(Config{Model: func(context.Context) (model.BaseChatModel, uint64, error) { return chat, 32768, nil }, Tools: tools.NewRegistry(tools.Dependencies{}), Store: storage})
	defer runner.Close()
	dispatcher := ipc.NewDispatcher()
	if err := runner.RegisterCommands(dispatcher); err != nil {
		t.Fatal(err)
	}
	runtime := []string{"ai_chat", "ai_cancel", "ai_steer", "ai_edit_resend", "ai_conversation_retitle", "ai_confirm", "ai_answer", "ai_hitl_snapshot", "ai_hitl_events", "ai_run_get", "ai_run_list", "ai_run_events", "ai_get_permission", "ai_set_permission", "ai_grant_list", "ai_grant_set", "ai_grant_revoke", "ai_grant_rule_list", "ai_grant_rule_set", "ai_grant_rule_revoke"}
	registered := dispatcher.Commands()
	for _, command := range runtime {
		found := false
		for _, name := range registered {
			found = found || name == command
		}
		if !found {
			t.Errorf("missing command %s", command)
		}
	}
	stream := newRecordingJSONStream()
	channels := make(chan string, 1)
	factory := ipc.StreamFactoryFuncs{JSON: func(_ context.Context, channel ipc.ChannelRef) (ipc.JSONStream, error) {
		channels <- channel.ID
		return stream, nil
	}}
	response := dispatcher.Dispatch(context.Background(), ipc.Request{Command: "ai_chat", Args: json.RawMessage(`{"args":{"message":"hello"}}`), Channel: ipc.ChannelRef{ID: "channel-1"}}, ipc.Environment{Streams: factory})
	if !response.OK {
		t.Fatalf("dispatch failed: %+v", response.Error)
	}
	var started StartResponse
	if err := json.Unmarshal(response.Data, &started); err != nil || started.JobID == "" || started.ConversationID == "" {
		t.Fatalf("start response=%s err=%v", response.Data, err)
	}
	if channel := <-channels; channel != "channel-1" {
		t.Fatalf("channel=%q", channel)
	}
	select {
	case <-stream.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("IPC stream did not close")
	}
	stream.mu.Lock()
	defer stream.mu.Unlock()
	terminals := 0
	for _, event := range stream.events {
		if event["type"] == "done" || event["type"] == "error" {
			terminals++
		}
	}
	if terminals != 1 || stream.events[len(stream.events)-1]["type"] != "done" {
		t.Fatalf("events=%+v", stream.events)
	}
}

func TestSteerDispatchParsesWireArgs(t *testing.T) {
	storage, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	runner := NewRunner(Config{Store: storage})
	defer runner.Close()
	dispatcher := ipc.NewDispatcher()
	if err := runner.RegisterCommands(dispatcher); err != nil {
		t.Fatal(err)
	}
	unknown := dispatcher.Dispatch(context.Background(), ipc.Request{Command: "ai_steer", Args: json.RawMessage(`{"jobId":"job-missing","message":"hi"}`)}, ipc.Environment{})
	if unknown.OK || unknown.Error == nil || !strings.Contains(unknown.Error.Message, ErrJobNotFound.Error()) {
		t.Fatalf("unknown job dispatch = %+v", unknown)
	}
	empty := dispatcher.Dispatch(context.Background(), ipc.Request{Command: "ai_steer", Args: json.RawMessage(`{"jobId":"job-missing","message":"  "}`)}, ipc.Environment{})
	if empty.OK || empty.Error == nil || !strings.Contains(empty.Error.Message, "AI supplementary instructions cannot be empty") {
		t.Fatalf("empty message dispatch = %+v", empty)
	}
}

func TestEditResendDispatchParsesWireArgsAndPropagatesErrors(t *testing.T) {
	storage, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	runner := NewRunner(Config{Store: storage})
	defer runner.Close()
	dispatcher := ipc.NewDispatcher()
	if err := runner.RegisterCommands(dispatcher); err != nil {
		t.Fatal(err)
	}

	missing := dispatcher.Dispatch(context.Background(), ipc.Request{Command: "ai_edit_resend", Args: json.RawMessage(`{"conversationId":"conv-missing","messageId":"msg-missing"}`)}, ipc.Environment{})
	if missing.OK || missing.Error == nil || !strings.Contains(missing.Error.Message, "The message does not exist") {
		t.Fatalf("missing message dispatch = %+v", missing)
	}

	conversation, err := storage.ConvCreate(context.Background(), "edit", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.MsgInsert(context.Background(), conversation.ID, "user", map[string]any{"role": "user", "content": "hello"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := storage.MsgInsert(context.Background(), conversation.ID, "assistant", map[string]any{"role": "assistant", "content": "hi"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := storage.MsgList(context.Background(), conversation.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %+v err=%v", rows, err)
	}

	nonUser := dispatcher.Dispatch(context.Background(), ipc.Request{Command: "ai_edit_resend", Args: json.RawMessage(`{"conversationId":"` + conversation.ID + `","messageId":"` + rows[1].ID + `"}`)}, ipc.Environment{})
	if nonUser.OK || nonUser.Error == nil || !strings.Contains(nonUser.Error.Message, "Only user messages can be edited") {
		t.Fatalf("non-user message dispatch = %+v", nonUser)
	}

	ok := dispatcher.Dispatch(context.Background(), ipc.Request{Command: "ai_edit_resend", Args: json.RawMessage(`{"conversationId":"` + conversation.ID + `","messageId":"` + rows[0].ID + `"}`)}, ipc.Environment{})
	if !ok.OK {
		t.Fatalf("edit resend dispatch failed: %+v", ok.Error)
	}
	truncated, err := storage.MsgList(context.Background(), conversation.ID)
	if err != nil || len(truncated) != 1 || truncated[0].ID != rows[0].ID {
		t.Fatalf("truncated rows = %+v err=%v", truncated, err)
	}

	withoutStore := NewRunner(Config{})
	defer withoutStore.Close()
	bare := ipc.NewDispatcher()
	if err := withoutStore.RegisterCommands(bare); err != nil {
		t.Fatal(err)
	}
	unconfigured := bare.Dispatch(context.Background(), ipc.Request{Command: "ai_edit_resend", Args: json.RawMessage(`{"conversationId":"conv-1","messageId":"msg-1"}`)}, ipc.Environment{})
	if unconfigured.OK || unconfigured.Error == nil || !strings.Contains(unconfigured.Error.Message, "AI conversation store is not configured") {
		t.Fatalf("unconfigured store dispatch = %+v", unconfigured)
	}
}
func TestModuleComposesAfterOwnerModules(t *testing.T) {
	storage, err := store.OpenInMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	runner := NewRunner(Config{Store: storage})
	defer runner.Close()
	dispatcher := ipc.NewDispatcher()
	ownerCommands := []string{
		"ai_conversation_create", "ai_conversation_list", "ai_conversation_delete", "ai_messages",
		"ai_presets", "ai_models", "ai_model_refresh", "ai_model_profiles", "ai_model_save",
		"ai_model_delete", "ai_model_activate", "ai_model_preset",
		"ai_test_provider",
	}
	for _, command := range ownerCommands {
		if err := dispatcher.RegisterRaw(command, func(context.Context, *ipc.Call) (any, error) { return nil, nil }); err != nil {
			t.Fatal(err)
		}
	}
	if err := Module(runner).RegisterCommands(dispatcher); err != nil {
		t.Fatalf("agent module must compose after owner modules: %v", err)
	}
	for _, command := range ownerCommands {
		for _, name := range dispatcher.Commands() {
			if name != command {
				continue
			}
			response := dispatcher.Dispatch(context.Background(), ipc.Request{Command: command}, ipc.Environment{})
			if !response.OK {
				t.Fatalf("owner command %s shadowed: %+v", command, response.Error)
			}
		}
	}
}

func TestJobCancelWithoutIdentityRequiresExplicitOpenAccess(t *testing.T) {
	tests := []struct {
		name       string
		serverMode bool
		open       bool
		allowed    bool
	}{
		{name: "server unknown identity", serverMode: true},
		{name: "server explicit open", serverMode: true, open: true, allowed: true},
		{name: "desktop", allowed: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			storage, err := store.OpenInMemory(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer storage.Close()
			chat := &fakeModel{stream: func(ctx context.Context, _ []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}}
			runner := NewRunner(Config{
				Model: func(context.Context) (model.BaseChatModel, uint64, error) { return chat, 32768, nil },
				Tools: tools.NewRegistry(tools.Dependencies{}), Store: storage, ServerMode: test.serverMode,
			})
			defer runner.Close()
			dispatcher := ipc.NewDispatcher()
			if err := runner.RegisterCommands(dispatcher); err != nil {
				t.Fatal(err)
			}
			stream := &SliceStream{}
			ctx := context.Background()
			if test.open {
				ctx = WithOpenAccess(ctx)
			}
			started, err := runner.Start(ctx, ChatArgs{Message: "go"}, StaticStream(stream))
			if test.serverMode && !test.allowed {
				if err == nil {
					t.Fatal("server accepted an unknown identity")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			response := dispatcher.Dispatch(ctx, ipc.Request{Command: "ai_cancel", Args: json.RawMessage(`{"jobId":"` + started.JobID + `"}`)}, ipc.Environment{})
			if response.OK != test.allowed {
				t.Fatalf("cancel response = %+v, allowed=%v", response, test.allowed)
			}
			if !test.allowed {
				if response.Error == nil || response.Error.Code != ipc.CodeForbidden {
					t.Fatalf("unknown identity error = %+v", response.Error)
				}
				if current := runner.lookupJob(started.JobID); current == nil || current.ctx.Err() != nil {
					t.Fatal("unknown identity changed job state")
				}
				if err := runner.Cancel(started.JobID); err != nil {
					t.Fatal(err)
				}
			}
			waitClosed(t, stream)
		})
	}
}
