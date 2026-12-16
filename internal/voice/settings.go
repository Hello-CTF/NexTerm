package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// CleanupMode decides when a transcript is tidied by an AI model.
type CleanupMode string

const (
	CleanupOff  CleanupMode = "off"
	CleanupAuto CleanupMode = "auto"
	CleanupAsk  CleanupMode = "ask"
)

// MaskedKey stands in for a stored key in what the frontend reads; sending it back keeps the key.
const MaskedKey = "••••••••••••"

// Settings is the effective voice input configuration of one recording: a profile's service fields, the synced
// preferences and the device options flattened together (Config.Resolve). It is also the shape of the single
// settings blob earlier versions stored, which Migrate reads once. APIKey holds a vault envelope.
type Settings struct {
	Provider Provider `json:"provider"`
	// ProfileID reuses an AI model profile's endpoint, key and proxy instead of a key of its own.
	ProfileID  string `json:"profileId,omitempty"`
	BaseURL    string `json:"baseUrl,omitempty"`
	APIKey     string `json:"apiKey,omitempty"`
	AppID      string `json:"appId,omitempty"`
	Model      string `json:"model,omitempty"`
	Region     string `json:"region,omitempty"`
	ResourceID string `json:"resourceId,omitempty"`
	Language   string `json:"language,omitempty"`

	Cleanup          CleanupMode `json:"cleanup"`
	CleanupProfileID string      `json:"cleanupProfileId,omitempty"`
	ChatStyle        Style       `json:"chatStyle"`
	TerminalStyle    Style       `json:"terminalStyle"`
	// TerminalEnter presses Enter after a transcript is inserted into a terminal. Off by default: nothing spoken
	// runs until the user presses Enter.
	TerminalEnter bool `json:"terminalEnter"`

	// RetryAttempts is how many times a one-shot upload is tried in total when it times out, cannot connect or the
	// service answers 429 or 5xx.
	RetryAttempts int `json:"retryAttempts,omitempty"`

	// SilenceThresholdDB is the RMS level in dBFS above which captured audio counts as sound. A recording that never
	// rises above it is not sent for transcription.
	SilenceThresholdDB int `json:"silenceThresholdDb,omitempty"`
	// SilenceAutoStopSeconds ends a recording after this long without sound; 0 turns it off. It is a pointer so a
	// value stored before the setting existed (absent) is told apart from an explicit 0.
	SilenceAutoStopSeconds *int `json:"silenceAutoStopSeconds,omitempty"`
	// MaxRecordingSeconds caps one recording below the provider's own limit; 0 uses the provider's limit.
	MaxRecordingSeconds int `json:"maxRecordingSeconds,omitempty"`
	// EndSilenceMs is how long a pause ends an utterance for streaming providers that detect it; 0 uses the default.
	EndSilenceMs int `json:"endSilenceMs,omitempty"`
	// Sounds plays short tones when a recording starts, stops or is cancelled.
	Sounds bool `json:"sounds,omitempty"`
	// Hotwords are terms the recognizer and the cleanup model should spell exactly so.
	Hotwords []string `json:"hotwords,omitempty"`
	// Corrections replace recurring misrecognitions in every final transcript.
	Corrections []Correction `json:"corrections,omitempty"`
	// UseContext sends recent terminal output or conversation text to the speech provider and the cleanup model.
	// Off by default: it shares more than the recording itself.
	UseContext bool `json:"useContext,omitempty"`

	// Verified is the fingerprint of the configuration a test from the settings card last succeeded with. It stops
	// matching, and the configuration reads as unverified, once the service, endpoint, model, key source or key change.
	Verified string `json:"verified,omitempty"`
}

// VerifyPending asks Save to mark the saved configuration as verified; the caller checked a successful test.
const VerifyPending = "pending"

