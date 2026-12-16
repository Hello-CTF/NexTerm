package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const (
	// MaxTurnsSettingKey stores the step limit for one assistant run where no account preferences are available.
	// With an account it keeps the last value the account confirmed; before the limit became an account preference
	// it was the only copy.
	MaxTurnsSettingKey = "ai.max_turns"
	// DefaultMaxTurns applies when no valid limit is stored.
	DefaultMaxTurns = 999
	MinMaxTurns     = 1
	MaxMaxTurns     = 999
	// RecordEvidenceSettingKey stores whether each run keeps a sealed evidence
	// capture of its tool output and answer; recording is on unless turned off.
	RecordEvidenceSettingKey = "ai.record_evidence"

	// MaxTurnsPreferenceKey and RecordEvidencePreferenceKey are the account preferences (internal/account) the run
	// settings sync as.
	MaxTurnsPreferenceKey       = "ai.maxTurns"
	RecordEvidencePreferenceKey = "ai.recordEvidence"
)

var ErrMaxTurnsRange = msg.New("Maximum steps per answer must be a whole number from 1 to 999")

// RunSettingsStore is the setting table subset the run settings are kept in without an account.
type RunSettingsStore interface {
	SettingGet(context.Context, string) (string, bool, error)
	SettingSet(context.Context, string, string) error
}

// runSettingsDater reads when a setting row was last saved; the copy into the account carries that time.
type runSettingsDater interface {
	SettingUpdatedAt(context.Context, string) (int64, bool, error)
}

// RunPreferenceState tells whether the caller's account preferences can be used.
type RunPreferenceState int

const (
	// RunPreferencesNone: the caller has no account (a desktop without a sync link, an ownerless server run).
	RunPreferencesNone RunPreferenceState = iota
	// RunPreferencesAvailable: AccountID names the account and its layers are loaded.
	RunPreferencesAvailable
	// RunPreferencesUnreadable: an account is linked but cannot be read now (a locked vault).
	RunPreferencesUnreadable
)

// RunPreferenceView is the caller's account preference layers; Defaults (the server default) is also set without an account.
type RunPreferenceView struct {
	State     RunPreferenceState
	AccountID string
	// LinkTag identifies the desktop's saved sync link (empty without one, and on a server). It is readable while the
	// vault is locked, so the values confirmed for one link are never used for another.
	LinkTag   string
	Defaults  map[string]json.RawMessage
	Overrides map[string]json.RawMessage
}

// RunPreferences reaches the caller's account preferences: the server account of the request, or on the desktop the
// linked sync account.
type RunPreferences interface {
	RunPreferences(ctx context.Context) RunPreferenceView
	UpdateRunPreferences(ctx context.Context, accountID string, set map[string]json.RawMessage) error
	// ImportRunPreference stores a value carried over from before the settings synced, dated updatedAt, unless the
	// account already has one; it reports whether it stored the value.
	ImportRunPreference(ctx context.Context, accountID, key string, value json.RawMessage, updatedAt int64) (bool, error)
}

var errRunPreferencesUnreadable = msg.New("The AI run settings cannot be saved while the sync account is locked")

// RunSettings are the user's assistant run options.
type RunSettings struct {
	MaxTurns       int  `json:"maxTurns"`
	RecordEvidence bool `json:"recordEvidence"`
}

// RunSettingsInput leaves the evidence switch unchanged when it is absent.
type RunSettingsInput struct {
	MaxTurns       int   `json:"maxTurns"`
	RecordEvidence *bool `json:"recordEvidence,omitempty"`
}

// MaxTurnsSettingKeyForUser keeps each server account's limit apart; desktop and
// open access use the instance-wide key.
func MaxTurnsSettingKeyForUser(ctx context.Context) string {
	return settingKeyForUser(ctx, MaxTurnsSettingKey)
}

func settingKeyForUser(ctx context.Context, key string) string {
	if userID, ok := ipc.UserIDFromContext(ctx); ok {
		return key + ".user." + userID
	}
	return key
}

