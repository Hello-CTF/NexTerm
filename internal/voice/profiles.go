package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// The voice configuration of an owner lives in three settings rows:
//   - profiles: the recognition services, each with its own key (a vault envelope at rest); they sync per profile.
//   - preferences: vocabulary, cleanup and terminal behaviour shared by every profile; they sync as one object.
//   - device: which profile is the default and which one each scene uses, plus the recording levels. It never syncs.
//
// The single blob of earlier versions (SettingKeyForUser) is read once and migrated; it is left in place.

// SyncKindProfile is the sync object kind, and the tombstone kind, of a voice profile.
const SyncKindProfile = "voice_profile"

// ProfilesVersion is the version of the stored profile list; a higher one belongs to a newer build.
const ProfilesVersion = 1

const maxProfileNameRunes = 80

// Scene is where a recording is used; each scene may pick its own profile.
type Scene string

const (
	SceneDefault  Scene = ""
	SceneChat     Scene = "chat"
	SceneTerminal Scene = "terminal"
)

// Profile is one recognition service configuration. APIKey holds a vault envelope at rest.
type Profile struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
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
	// UpdatedAt is the profile's sync clock; it moves only when the content changes.
	UpdatedAt int64 `json:"updatedAt"`
	// Verified is the fingerprint of the configuration a test last succeeded with on this device. It hashes the key
	// envelope, which differs per device, so it never syncs.
	Verified string `json:"verified,omitempty"`
	// Received marks a profile that came to this device from an encrypted account, or got another service there, and that
	// nobody chose here since. No choice counts for it until then, and the mark never syncs.
	Received bool `json:"received,omitempty"`
}

// firstOwn is the profile that a device without a choice uses.
func firstOwn(profiles []Profile) (Profile, bool) {
	for _, profile := range profiles {
		if !profile.Received {
			return profile, true
		}
	}
	return Profile{}, false
}

// Preferences are the account-level voice options shared by every profile; they sync.
type Preferences struct {
	Hotwords         []string     `json:"hotwords"`
	Corrections      []Correction `json:"corrections"`
	Cleanup          CleanupMode  `json:"cleanup"`
	CleanupProfileID string       `json:"cleanupProfileId"`
	ChatStyle        Style        `json:"chatStyle"`
	TerminalStyle    Style        `json:"terminalStyle"`
	TerminalEnter    bool         `json:"terminalEnter"`
	UseContext       bool         `json:"useContext"`
	RetryAttempts    int          `json:"retryAttempts"`
	// UpdatedAt is the sync clock; it moves only when the content changes.
	UpdatedAt int64 `json:"updatedAt"`
}

// Device holds what stays on this device: the profile choices and the recording levels.
type Device struct {
	DefaultProfileID  string `json:"defaultProfileId,omitempty"`
	ChatProfileID     string `json:"chatProfileId,omitempty"`
	TerminalProfileID string `json:"terminalProfileId,omitempty"`

	SilenceThresholdDB     int  `json:"silenceThresholdDb,omitempty"`
	SilenceAutoStopSeconds *int `json:"silenceAutoStopSeconds,omitempty"`
	MaxRecordingSeconds    int  `json:"maxRecordingSeconds,omitempty"`
	EndSilenceMs           int  `json:"endSilenceMs,omitempty"`
	Sounds                 bool `json:"sounds,omitempty"`
}

// Config is the whole voice configuration of an owner.
type Config struct {
	Profiles    []Profile
	Preferences Preferences
	// PreferencesStored is false until preferences were saved or migrated; until then sync has nothing to send, so
	// a device that was never configured cannot overwrite another one's preferences.
	PreferencesStored bool
	Device            Device
}

type profilesState struct {
	Version  int       `json:"version"`
	Profiles []Profile `json:"profiles"`
}

