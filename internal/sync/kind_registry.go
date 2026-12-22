package sync

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

// optInID names one per-user sync opt-in switch. optInNone marks kinds that always sync.
type optInID int

const (
	optInNone optInID = iota
	optInKnownHost
	optInAIProfile
	optInAIPermission
	optInAIGrant
	optInPreferences
	optInStateRule
	optInSkill
	optInMemory
	optInCron
	optInVoice
	optInCount
)

// optInSpec binds an opt-in switch to its per-user storage and its fields in the IPC view.
type optInSpec struct {
	id optInID
	// name is the switch's field in the IPC view.
	name  string
	get   func(*store.Store, context.Context, string) (bool, error)
	set   func(*store.Store, context.Context, string, bool) error
	view  func(*KindOptIn) *bool
	patch func(KindOptInPatch) *bool
}

// optInSpecs is ordered: the order defines load/set order, the cursor opt-in key, and the compare token,
// so new switches must be appended.
var optInSpecs = []optInSpec{
	{
		id: optInKnownHost, name: "knownHost", get: (*store.Store).KnownHostSyncOptIn, set: (*store.Store).SetKnownHostSyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.KnownHost }, patch: func(p KindOptInPatch) *bool { return p.KnownHost },
	},
	{
		id: optInAIProfile, name: "aiProfile", get: (*store.Store).AIProfileSyncOptIn, set: (*store.Store).SetAIProfileSyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.AIProfile }, patch: func(p KindOptInPatch) *bool { return p.AIProfile },
	},
	{
		id: optInAIPermission, name: "aiPermission", get: (*store.Store).AIPermissionSyncOptIn, set: (*store.Store).SetAIPermissionSyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.AIPermission }, patch: func(p KindOptInPatch) *bool { return p.AIPermission },
	},
	{
		id: optInAIGrant, name: "aiGrant", get: (*store.Store).AIGrantSyncOptIn, set: (*store.Store).SetAIGrantSyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.AIGrant }, patch: func(p KindOptInPatch) *bool { return p.AIGrant },
	},
	{
		id: optInPreferences, name: "preferences", get: (*store.Store).PreferencesSyncOptIn, set: (*store.Store).SetPreferencesSyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.Preferences }, patch: func(p KindOptInPatch) *bool { return p.Preferences },
	},
	{
		id: optInStateRule, name: "stateRules", get: (*store.Store).StateRuleSyncOptIn, set: (*store.Store).SetStateRuleSyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.StateRules }, patch: func(p KindOptInPatch) *bool { return p.StateRules },
	},
	{
		id: optInSkill, name: "skills", get: (*store.Store).SkillSyncOptIn, set: (*store.Store).SetSkillSyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.Skills }, patch: func(p KindOptInPatch) *bool { return p.Skills },
	},
	{
		id: optInMemory, name: "memory", get: (*store.Store).MemorySyncOptIn, set: (*store.Store).SetMemorySyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.Memory }, patch: func(p KindOptInPatch) *bool { return p.Memory },
	},
	{
		id: optInCron, name: "cron", get: (*store.Store).CronSyncOptIn, set: (*store.Store).SetCronSyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.Cron }, patch: func(p KindOptInPatch) *bool { return p.Cron },
	},
	{
		id: optInVoice, name: "voice", get: (*store.Store).VoiceSyncOptIn, set: (*store.Store).SetVoiceSyncOptIn,
		view: func(v *KindOptIn) *bool { return &v.Voice }, patch: func(p KindOptInPatch) *bool { return p.Voice },
	},
}

// revisionSource selects the payload field that carries an object's LWW revision.
type revisionSource int

const (
	revisionUpdated revisionSource = iota // updatedAt, or a later deletedAt
	revisionAdded                         // addedAt
	revisionEnded                         // endedAt
	revisionDeleted                       // deletedAt only
)

// localCollection is the shared state for one collectLocalObjects pass.
type localCollection struct {
	objects map[string]localObject
	report  *SyncReport
	optIn   kindOptIn
	userID  string
	// secretState is empty for the engine, which reads secrets itself; for a browser collect it is the reveal
	// state, and objects whose secret is not revealed go to withheld instead of objects.
	secretState string
	withheld    map[string]withheldObject
	// revealed marks the collected objects whose payload carries a revealed secret.
	revealed map[string]bool
}

// withheldObject is an object a browser collect left out because its secret was not revealed.
type withheldObject struct {
	name      string
	updatedAt int64
	state     string
}

