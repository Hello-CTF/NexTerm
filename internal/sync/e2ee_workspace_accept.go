package sync

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

// The server chooses what the pages of a transfer hold, and the device seals it into the account, where every device
// trusts it. So the device accepts only what the kind it asked for can carry. The server applies the same check to what
// it offers, and what would fail counts as unavailable there.

// workspaceHarmlessPreferences are the preferences a transfer copies: a value that somebody else chose gives them
// nothing. Every other preference is a safeguard, also one that is added later: the user sets it again in the app.
var workspaceHarmlessPreferences = map[string]bool{
	"notifications.finished": true,

	"appearance.uiFontPreset":           true,
	"appearance.terminalFontSize":       true,
	"appearance.mobileTerminalFontSize": true,
	"appearance.terminalFontFamily":     true,
	"appearance.terminalTheme":          true,
	"appearance.terminalContrast":       true,
	"appearance.themeMode":              true,
	"appearance.terminalSchemeDark":     true,
	"appearance.terminalSchemeLight":    true,
	"appearance.terminalCustomSchemes":  true,
	"appearance.accent":                 true,
	"terminal.keyBar":                   true, // names of built-in keys
	"terminal.keywordHighlights":        true,
	"explorer.hiddenAssets":             true,

	// The user wrote these, like snippets and hosts, and nothing in them runs before the user chooses the entry.
	"terminal.quickCommands":    true,
	"explorer.connectTemplates": true,
	"workspace.layoutTemplates": true,

	// A transfer only adds environments, and each one makes the assistant ask more often.
	account.ProductionEnvironmentsKey: true,

	"keybinding.commandPalette":       true,
	"keybinding.quickConnect":         true,
	"keybinding.newTerminal":          true,
	"keybinding.nextWorkspace":        true,
	"keybinding.previousWorkspace":    true,
	"keybinding.nextTab":              true,
	"keybinding.previousTab":          true,
	"keybinding.focusPaneLeft":        true,
	"keybinding.focusPaneRight":       true,
	"keybinding.focusPaneUp":          true,
	"keybinding.focusPaneDown":        true,
	"keybinding.toggleSidebar":        true,
	"keybinding.toggleAiSidebar":      true,
	"keybinding.closeTab":             true,
	"keybinding.splitRight":           true,
	"keybinding.splitDown":            true,
	"keybinding.closePane":            true,
	"keybinding.switchTab":            true,
	"keybinding.restoreClosedTab":     true,
	"keybinding.terminalSearch":       true,
	"keybinding.terminalQuickSelect":  true,
	"keybinding.terminalLinks":        true,
	"keybinding.sessionSidebar":       true,
	"keybinding.reclaimTakeover":      true,
	"keybinding.openSettings":         true,
	"keybinding.focusAiInput":         true,
	"keybinding.terminalFontIncrease": true,
	"keybinding.terminalFontDecrease": true,
	"keybinding.terminalFontReset":    true,
	"keybinding.toggleZoomPane":       true,
	"keybinding.equalizeSplits":       true,
	"keybinding.showShortcuts":        true,
	"keybinding.terminalCopyMode":     true,
	"keybinding.previousPrompt":       true,
	"keybinding.nextPrompt":           true,
}

// workspaceEntryID names an entry of a list in a kind whose settings are items of their own.
func workspaceEntryID(setting, entry string) string {
	if id := setting + "#" + entry; len(id) <= 191 { // the size of the column
		return id
	}
	return fmt.Sprintf("%s#%x", setting, sha256.Sum256([]byte(entry)))
}

// workspacePreferenceOf returns the key of the account preference that carries an item of the preferences, and the
// setting it is stored in.
func workspacePreferenceOf(userID, itemID string) (key, setting string) {
	setting, _, _ = strings.Cut(itemID, "#")
	if name, ok := strings.CutPrefix(setting, account.PreferenceUserKeyPrefix(userID)); ok {
		return name, setting
	}
	switch setting {
	case "ai.production_environments.user." + userID, "ai.production_environments_shared.user." + userID:
		return account.ProductionEnvironmentsKey, setting
	case "ai.max_turns.user." + userID:
		return "ai.maxTurns", setting
	case "ai.record_evidence.user." + userID:
		return "ai.recordEvidence", setting
	}
	return "", setting
}

// workspaceSafeguard reports whether an item holds a preference that no transfer copies.
func workspaceSafeguard(userID string, item *workspaceItem) bool {
	key, _ := workspacePreferenceOf(userID, item.id)
	return item.kind.name == "preferences" && account.PreferenceKeySynced(key) && !workspaceHarmlessPreferences[key]
}

// bareShortcut reports whether a shortcut takes a key away that the user types with.
func bareShortcut(payload []byte) bool {
	preference, binding := preferenceOf(payload), ""
	return strings.HasPrefix(preference.Key, "keybinding.") && json.Unmarshal(preference.Value, &binding) == nil && binding != "" &&
		!slices.ContainsFunc([]string{"Mod+", "Primary+", "Ctrl+", "Meta+", "Alt+"}, func(modifier string) bool { return strings.Contains(binding, modifier) })
}

