package account

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// The frontend compares its keys and shortcuts with the same file, so a key declared on one side only fails a test.
func TestSyncedPreferenceKeysMatchTheFrontendList(t *testing.T) {
	raw, err := os.ReadFile("testdata/synced_preference_keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var listed struct{ Synced, Merged []string }
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if declared := SyncedPreferenceKeys(); !slices.Equal(listed.Synced, declared) {
		t.Fatalf("testdata/synced_preference_keys.json = %q, declared %q", listed.Synced, declared)
	}
	if declared := MergedPreferenceKeys(); !slices.Equal(listed.Merged, declared) {
		t.Fatalf("merged keys = %q, declared %q", listed.Merged, declared)
	}
}
