package production

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// A device that has only received models says that one has to be chosen here, wherever the active one is used, and
// calls none of them.
func TestReceivedModelsWaitForAChoiceEverywhere(t *testing.T) {
	services, database := composeAccountMemoryRuntime(t, "http://127.0.0.1:1/v1")
	ctx := ipc.WithUserID(context.Background(), "owner-a")
	key := store.AIProfilesSettingKeyForUser("owner-a")
	raw, found, err := database.SettingGet(ctx, key)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	var stored map[string]any
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	stored["activeId"] = nil
	for _, profile := range stored["profiles"].([]any) {
		profile.(map[string]any)["received"] = true
	}
	if err := database.SettingSet(ctx, key, string(mustJSON(t, stored))); err != nil {
		t.Fatal(err)
	}
	if err := services.Profiles.Reload(ctx); err != nil {
		t.Fatal(err)
	}

	conversation, err := database.ConvCreate(ctx, "job", map[string]any{"scope": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	executor := &cron.AgentExecutor{Runner: cronAgentRunner{Runner: services.Agent}}
	uses := map[string]func() error{
		"scheduled job": func() error {
			return executor.Execute(context.Background(), cron.Trigger{SessionID: conversation.ID, Prompt: "hi", OwnerID: "owner-a", OwnerKind: cron.OwnerKindAccount})
		},
		"written command, drafted rule": func() error {
			_, _, err := aiModelFactory(services.Profiles)(ctx)
			return err
		},
		"voice clean-up": func() error {
			_, err := (&voiceRuntime{profiles: services.Profiles}).generator(ctx, "")
			return err
		},
	}
	for name, use := range uses {
		if err := use(); err == nil || !strings.Contains(err.Error(), "has to be chosen on this device") {
			t.Errorf("%s = %v", name, err)
		}
	}
}
