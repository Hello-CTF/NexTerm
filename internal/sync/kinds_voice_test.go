package sync

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

const voiceTestPassword = "alice-pw-123"

// voiceStore is the settings card's store on a desktop device: owner "" and the device vault.
// Like production, a delete is recorded for the account the device engine is signed in to.
func voiceStore(device *testDevice) *voice.SettingsStore {
	return voice.NewSettingsStore(device.db, func() store.SecretProtector { return device.vault }).WithSyncUser(func(context.Context) (string, bool) {
		device.engine.sessionMu.Lock()
		defer device.engine.sessionMu.Unlock()
		if device.engine.session == nil || device.engine.session.userID == "" {
			return "", false
		}
		return device.engine.session.userID, true
	})
}

func voiceConfig(t *testing.T, device *testDevice) voice.Config {
	t.Helper()
	config, err := voiceStore(device).Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// serverVoicePayload decrypts the server's copy of an object; found is false when the slot is empty.
func serverVoicePayload(t *testing.T, server *testSyncServer, objectID string) (string, []byte, bool) {
	t.Helper()
	var blob []byte
	if err := server.db.DB().QueryRowContext(context.Background(), "SELECT blob FROM user_sync_object WHERE id = ?", objectID).Scan(&blob); err != nil {
		return "", nil, false
	}
	kind, plaintext, err := tryOpenObject(mustDEK(t, server, "alice", voiceTestPassword), blob, objectID)
	if err != nil {
		return "", nil, true
	}
	return kind, plaintext, true
}

func serverBlobDigests(t *testing.T, server *testSyncServer) map[string][32]byte {
	t.Helper()
	rows, err := server.db.DB().QueryContext(context.Background(), "SELECT id, blob FROM user_sync_object")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	digests := map[string][32]byte{}
	for rows.Next() {
		var id string
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			t.Fatal(err)
		}
		digests[id] = sha256.Sum256(blob)
	}
	return digests
}

