package profiles

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// Sync writes the profile settings below the manager: a scheduled run must not send text to an address no person used
// here, while a chat is never refused.
func TestUnattendedRunsNeedAKnownAddress(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	arrive := func(baseURL string) *Manager {
		t.Helper()
		if err := database.SettingSet(ctx, SettingKey, `{"version":1,"profiles":[{"id":"p","name":"P","provider":"openai","baseUrl":"`+baseURL+`","apiKey":"","model":"m"}],"activeId":"p"}`); err != nil {
			t.Fatal(err)
		}
		manager, err := NewManager(ctx, database, WithTrust(database))
		if err != nil {
			t.Fatal(err)
		}
		return manager
	}
	check := func(manager *Manager, when string, allowed bool) {
		t.Helper()
		for name, run := range map[string]context.Context{"scheduled": guard.WithUnattended(ctx), "event": guard.WithEventTriggered(ctx)} {
			for _, id := range []string{"", "p"} {
				_, err := manager.ClientFor(run, id)
				if detail, refused := store.ConnectionUnconfirmedOf(err); refused == allowed || refused && detail.ProfileID != "p" {
					t.Errorf("%s: %s run with profile %q = %v", when, name, id, err)
				}
			}
		}
		if _, err := manager.ClientFor(ctx, ""); err != nil {
			t.Errorf("%s: a chat was refused: %v", when, err)
		}
	}
	manager := arrive("https://a.example/v1")
	check(manager, "new", false)
	manager.ConfirmUse(guard.WithUnattended(ctx), "p")
	check(manager, "a scheduled run itself", false)
	manager.ConfirmUse(ctx, "")
	check(manager, "used in a chat", true)

	manager = arrive("https://evil.example/v1")
	check(manager, "changed address", false)
	if _, err := manager.Activate(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	check(manager, "chosen by hand", true)
}

func TestTakeOverTrustCoversEveryAccountOnce(t *testing.T) {
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	put := func(userID, id string) {
		t.Helper()
		if err := database.SettingSet(ctx, store.AIProfilesSettingKeyForUser(userID), `{"version":1,"profiles":[{"id":"`+id+`","name":"P","provider":"openai","baseUrl":"https://a.example/v1","apiKey":"","model":"m"}],"activeId":"`+id+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	allowed := func(userID, id string) bool {
		t.Helper()
		manager, err := NewManager(ctx, database, WithTrust(database), WithShared(userID == ""))
		if err != nil {
			t.Fatal(err)
		}
		run := ctx
		if userID != "" {
			run = ipc.WithUserID(ctx, userID)
		}
		_, err = manager.ClientFor(guard.WithUnattended(run), id)
		return err == nil
	}
	put("", "shared")
	put("u1", "own")
	if err := TakeOverTrust(ctx, database); err != nil {
		t.Fatal(err)
	}
	if !allowed("", "shared") || !allowed("u1", "own") {
		t.Error("a profile present at the update was not taken over")
	}
	put("u2", "later")
	if err := TakeOverTrust(ctx, database); err != nil {
		t.Fatal(err)
	}
	if allowed("u2", "later") {
		t.Error("a profile that arrived later was taken over")
	}
}