func validMaxTurns(value int) bool {
	return value >= MinMaxTurns && value <= MaxMaxTurns
}

func parseMaxTurns(raw string) (int, bool) {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || !validMaxTurns(value) {
		return 0, false
	}
	return value, true
}

// runSetting pairs an account preference with the setting row that held it before it synced (and still holds it
// without an account) and the builtin default a carried-over value must differ from.
type runSetting struct {
	preference string
	legacy     string
	fallback   string
}

func runSettingFields(ctx context.Context) []runSetting {
	return []runSetting{
		{preference: MaxTurnsPreferenceKey, legacy: MaxTurnsSettingKeyForUser(ctx), fallback: strconv.Itoa(DefaultMaxTurns)},
		{preference: RecordEvidencePreferenceKey, legacy: settingKeyForUser(ctx, RecordEvidenceSettingKey), fallback: "true"},
	}
}

// runSettingsConfirmedKey keeps the last values the account confirmed, used while the account cannot be read.
// It is separate from the rows of before the settings synced, which are never filled from an account.
func runSettingsConfirmedKey(ctx context.Context) string {
	return settingKeyForUser(ctx, "ai.run_settings.confirmed")
}

// runSettingsMigratedKey records that a row of before the settings synced was carried over (or found unneeded) for
// the first account seen, so it is never copied again: not after the account's value is cleared, not into another account.
func runSettingsMigratedKey(legacy string) string {
	return legacy + ".migrated"
}

type confirmedRunSettings struct {
	AccountID string                     `json:"accountId"`
	LinkTag   string                     `json:"linkTag,omitempty"`
	Values    map[string]json.RawMessage `json:"values"`
}

// legacyPreferenceValue turns a setting row into the account preference value, or reports it unusable.
func legacyPreferenceValue(preference, raw string) (json.RawMessage, bool) {
	switch preference {
	case MaxTurnsPreferenceKey:
		value, ok := parseMaxTurns(raw)
		return json.RawMessage(strconv.Itoa(value)), ok
	case RecordEvidencePreferenceKey:
		switch strings.TrimSpace(raw) {
		case "true":
			return json.RawMessage("true"), true
		case "false":
			return json.RawMessage("false"), true
		}
	}
	return nil, false
}

// migrateRunSettings carries the rows of before the settings synced into the first account seen, once per row. A row
// equal to the builtin default or unusable is not carried over, and neither is one whose account already has a value.
// The copy is dated when the row was last saved and never replaces a value, so a choice made later on any device,
// including one that arrives with the next pull, wins. A failed copy is tried again at the next read.
func (r *Runner) migrateRunSettings(ctx context.Context, view *RunPreferenceView) {
	for _, field := range runSettingFields(ctx) {
		marker := runSettingsMigratedKey(field.legacy)
		if _, done, err := r.config.Settings.SettingGet(ctx, marker); err != nil || done {
			continue
		}
		raw, found, err := r.config.Settings.SettingGet(ctx, field.legacy)
		if err != nil {
			continue
		}
		value, usable := legacyPreferenceValue(field.preference, raw)
		_, set := view.Overrides[field.preference]
		if found && usable && !set && string(value) != field.fallback {
			var updatedAt int64
			if dater, ok := r.config.Settings.(runSettingsDater); ok {
				updatedAt, _, _ = dater.SettingUpdatedAt(ctx, field.legacy)
			}
			if updatedAt <= 0 {
				updatedAt = 1
			}
			stored, err := r.config.Preferences.ImportRunPreference(ctx, view.AccountID, field.preference, value, updatedAt)
			if err != nil {
				slog.Warn("copy an AI run setting to the account failed; tried again later", "error", err)
				continue
			}
			if stored {
				overrides := make(map[string]json.RawMessage, len(view.Overrides)+1)
				for key, current := range view.Overrides {
					overrides[key] = current
				}
				overrides[field.preference] = value
				view.Overrides = overrides
			}
		}
		if err := r.config.Settings.SettingSet(ctx, marker, view.AccountID); err != nil {
			slog.Warn("record the AI run setting copy failed", "error", err)
		}
	}
}

