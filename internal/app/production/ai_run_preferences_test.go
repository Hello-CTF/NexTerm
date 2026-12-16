package production

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/agent"
	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

func aiRunPreferencesRunner(t *testing.T, desktop bool) (*agent.Runner, *store.Store) {
	t.Helper()
	ctx := t.Context()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	services := &ProductionServices{Store: database, Sync: syncservice.New(database, vault.Load(ctx, database), syncservice.WithMetadata("test", desktop)), desktop: desktop}
	runner := agent.NewRunner(agent.Config{
		Tools:       tools.NewRegistry(tools.Dependencies{}),
		Store:       database,
		Settings:    database,
		Preferences: newAIRunPreferences(services),
		MaxTurns:    agent.DefaultMaxTurns,
		ServerMode:  !desktop,
	})
	t.Cleanup(func() { _ = runner.Close() })
	return runner, database
}

// On a server each account's run settings are its account preferences, the rows that sync: two accounts keep their
// own values, a run in an owner's account context (cron, watches) reads that owner's, a device value from before the
// sync is carried over dated when it was saved, and an ownerless run uses the server default without borrowing an account.
func TestAIRunSettingsServerAccounts(t *testing.T) {
	runner, database := aiRunPreferencesRunner(t, false)
	ctx := t.Context()
	alice := ipc.WithUserID(ctx, "alice")
	bob := ipc.WithUserID(ctx, "bob")

	if err := database.SettingSet(ctx, agent.MaxTurnsSettingKeyForUser(alice), "15"); err != nil {
		t.Fatal(err)
	}
	savedAt, _, err := database.SettingUpdatedAt(ctx, agent.MaxTurnsSettingKeyForUser(alice))
	if err != nil {
		t.Fatal(err)
	}
	if settings, err := runner.RunSettings(alice); err != nil || settings.MaxTurns != 15 {
		t.Fatalf("migrated settings = %+v, %v", settings, err)
	}
	if updatedAt, _, err := database.SettingUpdatedAt(ctx, account.PreferenceUserKeyPrefix("alice")+agent.MaxTurnsPreferenceKey); err != nil || updatedAt != savedAt {
		t.Fatalf("carried-over value dated %d, want %d (%v)", updatedAt, savedAt, err)
	}

	off := false
	if _, err := runner.SetRunSettings(alice, agent.RunSettingsInput{MaxTurns: 21, RecordEvidence: &off}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.SetRunSettings(bob, agent.RunSettingsInput{MaxTurns: 8}); err != nil {
		t.Fatal(err)
	}
	overrides, err := account.NewPreferences(database).UserOverrides(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if string(overrides[agent.MaxTurnsPreferenceKey]) != "21" || string(overrides[agent.RecordEvidencePreferenceKey]) != "false" {
		t.Fatalf("alice preferences = %s, %s", overrides[agent.MaxTurnsPreferenceKey], overrides[agent.RecordEvidencePreferenceKey])
	}
	if settings, err := runner.RunSettings(bob); err != nil || settings.MaxTurns != 8 || !settings.RecordEvidence {
		t.Fatalf("bob settings = %+v, %v", settings, err)
	}
	if settings, err := runner.RunSettings(owner.AccountContext(ctx, "alice")); err != nil || settings.MaxTurns != 21 || settings.RecordEvidence {
		t.Fatalf("alice's owner context settings = %+v, %v", settings, err)
	}

	if _, err := account.NewPreferences(database).UpdateDefaults(ctx, map[string]json.RawMessage{agent.MaxTurnsPreferenceKey: json.RawMessage("60")}, nil); err != nil {
		t.Fatal(err)
	}
	if settings, err := runner.RunSettings(owner.WithOpenAccess(context.Background())); err != nil || settings.MaxTurns != 60 || !settings.RecordEvidence {
		t.Fatalf("ownerless settings = %+v, %v; want the server default", settings, err)
	}
}

// A desktop without a linked sync account keeps the settings on this installation.
func TestAIRunSettingsDesktopWithoutAccount(t *testing.T) {
	runner, database := aiRunPreferencesRunner(t, true)
	ctx := context.Background()
	if _, err := runner.SetRunSettings(ctx, agent.RunSettingsInput{MaxTurns: 8}); err != nil {
		t.Fatal(err)
	}
	if value, found, err := database.SettingGet(ctx, agent.MaxTurnsSettingKey); err != nil || !found || value != "8" {
		t.Fatalf("local step limit = %q, %v, %v", value, found, err)
	}
	if settings, err := runner.RunSettings(ctx); err != nil || settings.MaxTurns != 8 || !settings.RecordEvidence {
		t.Fatalf("local settings = %+v, %v", settings, err)
	}
}