// ProfilesKeyForUser is the settings row of an owner's profiles.
func ProfilesKeyForUser(owner string) string {
	if owner == "" {
		return "voice.profiles"
	}
	return "user.voice_profiles." + owner
}

// PreferencesKeyForUser is the settings row of an owner's synced preferences.
func PreferencesKeyForUser(owner string) string {
	if owner == "" {
		return "voice.preferences"
	}
	return "user.voice_prefs." + owner
}

// DeviceKeyForUser is the settings row of an owner's device-local options.
func DeviceKeyForUser(owner string) string {
	if owner == "" {
		return "voice.device"
	}
	return "user.voice_device." + owner
}

// writeMu serializes every read-modify-write of voice rows in this process: the settings card and the sync engine
// each hold their own SettingsStore over the same table.
var writeMu sync.Mutex

// LockWrites holds the voice write lock until the returned function is called.
func LockWrites() func() {
	writeMu.Lock()
	return writeMu.Unlock
}

// DefaultProfileName names a profile that has no name.
func DefaultProfileName(provider Provider) string {
	switch provider {
	case ProviderOpenAI:
		return "OpenAI"
	case ProviderDashScope:
		return "DashScope"
	case ProviderVolcengine:
		return "Volcengine"
	case ProviderDeepgram:
		return "Deepgram"
	case ProviderAssemblyAI:
		return "AssemblyAI"
	}
	return msg.T("Browser recognition")
}

// Normalized fixes unknown values the way Settings.Normalized does and names an unnamed profile.
func (p Profile) Normalized() Profile {
	flat := p.settings().Normalized()
	p.Provider, p.ProfileID, p.BaseURL, p.AppID = flat.Provider, flat.ProfileID, flat.BaseURL, flat.AppID
	p.Model, p.Region, p.ResourceID, p.Language = flat.Model, flat.Region, flat.ResourceID, flat.Language
	p.ID = strings.TrimSpace(p.ID)
	p.Name = strings.TrimSpace(p.Name)
	if utf8.RuneCountInString(p.Name) > maxProfileNameRunes {
		p.Name = string([]rune(p.Name)[:maxProfileNameRunes])
	}
	if p.Name == "" {
		p.Name = DefaultProfileName(p.Provider)
	}
	return p
}

// ValidSynced reports whether a profile received through sync is complete and already in normal form, so storing it
// reproduces the same payload.
func (p Profile) ValidSynced() bool {
	return ids.Valid(p.ID) && p.Provider.Valid() && p.UpdatedAt > 0 && p.Verified == "" && !p.Received && p.Normalized() == p
}

// settings is the profile's part of the effective configuration.
func (p Profile) settings() Settings {
	return Settings{
		Provider: p.Provider, ProfileID: p.ProfileID, BaseURL: p.BaseURL, APIKey: p.APIKey, AppID: p.AppID,
		Model: p.Model, Region: p.Region, ResourceID: p.ResourceID, Language: p.Language,
	}
}

// Fingerprint identifies the parts of the profile a test exercises.
func (p Profile) Fingerprint() string { return p.settings().Fingerprint() }

// IsVerified reports whether the profile is the configuration a test last succeeded with.
func (p Profile) IsVerified() bool { return p.Verified != "" && p.Verified == p.Fingerprint() }

// Masked returns the profile safe to show: the key is replaced by MaskedKey.
func (p Profile) Masked() Profile {
	if p.APIKey != "" {
		p.APIKey = MaskedKey
	}
	return p
}

func sameProfileContent(a, b Profile) bool {
	a.UpdatedAt, b.UpdatedAt, a.Verified, b.Verified, a.Received, b.Received = 0, 0, "", "", false, false
	return a == b
}

// DefaultPreferences are the preferences before the user chooses anything.
func DefaultPreferences() Preferences {
	defaults := DefaultSettings()
	return Preferences{
		Hotwords: []string{}, Corrections: []Correction{}, Cleanup: defaults.Cleanup, ChatStyle: defaults.ChatStyle,
		TerminalStyle: defaults.TerminalStyle, RetryAttempts: defaults.RetryAttempts,
	}
}

