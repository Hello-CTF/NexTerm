package account

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// These merged lists are kept by the features that own them and only travel as preferences: an app that does not know
// a preference key ignores it, while it would report an unknown object kind as damaged data.
const (
	ProductionEnvironmentsKey = "ai.productionEnvironments"
	ForwardRulesKey           = "forward.rules"
)

// ForwardRulesMaxBytes holds mergeset.MaxItems rules with long names. The list never passes through a request of the
// account API, so only the sync object limit applies to it.
const ForwardRulesMaxBytes = 1 << 20

// PreferenceKeyMerged reports whether the values of the key merge entry by entry.
func PreferenceKeyMerged(key string) bool { return preferenceSpecs[key].kind == preferenceKindMerged }

// ParseMergedPreference reads the value of a merged key.
func ParseMergedPreference(key string, raw json.RawMessage) (mergeset.Set, bool) {
	spec, ok := preferenceSpecs[key]
	if !ok || spec.kind != preferenceKindMerged {
		return mergeset.Set{}, false
	}
	set, ok := mergeset.Parse(raw, spec.maxBytes, spec.item)
	return set, ok && set.Fits()
}

type settingUpdater interface {
	SettingUpdate(ctx context.Context, key string, change func(value string, updatedAt int64, found bool) (string, int64, bool, error)) error
}

// syncStateReader tells whether the account is known to hold an object.
type syncStateReader interface {
	SyncStateKnown(ctx context.Context, userID, objectID string) (bool, error)
}

func listFullError() error {
	return ipc.BadParam(msg.New("This list is full. Remove entries you no longer need."))
}

// mergeOwnEdit merges an edit made on this device into the stored list, so an edit based on an older view of the list
// does not drop what arrived since. Removing an entry sends it marked as removed.
func (p *Preferences) mergeOwnEdit(ctx context.Context, userID, key string, raw json.RawMessage) error {
	edit, ok := ParseMergedPreference(key, raw)
	if !ok {
		return invalidPreferenceValue(key)
	}
	updater, ok := p.store.(settingUpdater)
	if !ok {
		return ipc.NewError(ipc.CodeUnsupported, msg.T("Settings storage is not configured"))
	}
	synced := false
	if states, ok := p.store.(syncStateReader); ok {
		var err error
		if synced, err = states.SyncStateKnown(ctx, userID, PreferenceObjectID(key)); err != nil {
			return err
		}
	}
	return updater.SettingUpdate(ctx, preferenceUserKeyPrefix(userID)+key, func(value string, updatedAt int64, found bool) (string, int64, bool, error) {
		stored, readable := ParseMergedPreference(key, json.RawMessage(value))
		if found && !readable && synced {
			// Starting a new list here would send it over the complete one of the account.
			return "", 0, false, ipc.BadParam(msg.New("This list is damaged on this device. The next sync restores it from your account; try again then."))
		}
		merged := mergeset.Merge(stored, edit)
		if !merged.Fits() {
			return "", 0, false, listFullError()
		}
		return merged.JSON(), max(ids.NowMS(), updatedAt+1), !found || !merged.Equal(stored), nil
	})
}

// ApplyMergedPreference merges a list another device of the account sent.
func (p *Preferences) ApplyMergedPreference(ctx context.Context, userID, key string, remote mergeset.Set, revision int64) (mergeset.Outcome, error) {
	updater, ok := p.store.(settingUpdater)
	if !ok {
		return mergeset.Outcome{}, ipc.NewError(ipc.CodeUnsupported, msg.T("Settings storage is not configured"))
	}
	var outcome mergeset.Outcome
	err := updater.SettingUpdate(ctx, preferenceUserKeyPrefix(userID)+key, func(value string, updatedAt int64, _ bool) (string, int64, bool, error) {
		stored, _ := ParseMergedPreference(key, json.RawMessage(value))
		outcome = mergeset.Reconcile(stored, updatedAt, remote, revision)
		if !outcome.Set.Fits() {
			return "", 0, false, listFullError()
		}
		return outcome.Set.JSON(), outcome.Revision, outcome.Write, nil
	})
	return outcome, err
}

func normalizeHiddenAssetItem(_ string, value json.RawMessage) (json.RawMessage, bool) {
	return nil, len(value) == 0
}

func normalizeMutedSessionItem(id string, value json.RawMessage) (json.RawMessage, bool) {
	return nil, ids.ValidTerminal(id) && len(value) == 0
}

// SyncedForwardRule is what travels of a saved port-forward rule. It has no listen address, since a saved rule only
// listens on loopback, and no auto-start, which each device decides for itself.
type SyncedForwardRule struct {
	AssetID    string `json:"assetId"`
	Name       string `json:"name"`
	ListenPort int32  `json:"listenPort"`
	TargetHost string `json:"targetHost"`
	TargetPort int32  `json:"targetPort"`
	CreatedAt  int64  `json:"createdAt"`
}

func normalizeForwardRuleItem(_ string, value json.RawMessage) (json.RawMessage, bool) {
	var rule SyncedForwardRule
	if !decodeStrict(value, &rule) || rule.AssetID == "" || strings.TrimSpace(rule.TargetHost) == "" ||
		rule.ListenPort < 1 || rule.ListenPort > 65535 || rule.TargetPort < 1 || rule.TargetPort > 65535 {
		return nil, false
	}
	encoded, err := json.Marshal(rule)
	return encoded, err == nil
}

// connectTemplate mirrors src/features/explorer/connectTemplates.ts. It never holds a password or key material.
type connectTemplate struct {
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	Port           int32  `json:"port"`
	Username       string `json:"username"`
	AuthKind       string `json:"authKind"`
	KeyOrigin      string `json:"keyOrigin"`
	KeyPath        string `json:"keyPath"`
	VaultCredID    string `json:"vaultCredId"`
	JumpAssetID    string `json:"jumpAssetId"`
	ProxyCommand   string `json:"proxyCommand"`
	ForwardAgent   bool   `json:"forwardAgent"`
	AgentSocket    string `json:"agentSocket"`
	CertPath       string `json:"certPath"`
	StartupCommand string `json:"startupCommand"`
	Encoding       string `json:"encoding"`
	EnvText        string `json:"envText"`
}

const maxConnectTemplateBytes = 16 << 10

func normalizeConnectTemplateItem(_ string, value json.RawMessage) (json.RawMessage, bool) {
	var template connectTemplate
	if !decodeStrict(value, &template) || strings.TrimSpace(template.Name) == "" || utf8.RuneCountInString(template.Name) > 200 ||
		template.Kind == "" || template.Port < 0 || template.Port > 65535 || len(value) > maxConnectTemplateBytes {
		return nil, false
	}
	encoded, err := json.Marshal(template)
	return encoded, err == nil
}

func decodeStrict(raw json.RawMessage, out any) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out) == nil && !decoder.More()
}
