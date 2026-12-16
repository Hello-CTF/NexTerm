package sync

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ids"
)

// The AI run settings and the notification categories converge between devices as account preferences.
func TestEngineRunAndNotificationPreferencesConverge(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	deviceA := newTestDevice(t)
	deviceB := newTestDevice(t)
	userID := serverUserID(t, server, "alice", "alice-pw-123")
	for _, device := range []*testDevice{deviceA, deviceB} {
		enableDeviceKindOptIn(t, device, userID)
	}
	ctx := context.Background()
	overrides := func(device *testDevice) map[string]json.RawMessage {
		t.Helper()
		values, err := account.NewPreferences(device.db).UserOverrides(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		return values
	}
	want := map[string]string{
		"ai.maxTurns":                "25",
		"ai.recordEvidence":          "false",
		"notifications.needsMe":      "false",
		"notifications.finished":     "true",
		"notifications.ai":           "false",
		"notifications.deviceAlerts": "false",
	}
	set := map[string]json.RawMessage{}
	for key, value := range want {
		set[key] = json.RawMessage(value)
	}
	if _, err := account.NewPreferences(deviceA.db).UpdateUserOverrides(ctx, userID, set, nil); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, deviceA, server, "alice", "alice-pw-123")
	syncDevice(t, deviceB, server, "alice", "alice-pw-123")
	got := overrides(deviceB)
	for key, value := range want {
		if string(got[key]) != value {
			t.Fatalf("device B %s = %s, want %s", key, got[key], value)
		}
	}

	putPreferenceSetting(t, deviceB, "prefs.user."+userID+".ai.maxTurns", "60", ids.NowMS()+1000)
	syncDevice(t, deviceB, server, "alice", "alice-pw-123")
	syncDevice(t, deviceA, server, "alice", "alice-pw-123")
	if value := string(overrides(deviceA)["ai.maxTurns"]); value != "60" {
		t.Fatalf("device A step limit after B's change = %s, want 60", value)
	}

	// An out-of-range step limit stored on a device (an older or broken client) is neither sent nor applied.
	putPreferenceSetting(t, deviceA, "prefs.user."+userID+".ai.maxTurns", "5000", ids.NowMS()+5000)
	objects, err := deviceA.engine.collectLocalObjects(ctx, &SyncReport{}, kindOptIn{optInPreferences: true}, userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := objects["preference:ai.maxTurns"]; found {
		t.Fatal("an out-of-range step limit was collected for sync")
	}
}

// Settings that stay on the device never become sync objects, even when stored under the account prefix: the AI run
// settings rows, the durable terminal wait of the production settings, the device-only notification switch, the
// update channel, close-to-tray, local helper exposure and the vault's auto-lock.
func TestDeviceOnlySettingsStayOutOfSync(t *testing.T) {
	device := newTestDevice(t)
	ctx := context.Background()
	userID := ids.New()
	local := map[string]string{
		"ai.max_turns":                                    "12",
		"ai.max_turns.user." + userID:                     "12",
		"ai.record_evidence":                              "false",
		"ai.record_evidence.user." + userID:               "false",
		"ai.durable_wait_seconds":                         "30",
		"ai.durable_wait_seconds.user." + userID:          "30",
		"prefs.user." + userID + ".notifications.system":  "false",
		"prefs.user." + userID + ".ai.durableWaitSeconds": "30",
		"update.releaseChannel":                           `"rc"`,
		"prefs.user." + userID + ".update.releaseChannel": `"rc"`,
		"desktop.close_to_tray":                           "true",
		"prefs.user." + userID + ".desktop.close_to_tray": "true",
		"local_helper.expose":                             "true",
		"vault.autolock_ms":                               "60000",
	}
	for key, value := range local {
		putPreferenceSetting(t, device, key, value, 100)
	}
	putPreferenceSetting(t, device, "prefs.user."+userID+".notifications.needsMe", "false", 100)
	objects, err := device.engine.collectLocalObjects(ctx, &SyncReport{}, kindOptIn{optInAIPermission: true, optInPreferences: true}, userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := objects["preference:notifications.needsMe"]; !found {
		t.Fatal("the synced notification category was not collected")
	}
	for id, object := range objects {
		text := id + " " + string(object.plaintext)
		for _, forbidden := range []string{"max_turns", "record_evidence", "durable_wait", "durableWait", "notifications.system", "releaseChannel", "close_to_tray", "local_helper", "autolock"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("device-only setting %q reached sync object %s", forbidden, id)
			}
		}
	}
}

// A value carried over from before the settings synced is dated when the device saved it, so a choice made later on
// another device wins in both orders: pushed before the carried-over value, or pulled after it.
func TestCarriedOverPreferenceLosesToLaterChoice(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	deviceA := newTestDevice(t)
	deviceB := newTestDevice(t)
	userID := serverUserID(t, server, "alice", "alice-pw-123")
	for _, device := range []*testDevice{deviceA, deviceB} {
		enableDeviceKindOptIn(t, device, userID)
	}
	ctx := context.Background()
	const key = "ai.maxTurns"
	value := func(device *testDevice) string {
		t.Helper()
		values, err := account.NewPreferences(device.db).UserOverrides(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		return string(values[key])
	}
	carriedAt := ids.NowMS() - 60_000

	// B chose 40 and pushed it; A then carries over its older device value before its first pull.
	if _, err := account.NewPreferences(deviceB.db).UpdateUserOverrides(ctx, userID, map[string]json.RawMessage{key: json.RawMessage("40")}, nil); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, deviceB, server, "alice", "alice-pw-123")
	if stored, err := account.NewPreferences(deviceA.db).ImportUserOverride(ctx, userID, key, json.RawMessage("12"), carriedAt); err != nil || !stored {
		t.Fatalf("carry over = %v, %v", stored, err)
	}
	syncDevice(t, deviceA, server, "alice", "alice-pw-123")
	syncDevice(t, deviceB, server, "alice", "alice-pw-123")
	if value(deviceA) != "40" || value(deviceB) != "40" {
		t.Fatalf("after the pull A=%s B=%s, want the later choice 40 on both", value(deviceA), value(deviceB))
	}

	// A carried-over value never replaces one the account already has.
	if stored, err := account.NewPreferences(deviceA.db).ImportUserOverride(ctx, userID, key, json.RawMessage("7"), carriedAt); err != nil || stored {
		t.Fatalf("carry over onto an existing value = %v, %v", stored, err)
	}
	if value(deviceA) != "40" {
		t.Fatalf("existing value replaced with %s", value(deviceA))
	}
}