// configureVoice gives device one keyed profile chosen for the terminal, preferences and device-only options.
func configureVoice(t *testing.T, device *testDevice) voice.Profile {
	t.Helper()
	ctx := context.Background()
	settings := voiceStore(device)
	config, profile, err := settings.SaveProfile(ctx, "", voice.Profile{Name: "Cloud", Provider: voice.ProviderDeepgram, APIKey: "dg-secret", Language: "en"}, false)
	if err != nil {
		t.Fatal(err)
	}
	prefs := config.Preferences
	prefs.Hotwords = []string{"NexTerm", "kubectl"}
	prefs.Corrections = []voice.Correction{{From: "next term", To: "NexTerm"}}
	prefs.TerminalStyle = voice.StyleCommand
	five := 5
	device2 := voice.Device{TerminalProfileID: profile.ID, Sounds: true, MaxRecordingSeconds: 30, SilenceThresholdDB: -30, SilenceAutoStopSeconds: &five, EndSilenceMs: 1500}
	if _, err := settings.SaveOptions(ctx, "", prefs, device2); err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestVoiceProfileAndPreferencesSyncWithKey(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", voiceTestPassword)
	deviceA := newTestDevice(t)
	deviceB := newTestDevice(t)
	profile := configureVoice(t, deviceA)

	syncDevice(t, deviceA, server, "alice", voiceTestPassword)
	syncDevice(t, deviceB, server, "alice", voiceTestPassword)

	config := voiceConfig(t, deviceB)
	if len(config.Profiles) != 1 || config.Profiles[0].ID != profile.ID || config.Profiles[0].Name != "Cloud" || config.Profiles[0].Language != "en" {
		t.Fatalf("device B profiles = %+v", config.Profiles)
	}
	received := config.Profiles[0]
	if !strings.HasPrefix(received.APIKey, store.SecretEnvelopePrefix) || received.UpdatedAt != profile.UpdatedAt || received.Verified != "" {
		t.Fatalf("received profile = %+v", received)
	}
	if key, err := voiceStore(deviceB).Key(context.Background(), config.Resolve(voice.SceneChat)); err != nil || key != "dg-secret" {
		t.Fatalf("device B key = %q, %v", key, err)
	}
	if strings.Join(config.Preferences.Hotwords, ",") != "NexTerm,kubectl" || len(config.Preferences.Corrections) != 1 ||
		config.Preferences.TerminalStyle != voice.StyleCommand {
		t.Fatalf("device B preferences = %+v", config.Preferences)
	}
	// Device options stay where they were set: B keeps its own defaults and uses the received profile as default.
	if config.Device.Sounds || config.Device.MaxRecordingSeconds != 0 || config.Device.TerminalProfileID != "" || config.Device.SilenceThresholdDB != -50 {
		t.Fatalf("device options crossed devices: %+v", config.Device)
	}
	if got := config.Resolve(voice.SceneTerminal); got.Provider != voice.ProviderDeepgram {
		t.Fatalf("terminal on B = %+v", got)
	}

	// Neither payload carries a device option or the verified mark.
	for _, id := range []string{profile.ID, voicePreferencesObjectID} {
		kind, plaintext, found := serverVoicePayload(t, server, id)
		if !found || (kind != KindVoiceProfile && kind != KindVoicePreferences) {
			t.Fatalf("server object %s kind=%q found=%v", id, kind, found)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(plaintext, &fields); err != nil {
			t.Fatal(err)
		}
		for _, local := range []string{"sounds", "maxRecordingSeconds", "silenceThresholdDb", "silenceAutoStopSeconds", "endSilenceMs",
			"defaultProfileId", "chatProfileId", "terminalProfileId", "verified"} {
			if _, ok := fields[local]; ok {
				t.Fatalf("%s payload carries device option %s: %s", kind, local, plaintext)
			}
		}
	}

	// A second round on each device changes nothing.
	requireDeviceQuiescent(t, deviceA, server, "alice", voiceTestPassword)
	requireDeviceQuiescent(t, deviceB, server, "alice", voiceTestPassword)

	// An edit on B wins by its newer clock and reaches A with the key intact.
	if _, _, err := voiceStore(deviceB).SaveProfile(context.Background(), "", voice.Profile{ID: profile.ID, Name: "Renamed", Provider: voice.ProviderDeepgram, APIKey: voice.MaskedKey}, false); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, deviceB, server, "alice", voiceTestPassword)
	syncDevice(t, deviceA, server, "alice", voiceTestPassword)
	config = voiceConfig(t, deviceA)
	if len(config.Profiles) != 1 || config.Profiles[0].Name != "Renamed" {
		t.Fatalf("device A after B's edit = %+v", config.Profiles)
	}
	if key, err := voiceStore(deviceA).Key(context.Background(), config.Resolve(voice.SceneDefault)); err != nil || key != "dg-secret" {
		t.Fatalf("device A key = %q, %v", key, err)
	}
	// A's device options survived the applied edit.
	if !config.Device.Sounds || config.Device.TerminalProfileID != profile.ID {
		t.Fatalf("device A options = %+v", config.Device)
	}
}

func TestVoiceProfileTombstonePropagates(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", voiceTestPassword)
	deviceA := newTestDevice(t)
	deviceB := newTestDevice(t)
	profile := configureVoice(t, deviceA)
	syncDevice(t, deviceA, server, "alice", voiceTestPassword)
	syncDevice(t, deviceB, server, "alice", voiceTestPassword)

	if _, err := voiceStore(deviceA).DeleteProfile(context.Background(), "", profile.ID); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, deviceA, server, "alice", voiceTestPassword)
	assertServerObjectKind(t, server, "alice", voiceTestPassword, profile.ID, KindTombstone)
	syncDevice(t, deviceB, server, "alice", voiceTestPassword)
	if config := voiceConfig(t, deviceB); len(config.Profiles) != 0 {
		t.Fatalf("device B kept the deleted profile: %+v", config.Profiles)
	}
	assertDeviceTombstone(t, deviceB, profile.ID, KindVoiceProfile)

	// A device that joins later does not bring it back.
	newcomer := newTestDevice(t)
	syncDevice(t, newcomer, server, "alice", voiceTestPassword)
	if config := voiceConfig(t, newcomer); len(config.Profiles) != 0 {
		t.Fatalf("newcomer resurrected the profile: %+v", config.Profiles)
	}
	requireDeviceQuiescent(t, deviceA, server, "alice", voiceTestPassword)
	requireDeviceQuiescent(t, deviceB, server, "alice", voiceTestPassword)
}

