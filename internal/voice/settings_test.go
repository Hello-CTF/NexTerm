package voice

import (
	"context"
	"encoding/json"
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
	settings, err := NewSettingsStore(&memoryKV{}, protector).Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if settings.Provider != ProviderBrowser || settings.Cleanup != CleanupAsk || settings.TerminalStyle != StylePrompt || settings.TerminalEnter {
		t.Fatalf("defaults = %+v", settings)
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
	loaded, err := NewSettingsStore(kv, protector).Load(context.Background(), "")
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
	legacy, err := NewSettingsStore(kv, protector).Load(context.Background(), "")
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
	if _, err := store.Save(context.Background(), "", Settings{Provider: ProviderOpenAI, SilenceAutoStopSeconds: intPointer(0)}); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := store.Load(context.Background(), ""); loaded.AutoStopSeconds() != 0 {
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

func TestSettingsVerifiedMarkFollowsTheTestedConfiguration(t *testing.T) {
	ctx := context.Background()
	store := NewSettingsStore(&memoryKV{}, protector)
	saved, err := store.Save(ctx, "", Settings{Provider: ProviderOpenAI, BaseURL: "https://api.groq.com/openai/v1", APIKey: "gsk-1", Verified: VerifyPending})
	if err != nil || !saved.IsVerified() {
		t.Fatalf("pending mark not stored: %+v, %v", saved, err)
	}
	// A client cannot forge the mark, and unrelated edits keep it.
	kept, err := store.Save(ctx, "", Settings{Provider: ProviderOpenAI, BaseURL: "https://api.groq.com/openai/v1", APIKey: MaskedKey, Language: "en", Verified: "forged"})
	if err != nil || !kept.IsVerified() {
		t.Fatalf("unrelated edit dropped the mark: %+v, %v", kept, err)
	}
	for name, edit := range map[string]Settings{
		"model":    {Provider: ProviderOpenAI, BaseURL: "https://api.groq.com/openai/v1", APIKey: MaskedKey, Model: "whisper-large-v3"},
		"endpoint": {Provider: ProviderOpenAI, BaseURL: "https://api.openai.com/v1", APIKey: MaskedKey},
		"key":      {Provider: ProviderOpenAI, BaseURL: "https://api.groq.com/openai/v1", APIKey: "gsk-2"},
		"source":   {Provider: ProviderOpenAI, ProfileID: "p1"},
	} {
		if _, err := store.Save(ctx, "", Settings{Provider: ProviderOpenAI, BaseURL: "https://api.groq.com/openai/v1", APIKey: "gsk-1", Verified: VerifyPending}); err != nil {
			t.Fatal(err)
		}
		changed, err := store.Save(ctx, "", edit)
		if err != nil || changed.IsVerified() || changed.Verified != "" {
			t.Errorf("%s change kept the mark: %+v, %v", name, changed, err)
		}
	}
}

func TestSettingsKeyEncryptedMaskedAndKept(t *testing.T) {
	kv := &memoryKV{}
	settings := NewSettingsStore(kv, protector)
	ctx := context.Background()
	saved, err := settings.Save(ctx, "u1", Settings{Provider: ProviderDashScope, APIKey: "sk-live"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(kv.values[SettingKeyForUser("u1")], "sk-live") {
		t.Fatal("key stored in plain text")
	}
	if saved.Masked().APIKey != MaskedKey {
		t.Fatalf("masked = %q", saved.Masked().APIKey)
	}
	if key, err := settings.Key(ctx, saved); err != nil || key != "sk-live" {
		t.Fatalf("key = %q, %v", key, err)
	}

	// Sending the mask back with other changes keeps the key.
	kept, err := settings.Save(ctx, "u1", Settings{Provider: ProviderDashScope, APIKey: MaskedKey, Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if key, _ := settings.Key(ctx, kept); key != "sk-live" || kept.Language != "en" {
		t.Fatalf("mask did not keep the key: %q %+v", key, kept)
	}
	// The mask never carries a key over to another service.
	switched, err := settings.Save(ctx, "u1", Settings{Provider: ProviderVolcengine, APIKey: MaskedKey})
	if err != nil || switched.APIKey != "" {
		t.Fatalf("key followed a provider switch: %+v, %v", switched, err)
	}
	if _, err := settings.Save(ctx, "u1", Settings{Provider: ProviderDashScope, APIKey: "sk-live"}); err != nil {
		t.Fatal(err)
	}
	// Owners do not share settings.
	if other, _ := settings.Load(ctx, "u2"); other.APIKey != "" || other.Provider != ProviderBrowser {
		t.Fatalf("u2 sees u1 settings: %+v", other)
	}
	// An empty key clears it.
	cleared, err := settings.Save(ctx, "u1", Settings{Provider: ProviderDashScope})
	if err != nil || cleared.APIKey != "" {
		t.Fatalf("cleared = %+v, %v", cleared, err)
	}
	var stored map[string]any
	_ = json.Unmarshal([]byte(kv.values[SettingKeyForUser("u1")]), &stored)
	if _, has := stored["apiKey"]; has {
		t.Fatalf("cleared key still stored: %v", stored)
	}
}

func TestSettingsRefuseKeyWithoutVault(t *testing.T) {
	settings := NewSettingsStore(&memoryKV{}, func() store.SecretProtector { return nil })
	if _, err := settings.Save(context.Background(), "", Settings{Provider: ProviderOpenAI, APIKey: "sk"}); err == nil {
		t.Fatal("stored a key without the vault")
	}
	if _, err := settings.Save(context.Background(), "", Settings{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:8000/v1"}); err != nil {
		t.Fatalf("keyless local endpoint refused: %v", err)
	}
}

func TestSettingKeyForUser(t *testing.T) {
	if SettingKeyForUser("") != "voice.settings" || SettingKeyForUser("abc") != "user.voice.abc" {
		t.Fatal("setting keys")
	}
}
