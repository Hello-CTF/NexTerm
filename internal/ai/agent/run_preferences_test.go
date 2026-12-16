package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

type datedValue struct {
	value     string
	updatedAt int64
}

// fakeRunPreferences holds the account preferences of several accounts as dated rows: an update is dated now, an
// import only fills an absent row, and a pull applies a remote row when it is newer (last writer wins).
type fakeRunPreferences struct {
	mu        sync.Mutex
	state     RunPreferenceState
	accountID string
	linkTag   string
	failWrite bool
	defaults  map[string]json.RawMessage
	accounts  map[string]map[string]datedValue
	clock     int64
	imports   int
}

func newFakeRunPreferences(accountID string) *fakeRunPreferences {
	return &fakeRunPreferences{state: RunPreferencesAvailable, accountID: accountID, accounts: map[string]map[string]datedValue{}, clock: 1_000_000}
}

func (f *fakeRunPreferences) RunPreferences(ctx context.Context) RunPreferenceView {
	f.mu.Lock()
	defer f.mu.Unlock()
	accountID := f.accountID
	if userID, ok := ipc.UserIDFromContext(ctx); ok {
		accountID = userID
	}
	if f.state != RunPreferencesAvailable || accountID == "" {
		return RunPreferenceView{State: f.state, Defaults: f.defaults, LinkTag: f.linkTag}
	}
	overrides := map[string]json.RawMessage{}
	for key, row := range f.accounts[accountID] {
		overrides[key] = json.RawMessage(row.value)
	}
	return RunPreferenceView{State: RunPreferencesAvailable, AccountID: accountID, LinkTag: f.linkTag, Defaults: f.defaults, Overrides: overrides}
}

func (f *fakeRunPreferences) rows(accountID string) map[string]datedValue {
	if f.accounts[accountID] == nil {
		f.accounts[accountID] = map[string]datedValue{}
	}
	return f.accounts[accountID]
}

func (f *fakeRunPreferences) UpdateRunPreferences(_ context.Context, accountID string, set map[string]json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWrite {
		return errors.New("account unreachable")
	}
	f.clock++
	for key, value := range set {
		f.rows(accountID)[key] = datedValue{value: string(value), updatedAt: f.clock}
	}
	return nil
}

func (f *fakeRunPreferences) ImportRunPreference(_ context.Context, accountID, key string, value json.RawMessage, updatedAt int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWrite {
		return false, errors.New("account unreachable")
	}
	if _, found := f.rows(accountID)[key]; found {
		return false, nil
	}
	f.imports++
	f.rows(accountID)[key] = datedValue{value: string(value), updatedAt: updatedAt}
	return true, nil
}

// pull applies a row from another device the way sync does: the later revision wins.
func (f *fakeRunPreferences) pull(accountID, key, value string, updatedAt int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if current, found := f.rows(accountID)[key]; found && current.updatedAt >= updatedAt {
		return
	}
	f.rows(accountID)[key] = datedValue{value: value, updatedAt: updatedAt}
}

func (f *fakeRunPreferences) override(accountID, key string) (datedValue, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, found := f.accounts[accountID][key]
	return row, found
}

func (f *fakeRunPreferences) set(change func(*fakeRunPreferences)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeRunPreferences) importCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.imports
}

func preferencesRunner(t *testing.T, preferences *fakeRunPreferences, serverMode bool) (*Runner, RunSettingsStore) {
	t.Helper()
	runner, storage := settingsRunner(t, sequenceModel(), serverMode)
	runner.config.Preferences = preferences
	return runner, storage
}

func legacyUpdatedAt(t *testing.T, ctx context.Context, storage RunSettingsStore, key string) int64 {
	t.Helper()
	updatedAt, found, err := storage.(runSettingsDater).SettingUpdatedAt(ctx, key)
	if err != nil || !found {
		t.Fatalf("legacy row %s: found=%v err=%v", key, found, err)
	}
	return updatedAt
}

