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

// RunPreferences reads and writes the caller's account preferences: the server account of the request, or on the
// desktop the linked sync account. ok is false when the caller has no account preferences (a desktop without a sync
// account, open access); the run settings then stay in the setting table.
type RunPreferences interface {
	RunPreferences(ctx context.Context) (defaults, overrides map[string]json.RawMessage, ok bool)
	UpdateRunPreferences(ctx context.Context, set map[string]json.RawMessage) error
}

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

// runSetting pairs an account preference with the setting row that held it before.
type runSetting struct {
	preference string
	legacy     string
}

func runSettingFields(ctx context.Context) []runSetting {
	return []runSetting{
		{preference: MaxTurnsPreferenceKey, legacy: MaxTurnsSettingKeyForUser(ctx)},
		{preference: RecordEvidencePreferenceKey, legacy: settingKeyForUser(ctx, RecordEvidenceSettingKey)},
	}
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

// settingRowValue turns an account preference value into the setting row form, or reports it unusable.
func settingRowValue(preference string, raw json.RawMessage) (string, bool) {
	switch preference {
	case MaxTurnsPreferenceKey:
		var value int
		if json.Unmarshal(raw, &value) == nil && validMaxTurns(value) {
			return strconv.Itoa(value), true
		}
	case RecordEvidencePreferenceKey:
		var value bool
		if json.Unmarshal(raw, &value) == nil {
			return strconv.FormatBool(value), true
		}
	}
	return "", false
}

// accountRunPreferences returns the caller's account preference layers. A value the setting table holds is copied
// into the account only while the account has no value of its own, so a value that came from another device is never
// replaced; a failed copy keeps the device value in use and is tried again at the next read. Afterwards the row
// follows the account value, so the last value the account confirmed still applies while the account cannot be read
// (a locked vault, a desktop whose sync link was removed).
func (r *Runner) accountRunPreferences(ctx context.Context) (defaults, overrides map[string]json.RawMessage, ok bool) {
	if r.config.Preferences == nil {
		return nil, nil, false
	}
	defaults, overrides, ok = r.config.Preferences.RunPreferences(ctx)
	if !ok || r.config.Settings == nil {
		return defaults, overrides, ok
	}
	fields := runSettingFields(ctx)
	rows := make(map[string]string, len(fields))
	imported := map[string]json.RawMessage{}
	for _, field := range fields {
		raw, found, err := r.config.Settings.SettingGet(ctx, field.legacy)
		if err != nil || !found {
			continue
		}
		rows[field.legacy] = raw
		if _, set := overrides[field.preference]; set {
			continue
		}
		if value, usable := legacyPreferenceValue(field.preference, raw); usable {
			imported[field.preference] = value
		}
	}
	if len(imported) > 0 {
		merged := make(map[string]json.RawMessage, len(overrides)+len(imported))
		for key, value := range overrides {
			merged[key] = value
		}
		for key, value := range imported {
			merged[key] = value
		}
		overrides = merged
		if err := r.config.Preferences.UpdateRunPreferences(ctx, imported); err != nil {
			slog.Warn("copy AI run settings to the account failed; kept on this device", "error", err)
			return defaults, overrides, true
		}
	}
	for _, field := range fields {
		value, usable := settingRowValue(field.preference, overrides[field.preference])
		if !usable {
			continue
		}
		if current, found := rows[field.legacy]; found && strings.TrimSpace(current) == value {
			continue
		}
		if err := r.config.Settings.SettingSet(ctx, field.legacy, value); err != nil {
			slog.Warn("keep the device copy of an AI run setting failed", "error", err)
		}
	}
	return defaults, overrides, true
}

// resolveRunSettings reads the run settings when a run starts or the settings are shown, so a change saved on any
// device applies to the next run without a restart. With an account the order is the account value, the server
// default, then the configured default; without one the setting table, then the configured default. A missing,
// unreadable or out-of-range value falls back; recording evidence stays on unless it is explicitly off.
func (r *Runner) resolveRunSettings(ctx context.Context) RunSettings {
	settings := RunSettings{MaxTurns: r.config.MaxTurns, RecordEvidence: true}
	if defaults, overrides, ok := r.accountRunPreferences(ctx); ok {
		for _, layer := range []map[string]json.RawMessage{overrides, defaults} {
			if raw, found := layer[MaxTurnsPreferenceKey]; found {
				var value int
				if json.Unmarshal(raw, &value) == nil && validMaxTurns(value) {
					settings.MaxTurns = value
					break
				}
			}
		}
		for _, layer := range []map[string]json.RawMessage{overrides, defaults} {
			if raw, found := layer[RecordEvidencePreferenceKey]; found {
				var value bool
				if json.Unmarshal(raw, &value) == nil {
					settings.RecordEvidence = value
					break
				}
			}
		}
		return settings
	}
	if r.config.Settings == nil {
		return settings
	}
	raw, found, err := r.config.Settings.SettingGet(ctx, MaxTurnsSettingKeyForUser(ctx))
	if err != nil {
		slog.Warn("read AI step limit failed; using default", "error", err)
	} else if found {
		if value, ok := parseMaxTurns(raw); ok {
			settings.MaxTurns = value
		}
	}
	raw, found, err = r.config.Settings.SettingGet(ctx, settingKeyForUser(ctx, RecordEvidenceSettingKey))
	if err != nil {
		slog.Warn("read AI evidence setting failed; recording stays on", "error", err)
	} else if found && strings.TrimSpace(raw) == "false" {
		settings.RecordEvidence = false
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
	if _, _, ok := r.accountRunPreferences(ctx); ok {
		set := map[string]json.RawMessage{MaxTurnsPreferenceKey: json.RawMessage(strconv.Itoa(input.MaxTurns))}
		if input.RecordEvidence != nil {
			set[RecordEvidencePreferenceKey] = json.RawMessage(strconv.FormatBool(*input.RecordEvidence))
		}
		if err := r.config.Preferences.UpdateRunPreferences(ctx, set); err != nil {
			return RunSettings{}, err
		}
		return r.resolveRunSettings(ctx), nil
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
