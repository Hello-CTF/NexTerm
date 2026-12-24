package sync

import (
	"bytes"
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/voice"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// voicePreferencesObjectID is the one object of the voice_preferences kind; object IDs are shared across kinds,
// so it is prefixed.
const voicePreferencesObjectID = "voice/preferences"

// voiceProfileObject is a voice.Profile without its device-local verified mark; apiKey is plaintext inside the
// encrypted payload and becomes a vault envelope again before it is stored.
type voiceProfileObject struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Provider   string `json:"provider"`
	ProfileID  string `json:"profileId"`
	BaseURL    string `json:"baseUrl"`
	APIKey     string `json:"apiKey"`
	AppID      string `json:"appId"`
	Model      string `json:"model"`
	Region     string `json:"region"`
	ResourceID string `json:"resourceId"`
	Language   string `json:"language"`
	UpdatedAt  int64  `json:"updatedAt"`
}

type voiceCorrectionObject struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// voicePreferencesObject carries the account-level voice options. Device options (recording levels, sounds and the
// profile chosen per scene) have no field here and never leave the device.
type voicePreferencesObject struct {
	ID               string                  `json:"id"`
	Hotwords         []string                `json:"hotwords"`
	Corrections      []voiceCorrectionObject `json:"corrections"`
	Cleanup          string                  `json:"cleanup"`
	CleanupProfileID string                  `json:"cleanupProfileId"`
	ChatStyle        string                  `json:"chatStyle"`
	TerminalStyle    string                  `json:"terminalStyle"`
	TerminalEnter    bool                    `json:"terminalEnter"`
	UseContext       bool                    `json:"useContext"`
	RetryAttempts    int                     `json:"retryAttempts"`
	UpdatedAt        int64                   `json:"updatedAt"`
}

func (p *voiceProfileObject) payloadID() string     { return p.ID }
func (p *voicePreferencesObject) payloadID() string { return p.ID }

func voiceProfilePayload(profile voice.Profile, key string) voiceProfileObject {
	return voiceProfileObject{
		ID: profile.ID, Name: profile.Name, Provider: string(profile.Provider), ProfileID: profile.ProfileID, BaseURL: profile.BaseURL,
		APIKey: key, AppID: profile.AppID, Model: profile.Model, Region: profile.Region, ResourceID: profile.ResourceID,
		Language: profile.Language, UpdatedAt: profile.UpdatedAt,
	}
}

func voiceProfileFromPayload(payload voiceProfileObject) voice.Profile {
	return voice.Profile{
		ID: payload.ID, Name: payload.Name, Provider: voice.Provider(payload.Provider), ProfileID: payload.ProfileID,
		BaseURL: payload.BaseURL, APIKey: payload.APIKey, AppID: payload.AppID, Model: payload.Model, Region: payload.Region,
		ResourceID: payload.ResourceID, Language: payload.Language, UpdatedAt: payload.UpdatedAt,
	}
}

func voicePreferencesPayload(prefs voice.Preferences) voicePreferencesObject {
	prefs = prefs.Normalized()
	payload := voicePreferencesObject{
		ID: voicePreferencesObjectID, Hotwords: append([]string{}, prefs.Hotwords...), Corrections: []voiceCorrectionObject{},
		Cleanup: string(prefs.Cleanup), CleanupProfileID: prefs.CleanupProfileID, ChatStyle: string(prefs.ChatStyle),
		TerminalStyle: string(prefs.TerminalStyle), TerminalEnter: prefs.TerminalEnter, UseContext: prefs.UseContext,
		RetryAttempts: prefs.RetryAttempts, UpdatedAt: prefs.UpdatedAt,
	}
	for _, correction := range prefs.Corrections {
		payload.Corrections = append(payload.Corrections, voiceCorrectionObject{From: correction.From, To: correction.To})
	}
	return payload
}

func voicePreferencesFromPayload(payload voicePreferencesObject) voice.Preferences {
	prefs := voice.Preferences{
		Hotwords: payload.Hotwords, Corrections: []voice.Correction{}, Cleanup: voice.CleanupMode(payload.Cleanup),
		CleanupProfileID: payload.CleanupProfileID, ChatStyle: voice.Style(payload.ChatStyle), TerminalStyle: voice.Style(payload.TerminalStyle),
		TerminalEnter: payload.TerminalEnter, UseContext: payload.UseContext, RetryAttempts: payload.RetryAttempts, UpdatedAt: payload.UpdatedAt,
	}
	if prefs.Hotwords == nil {
		prefs.Hotwords = []string{}
	}
	for _, correction := range payload.Corrections {
		prefs.Corrections = append(prefs.Corrections, voice.Correction{From: correction.From, To: correction.To})
	}
	return prefs
}