// A device value from before the settings synced is copied to the first account once, dated when it was saved, so
// a later choice on another device that arrives with the next pull wins over it.
func TestRunSettingsMigrateDatedOnceAndPullWins(t *testing.T) {
	ctx := context.Background()
	preferences := newFakeRunPreferences("acct-a")
	runner, storage := preferencesRunner(t, preferences, false)
	if err := storage.SettingSet(ctx, MaxTurnsSettingKey, "12"); err != nil {
		t.Fatal(err)
	}
	if err := storage.SettingSet(ctx, RecordEvidenceSettingKey, "false"); err != nil {
		t.Fatal(err)
	}
	savedAt := legacyUpdatedAt(t, ctx, storage, MaxTurnsSettingKey)

	settings, err := runner.RunSettings(ctx)
	if err != nil || settings.MaxTurns != 12 || settings.RecordEvidence {
		t.Fatalf("settings after migration = %+v, %v", settings, err)
	}
	if row, _ := preferences.override("acct-a", MaxTurnsPreferenceKey); row.value != "12" || row.updatedAt != savedAt {
		t.Fatalf("imported step limit = %+v, want 12 dated %d", row, savedAt)
	}
	if row, _ := preferences.override("acct-a", RecordEvidencePreferenceKey); row.value != "false" {
		t.Fatalf("imported evidence switch = %+v", row)
	}

	// A choice made on another device after the device value was saved arrives with the pull and wins.
	preferences.pull("acct-a", MaxTurnsPreferenceKey, "40", savedAt+1)
	if got := runner.maxTurns(ctx); got != 40 {
		t.Fatalf("step limit after the pull = %d, want 40", got)
	}
	// The account's value is cleared (a synced reset): the device value is not copied again.
	preferences.set(func(f *fakeRunPreferences) { delete(f.accounts["acct-a"], MaxTurnsPreferenceKey) })
	if got := runner.maxTurns(ctx); got != DefaultMaxTurns {
		t.Fatalf("step limit after a synced reset = %d, want the default", got)
	}
	if imports := preferences.importCount(); imports != 2 {
		t.Fatalf("imports = %d, want 2 (each row once)", imports)
	}
}

// A device value equal to the default is never copied, so an untouched device does not outvote a choice made elsewhere.
func TestRunSettingsMigrationSkipsDefaults(t *testing.T) {
	ctx := context.Background()
	preferences := newFakeRunPreferences("acct-a")
	runner, storage := preferencesRunner(t, preferences, false)
	if err := storage.SettingSet(ctx, MaxTurnsSettingKey, "999"); err != nil {
		t.Fatal(err)
	}
	if err := storage.SettingSet(ctx, RecordEvidenceSettingKey, "true"); err != nil {
		t.Fatal(err)
	}
	runner.maxTurns(ctx)
	if imports := preferences.importCount(); imports != 0 {
		t.Fatalf("default values were copied %d times", imports)
	}
	// Another device's choice arrives later, even with an old revision.
	preferences.pull("acct-a", MaxTurnsPreferenceKey, "20", 1)
	if got := runner.maxTurns(ctx); got != 20 {
		t.Fatalf("step limit = %d, want the synced 20", got)
	}
}

// A value that already came from sync is kept.
func TestRunSettingsMigrationKeepsSyncedValue(t *testing.T) {
	ctx := context.Background()
	preferences := newFakeRunPreferences("acct-a")
	preferences.pull("acct-a", MaxTurnsPreferenceKey, "30", 5)
	runner, storage := preferencesRunner(t, preferences, false)
	if err := storage.SettingSet(ctx, MaxTurnsSettingKey, "5"); err != nil {
		t.Fatal(err)
	}
	if got := runner.maxTurns(ctx); got != 30 {
		t.Fatalf("step limit = %d, want the synced 30", got)
	}
	if preferences.importCount() != 0 {
		t.Fatal("a device value was copied over a synced one")
	}
}