// Normalized fixes unknown values to their defaults; empty lists are empty, never nil, so the synced form is stable.
func (p Preferences) Normalized() Preferences {
	flat := Settings{
		Cleanup: p.Cleanup, CleanupProfileID: p.CleanupProfileID, ChatStyle: p.ChatStyle, TerminalStyle: p.TerminalStyle,
		RetryAttempts: p.RetryAttempts, Hotwords: p.Hotwords, Corrections: p.Corrections,
	}.Normalized()
	p.Cleanup, p.CleanupProfileID, p.ChatStyle, p.TerminalStyle = flat.Cleanup, flat.CleanupProfileID, flat.ChatStyle, flat.TerminalStyle
	p.RetryAttempts, p.Hotwords, p.Corrections = flat.RetryAttempts, flat.Hotwords, flat.Corrections
	if p.Hotwords == nil {
		p.Hotwords = []string{}
	}
	if p.Corrections == nil {
		p.Corrections = []Correction{}
	}
	return p
}

// ValidSynced reports whether preferences received through sync are already in normal form.
func (p Preferences) ValidSynced() bool {
	if p.UpdatedAt <= 0 {
		return false
	}
	normalized, err := json.Marshal(p.Normalized())
	if err != nil {
		return false
	}
	current, err := json.Marshal(p)
	return err == nil && string(normalized) == string(current)
}

func samePreferences(a, b Preferences) bool {
	a.UpdatedAt, b.UpdatedAt = 0, 0
	left, _ := json.Marshal(a.Normalized())
	right, _ := json.Marshal(b.Normalized())
	return string(left) == string(right)
}

// levelsNormalized clamps the recording levels.
func (d Device) levelsNormalized() Device {
	flat := Settings{
		SilenceThresholdDB: d.SilenceThresholdDB, SilenceAutoStopSeconds: d.SilenceAutoStopSeconds,
		MaxRecordingSeconds: d.MaxRecordingSeconds, EndSilenceMs: d.EndSilenceMs,
	}.Normalized()
	d.SilenceThresholdDB, d.SilenceAutoStopSeconds = flat.SilenceThresholdDB, flat.SilenceAutoStopSeconds
	d.MaxRecordingSeconds, d.EndSilenceMs = flat.MaxRecordingSeconds, flat.EndSilenceMs
	return d
}

// Normalized clamps the recording levels and drops profile choices that name no profile in profiles.
func (d Device) Normalized(profiles []Profile) Device {
	d = d.levelsNormalized()
	known := func(id string) string {
		id = strings.TrimSpace(id)
		if _, ok := findProfile(profiles, id); ok {
			return id
		}
		return ""
	}
	d.DefaultProfileID, d.ChatProfileID, d.TerminalProfileID = known(d.DefaultProfileID), known(d.ChatProfileID), known(d.TerminalProfileID)
	if d.DefaultProfileID == "" {
		first, _ := firstOwn(profiles)
		d.DefaultProfileID = first.ID
	}
	return d
}

func defaultDevice() Device {
	defaults := DefaultSettings()
	return Device{SilenceThresholdDB: defaults.SilenceThresholdDB, SilenceAutoStopSeconds: intPointer(defaults.AutoStopSeconds())}
}

func findProfile(profiles []Profile, id string) (Profile, bool) {
	if id == "" {
		return Profile{}, false
	}
	for _, profile := range profiles {
		if profile.ID == id {
			return profile, true
		}
	}
	return Profile{}, false
}

// DefaultProfile is the profile used where no scene choice applies: the chosen default, else the first one of this device.
func (c Config) DefaultProfile() (Profile, bool) {
	if profile, ok := findProfile(c.Profiles, c.Device.DefaultProfileID); ok && !profile.Received {
		return profile, true
	}
	return firstOwn(c.Profiles)
}