// unguardedVoice switches off what makes dictation run commands, changes what was said, or sends it or text of the
// terminal somewhere.
func unguardedVoice(payload []byte) ([]byte, error) {
	var preferences voicePreferencesObject
	if err := json.Unmarshal(payload, &preferences); err != nil {
		return nil, err
	}
	preferences.TerminalEnter, preferences.UseContext = false, false
	preferences.Cleanup, preferences.CleanupProfileID, preferences.Corrections = string(voice.CleanupOff), "", []voiceCorrectionObject{}
	return marshalObject(preferences)
}

// acceptWorkspacePage refuses a page as a whole when an object in it does not belong to its item.
func acceptWorkspacePage(userID string, items []E2EEWorkspacePageItem) error {
	for _, item := range items {
		if err := acceptWorkspaceObjects(userID, item.Kind, item.ID, item.Objects); err != nil {
			return e2eeFailBecause(E2EEReasonWorkspaceUnexpected, fmt.Errorf("%s: %w", item.Kind, err))
		}
	}
	return nil
}

// acceptWorkspaceObjects reports whether the objects are ones that carry the item.
func acceptWorkspaceObjects(userID, kind, itemID string, objects []E2EEWorkspaceObject) error {
	seen := map[string]bool{}
	for index, object := range objects {
		if seen[object.ID] || !slices.Contains(workspaceSyncKinds[kind], object.Kind) {
			return fmt.Errorf("an object of the kind %q", object.Kind)
		}
		seen[object.ID] = true
		payload, err := canonicalApplyPayload(ApplyObject{ID: object.ID, Kind: object.Kind, Payload: object.Payload})
		if err != nil {
			return err
		}
		// What is checked is what is copied: a name in another case or twice reads differently elsewhere.
		object.Payload, objects[index].Payload = payload, payload
		if !carriesWorkspaceItem(userID, kind, itemID, object) {
			return errors.New("an object that does not belong to its item")
		}
	}
	return nil
}

// repeatsName reports whether an object in the JSON names a field twice. Readers differ in which value they take, so
// the one that is shown could be another than the one that is used.
func repeatsName(raw []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var visit func() bool
	visit = func() bool {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		names := map[json.Token]bool{}
		for (token == json.Delim('{') || token == json.Delim('[')) && decoder.More() {
			if token == json.Delim('{') {
				name, err := decoder.Token()
				if err != nil || names[name] {
					return err == nil
				}
				names[name] = true
			}
			if visit() {
				return true
			}
		}
		if token == json.Delim('{') || token == json.Delim('[') {
			_, _ = decoder.Token()
		}
		return false
	}
	return visit()
}

func carriesWorkspaceItem(userID, kind, itemID string, object E2EEWorkspaceObject) bool {
	switch object.Kind {
	case KindSnippetSteps:
		return object.ID == store.SnippetStepsObjectID(itemID)
	case KindSkill:
		return object.ID == skills.SyncObjectID(itemID)
	case KindVoiceProfile:
		return object.ID == itemID || itemID == "user.voice."+userID // the settings of an old version hold several
	case KindVoicePreferences:
		unguarded, err := unguardedVoice(object.Payload)
		return object.ID == voicePreferencesObjectID && err == nil && sameContent(unguarded, object.Payload) &&
			(kind == "voice_profiles" && itemID == "user.voice."+userID || kind == "preferences" && itemID == "user.voice_prefs."+userID)
	case KindPreference:
		return carriesWorkspacePreference(userID, kind, itemID, object)
	}
	if object.Kind == KindAsset {
		var asset assetObject
		var options map[string]json.RawMessage
		if json.Unmarshal(object.Payload, &asset) != nil ||
			asset.OptionsJSON != "" && (json.Unmarshal([]byte(asset.OptionsJSON), &options) != nil || repeatsName([]byte(asset.OptionsJSON))) {
			return false
		}
	}
	return object.ID == itemID
}

func carriesWorkspacePreference(userID, kind, itemID string, object E2EEWorkspaceObject) bool {
	key, setting := account.ForwardRulesKey, ""
	if kind == "preferences" {
		if key, setting = workspacePreferenceOf(userID, itemID); !workspaceHarmlessPreferences[key] {
			return false
		}
	}
	var preference preferenceObject
	if json.Unmarshal(object.Payload, &preference) != nil || preference.Key != key || object.ID != account.PreferenceObjectID(key) || !account.PreferenceKeySynced(key) || repeatsName(preference.Value) {
		return false
	}
	if workspaceOrderedList(key) {
		entries, ok := orderedListEntries(key, preference.Value)
		_, err := account.NormalizePreferenceValue(key, preference.Value)
		return ok && err == nil && len(entries) == 1 && ofOrderedEntry(entries[0].id, itemID, setting)
	}
	if !account.PreferenceKeyMerged(key) {
		_, err := account.NormalizePreferenceValue(key, preference.Value)
		return err == nil && itemID == setting && !bareShortcut(object.Payload)
	}
	// A list arrives one entry at a time. An entry marked as removed would delete the one of the account.
	set, ok := account.ParseMergedPreference(key, preference.Value)
	if !ok || len(set.Items) != 1 || set.Items[0].Removed {
		return false
	}
	entry := set.Items[0].ID
	return kind == "forwards" && itemID == entry || kind == "preferences" && itemID == workspaceEntryID(setting, entry)
}
