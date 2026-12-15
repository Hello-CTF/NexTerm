package profiles_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
)

func TestResolvedProfileDecryptsKey(t *testing.T) {
	ctx := context.Background()
	database, _ := openVaultStore(t)
	manager, err := profiles.NewManager(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	overview := saveKeyedProfile(t, manager, "voice", "sk-voice")
	id := overview.Profiles[0].ID
	resolved, err := manager.ResolvedProfile(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.APIKey != "sk-voice" || resolved.BaseURL != "https://ai.example/v1" {
		t.Fatalf("resolved = %+v", resolved)
	}
	// The stored profile keeps its encrypted key.
	if stored, _, _ := manager.Profile(ctx, id); stored.APIKey == "sk-voice" {
		t.Fatal("ResolvedProfile changed the stored profile")
	}
	if _, err := manager.ResolvedProfile(ctx, "missing"); !errors.Is(err, profiles.ErrProfileNotFound) {
		t.Fatalf("missing profile: %v", err)
	}
}