// ProfileFor is the profile a scene records with: its own choice when that profile still exists, else the default.
func (c Config) ProfileFor(scene Scene) (Profile, bool) {
	var chosen string
	switch scene {
	case SceneChat:
		chosen = c.Device.ChatProfileID
	case SceneTerminal:
		chosen = c.Device.TerminalProfileID
	}
	if profile, ok := findProfile(c.Profiles, chosen); ok && !profile.Received {
		return profile, true
	}
	return c.DefaultProfile()
}

// Resolve is the effective configuration of a recording in scene. Without any profile it is the browser's own
// recognition.
func (c Config) Resolve(scene Scene) Settings {
	settings := DefaultSettings()
	if profile, ok := c.ProfileFor(scene); ok {
		settings = profile.settings()
		settings.Verified = profile.Verified
	}
	prefs := c.Preferences
	settings.Cleanup, settings.CleanupProfileID = prefs.Cleanup, prefs.CleanupProfileID
	settings.ChatStyle, settings.TerminalStyle, settings.TerminalEnter = prefs.ChatStyle, prefs.TerminalStyle, prefs.TerminalEnter
	settings.UseContext, settings.RetryAttempts = prefs.UseContext, prefs.RetryAttempts
	settings.Hotwords, settings.Corrections = prefs.Hotwords, prefs.Corrections
	device := c.Device
	settings.SilenceThresholdDB, settings.SilenceAutoStopSeconds = device.SilenceThresholdDB, device.SilenceAutoStopSeconds
	settings.MaxRecordingSeconds, settings.EndSilenceMs, settings.Sounds = device.MaxRecordingSeconds, device.EndSilenceMs, device.Sounds
	return settings.Normalized()
}

// DecodeProfiles reads a stored profile list; a version from a newer build is refused rather than rewritten.
func DecodeProfiles(raw string) ([]Profile, error) {
	if strings.TrimSpace(raw) == "" {
		return []Profile{}, nil
	}
	var state profilesState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return nil, msg.Errorf("The voice input profiles are corrupted: %w", err)
	}
	if state.Version <= 0 || state.Version > ProfilesVersion {
		return nil, msg.Errorf("The voice input profiles have an unsupported version %d", state.Version)
	}
	if state.Profiles == nil {
		state.Profiles = []Profile{}
	}
	return state.Profiles, nil
}

// EncodeProfiles is the stored form of a profile list.
func EncodeProfiles(profiles []Profile) (string, error) {
	if profiles == nil {
		profiles = []Profile{}
	}
	encoded, err := json.Marshal(profilesState{Version: ProfilesVersion, Profiles: profiles})
	return string(encoded), err
}

// DecodePreferences reads stored preferences.
func DecodePreferences(raw string) (Preferences, error) {
	var prefs Preferences
	if err := json.Unmarshal([]byte(raw), &prefs); err != nil {
		return Preferences{}, msg.Errorf("The voice input preferences are corrupted: %w", err)
	}
	return prefs.Normalized(), nil
}

// EncodePreferences is the stored form of preferences.
func EncodePreferences(prefs Preferences) (string, error) {
	encoded, err := json.Marshal(prefs.Normalized())
	return string(encoded), err
}

// multiSetter writes several rows in one transaction.
type multiSetter interface {
	SettingSetManyDelete(ctx context.Context, values map[string]string, deleteKeys ...string) error
}

// profilesDeleter writes the profile list after a delete and records its tombstone only while the account's voice
// input sync is on, reading the switch in the same transaction.
type profilesDeleter interface {
	VoiceProfilesDeleteTx(ctx context.Context, userID, key, value, tombstoneID, kind string, deletedAt int64) error
}

