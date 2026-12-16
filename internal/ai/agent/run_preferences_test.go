package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// fakeRunPreferences stands for the account preferences of one caller; available=false is a caller without an account.
type fakeRunPreferences struct {
	mu        sync.Mutex
	available bool
	failWrite bool
	defaults  map[string]json.RawMessage
	overrides map[string]json.RawMessage
	writes    []map[string]json.RawMessage
}

func (f *fakeRunPreferences) RunPreferences(context.Context) (map[string]json.RawMessage, map[string]json.RawMessage, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.available {
		return nil, nil, false
	}
	overrides := make(map[string]json.RawMessage, len(f.overrides))
	for key, value := range f.overrides {
		overrides[key] = value
	}
	return f.defaults, overrides, true
}

func (f *fakeRunPreferences) UpdateRunPreferences(_ context.Context, set map[string]json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWrite {
		return errors.New("account unreachable")
	}
	f.writes = append(f.writes, set)
	if f.overrides == nil {
		f.overrides = map[string]json.RawMessage{}
	}
	for key, value := range set {
		f.overrides[key] = value
	}
	return nil
}

func (f *fakeRunPreferences) override(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.overrides[key])
}

func (f *fakeRunPreferences) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

func preferencesRunner(t *testing.T, preferences *fakeRunPreferences, serverMode bool) (*Runner, RunSettingsStore) {
	t.Helper()
	runner, storage := settingsRunner(t, sequenceModel(), serverMode)
	runner.config.Preferences = preferences
	return runner, storage
}

func requireSetting(t *testing.T, ctx context.Context, storage RunSettingsStore, key, want string) {
	t.Helper()
	if value, found, err := storage.SettingGet(ctx, key); err != nil || !found || value != want {
		t.Fatalf("setting %s = %q, found=%v, err=%v; want %q", key, value, found, err, want)
	}
}

// A device value saved before the settings synced is copied to an account that has none, exactly once; afterwards the
// device copy follows the account, so a later change on another device is not overwritten by it.
func TestRunSettingsMigrateDeviceValueOnce(t *testing.T) {
	ctx := context.Background()
	preferences := &fakeRunPreferences{available: true}
	runner, storage := preferencesRunner(t, preferences, false)
	if err := storage.SettingSet(ctx, MaxTurnsSettingKey, "12"); err != nil {
		t.Fatal(err)
	}
	if err := storage.SettingSet(ctx, RecordEvidenceSettingKey, "false"); err != nil {
		t.Fatal(err)
	}

	settings, err := runner.RunSettings(ctx)
	if err != nil || settings.MaxTurns != 12 || settings.RecordEvidence {
		t.Fatalf("settings after migration = %+v, %v", settings, err)
	}
	if got := preferences.override(MaxTurnsPreferenceKey); got != "12" {
		t.Fatalf("account step limit = %q, want 12", got)
	}
	if got := preferences.override(RecordEvidencePreferenceKey); got != "false" {
		t.Fatalf("account evidence switch = %q, want false", got)
	}
	requireSetting(t, ctx, storage, MaxTurnsSettingKey, "12")
	requireSetting(t, ctx, storage, RecordEvidenceSettingKey, "false")

	// Another device changes the value; reading again does not copy anything back.
	if err := preferences.UpdateRunPreferences(ctx, map[string]json.RawMessage{MaxTurnsPreferenceKey: json.RawMessage("40")}); err != nil {
		t.Fatal(err)
	}
	writes := preferences.writeCount()
	if got := runner.maxTurns(ctx); got != 40 {
		t.Fatalf("step limit after a synced change = %d, want 40", got)
	}
	if preferences.writeCount() != writes {
		t.Fatal("a later read wrote to the account again")
	}
	requireSetting(t, ctx, storage, MaxTurnsSettingKey, "40")

	// While the account cannot be read (a locked vault, a removed sync link) the last confirmed values apply,
	// not the defaults.
	preferences.mu.Lock()
	preferences.available = false
	preferences.mu.Unlock()
	if settings := runner.resolveRunSettings(ctx); settings.MaxTurns != 40 || settings.RecordEvidence {
		t.Fatalf("settings without a readable account = %+v, want the confirmed 40 and recording off", settings)
	}
}

// A value that already came from sync is kept: the device value does not replace it and follows it instead.
func TestRunSettingsMigrationKeepsSyncedValue(t *testing.T) {
	ctx := context.Background()
	preferences := &fakeRunPreferences{available: true, overrides: map[string]json.RawMessage{MaxTurnsPreferenceKey: json.RawMessage("30")}}
	runner, storage := preferencesRunner(t, preferences, false)
	if err := storage.SettingSet(ctx, MaxTurnsSettingKey, "5"); err != nil {
		t.Fatal(err)
	}

	if got := runner.maxTurns(ctx); got != 30 {
		t.Fatalf("step limit = %d, want the synced 30", got)
	}
	if got := preferences.override(MaxTurnsPreferenceKey); got != "30" {
		t.Fatalf("synced value was replaced with %q", got)
	}
	if preferences.writeCount() != 0 {
		t.Fatalf("migration wrote %d times over a synced value", preferences.writeCount())
	}
	requireSetting(t, ctx, storage, MaxTurnsSettingKey, "30")
}