// kindSpec describes everything kind-specific about one sync object kind in the Go engine. Adding a kind means
// adding one spec here; browser mode collects through the per-kind IPC in collect.go (or, with browserCollect,
// the generic CommandCollectKindObjects) and the frontend push, so a new kind also needs frontend support.
type kindSpec struct {
	kind string
	// rank orders kinds by dependency for push and plaintext apply.
	rank int
	// optIn gates collection and remote apply of the kind and of tombstones targeting it.
	optIn optInID
	// aiOwner kinds (and tombstones targeting them) require an AI owner identity before a batch writes.
	aiOwner bool
	// strictID requires a store ID; otherwise any valid sync object ID is accepted.
	strictID bool
	// idInPayload requires the decoded payload's ID to equal the object ID.
	idInPayload bool
	revision    revisionSource
	// newPayload returns the strict decode target for a plaintext payload.
	newPayload func(objectID string) (any, error)
	// displayName names the object in compare results; "" falls back to the object ID. nil uses the payload name.
	displayName func(objectID string, plaintext []byte) string
	// validateApply returns a warning that rejects a browser-applied canonical payload before it writes.
	validateApply func(e *Engine, ctx context.Context, canonical []byte) string
	apply         func(e *Engine, ctx context.Context, objectID string, plaintext []byte, report *SyncReport, userID string) (bool, bool)
	// applyTombstone is nil when the kind cannot be a tombstone target.
	applyTombstone func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, userID string) (bool, bool)
	// collect adds the kind's local objects; specs run in registry order, and later specs win on ID collisions.
	// Tombstones have no collect hook: collectLocalObjects always collects them after every other kind.
	collect func(e *Engine, ctx context.Context, c *localCollection) error
	// collectNeedsUser skips collection without a session user.
	collectNeedsUser bool
	// serverGated kinds (and tombstones targeting them) are applied for a browser only while the
	// account's switch is on; the browser filters every optional kind itself.
	serverGated bool
	// holdsSecrets kinds carry a plaintext secret in their payload: a browser collect checks the account's switch
	// and reveals the secret only on request with the vault unlocked.
	holdsSecrets bool
	// sources names what holds the kind's local copy; a write to one of them wakes a sync round (local_changes.go).
	sources []changeSource
	// browserCollect lets the browser collect the kind's payloads through CommandCollectKindObjects
	// instead of a kind-specific collect command.
	browserCollect bool
}

// syncKinds is the kind registry in collection order. It is assigned in init because spec functions refer back to the registry.
var (
	syncKinds   []kindSpec
	syncKindMap map[string]*kindSpec
	// objectKinds is the validated decryption attempt order, copied from decryptOrder.
	objectKinds []string
	// aiOwnerKinds lists the kinds whose objects and tombstones require an AI owner identity.
	aiOwnerKinds []string
	// unknownKindRank orders kinds this build does not know after every registered kind.
	unknownKindRank int
)

// decryptOrder is the fixed decryption attempt order; AAD binds kind, so a wrong kind can never decrypt.
// It must list every registered kind exactly once.
var decryptOrder = []string{KindGroup, KindAsset, KindCredential, KindSnippet, KindSnippetSteps, KindTombstone, KindTranscript, KindKnownHost, KindAIProfile, KindAIPermission, KindAIGrant, KindPreference,
	KindStateRule, KindSkill, KindMemory, KindCron, KindVoiceProfile, KindVoicePreferences}