// The blob of an earlier version migrates on the device and then syncs like any profile.
func TestVoiceLegacyBlobSyncsAfterMigration(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", voiceTestPassword)
	deviceA := newTestDevice(t)
	deviceB := newTestDevice(t)
	ctx := context.Background()
	envelope, err := deviceA.vault.EncryptSecret(ctx, "sk-legacy")
	if err != nil {
		t.Fatal(err)
	}
	legacy, _ := json.Marshal(voice.Settings{Provider: voice.ProviderDashScope, APIKey: envelope, Hotwords: []string{"NexTerm"}, Sounds: true})
	if err := deviceA.db.SettingSet(ctx, voice.SettingKeyForUser(""), string(legacy)); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, deviceA, server, "alice", voiceTestPassword)
	syncDevice(t, deviceB, server, "alice", voiceTestPassword)
	config := voiceConfig(t, deviceB)
	if len(config.Profiles) != 1 || config.Profiles[0].Provider != voice.ProviderDashScope || strings.Join(config.Preferences.Hotwords, ",") != "NexTerm" {
		t.Fatalf("device B = %+v", config)
	}
	if key, err := voiceStore(deviceB).Key(ctx, config.Resolve(voice.SceneDefault)); err != nil || key != "sk-legacy" {
		t.Fatalf("legacy key on B = %q, %v", key, err)
	}
	if config.Device.Sounds {
		t.Fatal("device-only sounds option synced")
	}
}

// A device that never configured voice input has no preferences to send, so it cannot overwrite another device's.
func TestVoiceUnconfiguredDeviceDoesNotOverwritePreferences(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", voiceTestPassword)
	fresh := newTestDevice(t)
	configured := newTestDevice(t)
	syncDevice(t, fresh, server, "alice", voiceTestPassword)
	if _, _, found := serverVoicePayload(t, server, voicePreferencesObjectID); found {
		t.Fatal("unconfigured device pushed voice preferences")
	}
	configureVoice(t, configured)
	syncDevice(t, configured, server, "alice", voiceTestPassword)
	syncDevice(t, fresh, server, "alice", voiceTestPassword)
	if config := voiceConfig(t, fresh); config.Preferences.TerminalStyle != voice.StyleCommand {
		t.Fatalf("fresh device preferences = %+v", config.Preferences)
	}
}

func TestVoiceSyncRespectsTheOptIn(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", voiceTestPassword)
	device := newTestDevice(t)
	userID := serverUserID(t, server, "alice", voiceTestPassword)
	if err := device.db.SetVoiceSyncOptIn(context.Background(), userID, false); err != nil {
		t.Fatal(err)
	}
	profile := configureVoice(t, device)
	syncDevice(t, device, server, "alice", voiceTestPassword)
	for _, id := range []string{profile.ID, voicePreferencesObjectID} {
		if _, _, found := serverVoicePayload(t, server, id); found {
			t.Fatalf("object %s pushed while voice sync is off", id)
		}
	}
	if err := device.db.SetVoiceSyncOptIn(context.Background(), userID, true); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, device, server, "alice", voiceTestPassword)
	if kind, _, found := serverVoicePayload(t, server, profile.ID); !found || kind != KindVoiceProfile {
		t.Fatalf("profile not pushed after opting in: %q %v", kind, found)
	}
}

// withoutVoiceKinds makes this process behave like a build from before the voice kinds existed.
func withoutVoiceKinds(t *testing.T) func() {
	t.Helper()
	kinds, order := syncKinds, decryptOrder
	restore := func() {
		syncKinds, decryptOrder = kinds, order
		validateKindRegistry()
	}
	syncKinds = slices.DeleteFunc(slices.Clone(kinds), func(spec kindSpec) bool {
		return spec.kind == KindVoiceProfile || spec.kind == KindVoicePreferences
	})
	decryptOrder = slices.DeleteFunc(slices.Clone(order), func(kind string) bool {
		return kind == KindVoiceProfile || kind == KindVoicePreferences
	})
	validateKindRegistry()
	t.Cleanup(restore)
	return restore
}