// A failed copy keeps the device value in place and is tried again at the next read.
func TestRunSettingsMigrationRetriesAfterFailedCopy(t *testing.T) {
	ctx := context.Background()
	preferences := newFakeRunPreferences("acct-a")
	preferences.failWrite = true
	runner, storage := preferencesRunner(t, preferences, false)
	if err := storage.SettingSet(ctx, MaxTurnsSettingKey, "7"); err != nil {
		t.Fatal(err)
	}
	runner.maxTurns(ctx)
	if _, found := preferences.override("acct-a", MaxTurnsPreferenceKey); found {
		t.Fatal("a failed copy stored a value")
	}
	preferences.set(func(f *fakeRunPreferences) { f.failWrite = false })
	if got := runner.maxTurns(ctx); got != 7 {
		t.Fatalf("step limit after the retry = %d, want 7", got)
	}
	runner.maxTurns(ctx)
	if imports := preferences.importCount(); imports != 1 {
		t.Fatalf("imports = %d, want 1", imports)
	}
}

// Unlinking account A and linking account B does not carry A's values (or the device value A received) into B.
func TestRunSettingsAccountSwitch(t *testing.T) {
	ctx := context.Background()
	preferences := newFakeRunPreferences("acct-a")
	runner, storage := preferencesRunner(t, preferences, false)
	if err := storage.SettingSet(ctx, MaxTurnsSettingKey, "12"); err != nil {
		t.Fatal(err)
	}
	if got := runner.maxTurns(ctx); got != 12 {
		t.Fatalf("account A step limit = %d", got)
	}
	if _, err := runner.SetRunSettings(ctx, RunSettingsInput{MaxTurns: 33}); err != nil {
		t.Fatal(err)
	}

	// Unlinked: the device keeps its own value from before the sync, not account A's.
	preferences.set(func(f *fakeRunPreferences) { f.state = RunPreferencesNone; f.accountID = "" })
	if got := runner.maxTurns(ctx); got != 12 {
		t.Fatalf("step limit without an account = %d, want the device's 12", got)
	}

	preferences.set(func(f *fakeRunPreferences) { f.state = RunPreferencesAvailable; f.accountID = "acct-b" })
	if got := runner.maxTurns(ctx); got != DefaultMaxTurns {
		t.Fatalf("account B step limit = %d, want the default", got)
	}
	if _, found := preferences.override("acct-b", MaxTurnsPreferenceKey); found {
		t.Fatal("a value reached account B without being chosen there")
	}
	if row, _ := preferences.override("acct-a", MaxTurnsPreferenceKey); row.value != "33" {
		t.Fatalf("account A step limit changed to %+v", row)
	}
}

// While the linked account cannot be read (a locked vault) runs use what it last confirmed, and a save is refused
// instead of landing in a copy the account value would replace.
func TestRunSettingsUnreadableAccountUsesConfirmed(t *testing.T) {
	ctx := context.Background()
	preferences := newFakeRunPreferences("acct-a")
	preferences.linkTag = "link-a"
	runner, storage := preferencesRunner(t, preferences, false)
	off := false
	if _, err := runner.SetRunSettings(ctx, RunSettingsInput{MaxTurns: 40, RecordEvidence: &off}); err != nil {
		t.Fatal(err)
	}
	preferences.set(func(f *fakeRunPreferences) { f.state = RunPreferencesUnreadable })
	if settings := runner.resolveRunSettings(ctx); settings.MaxTurns != 40 || settings.RecordEvidence {
		t.Fatalf("settings while unreadable = %+v, want the confirmed 40 and recording off", settings)
	}
	var appErr *ipc.Error
	if _, err := runner.SetRunSettings(ctx, RunSettingsInput{MaxTurns: 5}); !errors.As(err, &appErr) || appErr.Code != ipc.CodeVaultLocked {
		t.Fatalf("save while unreadable error = %v", err)
	}
	if _, found, err := storage.SettingGet(ctx, MaxTurnsSettingKey); err != nil || found {
		t.Fatalf("a save while unreadable wrote the device row: found=%v err=%v", found, err)
	}

	// Relinked to another account while locked: account A's values do not apply.
	preferences.set(func(f *fakeRunPreferences) { f.linkTag = "link-b" })
	if settings := runner.resolveRunSettings(ctx); settings.MaxTurns != DefaultMaxTurns || !settings.RecordEvidence {
		t.Fatalf("settings for another link = %+v, want the defaults", settings)
	}
}