func init() {
	syncKinds = []kindSpec{
		{
			kind: KindGroup, rank: 0, strictID: true, idInPayload: true,
			sources:       []changeSource{{table: "asset_group"}},
			newPayload:    newPayload[groupObject],
			validateApply: (*Engine).validateGroupApply,
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyGroupObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyGroupTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect: (*Engine).collectGroupObjects,
		},
		{
			kind: KindCredential, rank: 1, strictID: true, idInPayload: true,
			sources:    []changeSource{{table: "credential"}, {table: "credential_tombstone"}},
			newPayload: newPayload[credentialObject],
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyCredentialObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyCredentialTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect: (*Engine).collectCredentialObjects,
		},
		{
			kind: KindSnippet, rank: 2, strictID: true, idInPayload: true,
			sources:    []changeSource{{table: "snippet"}},
			newPayload: newPayload[snippetObject],
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applySnippetObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applySnippetTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect: (*Engine).collectSnippetObjects,
		},
		{
			// Steps of a multi-step snippet. It has no opt-in of its own: it syncs wherever snippets do.
			kind: KindSnippetSteps, rank: 16, strictID: true, idInPayload: true,
			sources:       []changeSource{{table: "snippet"}},
			newPayload:    newPayload[snippetStepsObject],
			displayName:   snippetStepsDisplayName,
			validateApply: (*Engine).validateSnippetStepsApply,
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applySnippetStepsObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applySnippetStepsTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect:        (*Engine).collectSnippetStepsObjects,
			browserCollect: true,
		},
		{
			kind: KindAsset, rank: 3, strictID: true, idInPayload: true,
			sources:    []changeSource{{table: "asset"}},
			newPayload: newPayload[assetObject],
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyAssetObject(ctx, plaintext, report)
			},
			collect: (*Engine).collectAssetObjects,
		},
		{
			kind: KindTranscript, rank: 15, strictID: true, idInPayload: true, revision: revisionEnded,
			sources:     []changeSource{{table: "transcript", columns: []string{"sync_opt_in", "ended_at"}}},
			newPayload:  newPayload[transcriptObject],
			displayName: transcriptDisplayName,
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyTranscriptObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyTranscriptTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect: (*Engine).collectTranscriptObjects,
		},
		{
			kind: KindKnownHost, rank: 4, optIn: optInKnownHost, strictID: true, idInPayload: true, revision: revisionAdded,
			sources:     []changeSource{{table: "known_host"}},
			newPayload:  newPayload[knownHostObject],
			displayName: knownHostDisplayName,
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyKnownHostObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyKnownHostTombstone(ctx, objectID, tombstone, report)
			},
			collect: (*Engine).collectKnownHostObjects,
		},
		{
			kind: KindAIProfile, rank: 5, optIn: optInAIProfile, aiOwner: true, strictID: true, idInPayload: true,
			sources:    []changeSource{{setting: store.AIProfilesSettingKey}},
			newPayload: newPayload[aiProfileObject],
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyAIProfileObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyAIProfileTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect: (*Engine).collectAIProfileObjects,
		},
		{
			kind: KindAIPermission, rank: 6, optIn: optInAIPermission, aiOwner: true, idInPayload: true,
			sources:     []changeSource{{setting: guard.PermissionSettingKey}},
			newPayload:  newPayload[aiPermissionObject],
			displayName: func(string, []byte) string { return msg.T("Global AI permissions") },
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyAIPermissionObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyAIPermissionTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect: func(e *Engine, ctx context.Context, c *localCollection) error {
				return e.collectAIPermission(ctx, c.objects)
			},
			collectNeedsUser: true,
		},
		{
			kind: KindAIGrant, rank: 7, optIn: optInAIGrant, aiOwner: true, idInPayload: true,
			sources:     []changeSource{{setting: guard.DeviceGrantsSettingKey}, {setting: guard.GrantRulesSettingKey}, {setting: guard.DevicePermissionSettingKey}},
			newPayload:  newAIGrantPayload,
			displayName: aiGrantDisplayName,
			apply: func(e *Engine, ctx context.Context, objectID string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyAIGrantObject(ctx, objectID, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyAIGrantTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect: func(e *Engine, ctx context.Context, c *localCollection) error {
				return e.collectAIGrantObjects(ctx, c.objects)
			},
			collectNeedsUser: true,
		},
		{
			kind: KindPreference, rank: 8, optIn: optInPreferences, idInPayload: true,
			sources:     []changeSource{{setting: "prefs.user."}, {setting: guard.ProductionEnvironmentsSettingKey}, {table: "forward_rule"}},
			newPayload:  newPayload[preferenceObject],
			displayName: preferenceDisplayName,
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, userID string) (bool, bool) {
				return e.applyPreferenceObject(ctx, plaintext, report, userID)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, userID string) (bool, bool) {
				return e.applyPreferenceTombstone(ctx, objectID, tombstone.DeletedAt, report, userID)
			},
			collect: func(e *Engine, ctx context.Context, c *localCollection) error {
				return e.collectPreferences(ctx, c.userID, c.objects, c.report)
			},
			collectNeedsUser: true,
		},
		{
			kind: KindStateRule, rank: 9, optIn: optInStateRule, strictID: true, idInPayload: true,
			sources:    []changeSource{{table: "state_rule"}},
			newPayload: newPayload[stateRuleObject],
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyStateRuleObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyStateRuleTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect:        (*Engine).collectStateRuleObjects,
			browserCollect: true,
		},
		{
			kind: KindSkill, rank: 11, optIn: optInSkill, aiOwner: true, idInPayload: true,
			sources:    []changeSource{{setting: skills.SettingKey}},
			newPayload: newPayload[skillObject],
			apply: func(e *Engine, ctx context.Context, objectID string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applySkillObject(ctx, objectID, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applySkillTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect:        (*Engine).collectSkillObjects,
			browserCollect: true,
		},
		{
			kind: KindMemory, rank: 12, optIn: optInMemory, aiOwner: true, idInPayload: true, serverGated: true,
			sources:     []changeSource{{table: "memory_entry"}},
			newPayload:  newPayload[memoryObject],
			displayName: memoryDisplayName,
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyMemoryObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyMemoryTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect:        (*Engine).collectMemoryObjects,
			browserCollect: true,
		},
		{
			kind: KindCron, rank: 13, optIn: optInCron, aiOwner: true, idInPayload: true, serverGated: true,
			sources:    []changeSource{{table: "cron_job"}},
			newPayload: newPayload[cronObject],
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyCronObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyCronTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect:        (*Engine).collectCronObjects,
			browserCollect: true,
		},
		{
			// Voice input profiles carry their own key, encrypted like an AI model profile's.
			kind: KindVoiceProfile, rank: 17, optIn: optInVoice, aiOwner: true, serverGated: true, strictID: true, idInPayload: true,
			sources:    []changeSource{{setting: voice.ProfilesKeyForUser("")}, {setting: "user.voice_profiles."}},
			newPayload: newPayload[voiceProfileObject],
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyVoiceProfileObject(ctx, plaintext, report)
			},
			applyTombstone: func(e *Engine, ctx context.Context, objectID string, tombstone tombstoneObject, report *SyncReport, _ string) (bool, bool) {
				return e.applyVoiceProfileTombstone(ctx, objectID, tombstone.DeletedAt, report)
			},
			collect:        (*Engine).collectVoiceProfileObjects,
			holdsSecrets:   true,
			browserCollect: true,
		},
		{
			// The account-level voice options, one object; device options never enter it.
			kind: KindVoicePreferences, rank: 18, optIn: optInVoice, aiOwner: true, serverGated: true, idInPayload: true,
			sources:     []changeSource{{setting: voice.PreferencesKeyForUser("")}, {setting: "user.voice_prefs."}},
			newPayload:  newPayload[voicePreferencesObject],
			displayName: func(string, []byte) string { return msg.T("Voice input preferences") },
			apply: func(e *Engine, ctx context.Context, _ string, plaintext []byte, report *SyncReport, _ string) (bool, bool) {
				return e.applyVoicePreferencesObject(ctx, plaintext, report)
			},
			collect:        (*Engine).collectVoicePreferencesObjects,
			browserCollect: true,
		},
		{
			kind: KindTombstone, rank: 14, revision: revisionDeleted,
			sources:     []changeSource{{table: "sync_tombstone"}},
			newPayload:  newPayload[tombstoneObject],
			displayName: func(objectID string, _ []byte) string { return objectID },
			apply: func(e *Engine, ctx context.Context, objectID string, plaintext []byte, report *SyncReport, userID string) (bool, bool) {
				return e.applyTombstoneObject(ctx, objectID, plaintext, report, userID)
			},
		},
	}
	validateKindRegistry()
}