// An older build cannot decrypt the new kinds and cannot apply tombstones aimed at them: it skips them without
// writing over them, and syncs everything else as before. Once upgraded it reads them.
func TestVoiceKindsAreIgnoredByAnOlderClient(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", voiceTestPassword)
	current := newTestDevice(t)
	old := newTestDevice(t)
	kept := configureVoice(t, current)
	_, removed, err := voiceStore(current).SaveProfile(context.Background(), "", voice.Profile{Name: "Gone", Provider: voice.ProviderAssemblyAI}, false)
	if err != nil {
		t.Fatal(err)
	}
	syncDevice(t, current, server, "alice", voiceTestPassword)
	if _, err := voiceStore(current).DeleteProfile(context.Background(), "", removed.ID); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, current, server, "alice", voiceTestPassword)
	assertServerObjectKind(t, server, "alice", voiceTestPassword, removed.ID, KindTombstone)
	before := serverBlobDigests(t, server)

	restore := withoutVoiceKinds(t)
	putDeviceSnippet(t, old, "01JOLDSNIPPET0000000000000", "old snippet", "echo old", 10)
	report := syncDevice(t, old, server, "alice", voiceTestPassword)
	if report.DecryptFailed < 2 {
		t.Fatalf("old build decrypted the voice kinds: %+v", report)
	}
	after := serverBlobDigests(t, server)
	for id, digest := range before {
		if after[id] != digest {
			t.Fatalf("old build rewrote object %s", id)
		}
	}
	if len(after) != len(before)+1 {
		t.Fatalf("old build pushed %d objects, want only its snippet", len(after)-len(before))
	}
	if config := voiceConfig(t, old); len(config.Profiles) != 0 {
		t.Fatalf("old build wrote voice profiles: %+v", config.Profiles)
	}
	restore()

	syncDevice(t, old, server, "alice", voiceTestPassword)
	if config := voiceConfig(t, old); len(config.Profiles) != 1 || config.Profiles[0].ID != kept.ID {
		t.Fatalf("upgraded build did not read the voice profile: %+v", config.Profiles)
	}
}

// browserVoiceProfile saves a keyed profile for a browser-mode account on instance.
func browserVoiceProfile(t *testing.T, instance *testInstance, ctx context.Context) voice.Profile {
	t.Helper()
	owner, err := instance.service.engine.aiOwnerID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings := voice.NewSettingsStore(instance.db, func() store.SecretProtector { return instance.vault })
	_, profile, err := settings.SaveProfile(ctx, owner, voice.Profile{Name: "Cloud", Provider: voice.ProviderDeepgram, APIKey: "dg-secret"}, false)
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

// The browser collects voice profiles like AI model profiles: the key only on request with the vault unlocked,
// and nothing while the account's voice input sync is off.
func TestCollectVoiceProfilesRevealsKeysLikeAIProfiles(t *testing.T) {
	instance := newMasterTestInstance(t)
	ctx := WithUserID(context.Background(), "voice-user")
	profile := browserVoiceProfile(t, instance, ctx)
	collect := func(reveal bool) CollectKindObject {
		t.Helper()
		result, err := instance.service.CollectKindObjects(ctx, CollectKindObjectsRequest{Kind: KindVoiceProfile, RevealSecrets: reveal})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Objects) != 1 || result.Objects[0].ID != profile.ID {
			t.Fatalf("collected %+v", result.Objects)
		}
		return result.Objects[0]
	}
	if object := collect(true); object.SecretState != CollectSecretRevealed || !object.SecretSet || !strings.Contains(object.Payload, `"apiKey":"dg-secret"`) {
		t.Fatalf("revealed collect = %+v", object)
	}
	if object := collect(false); object.SecretState != CollectSecretWithheld || object.Payload != "" || strings.Contains(object.Name+object.Payload, "dg-secret") {
		t.Fatalf("withheld collect = %+v", object)
	}
	instance.vault.Lock()
	if object := collect(true); object.SecretState != CollectSecretLocked || object.Payload != "" || !object.SecretSet {
		t.Fatalf("locked collect = %+v", object)
	}
	if err := instance.db.SetVoiceSyncOptIn(ctx, "voice-user", false); err != nil {
		t.Fatal(err)
	}
	result, err := instance.service.CollectKindObjects(ctx, CollectKindObjectsRequest{Kind: KindVoiceProfile, RevealSecrets: true})
	if err != nil || len(result.Objects) != 0 {
		t.Fatalf("collected with voice sync off: %+v, %v", result.Objects, err)
	}
	result, err = instance.service.CollectKindObjects(context.Background(), CollectKindObjectsRequest{Kind: KindVoiceProfile, RevealSecrets: true})
	if err != nil || len(result.Objects) != 0 {
		t.Fatalf("collected without an account: %+v, %v", result.Objects, err)
	}
}

