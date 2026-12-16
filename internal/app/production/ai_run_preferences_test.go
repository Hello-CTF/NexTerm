package production

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// The runner reads and writes the run settings of a server account through its account preferences, the rows that
// sync, and keeps them in the setting table for a caller without an account.
func TestAIRunSettingsUseAccountPreferences(t *testing.T) {
	ctx := t.Context()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	services := &ProductionServices{Store: database, Sync: syncservice.New(database, vault.Load(ctx, database), syncservice.WithMetadata("test", false))}
	runner := agent.NewRunner(agent.Config{
		Tools:       tools.NewRegistry(tools.Dependencies{}),
		Store:       database,
		Settings:    database,
		Preferences: newAIRunPreferences(services),
		MaxTurns:    agent.DefaultMaxTurns,
	})
	t.Cleanup(func() { _ = runner.Close() })

	alice := ipc.WithUserID(ctx, "alice")
	if err := database.SettingSet(ctx, agent.MaxTurnsSettingKeyForUser(alice), "15"); err != nil {
		t.Fatal(err)
	}
	if settings, err := runner.RunSettings(alice); err != nil || settings.MaxTurns != 15 {
		t.Fatalf("migrated settings = %+v, %v", settings, err)
	}
	off := false
	if _, err := runner.SetRunSettings(alice, agent.RunSettingsInput{MaxTurns: 21, RecordEvidence: &off}); err != nil {
		t.Fatal(err)
	}
	overrides, err := account.NewPreferences(database).UserOverrides(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if string(overrides[agent.MaxTurnsPreferenceKey]) != "21" || string(overrides[agent.RecordEvidencePreferenceKey]) != "false" {
		t.Fatalf("account preferences = %s, %s", overrides[agent.MaxTurnsPreferenceKey], overrides[agent.RecordEvidencePreferenceKey])
	}
	if value, _, err := database.SettingGet(ctx, agent.MaxTurnsSettingKeyForUser(alice)); err != nil || value != "21" {
		t.Fatalf("device copy = %q, %v; want the account value 21", value, err)
	}

	// A desktop without a linked sync account keeps the settings on this installation.
	local := context.Background()
	if _, err := runner.SetRunSettings(local, agent.RunSettingsInput{MaxTurns: 8}); err != nil {
		t.Fatal(err)
	}
	if value, found, err := database.SettingGet(ctx, agent.MaxTurnsSettingKey); err != nil || !found || value != "8" {
		t.Fatalf("local step limit = %q, %v, %v", value, found, err)
	}
	if settings, err := runner.RunSettings(local); err != nil || settings.MaxTurns != 8 || !settings.RecordEvidence {
		t.Fatalf("local settings = %+v, %v", settings, err)
	}
}