func validateKindRegistry() {
	optInDeclared := make(map[optInID]bool, len(optInSpecs))
	for _, spec := range optInSpecs {
		if spec.id <= optInNone || spec.id >= optInCount || optInDeclared[spec.id] {
			panic("invalid or duplicate sync opt-in spec")
		}
		optInDeclared[spec.id] = true
	}
	syncKindMap = make(map[string]*kindSpec, len(syncKinds))
	ranks := make(map[int]string, len(syncKinds))
	aiOwnerKinds = nil
	unknownKindRank = 0
	for index := range syncKinds {
		spec := &syncKinds[index]
		if _, exists := syncKindMap[spec.kind]; exists {
			panic("duplicate sync kind " + spec.kind)
		}
		if other, exists := ranks[spec.rank]; exists {
			panic("sync kinds " + other + " and " + spec.kind + " share a rank")
		}
		if spec.newPayload == nil || spec.apply == nil {
			panic("incomplete sync kind " + spec.kind)
		}
		if len(spec.sources) == 0 {
			panic("sync kind " + spec.kind + " names no local source, so a change would wait for the next period")
		}
		if (spec.kind == KindTombstone) != (spec.collect == nil) {
			panic("sync kind " + spec.kind + ": only tombstones are collected outside the registry loop")
		}
		if spec.optIn != optInNone && !optInDeclared[spec.optIn] {
			panic("sync kind " + spec.kind + " uses an undeclared opt-in")
		}
		syncKindMap[spec.kind] = spec
		ranks[spec.rank] = spec.kind
		unknownKindRank = max(unknownKindRank, spec.rank+1)
		if spec.aiOwner {
			aiOwnerKinds = append(aiOwnerKinds, spec.kind)
		}
	}
	if _, ok := syncKindMap[KindTombstone]; !ok {
		panic("sync kind registry lacks tombstones")
	}
	if len(decryptOrder) != len(syncKinds) {
		panic("decryptOrder must list every sync kind once")
	}
	seen := make(map[string]bool, len(decryptOrder))
	for _, kind := range decryptOrder {
		if _, ok := syncKindMap[kind]; !ok || seen[kind] {
			panic("decryptOrder must list every sync kind once")
		}
		seen[kind] = true
	}
	objectKinds = append([]string(nil), decryptOrder...)
}