// keepConfirmed stores the account's values for use while the account cannot be read.
func (r *Runner) keepConfirmed(ctx context.Context, view RunPreferenceView) {
	confirmed := confirmedRunSettings{AccountID: view.AccountID, LinkTag: view.LinkTag, Values: map[string]json.RawMessage{}}
	for _, field := range runSettingFields(ctx) {
		if value, ok := view.Overrides[field.preference]; ok {
			confirmed.Values[field.preference] = value
		}
	}
	encoded, err := json.Marshal(confirmed)
	if err != nil {
		return
	}
	key := runSettingsConfirmedKey(ctx)
	if current, found, err := r.config.Settings.SettingGet(ctx, key); err == nil && found && current == string(encoded) {
		return
	}
	if err := r.config.Settings.SettingSet(ctx, key, string(encoded)); err != nil {
		slog.Warn("keep the confirmed AI run settings failed", "error", err)
	}
}

func (r *Runner) runPreferenceView(ctx context.Context) RunPreferenceView {
	if r.config.Preferences == nil {
		return RunPreferenceView{State: RunPreferencesNone}
	}
	view := r.config.Preferences.RunPreferences(ctx)
	if view.State == RunPreferencesAvailable && r.config.Settings != nil {
		r.migrateRunSettings(ctx, &view)
		r.keepConfirmed(ctx, view)
	}
	return view
}

// applyLayers resolves the settings from preference layers, the first usable value winning.
func applyLayers(settings *RunSettings, layers ...map[string]json.RawMessage) {
	for _, layer := range layers {
		if raw, found := layer[MaxTurnsPreferenceKey]; found {
			var value int
			if json.Unmarshal(raw, &value) == nil && validMaxTurns(value) {
				settings.MaxTurns = value
				break
			}
		}
	}
	for _, layer := range layers {
		if raw, found := layer[RecordEvidencePreferenceKey]; found {
			var value bool
			if json.Unmarshal(raw, &value) == nil {
				settings.RecordEvidence = value
				break
			}
		}
	}
}

// legacyLayer reads the rows the settings are kept in without an account as a preference layer.
func (r *Runner) legacyLayer(ctx context.Context) map[string]json.RawMessage {
	layer := map[string]json.RawMessage{}
	if r.config.Settings == nil {
		return layer
	}
	for _, field := range runSettingFields(ctx) {
		raw, found, err := r.config.Settings.SettingGet(ctx, field.legacy)
		if err != nil {
			slog.Warn("read an AI run setting failed; using default", "error", err)
			continue
		}
		if !found {
			continue
		}
		if value, ok := legacyPreferenceValue(field.preference, raw); ok {
			layer[field.preference] = value
		}
	}
	return layer
}

// confirmedLayer returns the values the account last confirmed, only when they belong to the account or sync link
// the caller has now: a desktop relinked to another account while locked does not get the old account's values.
func (r *Runner) confirmedLayer(ctx context.Context, view RunPreferenceView) map[string]json.RawMessage {
	if r.config.Settings == nil {
		return nil
	}
	raw, found, err := r.config.Settings.SettingGet(ctx, runSettingsConfirmedKey(ctx))
	if err != nil || !found {
		return nil
	}
	var confirmed confirmedRunSettings
	if json.Unmarshal([]byte(raw), &confirmed) != nil {
		return nil
	}
	sameAccount := view.AccountID != "" && view.AccountID == confirmed.AccountID
	sameLink := view.LinkTag != "" && view.LinkTag == confirmed.LinkTag
	if !sameAccount && !sameLink {
		return nil
	}
	return confirmed.Values
}

