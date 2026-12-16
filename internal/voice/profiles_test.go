package voice

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// recordingKV is the settings table with the optional writes the store uses: a delete that records a tombstone
// while the account syncs voice input (default on), and row times.
type recordingKV struct {
	memoryKV
	tombstones map[string]string
	updatedAt  map[string]int64
	optOut     map[string]bool
}

func (m *recordingKV) VoiceProfilesDeleteTx(ctx context.Context, userID, key, value, id, kind string, _ int64) error {
	if err := m.SettingSet(ctx, key, value); err != nil {
		return err
	}
	if userID == "" || m.optOut[userID] {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tombstones == nil {
		m.tombstones = map[string]string{}
	}
	m.tombstones[id] = kind
	return nil
}

func (m *recordingKV) SettingUpdatedAt(_ context.Context, key string) (int64, bool, error) {
	value, ok := m.updatedAt[key]
	return value, ok, nil
}

func TestDeleteRecordsATombstoneOnlyWhileTheAccountSyncsVoice(t *testing.T) {
	kv := &recordingKV{optOut: map[string]bool{"off": true}}
	linked := ""
	settings := NewSettingsStore(kv, protector).WithSyncUser(func(context.Context) (string, bool) { return linked, linked != "" })
	for _, test := range []struct {
		name, requestUser, linkedUser string
		want                          bool
	}{
		{"request account syncing voice", "on", "", true},
		{"request account with voice sync off", "off", "", false},
		{"desktop signed in to an account syncing voice", "", "on", true},
		{"desktop signed in with voice sync off", "", "off", false},
		{"desktop not signed in", "", "", false},
	} {
		ctx := context.Background()
		if test.requestUser != "" {
			ctx = ipc.WithUserID(ctx, test.requestUser)
		}
		linked = test.linkedUser
		_, profile, err := settings.SaveProfile(ctx, test.name, Profile{Name: test.name, Provider: ProviderDeepgram, APIKey: "dg"}, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := settings.DeleteProfile(ctx, test.name, profile.ID); err != nil {
			t.Fatal(err)
		}
		if _, recorded := kv.tombstones[profile.ID]; recorded != test.want {
			t.Errorf("%s: tombstone recorded = %v", test.name, recorded)
		}
		if config, err := settings.Load(ctx, test.name); err != nil || len(config.Profiles) != 0 {
			t.Errorf("%s kept the profile: %+v, %v", test.name, config.Profiles, err)
		}
	}
}

const legacyBlob = `{"provider":"dashscope","apiKey":"enc:v1:evil-ks","language":"zh","region":"intl","cleanup":"auto",` +
	`"cleanupProfileId":"ai-1","chatStyle":"plain","terminalStyle":"command","terminalEnter":true,"retryAttempts":4,` +
	`"silenceThresholdDb":-40,"silenceAutoStopSeconds":0,"maxRecordingSeconds":90,"endSilenceMs":1200,"sounds":true,` +
	`"hotwords":["NexTerm","kubectl"],"corrections":[{"from":"next term","to":"NexTerm"}],"useContext":true}`

func TestMigrateLegacyBlobIntoProfilePreferencesAndDevice(t *testing.T) {
	ctx := context.Background()
	kv := &recordingKV{memoryKV: memoryKV{values: map[string]string{SettingKeyForUser("u1"): legacyBlob}}, updatedAt: map[string]int64{SettingKeyForUser("u1"): 1700000000000}}
	settings := NewSettingsStore(kv, protector)
	config, err := settings.Load(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Profiles) != 1 {
		t.Fatalf("profiles = %+v", config.Profiles)
	}
	profile := config.Profiles[0]
	if profile.Provider != ProviderDashScope || profile.APIKey != "enc:v1:evil-ks" || profile.Language != "zh" || profile.Region != "intl" ||
		profile.Name != "DashScope" || profile.UpdatedAt != 1700000000000 {
		t.Fatalf("migrated profile = %+v", profile)
	}
	if config.Device.DefaultProfileID != profile.ID || config.Device.SilenceThresholdDB != -40 || config.Device.SilenceAutoStopSeconds == nil ||
		*config.Device.SilenceAutoStopSeconds != 0 || config.Device.MaxRecordingSeconds != 90 || config.Device.EndSilenceMs != 1200 || !config.Device.Sounds {
		t.Fatalf("migrated device = %+v", config.Device)
	}
	prefs := config.Preferences
	if !config.PreferencesStored || prefs.Cleanup != CleanupAuto || prefs.CleanupProfileID != "ai-1" || prefs.ChatStyle != StylePlain ||
		prefs.TerminalStyle != StyleCommand || !prefs.TerminalEnter || prefs.RetryAttempts != 4 || !prefs.UseContext ||
		strings.Join(prefs.Hotwords, ",") != "NexTerm,kubectl" || len(prefs.Corrections) != 1 || prefs.UpdatedAt != 1700000000000 {
		t.Fatalf("migrated preferences = %+v", prefs)
	}
	// The effective configuration is what the old blob described.
	resolved := config.Resolve(SceneTerminal)
	if resolved.Provider != ProviderDashScope || resolved.APIKey != profile.APIKey || resolved.TerminalStyle != StyleCommand || resolved.AutoStopSeconds() != 0 {
		t.Fatalf("resolved = %+v", resolved)
	}
	// The old row stays for an older build, and a second read migrates nothing again.
	if kv.values[SettingKeyForUser("u1")] != legacyBlob {
		t.Fatal("legacy row was rewritten")
	}
	again, err := settings.Load(ctx, "u1")
	if err != nil || len(again.Profiles) != 1 || again.Profiles[0].ID != profile.ID {
		t.Fatalf("second load = %+v, %v", again.Profiles, err)
	}
	// The key was never decrypted on the way.
	if key, err := settings.Key(ctx, resolved); err != nil || key != "sk-live" {
		t.Fatalf("key = %q, %v", key, err)
	}
}

func TestMigrateKeepsPreferencesThatArrivedThroughSync(t *testing.T) {
	ctx := context.Background()
	synced := `{"hotwords":["Synced"],"corrections":[],"cleanup":"off","cleanupProfileId":"","chatStyle":"prompt","terminalStyle":"prompt","terminalEnter":false,"useContext":false,"retryAttempts":2,"updatedAt":5}`
	existing, _ := EncodeProfiles([]Profile{{ID: "01HZZZZZZZZZZZZZZZZZZZZZZZ", Name: "Remote", Provider: ProviderDeepgram, UpdatedAt: 5}})
	kv := &memoryKV{values: map[string]string{SettingKeyForUser(""): legacyBlob, PreferencesKeyForUser(""): synced, ProfilesKeyForUser(""): existing}}
	config, err := NewSettingsStore(kv, protector).Load(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if config.Preferences.Cleanup != CleanupOff || strings.Join(config.Preferences.Hotwords, ",") != "Synced" {
		t.Fatalf("synced preferences overwritten: %+v", config.Preferences)
	}
	if len(config.Profiles) != 2 || config.Profiles[0].Name != "Remote" || config.Profiles[1].Provider != ProviderDashScope {
		t.Fatalf("profiles = %+v", config.Profiles)
	}
	if profile, _ := config.DefaultProfile(); profile.Provider != ProviderDashScope {
		t.Fatalf("default = %+v", profile)
	}
}

func TestMigrateKeepsTheVerifiedMark(t *testing.T) {
	legacy := Settings{Provider: ProviderOpenAI, BaseURL: "https://api.groq.com/openai/v1", APIKey: "enc:v1:x"}
	legacy.Verified = legacy.Fingerprint()
	encoded, _ := json.Marshal(legacy)
	config, err := NewSettingsStore(&memoryKV{values: map[string]string{SettingKeyForUser(""): string(encoded)}}, protector).Load(context.Background(), "")
	if err != nil || len(config.Profiles) != 1 || !config.Profiles[0].IsVerified() {
		t.Fatalf("verified mark lost: %+v, %v", config.Profiles, err)
	}
}

func TestProfileKeyEncryptedMaskedAndKept(t *testing.T) {
	kv := &memoryKV{}
	settings := NewSettingsStore(kv, protector)
	ctx := context.Background()
	_, saved, err := settings.SaveProfile(ctx, "u1", Profile{Provider: ProviderDashScope, APIKey: "sk-live"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(kv.values[ProfilesKeyForUser("u1")], "sk-live") {
		t.Fatal("key stored in plain text")
	}
	if saved.Masked().APIKey != MaskedKey {
		t.Fatalf("masked = %q", saved.Masked().APIKey)
	}
	if key, err := settings.Key(ctx, saved.settings()); err != nil || key != "sk-live" {
		t.Fatalf("key = %q, %v", key, err)
	}
	// Sending the mask back with other changes keeps the key.
	_, kept, err := settings.SaveProfile(ctx, "u1", Profile{ID: saved.ID, Provider: ProviderDashScope, APIKey: MaskedKey, Language: "en"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if key, _ := settings.Key(ctx, kept.settings()); key != "sk-live" || kept.Language != "en" || kept.UpdatedAt <= saved.UpdatedAt {
		t.Fatalf("mask did not keep the key: %q %+v", key, kept)
	}
	// An unchanged save does not move the sync clock.
	_, same, err := settings.SaveProfile(ctx, "u1", Profile{ID: saved.ID, Name: kept.Name, Provider: ProviderDashScope, APIKey: MaskedKey, Language: "en"}, false)
	if err != nil || same.UpdatedAt != kept.UpdatedAt {
		t.Fatalf("unchanged save moved the clock: %d -> %d, %v", kept.UpdatedAt, same.UpdatedAt, err)
	}
	// The mask never carries a key over to another service.
	_, switched, err := settings.SaveProfile(ctx, "u1", Profile{ID: saved.ID, Provider: ProviderVolcengine, APIKey: MaskedKey}, false)
	if err != nil || switched.APIKey != "" {
		t.Fatalf("key followed a provider switch: %+v, %v", switched, err)
	}
	// Owners do not share profiles.
	if other, _ := settings.Load(ctx, "u2"); len(other.Profiles) != 0 {
		t.Fatalf("u2 sees u1 profiles: %+v", other.Profiles)
	}
	// A profile that does not exist is not created under its ID.
	if _, _, err := settings.SaveProfile(ctx, "u1", Profile{ID: "missing", Provider: ProviderDeepgram}, false); err == nil {
		t.Fatal("saved an unknown profile ID")
	}
}

func TestProfileVerifiedMarkFollowsTheTestedConfiguration(t *testing.T) {
	ctx := context.Background()
	settings := NewSettingsStore(&memoryKV{}, protector)
	base := Profile{Provider: ProviderOpenAI, BaseURL: "https://api.groq.com/openai/v1", APIKey: "gsk-1"}
	_, saved, err := settings.SaveProfile(ctx, "", base, true)
	if err != nil || !saved.IsVerified() {
		t.Fatalf("verified mark not stored: %+v, %v", saved, err)
	}
	// A client cannot forge the mark, and unrelated edits keep it.
	_, kept, err := settings.SaveProfile(ctx, "", Profile{ID: saved.ID, Provider: ProviderOpenAI, BaseURL: base.BaseURL, APIKey: MaskedKey, Language: "en", Verified: "forged"}, false)
	if err != nil || !kept.IsVerified() {
		t.Fatalf("unrelated edit dropped the mark: %+v, %v", kept, err)
	}
	for name, edit := range map[string]Profile{
		"model":    {Provider: ProviderOpenAI, BaseURL: base.BaseURL, APIKey: MaskedKey, Model: "whisper-large-v3"},
		"endpoint": {Provider: ProviderOpenAI, BaseURL: "https://api.openai.com/v1", APIKey: MaskedKey},
		"key":      {Provider: ProviderOpenAI, BaseURL: base.BaseURL, APIKey: "gsk-2"},
		"source":   {Provider: ProviderOpenAI, ProfileID: "p1"},
	} {
		reset := base
		reset.ID = saved.ID
		if _, _, err := settings.SaveProfile(ctx, "", reset, true); err != nil {
			t.Fatal(err)
		}
		edit.ID = saved.ID
		_, changed, err := settings.SaveProfile(ctx, "", edit, false)
		if err != nil || changed.IsVerified() || changed.Verified != "" {
			t.Errorf("%s change kept the mark: %+v, %v", name, changed, err)
		}
	}
}

func TestSceneChoiceFallsBackToTheDefault(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "u1")
	kv := &recordingKV{}
	settings := NewSettingsStore(kv, protector)
	_, first, err := settings.SaveProfile(ctx, "", Profile{Name: "Cloud", Provider: ProviderDeepgram, APIKey: "dg"}, false)
	if err != nil {
		t.Fatal(err)
	}
	config, terminal, err := settings.SaveProfile(ctx, "", Profile{Name: "Local", Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:8000/v1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	// The first profile became the default; the second does not take it over.
	if config.Device.DefaultProfileID != first.ID {
		t.Fatalf("default = %q, want %q", config.Device.DefaultProfileID, first.ID)
	}
	device := config.Device
	device.TerminalProfileID = terminal.ID
	device.ChatProfileID = "gone"
	config, err = settings.SaveOptions(ctx, "", config.Preferences, device)
	if err != nil {
		t.Fatal(err)
	}
	if config.Device.ChatProfileID != "" {
		t.Fatalf("unknown scene profile kept: %+v", config.Device)
	}
	if got := config.Resolve(SceneTerminal); got.Provider != ProviderOpenAI || got.BaseURL != terminal.BaseURL {
		t.Fatalf("terminal resolved to %+v", got)
	}
	if got := config.Resolve(SceneChat); got.Provider != ProviderDeepgram {
		t.Fatalf("chat did not fall back to the default: %+v", got)
	}
	// A deleted scene profile falls back to the default and leaves a tombstone for sync.
	config, err = settings.DeleteProfile(ctx, "", terminal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := config.Resolve(SceneTerminal); got.Provider != ProviderDeepgram || config.Device.TerminalProfileID != "" {
		t.Fatalf("terminal after delete = %+v, %+v", got, config.Device)
	}
	if kv.tombstones[terminal.ID] != SyncKindProfile {
		t.Fatalf("tombstones = %v", kv.tombstones)
	}
	// Deleting the default moves it to the remaining profile; deleting the last one leaves the browser engine.
	if config, err = settings.DeleteProfile(ctx, "", first.ID); err != nil || len(config.Profiles) != 0 || config.Resolve(SceneChat).Provider != ProviderBrowser {
		t.Fatalf("after deleting everything = %+v, %v", config, err)
	}
	if _, err := settings.DeleteProfile(ctx, "", first.ID); err == nil {
		t.Fatal("deleted a missing profile")
	}
}

func TestSaveOptionsMovesThePreferenceClockOnlyOnChange(t *testing.T) {
	ctx := context.Background()
	kv := &memoryKV{}
	settings := NewSettingsStore(kv, protector)
	// Saving the defaults on a device that never configured anything stores no preferences, so it has nothing to sync.
	config, err := settings.SaveOptions(ctx, "", DefaultPreferences(), Device{Sounds: true})
	if err != nil || config.PreferencesStored || !config.Device.Sounds {
		t.Fatalf("defaults stored as preferences: %+v, %v", config, err)
	}
	if _, found := kv.values[PreferencesKeyForUser("")]; found {
		t.Fatal("preferences row written for defaults")
	}
	prefs := config.Preferences
	prefs.Hotwords = []string{"NexTerm"}
	config, err = settings.SaveOptions(ctx, "", prefs, config.Device)
	if err != nil || !config.PreferencesStored || config.Preferences.UpdatedAt == 0 {
		t.Fatalf("changed preferences not stored: %+v, %v", config.Preferences, err)
	}
	clock := config.Preferences.UpdatedAt
	device := config.Device
	device.MaxRecordingSeconds = 30
	config, err = settings.SaveOptions(ctx, "", config.Preferences, device)
	if err != nil || config.Preferences.UpdatedAt != clock || config.Device.MaxRecordingSeconds != 30 {
		t.Fatalf("device-only save moved the preference clock: %+v, %v", config, err)
	}
	// Device options never enter the synced row.
	if raw := kv.values[PreferencesKeyForUser("")]; strings.Contains(raw, "maxRecording") || strings.Contains(raw, "sounds") || strings.Contains(raw, "silence") ||
		strings.Contains(raw, "defaultProfileId") || strings.Contains(raw, "terminalProfileId") {
		t.Fatalf("device option in preferences: %s", raw)
	}
}

func TestMigrateGivesTheSameSettingsTheSameProfileOnEveryDevice(t *testing.T) {
	ctx := context.Background()
	migrated := func(blob string) Config {
		kv := &recordingKV{memoryKV: memoryKV{values: map[string]string{SettingKeyForUser(""): blob}}}
		config, err := NewSettingsStore(kv, protector).Load(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		return config
	}
	first, second := migrated(legacyBlob), migrated(legacyBlob)
	if len(first.Profiles) != 1 || len(second.Profiles) != 1 || first.Profiles[0].ID != second.Profiles[0].ID {
		t.Fatalf("two devices migrated %+v and %+v", first.Profiles, second.Profiles)
	}
	if !first.Profiles[0].ValidSynced() {
		t.Fatalf("migrated profile cannot sync: %+v", first.Profiles[0])
	}
	// Another key in the same settings is still the same profile; another service is not.
	otherKey := migrated(strings.Replace(legacyBlob, "enc:v1:evil-ks", "enc:v1:other", 1))
	otherRegion := migrated(strings.Replace(legacyBlob, `"region":"intl"`, `"region":""`, 1))
	if otherKey.Profiles[0].ID != first.Profiles[0].ID || otherRegion.Profiles[0].ID == first.Profiles[0].ID {
		t.Fatalf("IDs: same %s, other key %s, other region %s", first.Profiles[0].ID, otherKey.Profiles[0].ID, otherRegion.Profiles[0].ID)
	}
}

func TestMigrateKeepsAProfileThatAlreadyArrivedThroughSync(t *testing.T) {
	ctx := context.Background()
	kv := &recordingKV{memoryKV: memoryKV{values: map[string]string{SettingKeyForUser(""): legacyBlob}}}
	settings := NewSettingsStore(kv, protector)
	elsewhere := &recordingKV{memoryKV: memoryKV{values: map[string]string{SettingKeyForUser(""): legacyBlob}}}
	arrived, err := NewSettingsStore(elsewhere, protector).Load(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	synced := arrived.Profiles[0]
	synced.Name = "Renamed elsewhere"
	encoded, err := EncodeProfiles([]Profile{synced})
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.SettingSet(ctx, ProfilesKeyForUser(""), encoded); err != nil {
		t.Fatal(err)
	}
	config, err := settings.Load(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Profiles) != 1 || config.Profiles[0].Name != "Renamed elsewhere" || config.Device.DefaultProfileID != synced.ID {
		t.Fatalf("after migrating next to the synced copy: %+v, default %q", config.Profiles, config.Device.DefaultProfileID)
	}
}

func TestMigrateAnUntouchedBrowserSettingMakesNoProfile(t *testing.T) {
	ctx := context.Background()
	blob := `{"provider":"browser","sounds":true,"silenceThresholdDb":-40}`
	kv := &recordingKV{memoryKV: memoryKV{values: map[string]string{SettingKeyForUser(""): blob}}}
	config, err := NewSettingsStore(kv, protector).Load(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Profiles) != 0 || config.PreferencesStored || config.Resolve(SceneChat).Provider != ProviderBrowser {
		t.Fatalf("untouched browser setting migrated to %+v", config)
	}
	// The device options it held are kept, and the migration is done.
	if !config.Device.Sounds || config.Device.SilenceThresholdDB != -40 {
		t.Fatalf("device options lost: %+v", config.Device)
	}
	if _, found, _ := kv.SettingGet(ctx, ProfilesKeyForUser("")); found {
		t.Fatal("wrote a profile list for an untouched browser setting")
	}
}

func TestMigrateRacingItselfMakesOneProfile(t *testing.T) {
	ctx := context.Background()
	kv := &recordingKV{memoryKV: memoryKV{values: map[string]string{SettingKeyForUser(""): legacyBlob}}}
	settings := NewSettingsStore(kv, protector)
	other := NewSettingsStore(kv, protector)
	errs := make(chan error, 8)
	for i := range 8 {
		store := settings
		if i%2 == 1 {
			store = other
		}
		go func() {
			_, err := store.Load(ctx, "")
			errs <- err
		}()
	}
	for range 8 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	config, err := settings.Load(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Profiles) != 1 || config.Device.DefaultProfileID != config.Profiles[0].ID {
		t.Fatalf("racing migrations left %+v, default %q", config.Profiles, config.Device.DefaultProfileID)
	}
}