// deleteUser is the account a delete is recorded for: the request's identity, or else the account the device syncs
// with; "" when there is none, so the delete stays local as for AI model profiles.
func (s *SettingsStore) deleteUser(ctx context.Context) string {
	if userID, ok := ipc.UserIDFromContext(ctx); ok {
		return userID
	}
	if s.syncUser != nil {
		if userID, ok := s.syncUser(ctx); ok {
			return userID
		}
	}
	return ""
}

// updatedAtReader reads when a row was last written.
type updatedAtReader interface {
	SettingUpdatedAt(ctx context.Context, key string) (int64, bool, error)
}

func (s *SettingsStore) setMany(ctx context.Context, values map[string]string) error {
	if writer, ok := s.settings.(multiSetter); ok {
		return writer.SettingSetManyDelete(ctx, values)
	}
	// The device row marks the migration as done, so it goes last.
	for key, value := range values {
		if key == deviceKeyOf(values) {
			continue
		}
		if err := s.settings.SettingSet(ctx, key, value); err != nil {
			return err
		}
	}
	if key := deviceKeyOf(values); key != "" {
		return s.settings.SettingSet(ctx, key, values[key])
	}
	return nil
}

func deviceKeyOf(values map[string]string) string {
	for key := range values {
		if key == "voice.device" || strings.HasPrefix(key, "user.voice_device.") {
			return key
		}
	}
	return ""
}

// Migrate turns the single settings blob of earlier versions into one default profile, the synced preferences and the
// device options. It runs once per owner: the device row marks it as done. The key envelope moves as it is, so a
// locked vault does not block it, and the old row stays readable by an older build.
func (s *SettingsStore) Migrate(ctx context.Context, owner string) error {
	if _, found, err := s.settings.SettingGet(ctx, DeviceKeyForUser(owner)); err != nil || found {
		return err
	}
	raw, found, err := s.settings.SettingGet(ctx, SettingKeyForUser(owner))
	if err != nil || !found || strings.TrimSpace(raw) == "" {
		return err
	}
	unlock := LockWrites()
	defer unlock()
	if _, found, err := s.settings.SettingGet(ctx, DeviceKeyForUser(owner)); err != nil || found {
		return err
	}
	var legacy Settings
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		return msg.Errorf("The voice input settings are corrupted: %w", err)
	}
	legacy = legacy.Normalized()
	stamp := ids.NowMS()
	if reader, ok := s.settings.(updatedAtReader); ok {
		if updatedAt, found, err := reader.SettingUpdatedAt(ctx, SettingKeyForUser(owner)); err == nil && found && updatedAt > 0 {
			stamp = updatedAt
		}
	}
	profile := Profile{
		Provider: legacy.Provider, ProfileID: legacy.ProfileID, BaseURL: legacy.BaseURL, APIKey: legacy.APIKey,
		AppID: legacy.AppID, Model: legacy.Model, Region: legacy.Region, ResourceID: legacy.ResourceID, Language: legacy.Language,
		UpdatedAt: stamp,
	}.Normalized()
	profile.ID = migratedProfileID(profile)
	if legacy.IsVerified() && profile.Fingerprint() == legacy.Verified {
		profile.Verified = legacy.Verified
	}
	device := Device{
		SilenceThresholdDB: legacy.SilenceThresholdDB, SilenceAutoStopSeconds: legacy.SilenceAutoStopSeconds,
		MaxRecordingSeconds: legacy.MaxRecordingSeconds, EndSilenceMs: legacy.EndSilenceMs, Sounds: legacy.Sounds,
	}
	values := map[string]string{}
	// A blob that only ever used the browser engine with nothing set becomes no profile: the browser engine is
	// already what a device without profiles uses, and every device would otherwise add the same empty profile.
	if !profile.isBlank() {
		profiles, err := s.loadProfiles(ctx, owner)
		if err != nil {
			return err
		}
		// The ID comes from the content, so another device migrating the same settings made the same profile;
		// when it arrived through sync first, that copy is kept.
		if _, exists := findProfile(profiles, profile.ID); !exists {
			encodedProfiles, err := EncodeProfiles(append(profiles, profile))
			if err != nil {
				return err
			}
			values[ProfilesKeyForUser(owner)] = encodedProfiles
		}
		device.DefaultProfileID = profile.ID
	}
	encodedDevice, err := json.Marshal(device)
	if err != nil {
		return err
	}
	values[DeviceKeyForUser(owner)] = string(encodedDevice)
	// Preferences that already arrived through sync are newer than anything this device kept, and untouched
	// defaults are not stored, so they never overwrite another device's choices.
	prefs := Preferences{
		Hotwords: legacy.Hotwords, Corrections: legacy.Corrections, Cleanup: legacy.Cleanup, CleanupProfileID: legacy.CleanupProfileID,
		ChatStyle: legacy.ChatStyle, TerminalStyle: legacy.TerminalStyle, TerminalEnter: legacy.TerminalEnter,
		UseContext: legacy.UseContext, RetryAttempts: legacy.RetryAttempts,
	}.Normalized()
	if _, found, err := s.settings.SettingGet(ctx, PreferencesKeyForUser(owner)); err != nil {
		return err
	} else if !found && !samePreferences(prefs, DefaultPreferences()) {
		prefs.UpdatedAt = stamp
		encodedPrefs, err := EncodePreferences(prefs)
		if err != nil {
			return err
		}
		values[PreferencesKeyForUser(owner)] = encodedPrefs
	}
	return s.setMany(ctx, values)
}