// resolveRunSettings reads the run settings when a run starts or the settings are shown, so a change saved on any
// device applies to the next run without a restart. With an account: its value, the server default, the configured
// default. While the linked account cannot be read: the values it last confirmed, the device rows, the configured
// default. Without an account: the device rows, the server default, the configured default. A missing, unreadable or
// out-of-range value falls back; recording evidence stays on unless it is explicitly off.
func (r *Runner) resolveRunSettings(ctx context.Context) RunSettings {
	settings := RunSettings{MaxTurns: r.config.MaxTurns, RecordEvidence: true}
	view := r.runPreferenceView(ctx)
	switch view.State {
	case RunPreferencesAvailable:
		applyLayers(&settings, view.Overrides, view.Defaults)
	case RunPreferencesUnreadable:
		applyLayers(&settings, r.confirmedLayer(ctx, view), r.legacyLayer(ctx))
	default:
		applyLayers(&settings, r.legacyLayer(ctx), view.Defaults)
	}
	return settings
}

// recordEvidence resolves the caller's evidence switch when a run starts.
func (r *Runner) recordEvidence(ctx context.Context) bool {
	return r.resolveRunSettings(ctx).RecordEvidence
}

// maxTurns resolves the step limit when a run starts.
func (r *Runner) maxTurns(ctx context.Context) int {
	return r.resolveRunSettings(ctx).MaxTurns
}

func (r *Runner) runSettingsAccess(ctx context.Context) error {
	if r.config.Settings == nil && r.config.Preferences == nil {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("AI run settings are not configured"))
	}
	if !r.config.ServerMode {
		return nil
	}
	if _, ok := ipc.UserIDFromContext(ctx); ok || owner.OpenAccess(ctx) {
		return nil
	}
	return ipc.NewError(ipc.CodeForbidden, msg.T("The AI request has no account identity"))
}

// RunSettings returns the settings the next run of the caller will use.
func (r *Runner) RunSettings(ctx context.Context) (RunSettings, error) {
	if err := r.runSettingsAccess(ctx); err != nil {
		return RunSettings{}, err
	}
	return r.resolveRunSettings(ctx), nil
}

// SetRunSettings saves the caller's run settings after validating the step limit's range: to the account
// preferences when the caller has them, otherwise to the setting table.
func (r *Runner) SetRunSettings(ctx context.Context, input RunSettingsInput) (RunSettings, error) {
	if err := r.runSettingsAccess(ctx); err != nil {
		return RunSettings{}, err
	}
	if !validMaxTurns(input.MaxTurns) {
		return RunSettings{}, ipc.WrapError(ipc.CodeBadParam, ErrMaxTurnsRange.Error(), ErrMaxTurnsRange)
	}
	switch view := r.runPreferenceView(ctx); view.State {
	case RunPreferencesAvailable:
		set := map[string]json.RawMessage{MaxTurnsPreferenceKey: json.RawMessage(strconv.Itoa(input.MaxTurns))}
		if input.RecordEvidence != nil {
			set[RecordEvidencePreferenceKey] = json.RawMessage(strconv.FormatBool(*input.RecordEvidence))
		}
		if err := r.config.Preferences.UpdateRunPreferences(ctx, view.AccountID, set); err != nil {
			return RunSettings{}, err
		}
		return r.resolveRunSettings(ctx), nil
	case RunPreferencesUnreadable:
		// A device copy would be replaced by the account value once the account is readable again.
		return RunSettings{}, ipc.WrapError(ipc.CodeVaultLocked, errRunPreferencesUnreadable.Error(), errRunPreferencesUnreadable)
	}
	if r.config.Settings == nil {
		return RunSettings{}, ipc.NewError(ipc.CodeUnsupported, msg.T("AI run settings are not configured"))
	}
	if err := r.config.Settings.SettingSet(ctx, MaxTurnsSettingKeyForUser(ctx), strconv.Itoa(input.MaxTurns)); err != nil {
		return RunSettings{}, err
	}
	if input.RecordEvidence != nil {
		if err := r.config.Settings.SettingSet(ctx, settingKeyForUser(ctx, RecordEvidenceSettingKey), strconv.FormatBool(*input.RecordEvidence)); err != nil {
			return RunSettings{}, err
		}
	}
	return r.resolveRunSettings(ctx), nil
}
