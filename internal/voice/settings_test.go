package voice

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/store"
)

type memoryKV struct {
	mu     sync.Mutex
	values map[string]string
}

func (m *memoryKV) SettingGet(_ context.Context, key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.values[key]
	return value, ok, nil
}

func (m *memoryKV) SettingSet(_ context.Context, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[string]string{}
	}
	m.values[key] = value
	return nil
}

type reverseProtector struct{}

func reverse(text string) string {
	runes := []rune(text)
	for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
		runes[i], runes[j] = runes[j], runes[i]
	}
	return string(runes)
}

func (reverseProtector) EncryptSecret(_ context.Context, plaintext string) (string, error) {
	return store.SecretEnvelopePrefix + reverse(plaintext), nil
}

func (reverseProtector) DecryptSecret(_ context.Context, envelope string) (string, error) {
	if !strings.HasPrefix(envelope, store.SecretEnvelopePrefix) {
		return "", errors.New("not an envelope")
	}
	return reverse(strings.TrimPrefix(envelope, store.SecretEnvelopePrefix)), nil
}

func protector() store.SecretProtector { return reverseProtector{} }

func TestSettingsDefaults(t *testing.T) {
	config, err := NewSettingsStore(&memoryKV{}, protector).Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	settings := config.Resolve(SceneDefault)
	if len(config.Profiles) != 0 || config.PreferencesStored || settings.Provider != ProviderBrowser || settings.Cleanup != CleanupAsk ||
		settings.TerminalStyle != StylePrompt || settings.TerminalEnter {
		t.Fatalf("defaults = %+v, %+v", config, settings)
	}
	normalized := Settings{Provider: "nope", Cleanup: "always", ChatStyle: StyleCommand, TerminalStyle: "x", Region: "eu", Language: "zh-CN"}.Normalized()
	if normalized.Provider != ProviderBrowser || normalized.Cleanup != CleanupAsk || normalized.ChatStyle != StylePrompt ||
		normalized.TerminalStyle != StylePrompt || normalized.Region != "" || normalized.Language != "zh-CN" {
		t.Fatalf("normalized = %+v", normalized)
	}
}

func TestSettingsRetryAttemptsDefaultAndClamp(t *testing.T) {
	if got := DefaultSettings().RetryAttempts; got != 3 {
		t.Fatalf("default retry attempts = %d", got)
	}
	// A value stored before the setting existed is zero and loads as the default.
	kv := &memoryKV{values: map[string]string{SettingKeyForUser(""): `{"provider":"openai","cleanup":"off"}`}}
	loaded, err := NewSettingsStore(kv, protector).Resolve(context.Background(), "", SceneDefault)
	if err != nil || loaded.RetryAttempts != DefaultRetryAttempts {
		t.Fatalf("legacy settings = %+v, %v", loaded, err)
	}
	for input, want := range map[int]int{0: 3, 1: 1, 4: 4, 5: 5, 9: 5, -2: 1} {
		if got := (Settings{RetryAttempts: input}).Normalized().RetryAttempts; got != want {
			t.Errorf("RetryAttempts %d normalized to %d, want %d", input, got, want)
		}
	}
}

func TestSettingsSilenceDefaultsAndClamp(t *testing.T) {
	defaults := DefaultSettings()
	if defaults.SilenceThresholdDB != -50 || defaults.AutoStopSeconds() != 6 {
		t.Fatalf("defaults = %d dB, %d s", defaults.SilenceThresholdDB, defaults.AutoStopSeconds())
	}
	kv := &memoryKV{values: map[string]string{SettingKeyForUser(""): `{"provider":"openai"}`}}
	legacy, err := NewSettingsStore(kv, protector).Resolve(context.Background(), "", SceneDefault)
	if err != nil || legacy.SilenceThresholdDB != -50 || legacy.AutoStopSeconds() != 6 {
		t.Fatalf("legacy = %+v, %v", legacy, err)
	}
	for input, want := range map[int]int{0: -50, -90: -70, -10: -20, -42: -42} {
		if got := (Settings{SilenceThresholdDB: input}).Normalized().SilenceThresholdDB; got != want {
			t.Errorf("threshold %d normalized to %d, want %d", input, got, want)
		}
	}
	for input, want := range map[int]int{0: 0, -1: 0, 15: 15, 600: 60} {
		if got := (Settings{SilenceAutoStopSeconds: intPointer(input)}).Normalized().AutoStopSeconds(); got != want {
			t.Errorf("auto-stop %d normalized to %d, want %d", input, got, want)
		}
	}
	// An explicit 0 (off) survives a save and a load.
	store := NewSettingsStore(&memoryKV{}, protector)
	if _, err := store.SaveOptions(context.Background(), "", DefaultPreferences(), Device{SilenceAutoStopSeconds: intPointer(0)}); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := store.Resolve(context.Background(), "", SceneDefault); loaded.AutoStopSeconds() != 0 {
		t.Fatalf("off auto-stop loaded as %d", loaded.AutoStopSeconds())
	}
}

func TestSettingsMaxRecordingClamp(t *testing.T) {
	if DefaultSettings().MaxRecordingSeconds != 0 {
		t.Fatal("default cap is not the provider limit")
	}
	for input, want := range map[int]int{0: 0, -5: 0, 45: 45, 99999: 3600} {
		if got := (Settings{MaxRecordingSeconds: input}).Normalized().MaxRecordingSeconds; got != want {
			t.Errorf("cap %d normalized to %d, want %d", input, got, want)
		}
	}
}

func TestSettingsEndSilenceDefaultAndClamp(t *testing.T) {
	if DefaultSettings().Normalized().EndSilenceMs != 800 {
		t.Fatal("default pause is not 800 ms")
	}
	for input, want := range map[int]int{0: 800, -1: 300, 100: 300, 300: 300, 1500: 1500, 5000: 5000, 9000: 5000} {
		if got := (Settings{EndSilenceMs: input}).Normalized().EndSilenceMs; got != want {
			t.Errorf("pause %d normalized to %d, want %d", input, got, want)
		}
	}
}

func TestSettingKeyForUser(t *testing.T) {
	if SettingKeyForUser("") != "voice.settings" || SettingKeyForUser("abc") != "user.voice.abc" {
		t.Fatal("setting keys")
	}
	for _, key := range []string{ProfilesKeyForUser("abc"), PreferencesKeyForUser("abc"), DeviceKeyForUser("abc")} {
		if !strings.HasSuffix(key, ".abc") || strings.HasPrefix(key, "voice.") {
			t.Fatalf("per-account key %q", key)
		}
	}
	if ProfilesKeyForUser("") == SettingKeyForUser("") || PreferencesKeyForUser("") == DeviceKeyForUser("") {
		t.Fatal("rows overlap")
	}
}

func TestSettingsRefuseKeyWithoutVault(t *testing.T) {
	settings := NewSettingsStore(&memoryKV{}, func() store.SecretProtector { return nil })
	if _, _, err := settings.SaveProfile(context.Background(), "", Profile{Provider: ProviderOpenAI, APIKey: "sk"}, false); err == nil {
		t.Fatal("stored a key without the vault")
	}
	if _, _, err := settings.SaveProfile(context.Background(), "", Profile{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:8000/v1"}, false); err != nil {
		t.Fatalf("keyless local endpoint refused: %v", err)
	}
}