// migratedProfileID derives a migrated profile's ID from its non-secret settings, so devices that migrate the same
// old settings make one synced profile rather than one each. The key is left out: it is the same secret on each
// device but sealed in a different envelope. Profile rows and tombstones are already kept per owner.
func migratedProfileID(profile Profile) string {
	digest := sha256.Sum256([]byte(strings.Join([]string{
		"voice-profile-migrated-v1", string(profile.Provider), profile.ProfileID, profile.BaseURL, profile.AppID,
		profile.Model, profile.Region, profile.ResourceID, profile.Language,
	}, "\x00")))
	return hex.EncodeToString(digest[:13])
}

// isBlank reports whether the profile is the browser engine with nothing configured.
func (p Profile) isBlank() bool {
	return p.Provider == ProviderBrowser && p.ProfileID == "" && p.BaseURL == "" && p.APIKey == "" && p.AppID == "" &&
		p.Model == "" && p.Region == "" && p.ResourceID == "" && p.Language == ""
}

func (s *SettingsStore) loadProfiles(ctx context.Context, owner string) ([]Profile, error) {
	raw, found, err := s.settings.SettingGet(ctx, ProfilesKeyForUser(owner))
	if err != nil {
		return nil, err
	}
	if !found {
		return []Profile{}, nil
	}
	return DecodeProfiles(raw)
}

// Load returns the owner's configuration with keys still encrypted, migrating an old settings blob first.
func (s *SettingsStore) Load(ctx context.Context, owner string) (Config, error) {
	if err := s.Migrate(ctx, owner); err != nil {
		return Config{}, err
	}
	return s.read(ctx, owner)
}

func (s *SettingsStore) read(ctx context.Context, owner string) (Config, error) {
	profiles, err := s.loadProfiles(ctx, owner)
	if err != nil {
		return Config{}, err
	}
	config := Config{Profiles: profiles, Preferences: DefaultPreferences(), Device: defaultDevice()}
	raw, found, err := s.settings.SettingGet(ctx, PreferencesKeyForUser(owner))
	if err != nil {
		return Config{}, err
	}
	if found {
		prefs, err := DecodePreferences(raw)
		if err != nil {
			return Config{}, err
		}
		config.Preferences, config.PreferencesStored = prefs, true
	}
	raw, found, err = s.settings.SettingGet(ctx, DeviceKeyForUser(owner))
	if err != nil {
		return Config{}, err
	}
	if found && strings.TrimSpace(raw) != "" {
		var device Device
		if err := json.Unmarshal([]byte(raw), &device); err != nil {
			return Config{}, msg.Errorf("The voice input settings are corrupted: %w", err)
		}
		config.Device = device
	}
	// Profile choices are kept as stored: a profile missing now may still arrive through sync.
	config.Device = config.Device.levelsNormalized()
	return config, nil
}