// A failed copy keeps the device value in use and in place, and the next read tries again.
func TestRunSettingsMigrationRetriesAfterFailedCopy(t *testing.T) {
	ctx := context.Background()
	preferences := &fakeRunPreferences{available: true, failWrite: true}
	runner, storage := preferencesRunner(t, preferences, false)
	if err := storage.SettingSet(ctx, MaxTurnsSettingKey, "7"); err != nil {
		t.Fatal(err)
	}
	if got := runner.maxTurns(ctx); got != 7 {
		t.Fatalf("step limit during a failed copy = %d, want 7", got)
	}
	if value, found, err := storage.SettingGet(ctx, MaxTurnsSettingKey); err != nil || !found || value != "7" {
		t.Fatalf("device value after a failed copy = %q, %v, %v", value, found, err)
	}
	preferences.mu.Lock()
	preferences.failWrite = false
	preferences.mu.Unlock()
	if got := runner.maxTurns(ctx); got != 7 || preferences.override(MaxTurnsPreferenceKey) != "7" {
		t.Fatalf("retry: limit %d, account %q", got, preferences.override(MaxTurnsPreferenceKey))
	}
	if writes := preferences.writeCount(); writes != 1 {
		t.Fatalf("account writes after the retry = %d, want 1", writes)
	}
	runner.maxTurns(ctx)
	if writes := preferences.writeCount(); writes != 1 {
		t.Fatalf("a read after the copy wrote to the account again (%d writes)", writes)
	}
}

// With an account the settings are saved to it and read back from it; the range is still enforced.
func TestRunSettingsSaveToAccount(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "alice")
	preferences := &fakeRunPreferences{available: true}
	runner, storage := preferencesRunner(t, preferences, true)

	off := false
	settings, err := runner.SetRunSettings(ctx, RunSettingsInput{MaxTurns: 9, RecordEvidence: &off})
	if err != nil || settings.MaxTurns != 9 || settings.RecordEvidence {
		t.Fatalf("saved settings = %+v, %v", settings, err)
	}
	if preferences.override(MaxTurnsPreferenceKey) != "9" || preferences.override(RecordEvidencePreferenceKey) != "false" {
		t.Fatalf("account values = %q, %q", preferences.override(MaxTurnsPreferenceKey), preferences.override(RecordEvidencePreferenceKey))
	}
	requireSetting(t, ctx, storage, MaxTurnsSettingKeyForUser(ctx), "9")

	for _, value := range []int{0, 1000} {
		if _, err := runner.SetRunSettings(ctx, RunSettingsInput{MaxTurns: value}); !errors.Is(err, ErrMaxTurnsRange) {
			t.Fatalf("SetRunSettings(%d) error = %v", value, err)
		}
	}
	if preferences.override(MaxTurnsPreferenceKey) != "9" {
		t.Fatalf("a rejected value reached the account: %q", preferences.override(MaxTurnsPreferenceKey))
	}

	// An out-of-range synced value (from an older or broken client) falls back to the server default, then the builtin one.
	preferences.mu.Lock()
	preferences.overrides[MaxTurnsPreferenceKey] = json.RawMessage("5000")
	preferences.overrides[RecordEvidencePreferenceKey] = json.RawMessage(`"off"`)
	preferences.defaults = map[string]json.RawMessage{MaxTurnsPreferenceKey: json.RawMessage("50")}
	preferences.mu.Unlock()
	if settings := runner.resolveRunSettings(ctx); settings.MaxTurns != 50 || !settings.RecordEvidence {
		t.Fatalf("invalid synced values resolved to %+v", settings)
	}
	preferences.mu.Lock()
	preferences.defaults = nil
	preferences.mu.Unlock()
	if settings := runner.resolveRunSettings(ctx); settings.MaxTurns != DefaultMaxTurns || !settings.RecordEvidence {
		t.Fatalf("invalid synced values without a server default resolved to %+v", settings)
	}
}

// Without an account the settings stay on this installation and nothing is written to account preferences.
func TestRunSettingsWithoutAccountStayLocal(t *testing.T) {
	ctx := context.Background()
	preferences := &fakeRunPreferences{available: false}
	runner, storage := preferencesRunner(t, preferences, false)
	off := false
	settings, err := runner.SetRunSettings(ctx, RunSettingsInput{MaxTurns: 4, RecordEvidence: &off})
	if err != nil || settings.MaxTurns != 4 || settings.RecordEvidence {
		t.Fatalf("local settings = %+v, %v", settings, err)
	}
	if value, found, err := storage.SettingGet(ctx, MaxTurnsSettingKey); err != nil || !found || value != "4" {
		t.Fatalf("local step limit = %q, %v, %v", value, found, err)
	}
	if preferences.writeCount() != 0 {
		t.Fatalf("an installation without an account wrote %d account preferences", preferences.writeCount())
	}
}
