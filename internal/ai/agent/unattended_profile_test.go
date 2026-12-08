package agent

import (
	"context"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// An unattended run without its own model follows the conversation's latest
// run when that profile still exists, else the active profile; an explicit
// profile always wins and an ordinary chat run keeps using the active one.
func TestUnattendedRunFollowsTheConversationModel(t *testing.T) {
	ctx := context.Background()
	storage, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	manager, err := profiles.NewManager(ctx, storage)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Save(ctx, profiles.Profile{Name: "A", BaseURL: "https://a.example/v1", APIKey: "ka", Model: "ma"}); err != nil {
		t.Fatal(err)
	}
	overview, err := manager.Save(ctx, profiles.Profile{Name: "B", BaseURL: "https://b.example/v1", APIKey: "kb", Model: "mb"})
	if err != nil {
		t.Fatal(err)
	}
	activeID := *overview.ActiveID
	chosen := ""
	for _, p := range overview.Profiles {
		if p.ID != activeID {
			chosen = p.ID
		}
	}
	runner := NewRunner(Config{
		Profiles: manager,
		ModelForProfile: func(context.Context, string) (model.BaseChatModel, uint64, error) {
			return sequenceModel(schema.AssistantMessage("done", nil)), 32768, nil
		},
		Tools: tools.NewRegistry(tools.Dependencies{}), Store: storage, Runs: storage,
		Checkpoints: NewStoreCheckpoints(storage),
	})
	t.Cleanup(func() { _ = runner.Close() })

	run := func(args ChatArgs) (StartResponse, string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			stream := &SliceStream{}
			response, err := runner.Start(ctx, args, StaticStream(stream))
			if IsConversationBusy(err) && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			waitClosed(t, stream)
			row, err := storage.RunGet(ctx, response.JobID)
			if err != nil {
				t.Fatal(err)
			}
			return response, row.ProfileID
		}
	}

	first, got := run(ChatArgs{Message: "hi", ModelProfileID: chosen})
	if got != chosen {
		t.Fatalf("chat run profile = %q, want %q", got, chosen)
	}
	conversationID := first.ConversationID

	if _, got := run(ChatArgs{ConversationID: conversationID, Message: "tick", Source: "cron"}); got != chosen {
		t.Fatalf("scheduled run profile = %q, want the conversation's %q", got, chosen)
	}
	if _, got := run(ChatArgs{ConversationID: conversationID, Message: "tick", Source: "cron", ModelProfileID: activeID}); got != activeID {
		t.Fatalf("explicit job profile = %q, want %q", got, activeID)
	}
	// The explicit run is now the latest, so a job without a profile follows it.
	if _, got := run(ChatArgs{ConversationID: conversationID, Message: "tick", Source: "event"}); got != activeID {
		t.Fatalf("event run profile = %q, want the latest run's %q", got, activeID)
	}
	// An ordinary chat run without a profile keeps using the active profile.
	if _, got := run(ChatArgs{ConversationID: conversationID, Message: "plain"}); got != activeID {
		t.Fatalf("plain chat profile = %q, want the active %q", got, activeID)
	}
	if _, got := run(ChatArgs{ConversationID: conversationID, Message: "pin", ModelProfileID: chosen}); got != chosen {
		t.Fatalf("pinned chat profile = %q", got)
	}
	// A later subagent run uses its own profile and is not a conversation turn.
	if err := storage.RunInsert(ctx, store.RunRow{
		ID: "sub-1", ConversationID: conversationID, Status: store.RunStatusCompleted, Source: "subagent",
		ProfileID: activeID, CreatedAt: time.Now().Add(time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, got := run(ChatArgs{ConversationID: conversationID, Message: "tick", Source: "cron"}); got != chosen {
		t.Fatalf("profile after a subagent run = %q, want the conversation's %q", got, chosen)
	}
	if _, err := manager.Delete(ctx, chosen); err != nil {
		t.Fatal(err)
	}
	if _, got := run(ChatArgs{ConversationID: conversationID, Message: "tick", Source: "cron"}); got != activeID {
		t.Fatalf("deleted profile fallback = %q, want the active %q", got, activeID)
	}
}

func TestUserMessageRowRecordsTheTrigger(t *testing.T) {
	row := userMessageRow(ChatArgs{Message: "m", Source: "cron", TriggerName: "job", TriggerAt: 42}, "j")
	if row["source"] != "cron" || row["triggerName"] != "job" || row["triggerAt"] != int64(42) {
		t.Fatalf("row = %v", row)
	}
	if _, ok := userMessageRow(ChatArgs{Message: "m"}, "j")["source"]; ok {
		t.Fatal("a chat run must not record a source")
	}
}