// Fingerprint identifies the parts of the configuration a test exercises. The key enters as its stored envelope, so
// a newly entered key changes it without the key itself being hashed.
func (s Settings) Fingerprint() string {
	sum := sha256.New()
	for _, part := range []string{string(s.Provider), s.ProfileID, s.BaseURL, s.Model, s.Region, s.ResourceID, s.AppID, s.APIKey} {
		sum.Write([]byte(part))
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// IsVerified reports whether the configuration is the one a test last succeeded with.
func (s Settings) IsVerified() bool {
	return s.Verified != "" && s.Verified == s.Fingerprint()
}

const (
	DefaultRetryAttempts          = 3
	MaxRetryAttempts              = 5
	DefaultSilenceThresholdDB     = -50
	MinSilenceThresholdDB         = -70
	MaxSilenceThresholdDB         = -20
	DefaultEndSilenceMs           = 800
	MinEndSilenceMs               = 300
	MaxEndSilenceMs               = 5000
	DefaultSilenceAutoStopSeconds = 6
	MaxSilenceAutoStopSeconds     = 60
)

// AutoStopSeconds is the effective silence auto-stop, 0 when off.
func (s Settings) AutoStopSeconds() int {
	if s.SilenceAutoStopSeconds == nil {
		return DefaultSilenceAutoStopSeconds
	}
	return max(0, min(MaxSilenceAutoStopSeconds, *s.SilenceAutoStopSeconds))
}

// DefaultSettings is the configuration before the user chooses anything: the browser's own recognition where it
// exists, cleanup on request.
func DefaultSettings() Settings {
	return Settings{
		Provider: ProviderBrowser, Cleanup: CleanupAsk, ChatStyle: StylePrompt, TerminalStyle: StylePrompt,
		RetryAttempts: DefaultRetryAttempts, SilenceThresholdDB: DefaultSilenceThresholdDB,
		SilenceAutoStopSeconds: intPointer(DefaultSilenceAutoStopSeconds),
	}
}

func intPointer(value int) *int { return &value }

// clampInt keeps value within [low, high]; zero, the value of a setting stored before it existed, means fallback.
func clampInt(value, fallback, low, high int) int {
	if value == 0 {
		return fallback
	}
	return max(low, min(high, value))
}

// Normalized fixes unknown values to their defaults.
func (s Settings) Normalized() Settings {
	defaults := DefaultSettings()
	if !s.Provider.Valid() {
		s.Provider = defaults.Provider
	}
	s.ProfileID = strings.TrimSpace(s.ProfileID)
	s.BaseURL = strings.TrimSpace(s.BaseURL)
	s.AppID = strings.TrimSpace(s.AppID)
	s.Model = strings.TrimSpace(s.Model)
	s.ResourceID = strings.TrimSpace(s.ResourceID)
	if s.Region != DashScopeRegionIntl {
		s.Region = ""
	}
	if s.Language = strings.TrimSpace(s.Language); s.Language != "" && normalizeLanguage(s.Language) == "" {
		s.Language = ""
	}
	switch s.Cleanup {
	case CleanupOff, CleanupAuto, CleanupAsk:
	default:
		s.Cleanup = defaults.Cleanup
	}
	s.CleanupProfileID = strings.TrimSpace(s.CleanupProfileID)
	// The chat composer has no use for a shell command.
	if s.ChatStyle != StylePlain {
		s.ChatStyle = StylePrompt
	}
	if !s.TerminalStyle.Valid() {
		s.TerminalStyle = StylePrompt
	}
	s.RetryAttempts = clampInt(s.RetryAttempts, defaults.RetryAttempts, 1, MaxRetryAttempts)
	s.SilenceThresholdDB = clampInt(s.SilenceThresholdDB, defaults.SilenceThresholdDB, MinSilenceThresholdDB, MaxSilenceThresholdDB)
	s.SilenceAutoStopSeconds = intPointer(s.AutoStopSeconds())
	s.MaxRecordingSeconds = max(0, min(MaxRecordingSeconds, s.MaxRecordingSeconds))
	s.EndSilenceMs = clampInt(s.EndSilenceMs, DefaultEndSilenceMs, MinEndSilenceMs, MaxEndSilenceMs)
	s.Hotwords = NormalizeHotwords(s.Hotwords)
	s.Corrections = NormalizeCorrections(s.Corrections)
	return s
}

// SettingKeyForUser is the settings row of the single blob earlier versions stored; the shared desktop owner is "".
func SettingKeyForUser(owner string) string {
	if owner == "" {
		return "voice.settings"
	}
	return "user.voice." + owner
}

// SettingsStore reads and writes the voice configuration (profiles.go).
type SettingsStore struct {
	settings  KV
	protector func() store.SecretProtector
	// syncUser names the account whose voice input sync switch decides whether a delete leaves a tombstone,
	// when the request itself carries no identity (the desktop's linked account).
	syncUser func(context.Context) (string, bool)
}

// WithSyncUser sets how a request without an identity finds the account it syncs with.
func (s *SettingsStore) WithSyncUser(resolve func(context.Context) (string, bool)) *SettingsStore {
	s.syncUser = resolve
	return s
}

// KV is the settings table.
type KV interface {
	SettingGet(ctx context.Context, key string) (string, bool, error)
	SettingSet(ctx context.Context, key, value string) error
}

// NewSettingsStore keeps keys encrypted with the vault protector, read on every use because the vault can be set up
// after start. Without a protector no key is stored.
func NewSettingsStore(settings KV, protector func() store.SecretProtector) *SettingsStore {
	return &SettingsStore{settings: settings, protector: protector}
}

// Key decrypts the stored key.
func (s *SettingsStore) Key(ctx context.Context, settings Settings) (string, error) {
	if settings.APIKey == "" {
		return "", nil
	}
	protector := s.currentProtector()
	if protector == nil || !strings.HasPrefix(settings.APIKey, store.SecretEnvelopePrefix) {
		return "", ipc.NewError(ipc.CodeVaultLocked, msg.T("The credential vault is unavailable, so the speech recognition key cannot be read"))
	}
	return protector.DecryptSecret(ctx, settings.APIKey)
}

func (s *SettingsStore) currentProtector() store.SecretProtector {
	if s.protector == nil {
		return nil
	}
	return s.protector()
}

// Masked returns settings safe to show: the key is replaced by MaskedKey.
func (s Settings) Masked() Settings {
	if s.APIKey != "" {
		s.APIKey = MaskedKey
	}
	return s
}