// voiceMigrate runs the voice settings migration before sync reads or writes the rows, so a blob from an older
// version becomes a profile on this device instead of being bypassed by a profile list that arrived first.
func (e *Engine) voiceMigrate(ctx context.Context, owner string) error {
	return voice.NewSettingsStore(e.store, nil).Migrate(ctx, owner)
}

func (e *Engine) voiceProfilesLoad(ctx context.Context, owner string) ([]voice.Profile, error) {
	raw, found, err := e.store.SettingGet(ctx, voice.ProfilesKeyForUser(owner))
	if err != nil || !found {
		return []voice.Profile{}, err
	}
	return voice.DecodeProfiles(raw)
}

func (e *Engine) voicePreferencesLoad(ctx context.Context, owner string) (voice.Preferences, bool, error) {
	raw, found, err := e.store.SettingGet(ctx, voice.PreferencesKeyForUser(owner))
	if err != nil || !found {
		return voice.Preferences{}, false, err
	}
	prefs, err := voice.DecodePreferences(raw)
	return prefs, err == nil, err
}

// voiceRowSave writes a voice row and clears the same-ID deletion tombstone in one transaction.
func (e *Engine) voiceRowSave(ctx context.Context, key, value, clearTombstoneID string) error {
	return e.store.GORM().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
		}).Create(&store.Setting{Key: key, Value: value, UpdatedAt: ids.NowMS()}).Error; err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		if clearTombstoneID == "" {
			return nil
		}
		tombstone := e.store.Query().SyncTombstone
		if _, err := store.QueryOn(e.store.GORM(), tx, tombstone.WithContext(ctx)).
			Where(tombstone.ID.Eq(clearTombstoneID)).
			Where(ownerConditions(ctx, tombstone.TableName())...).
			Delete(); err != nil {
			return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
		}
		return nil
	})
}

func (e *Engine) revealVoiceKey(ctx context.Context, stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	if e.vault == nil {
		return "", ipc.NewError(ipc.CodeVaultLocked, msg.T("The credential vault is unavailable, so the speech recognition key cannot be read"))
	}
	return e.vault.DecryptSecret(ctx, stored)
}

func (e *Engine) collectVoiceProfileObjects(ctx context.Context, c *localCollection) error {
	if !e.aiSharedAccess(ctx) {
		return nil
	}
	owner, err := e.aiOwnerID(ctx)
	if err != nil {
		return err
	}
	if err := e.voiceMigrate(ctx, owner); err != nil {
		c.report.warnf(msg.T("Voice input settings could not be migrated; not synced this time: %v"), err)
		return nil
	}
	profiles, err := e.voiceProfilesLoad(ctx, owner)
	if err != nil {
		c.report.warnf(msg.T("Voice input profiles are corrupted; not synced this time: %v"), err)
		return nil
	}
	for _, profile := range profiles {
		if profile.APIKey != "" && c.secretState != "" && c.secretState != CollectSecretRevealed {
			c.withheld[profile.ID] = withheldObject{name: profile.Name, updatedAt: profile.UpdatedAt, state: c.secretState}
			continue
		}
		key, err := e.revealVoiceKey(ctx, profile.APIKey)
		if err != nil {
			if c.secretState != "" {
				c.withheld[profile.ID] = withheldObject{name: profile.Name, updatedAt: profile.UpdatedAt, state: CollectSecretError}
				continue
			}
			c.report.warnf(msg.T("Failed to decrypt voice input profile %s; not synced this time: %v"), profile.ID, err)
			continue
		}
		payload, err := marshalObject(voiceProfilePayload(profile, key))
		if err != nil {
			return err
		}
		c.objects[profile.ID] = localObject{KindVoiceProfile, payload}
		if c.revealed != nil && profile.APIKey != "" {
			c.revealed[profile.ID] = true
		}
	}
	return nil
}

