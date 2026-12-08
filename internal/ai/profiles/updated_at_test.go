package profiles_test

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
)

func profileByID(t *testing.T, overview profiles.Overview, id string) profiles.Profile {
	t.Helper()
	for _, profile := range overview.Profiles {
		if profile.ID == id {
			return profile
		}
	}
	t.Fatalf("profile %s not found", id)
	return profiles.Profile{}
}

func TestSaveAndDuplicateStampOnlyTheChangedProfile(t *testing.T) {
	ctx := context.Background()
	manager, err := profiles.NewManager(ctx, openStore(t))
	if err != nil {
		t.Fatal(err)
	}
	firstID := seedProfile(t, manager, "first")
	secondID := seedProfile(t, manager, "second")
	overview := mustOverview(t, manager)
	first, second := profileByID(t, overview, firstID), profileByID(t, overview, secondID)
	if first.UpdatedAt <= 0 || second.UpdatedAt <= 0 {
		t.Fatalf("saved profiles must carry an edit time: %d %d", first.UpdatedAt, second.UpdatedAt)
	}

	first.Model = "changed"
	if _, err := manager.Save(ctx, first); err != nil {
		t.Fatal(err)
	}
	overview = mustOverview(t, manager)
	if got := profileByID(t, overview, firstID); got.UpdatedAt <= first.UpdatedAt {
		t.Fatalf("edited profile must get a newer stamp: %d -> %d", first.UpdatedAt, got.UpdatedAt)
	}
	if got := profileByID(t, overview, secondID); got.UpdatedAt != second.UpdatedAt {
		t.Fatalf("untouched profile stamp moved: %d -> %d", second.UpdatedAt, got.UpdatedAt)
	}

	copied, err := manager.Duplicate(ctx, secondID, "copy")
	if err != nil {
		t.Fatal(err)
	}
	if copied.UpdatedAt <= 0 {
		t.Fatalf("duplicate must carry an edit time: %d", copied.UpdatedAt)
	}
	if got := profileByID(t, mustOverview(t, manager), secondID); got.UpdatedAt != second.UpdatedAt {
		t.Fatalf("duplicating must not touch the source stamp: %d -> %d", second.UpdatedAt, got.UpdatedAt)
	}
}

func TestActivateKeepsEveryProfileStamp(t *testing.T) {
	ctx := context.Background()
	manager, err := profiles.NewManager(ctx, openStore(t))
	if err != nil {
		t.Fatal(err)
	}
	firstID := seedProfile(t, manager, "first")
	secondID := seedProfile(t, manager, "second")
	before := mustOverview(t, manager)
	if _, err := manager.Activate(ctx, secondID); err != nil {
		t.Fatal(err)
	}
	after := mustOverview(t, manager)
	for _, id := range []string{firstID, secondID} {
		if profileByID(t, after, id).UpdatedAt != profileByID(t, before, id).UpdatedAt {
			t.Fatalf("Activate changed the stamp of %s", id)
		}
	}
}

func TestLoadNormalizationKeepsStamps(t *testing.T) {
	ctx := context.Background()
	database := openStore(t)
	// The blank name and zero-valued fields force normalization to rewrite the row on load.
	raw := `{"version":1,"profiles":[` +
		`{"id":"p-stamped","name":" padded ","baseUrl":"https://api.example.com/v1","model":"m","updatedAt":4242},` +
		`{"id":"p-legacy","name":"legacy","baseUrl":"https://api.example.com/v1","model":"m"}],"activeId":"missing"}`
	if err := database.SettingSet(ctx, profiles.SettingKey, raw); err != nil {
		t.Fatal(err)
	}
	rowTime, found, err := database.SettingUpdatedAt(ctx, profiles.SettingKey)
	if err != nil || !found {
		t.Fatalf("row time: found=%v err=%v", found, err)
	}
	manager, err := profiles.NewManager(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	overview := mustOverview(t, manager)
	if got := profileByID(t, overview, "p-stamped"); got.UpdatedAt != 4242 || got.Name != "padded" {
		t.Fatalf("normalization must keep the stamp and still normalize: %+v", got)
	}
	if got := profileByID(t, overview, "p-legacy"); got.UpdatedAt != rowTime {
		t.Fatalf("legacy profile must be pinned to the pre-write row time %d, got %d", rowTime, got.UpdatedAt)
	}
	reloaded, err := profiles.NewManager(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if got := profileByID(t, mustOverview(t, reloaded), "p-stamped"); got.UpdatedAt != 4242 {
		t.Fatalf("stamp must survive a persist round trip: %d", got.UpdatedAt)
	}
}

// A write that is not an edit of a legacy (unstamped) profile pins its clock at the row's pre-write time instead of letting the write move it.
func TestActivateAndDeletePinLegacyProfilesToPreWriteRowTime(t *testing.T) {
	ctx := context.Background()
	database := openStore(t)
	raw := `{"version":1,"profiles":[` +
		`{"id":"p1","name":"one","baseUrl":"https://api.example.com/v1","model":"m"},` +
		`{"id":"p2","name":"two","baseUrl":"https://api.example.com/v1","model":"m"},` +
		`{"id":"p3","name":"three","baseUrl":"https://api.example.com/v1","model":"m"}],"activeId":"p1"}`
	if err := database.SettingSet(ctx, profiles.SettingKey, raw); err != nil {
		t.Fatal(err)
	}
	// Move the row time well into the past so any stamp produced by the writes below is distinguishable from it.
	const rowTime = int64(1_000_000)
	if _, err := database.DB().ExecContext(ctx, "UPDATE setting SET updated_at = ? WHERE key = ?", rowTime, profiles.SettingKey); err != nil {
		t.Fatal(err)
	}
	manager, err := profiles.NewManager(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Activate(ctx, "p2"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p1", "p2", "p3"} {
		if got := profileByID(t, mustOverview(t, manager), id); got.UpdatedAt != rowTime {
			t.Fatalf("Activate must pin %s to %d, got %d", id, rowTime, got.UpdatedAt)
		}
	}
	if _, err := manager.Delete(ctx, "p3"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p1", "p2"} {
		if got := profileByID(t, mustOverview(t, manager), id); got.UpdatedAt != rowTime {
			t.Fatalf("Delete must keep %s pinned at %d, got %d", id, rowTime, got.UpdatedAt)
		}
	}
}