// On a server each account keeps its own values, an owner context (as cron and watches run with) reads its owner's,
// and an ownerless run uses the server default without borrowing any account.
func TestRunSettingsServerAccountsAndOwnerless(t *testing.T) {
	preferences := newFakeRunPreferences("")
	preferences.set(func(f *fakeRunPreferences) {
		f.defaults = map[string]json.RawMessage{MaxTurnsPreferenceKey: json.RawMessage("70")}
	})
	runner, storage := preferencesRunner(t, preferences, true)
	alice := ipc.WithUserID(context.Background(), "alice")
	bob := ipc.WithUserID(context.Background(), "bob")
	if _, err := runner.SetRunSettings(alice, RunSettingsInput{MaxTurns: 11}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.SetRunSettings(bob, RunSettingsInput{MaxTurns: 22}); err != nil {
		t.Fatal(err)
	}
	if runner.maxTurns(alice) != 11 || runner.maxTurns(bob) != 22 {
		t.Fatalf("alice %d, bob %d", runner.maxTurns(alice), runner.maxTurns(bob))
	}
	preferences.set(func(f *fakeRunPreferences) { f.state = RunPreferencesNone })
	if got := runner.maxTurns(context.Background()); got != 70 {
		t.Fatalf("ownerless run step limit = %d, want the server default 70", got)
	}
	if _, found, _ := storage.SettingGet(context.Background(), MaxTurnsSettingKey); found {
		t.Fatal("an account save wrote the instance-wide row")
	}
}

// Out-of-range synced values fall back to the server default, then the builtin one; recording stays on.
func TestRunSettingsInvalidSyncedValuesFallBack(t *testing.T) {
	ctx := ipc.WithUserID(context.Background(), "alice")
	preferences := newFakeRunPreferences("")
	runner, _ := preferencesRunner(t, preferences, true)
	for _, value := range []int{0, 1000} {
		if _, err := runner.SetRunSettings(ctx, RunSettingsInput{MaxTurns: value}); !errors.Is(err, ErrMaxTurnsRange) {
			t.Fatalf("SetRunSettings(%d) error = %v", value, err)
		}
	}
	preferences.pull("alice", MaxTurnsPreferenceKey, "5000", 1)
	preferences.pull("alice", RecordEvidencePreferenceKey, `"off"`, 1)
	preferences.set(func(f *fakeRunPreferences) {
		f.defaults = map[string]json.RawMessage{MaxTurnsPreferenceKey: json.RawMessage("50")}
	})
	if settings := runner.resolveRunSettings(ctx); settings.MaxTurns != 50 || !settings.RecordEvidence {
		t.Fatalf("invalid synced values resolved to %+v", settings)
	}
	preferences.set(func(f *fakeRunPreferences) { f.defaults = nil })
	if settings := runner.resolveRunSettings(ctx); settings.MaxTurns != DefaultMaxTurns || !settings.RecordEvidence {
		t.Fatalf("invalid synced values without a server default resolved to %+v", settings)
	}
}

// Without an account the settings stay on this installation and nothing is written to account preferences.
func TestRunSettingsWithoutAccountStayLocal(t *testing.T) {
	ctx := context.Background()
	preferences := newFakeRunPreferences("")
	preferences.state = RunPreferencesNone
	runner, storage := preferencesRunner(t, preferences, false)
	off := false
	settings, err := runner.SetRunSettings(ctx, RunSettingsInput{MaxTurns: 4, RecordEvidence: &off})
	if err != nil || settings.MaxTurns != 4 || settings.RecordEvidence {
		t.Fatalf("local settings = %+v, %v", settings, err)
	}
	if value, found, err := storage.SettingGet(ctx, MaxTurnsSettingKey); err != nil || !found || value != "4" {
		t.Fatalf("local step limit = %q, %v, %v", value, found, err)
	}
	if len(preferences.accounts) != 0 {
		t.Fatal("an installation without an account wrote account preferences")
	}
}