// collectVoicePreferencesObjects sends the preferences only once they were saved or migrated: defaults of a device
// that was never configured must not overwrite another device's choices.
func (e *Engine) collectVoicePreferencesObjects(ctx context.Context, c *localCollection) error {
	if !e.aiSharedAccess(ctx) {
		return nil
	}
	owner, err := e.aiOwnerID(ctx)
	if err != nil {
		return err
	}
	if err := e.voiceMigrate(ctx, owner); err != nil {
		return nil
	}
	prefs, found, err := e.voicePreferencesLoad(ctx, owner)
	if err != nil {
		c.report.warnf(msg.T("Voice input preferences are corrupted; not synced this time: %v"), err)
		return nil
	}
	if !found {
		return nil
	}
	payload, err := marshalObject(voicePreferencesPayload(prefs))
	if err != nil {
		return err
	}
	c.objects[voicePreferencesObjectID] = localObject{KindVoicePreferences, payload}
	return nil
}

func (e *Engine) applyVoiceProfileObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	owner, err := e.aiOwnerID(ctx)
	if err != nil {
		report.warnf(msg.T("Applying voice input profiles requires an account identity: %v"), err)
		return false, false
	}
	var payload voiceProfileObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("Voice input profile data is corrupted: %v"), err)
		return false, false
	}
	remote := voiceProfileFromPayload(payload)
	if !remote.ValidSynced() {
		report.warnf(msg.T("Voice input profile %s is not supported by this version and was skipped"), payload.ID)
		return false, false
	}
	if payload.APIKey != "" {
		if err := e.requireVault(ctx); err != nil {
			report.warnf(msg.T("Voice input profile %s requires the credential vault to be unlocked before it can be applied: %v"), payload.ID, err)
			return false, false
		}
	}
	if err := e.voiceMigrate(ctx, owner); err != nil {
		report.warnf(msg.T("Unable to read voice input profile %s: %v"), payload.ID, err)
		return false, false
	}
	unlock := voice.LockWrites()
	defer unlock()
	profiles, err := e.voiceProfilesLoad(ctx, owner)
	if err != nil {
		report.warnf(msg.T("Unable to read voice input profile %s: %v"), payload.ID, err)
		return false, false
	}
	if tombstone, found, err := e.syncTombstoneGet(ctx, payload.ID); err != nil {
		report.warnf(msg.T("Unable to check the deletion marker for voice input profile %s: %v"), payload.ID, err)
		return false, false
	} else if found && tombstone.DeletedAt >= payload.UpdatedAt {
		return false, false
	}
	index, localKey := -1, ""
	for i := range profiles {
		if profiles[i].ID == payload.ID {
			index = i
		}
	}
	if index >= 0 {
		local := profiles[index]
		localKey, err = e.revealVoiceKey(ctx, local.APIKey)
		if err != nil {
			report.warnf(msg.T("Failed to decrypt voice input profile %s locally: %v"), payload.ID, err)
			return false, false
		}
		localPayload, err := marshalObject(voiceProfilePayload(local, localKey))
		if err != nil {
			report.warnf(msg.T("Failed to encode local data for voice input profile %s: %v"), payload.ID, err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			return false, true
		}
		if !remoteWins(payload.UpdatedAt, local.UpdatedAt, plaintext, localPayload) {
			report.warnf(msg.T("The local changes to voice input profile %s are newer; the local version was kept and will sync to other devices"), payload.ID)
			return false, false
		}
	}
	if index >= 0 && remote.APIKey != "" && remote.APIKey == localKey {
		// The same key: keep this device's envelope, and with it the test result when the tested fields still match.
		remote.APIKey = profiles[index].APIKey
		if profiles[index].Verified != "" && remote.Fingerprint() == profiles[index].Verified {
			remote.Verified = profiles[index].Verified
		}
	} else if remote.APIKey != "" {
		envelope, err := e.vault.EncryptSecret(ctx, remote.APIKey)
		if err != nil {
			report.warnf(msg.T("Failed to re-encrypt voice input profile %s: %v"), payload.ID, err)
			return false, false
		}
		remote.APIKey = envelope
	}
	if index >= 0 {
		local := profiles[index]
		same := payload.APIKey == localKey && remote.Provider == local.Provider && remote.ProfileID == local.ProfileID &&
			remote.BaseURL == local.BaseURL && remote.Region == local.Region && remote.AppID == local.AppID && remote.ResourceID == local.ResourceID
		remote.Received = local.Received || !same && receivesEncrypted(ctx)
		profiles[index] = remote
	} else {
		remote.Received = receivesEncrypted(ctx)
		profiles = append(profiles, remote)
	}
	encoded, err := voice.EncodeProfiles(profiles)
	if err == nil {
		err = e.voiceRowSave(ctx, voice.ProfilesKeyForUser(owner), encoded, payload.ID)
	}
	if err != nil {
		report.warnf(msg.T("Failed to apply voice input profile %s: %v"), payload.ID, err)
		return false, false
	}
	return true, false
}