func lookupKind(kind string) (*kindSpec, bool) {
	spec, ok := syncKindMap[kind]
	return spec, ok
}

func newPayload[T any](string) (any, error) {
	return new(T), nil
}

// newAIGrantPayload picks the ai_grant entity family from the object ID prefix.
func newAIGrantPayload(objectID string) (any, error) {
	switch {
	case strings.HasPrefix(objectID, aiGrantDevicePrefix):
		return &aiGrantDeviceObject{}, nil
	case strings.HasPrefix(objectID, aiGrantRulePrefix), strings.HasPrefix(objectID, aiGrantScopedRulePrefix):
		return &aiGrantRuleObject{}, nil
	case strings.HasPrefix(objectID, aiGrantModePrefix):
		return &aiGrantModeObject{}, nil
	default:
		return nil, ipc.NewError(ipc.CodeBadParam, msg.T("AI authorization object ID is not supported"))
	}
}

// objectKindRank orders kinds by dependency; group ancestry is sorted separately within the group kind.
// Plain tombstones rank after content objects but before session records, matching the browser push order.
func objectKindRank(kind string) int {
	if spec, ok := lookupKind(kind); ok {
		return spec.rank
	}
	return unknownKindRank
}

// kindOptIn is the per-sync-round opt-in snapshot of sync object kinds, indexed by optInID; the zero value means hard-off.
type kindOptIn [optInCount]bool

func allKindOptIn() kindOptIn {
	var optIn kindOptIn
	for _, spec := range optInSpecs {
		optIn[spec.id] = true
	}
	return optIn
}

func (o kindOptIn) enabled(id optInID) bool {
	return id == optInNone || o[id]
}

// allowsKind reports whether objects of kind (or tombstones targeting it) sync this round; unknown kinds are not gated.
func (o kindOptIn) allowsKind(kind string) bool {
	spec, ok := lookupKind(kind)
	return !ok || o.enabled(spec.optIn)
}

// allowsServerApply reports whether a browser-applied object may write: serverGated kinds and
// tombstones targeting them need the account's switch on.
func (o kindOptIn) allowsServerApply(object ApplyObject) bool {
	kind := object.Kind
	if kind == KindTombstone {
		var payload tombstoneObject
		if json.Unmarshal(object.Payload, &payload) != nil {
			return true
		}
		kind = payload.TargetKind
	}
	spec, ok := lookupKind(kind)
	return !ok || !spec.serverGated || o.enabled(spec.optIn)
}

func (o kindOptIn) view() KindOptIn {
	var view KindOptIn
	for _, spec := range optInSpecs {
		*spec.view(&view) = o[spec.id]
	}
	return view
}

func countIgnored(ignored map[string]optInID) map[string]int {
	counts := map[string]int{}
	for _, id := range ignored {
		for _, spec := range optInSpecs {
			if spec.id == id {
				counts[spec.name]++
			}
		}
	}
	return counts
}

// loadKindOptIn reads the sync object opt-in for userID in optInSpecs order.
func loadKindOptIn(ctx context.Context, database *store.Store, userID string) (kindOptIn, error) {
	var optIn kindOptIn
	for _, spec := range optInSpecs {
		enabled, err := spec.get(database, ctx, userID)
		if err != nil {
			return kindOptIn{}, err
		}
		optIn[spec.id] = enabled
	}
	return optIn, nil
}