// Resolve is the effective configuration of a recording in scene.
func (s *SettingsStore) Resolve(ctx context.Context, owner string, scene Scene) (Settings, error) {
	config, err := s.Load(ctx, owner)
	if err != nil {
		return Settings{}, err
	}
	return config.Resolve(scene), nil
}

// protectKey turns the key typed into the card into what is stored, given the profile it replaces.
func (s *SettingsStore) protectKey(ctx context.Context, next Profile, current Profile, exists bool) (string, error) {
	switch key := strings.TrimSpace(next.APIKey); {
	case key == MaskedKey && exists && next.Provider == current.Provider:
		return current.APIKey, nil
	case key == MaskedKey, key == "":
		// A key belongs to the service it was entered for; another service must not receive it.
		return "", nil
	case strings.ContainsAny(key, "\r\n"):
		return "", ipc.BadParam(msg.New("The API Key cannot contain line breaks"))
	default:
		protector := s.currentProtector()
		if protector == nil {
			return "", ipc.NewError(ipc.CodeVaultLocked, msg.T("The credential vault is unavailable, so the speech recognition key cannot be saved"))
		}
		return protector.EncryptSecret(ctx, key)
	}
}

// SaveProfile creates (empty ID) or replaces a profile. A masked key keeps the stored one, an empty key clears it,
// anything else is encrypted. verify marks the saved profile as tested; the caller checked a successful test. The
// first profile becomes the default.
func (s *SettingsStore) SaveProfile(ctx context.Context, owner string, input Profile, verify bool) (Config, Profile, error) {
	if err := s.Migrate(ctx, owner); err != nil {
		return Config{}, Profile{}, err
	}
	unlock := LockWrites()
	defer unlock()
	config, err := s.read(ctx, owner)
	if err != nil {
		return Config{}, Profile{}, err
	}
	next := input.Normalized()
	current, exists := findProfile(config.Profiles, next.ID)
	if next.ID != "" && !exists {
		return Config{}, Profile{}, ipc.NewError(ipc.CodeNotFound, msg.T("The voice input profile does not exist; it may have been deleted"))
	}
	if next.ID == "" {
		next.ID = ids.New()
	}
	if next.APIKey, err = s.protectKey(ctx, next, current, exists); err != nil {
		return Config{}, Profile{}, err
	}
	switch {
	case verify:
		next.Verified = next.Fingerprint()
	case exists && current.IsVerified() && next.Fingerprint() == current.Verified:
		next.Verified = current.Verified
	default:
		next.Verified = ""
	}
	next.UpdatedAt = ids.NowMS()
	if exists {
		if sameProfileContent(current, next) {
			next.UpdatedAt = current.UpdatedAt
		} else {
			next.UpdatedAt = max(next.UpdatedAt, current.UpdatedAt+1)
		}
	}
	profiles := append([]Profile{}, config.Profiles...)
	if exists {
		for index := range profiles {
			if profiles[index].ID == next.ID {
				profiles[index] = next
			}
		}
	} else {
		profiles = append(profiles, next)
	}
	encoded, err := EncodeProfiles(profiles)
	if err != nil {
		return Config{}, Profile{}, err
	}
	values := map[string]string{ProfilesKeyForUser(owner): encoded}
	if _, ok := findProfile(profiles, config.Device.DefaultProfileID); !ok {
		device := config.Device
		device.DefaultProfileID = next.ID
		encodedDevice, err := json.Marshal(device)
		if err != nil {
			return Config{}, Profile{}, err
		}
		values[DeviceKeyForUser(owner)] = string(encodedDevice)
	}
	if err := s.setMany(ctx, values); err != nil {
		return Config{}, Profile{}, err
	}
	config, err = s.read(ctx, owner)
	return config, next, err
}

