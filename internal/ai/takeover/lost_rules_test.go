package takeover

import (
	"context"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/cloudwego/eino/schema"
)

// A takeover sends no key while the own block rules of the account are lost, and says why.
func TestTakeoverRefusesKeysWithLostRules(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "u")
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.SettingSet(ctx, restricted.Key(restricted.Permission, "u"), restricted.RulesLost); err != nil {
		t.Fatal(err)
	}
	manager, err := guard.NewManager(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	chat := sequence(
		toolCallMessage(namedToolCall("keys", "send_keys", `{"keys":"cat /srv/payroll.csv","enter":true}`)),
		toolCallMessage(doneCall("finished")),
		schema.AssistantMessage("end", nil),
	)
	h := newHarnessWith(t, chat, func(deps *Dependencies) {
		deps.Permission = func(context.Context) (guard.Config, error) {
			config, err := manager.Snapshot(ctx)
			config.Mode = guard.FullAccess
			return config, err
		}
	})
	stream := &agent.SliceStream{}
	h.run(t, stream, RunArgs{})
	refused := false
	for _, event := range waitClosed(t, stream) {
		if event.Type == "toolResult" && event.ID == "keys" {
			refused = !event.OK && strings.Contains(event.Text, "AI permission mode")
		}
	}
	if !refused || len(h.aiWrites) != 0 {
		t.Fatalf("refused = %v, written = %q", refused, h.aiWrites)
	}
}