func (e *Engine) applyVoiceProfileTombstone(ctx context.Context, objectID string, deletedAt int64, report *SyncReport) (bool, bool) {
	owner, err := e.aiOwnerID(ctx)
	if err != nil {
		report.warnf(msg.T("Voice input profile deletion markers require an account identity: %v"), err)
		return false, false
	}
	if err := e.voiceMigrate(ctx, owner); err != nil {
		report.warnf(msg.T("Unable to read voice input profile %s: %v"), objectID, err)
		return false, false
	}
	unlock := voice.LockWrites()
	defer unlock()
	profiles, err := e.voiceProfilesLoad(ctx, owner)
	if err != nil {
		report.warnf(msg.T("Unable to read voice input profile %s: %v"), objectID, err)
		return false, false
	}
	kept := make([]voice.Profile, 0, len(profiles))
	removed := false
	for _, profile := range profiles {
		if profile.ID != objectID {
			kept = append(kept, profile)
			continue
		}
		if profile.UpdatedAt > deletedAt {
			return false, false
		}
		removed = true
	}
	if err := e.syncTombstonePut(ctx, objectID, KindVoiceProfile, deletedAt); err != nil {
		report.warnf(msg.T("Failed to record the deletion marker for voice input profile %s: %v"), objectID, err)
		return false, false
	}
	if removed {
		encoded, err := voice.EncodeProfiles(kept)
		if err == nil {
			err = e.voiceRowSave(ctx, voice.ProfilesKeyForUser(owner), encoded, "")
		}
		if err != nil {
			report.warnf(msg.T("Failed to apply the deletion marker for voice input profile %s: %v"), objectID, err)
			return false, false
		}
	}
	return true, false
}

func (e *Engine) applyVoicePreferencesObject(ctx context.Context, plaintext []byte, report *SyncReport) (bool, bool) {
	owner, err := e.aiOwnerID(ctx)
	if err != nil {
		report.warnf(msg.T("Applying voice input preferences requires an account identity: %v"), err)
		return false, false
	}
	var payload voicePreferencesObject
	if err := unmarshalObject(plaintext, &payload); err != nil {
		report.warnf(msg.T("Voice input preference data is corrupted: %v"), err)
		return false, false
	}
	remote := voicePreferencesFromPayload(payload)
	if payload.ID != voicePreferencesObjectID || !remote.ValidSynced() {
		report.warnf("%s", msg.T("Voice input preferences from another device are not supported by this version and were skipped"))
		return false, false
	}
	if err := e.voiceMigrate(ctx, owner); err != nil {
		report.warnf(msg.T("Unable to read voice input preferences: %v"), err)
		return false, false
	}
	unlock := voice.LockWrites()
	defer unlock()
	local, found, err := e.voicePreferencesLoad(ctx, owner)
	if err != nil {
		report.warnf(msg.T("Unable to read voice input preferences: %v"), err)
		return false, false
	}
	if found {
		localPayload, err := marshalObject(voicePreferencesPayload(local))
		if err != nil {
			report.warnf(msg.T("Unable to read voice input preferences: %v"), err)
			return false, false
		}
		if bytes.Equal(plaintext, localPayload) {
			return false, true
		}
		if !remoteWins(payload.UpdatedAt, local.UpdatedAt, plaintext, localPayload) {
			return false, false
		}
	}
	encoded, err := voice.EncodePreferences(remote)
	if err == nil {
		err = e.voiceRowSave(ctx, voice.PreferencesKeyForUser(owner), encoded, "")
	}
	if err != nil {
		report.warnf(msg.T("Failed to apply voice input preferences: %v"), err)
		return false, false
	}
	return true, false
}