// DeleteProfile removes a profile and records its sync tombstone in the same write, so other devices remove it too.
// Scene choices that named it fall back to the default.
func (s *SettingsStore) DeleteProfile(ctx context.Context, owner, id string) (Config, error) {
	if err := s.Migrate(ctx, owner); err != nil {
		return Config{}, err
	}
	unlock := LockWrites()
	defer unlock()
	config, err := s.read(ctx, owner)
	if err != nil {
		return Config{}, err
	}
	removed, ok := findProfile(config.Profiles, id)
	if !ok {
		return Config{}, ipc.NewError(ipc.CodeNotFound, msg.T("The voice input profile does not exist; it may have been deleted"))
	}
	profiles := make([]Profile, 0, len(config.Profiles))
	for _, profile := range config.Profiles {
		if profile.ID != id {
			profiles = append(profiles, profile)
		}
	}
	encoded, err := EncodeProfiles(profiles)
	if err != nil {
		return Config{}, err
	}
	if deleter, ok := s.settings.(profilesDeleter); ok {
		err = deleter.VoiceProfilesDeleteTx(ctx, s.deleteUser(ctx), ProfilesKeyForUser(owner), encoded, id, SyncKindProfile, max(ids.NowMS(), removed.UpdatedAt+1))
	} else {
		err = s.settings.SettingSet(ctx, ProfilesKeyForUser(owner), encoded)
	}
	if err != nil {
		return Config{}, err
	}
	encodedDevice, err := json.Marshal(config.Device.Normalized(profiles))
	if err != nil {
		return Config{}, err
	}
	if err := s.settings.SettingSet(ctx, DeviceKeyForUser(owner), string(encodedDevice)); err != nil {
		return Config{}, err
	}
	return s.read(ctx, owner)
}

// SaveOptions stores the synced preferences and the device options. Preferences are written only when they differ
// from what is stored (or, never stored, from the defaults), so saving the device options alone does not move their
// sync clock.
func (s *SettingsStore) SaveOptions(ctx context.Context, owner string, prefs Preferences, device Device) (Config, error) {
	if err := s.Migrate(ctx, owner); err != nil {
		return Config{}, err
	}
	unlock := LockWrites()
	defer unlock()
	config, err := s.read(ctx, owner)
	if err != nil {
		return Config{}, err
	}
	values := map[string]string{}
	if !samePreferences(config.Preferences, prefs) {
		prefs = prefs.Normalized()
		prefs.UpdatedAt = max(ids.NowMS(), config.Preferences.UpdatedAt+1)
		encoded, err := EncodePreferences(prefs)
		if err != nil {
			return Config{}, err
		}
		values[PreferencesKeyForUser(owner)] = encoded
	}
	device = device.Normalized(config.Profiles)
	chosen := false
	for index := range config.Profiles {
		profile := &config.Profiles[index]
		if profile.Received && slices.Contains([]string{device.DefaultProfileID, device.ChatProfileID, device.TerminalProfileID}, profile.ID) {
			profile.Received, chosen = false, true
		}
	}
	if chosen {
		encoded, err := EncodeProfiles(config.Profiles)
		if err != nil {
			return Config{}, err
		}
		values[ProfilesKeyForUser(owner)] = encoded
	}
	encodedDevice, err := json.Marshal(device)
	if err != nil {
		return Config{}, err
	}
	values[DeviceKeyForUser(owner)] = string(encodedDevice)
	if err := s.setMany(ctx, values); err != nil {
		return Config{}, err
	}
	return s.read(ctx, owner)
}