// With voice input sync off, a browser cannot write voice objects for the account and a desktop does not pull them.
func TestVoicePullIsSkippedWhileTheOptInIsOff(t *testing.T) {
	instance := newMasterTestInstance(t)
	ctx := WithUserID(context.Background(), "voice-user")
	if err := instance.db.SetVoiceSyncOptIn(ctx, "voice-user", false); err != nil {
		t.Fatal(err)
	}
	profileID := ids.New()
	objects := []ApplyObject{
		{ID: profileID, Kind: KindVoiceProfile, Payload: applyPayload(t, voiceProfileObject{ID: profileID, Name: "Cloud", Provider: string(voice.ProviderDeepgram), APIKey: "dg", UpdatedAt: 100})},
		{ID: voicePreferencesObjectID, Kind: KindVoicePreferences, Payload: applyPayload(t, voicePreferencesPayload(voice.DefaultPreferences()))},
	}
	result, err := instance.service.ApplyObjects(ctx, ApplyObjectsRequest{Objects: objects})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range result.Objects {
		requireApplyResult(t, entry, ApplyResultSkipped)
	}

	server := newTestSyncServer(t)
	server.createUser(t, "alice", voiceTestPassword)
	deviceA := newTestDevice(t)
	deviceB := newTestDevice(t)
	configureVoice(t, deviceA)
	syncDevice(t, deviceA, server, "alice", voiceTestPassword)
	if err := deviceB.db.SetVoiceSyncOptIn(context.Background(), serverUserID(t, server, "alice", voiceTestPassword), false); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, deviceB, server, "alice", voiceTestPassword)
	if config := voiceConfig(t, deviceB); len(config.Profiles) != 0 || config.PreferencesStored {
		t.Fatalf("device B pulled voice settings with sync off: %+v", config)
	}
}

// Two devices that migrate the same old settings end up with one synced profile, not one each.
func TestVoiceTwoDevicesMigratingTheSameSettingsShareOneProfile(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", voiceTestPassword)
	devices := []*testDevice{newTestDevice(t), newTestDevice(t)}
	for _, device := range devices {
		key, err := device.vault.EncryptSecret(context.Background(), "dg-shared")
		if err != nil {
			t.Fatal(err)
		}
		legacy, err := json.Marshal(voice.Settings{Provider: voice.ProviderDeepgram, APIKey: key, Language: "en", Hotwords: []string{"NexTerm"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := device.db.SettingSet(context.Background(), voice.SettingKeyForUser(""), string(legacy)); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		for _, device := range devices {
			syncDevice(t, device, server, "alice", voiceTestPassword)
		}
	}
	first, second := voiceConfig(t, devices[0]), voiceConfig(t, devices[1])
	if len(first.Profiles) != 1 || len(second.Profiles) != 1 || first.Profiles[0].ID != second.Profiles[0].ID {
		t.Fatalf("profiles after both migrated: %+v and %+v", first.Profiles, second.Profiles)
	}
	var count int
	if err := server.db.DB().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM user_sync_object WHERE id = ?", first.Profiles[0].ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("server copies = %d, %v", count, err)
	}
}

// A remote edit that keeps the key keeps this device's envelope and its test result when the tested fields match.
func TestVoiceRemoteRenameKeepsTheLocalVerifiedMark(t *testing.T) {
	server := newTestSyncServer(t)
	server.createUser(t, "alice", voiceTestPassword)
	deviceA := newTestDevice(t)
	deviceB := newTestDevice(t)
	profile := configureVoice(t, deviceA)
	syncDevice(t, deviceA, server, "alice", voiceTestPassword)
	syncDevice(t, deviceB, server, "alice", voiceTestPassword)

	settingsB := voiceStore(deviceB)
	received := voiceConfig(t, deviceB).Profiles[0]
	received.APIKey = voice.MaskedKey
	if _, _, err := settingsB.SaveProfile(context.Background(), "", received, true); err != nil {
		t.Fatal(err)
	}
	before := voiceConfig(t, deviceB).Profiles[0]
	if !before.IsVerified() {
		t.Fatalf("device B profile not verified: %+v", before)
	}

	renamed := voiceConfig(t, deviceA).Profiles[0]
	renamed.Name, renamed.APIKey = "Cloud renamed", voice.MaskedKey
	if _, _, err := voiceStore(deviceA).SaveProfile(context.Background(), "", renamed, false); err != nil {
		t.Fatal(err)
	}
	syncDevice(t, deviceA, server, "alice", voiceTestPassword)
	syncDevice(t, deviceB, server, "alice", voiceTestPassword)
	after := voiceConfig(t, deviceB).Profiles[0]
	if after.ID != profile.ID || after.Name != "Cloud renamed" || after.APIKey != before.APIKey || !after.IsVerified() {
		t.Fatalf("after the remote rename: %+v (before %+v)", after, before)
	}
}
