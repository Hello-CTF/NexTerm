package guard

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

const DeviceGrantsSettingKey = "ai.device_grants"

// Sentinel validation errors for grant mutations; IPC layers classify them
// with errors.Is instead of matching error text.
var (
	ErrGrantKindsRequired  = msg.New("A device authorization requires at least one kind")
	ErrInvalidGrantKind    = msg.New("The device authorization kind must be terminal_write, session_exec, or db_query")
	ErrGrantDeviceRequired = msg.New("The device authorization is missing the device ID")
)

func DeviceGrantsSettingKeyForUser(ctx context.Context) string {
	if userID, ok := ipc.UserIDFromContext(ctx); ok {
		return DeviceGrantsSettingKey + ".user." + userID
	}
	return DeviceGrantsSettingKey
}

type GrantKind string

const (
	GrantKindTerminalWrite GrantKind = "terminal_write"
	GrantKindSessionExec   GrantKind = "session_exec"
	GrantKindDBQuery       GrantKind = "db_query"
)

// DeviceGrant is a long-term device authorization. Permanent and the
// generation are required in the persisted record.
type DeviceGrant struct {
	DeviceID   string      `json:"deviceId"`
	Kinds      []GrantKind `json:"kinds"`
	Permanent  bool        `json:"permanent"`
	UpdatedAt  int64       `json:"updatedAt"`
	generation string
}

func ParseGrantKinds(values []string) ([]GrantKind, error) {
	if len(values) == 0 {
		return nil, ErrGrantKindsRequired
	}
	seen := make(map[GrantKind]struct{}, len(values))
	kinds := make([]GrantKind, 0, len(values))
	for _, value := range values {
		kind := GrantKind(strings.TrimSpace(value))
		switch kind {
		case GrantKindTerminalWrite, GrantKindSessionExec, GrantKindDBQuery:
		default:
			return nil, ErrInvalidGrantKind
		}
		if _, ok := seen[kind]; ok {
			continue
		}
		seen[kind] = struct{}{}
		kinds = append(kinds, kind)
	}
	return kinds, nil
}

func (g DeviceGrant) Covers(kind GrantKind) bool {
	if kind == "" {
		return false
	}
	for _, granted := range g.Kinds {
		if granted == kind {
			return true
		}
	}
	return false
}

func OperationGrantKind(operation string) GrantKind {
	switch operation {
	case "send_keys":
		return GrantKindTerminalWrite
	case "exec_commands", "terminal_create":
		return GrantKindSessionExec
	case "db_list_tables", "db_describe", "db_query", "db_redis_scan":
		return GrantKindDBQuery
	default:
		return ""
	}
}

type GrantAuditEvent struct {
	Action    string      `json:"action"`
	DeviceID  string      `json:"deviceId"`
	Kinds     []GrantKind `json:"kinds,omitempty"`
	Operation string      `json:"operation,omitempty"`
	RunID     string      `json:"runId,omitempty"`
	RuleID    string      `json:"ruleId,omitempty"`
	RulePath  string      `json:"rulePath,omitempty"`
}

type GrantAuditor func(context.Context, GrantAuditEvent) error

type grantState struct {
	grants map[string]DeviceGrant
	rules  []GrantRule
}

type deviceGrantRecord struct {
	DeviceGrant
	Generation string `json:"generation,omitempty"`
}

type grantRuleRecord struct {
	GrantRule
	Generation string `json:"generation,omitempty"`
}

type Grants struct {
	settings               Settings
	audit                  GrantAuditor
	now                    func() time.Time
	newID                  func() string
	shared                 bool
	targetValidator        TargetValidator
	mutationValidator      MutationValidator
	environmentResolver    EnvironmentResolver
	revalidationAfterState func()
	conns                  *connAssetRegistry

	mu     sync.RWMutex
	states map[string]*grantState
}

func NewGrants(ctx context.Context, settings Settings, audit GrantAuditor, opts ...Option) (*Grants, error) {
	configuration := options{shared: true}
	for _, apply := range opts {
		apply(&configuration)
	}
	manager := &Grants{
		settings: settings, audit: audit, now: time.Now, newID: ids.New, shared: configuration.shared,
		targetValidator: configuration.targetValidator, mutationValidator: configuration.mutationValidator,
		environmentResolver: configuration.environmentResolver, revalidationAfterState: configuration.revalidationAfterState,
		conns:  newConnAssetRegistry(configuration.shared),
		states: map[string]*grantState{},
	}
	if _, err := owner.ID(ctx, manager.shared); err == nil {
		if err := manager.Reload(ctx); err != nil {
			return nil, err
		}
	}
	return manager, nil
}

// loadGrants reads only the current persisted format. Records without the
// current marker or that are malformed are dropped quietly and the row is
// rewritten (one atomic setting write per row, current entries untouched).
func (g *Grants) loadGrants(ctx context.Context) (grantState, error) {
	grantKey, ruleKey := DeviceGrantsSettingKeyForUser(ctx), GrantRulesSettingKeyForUser(ctx)
	raw, _, err := g.settings.SettingGet(ctx, grantKey)
	if err != nil {
		return grantState{}, err
	}
	grants, err := DecodeDeviceGrants(raw)
	if err != nil {
		return grantState{}, err
	}
	if grants.Dropped {
		if err := g.rewriteRow(ctx, grantKey, grants.Encode); err != nil {
			return grantState{}, err
		}
	}
	raw, _, err = g.settings.SettingGet(ctx, ruleKey)
	if err != nil {
		return grantState{}, err
	}
	rules, err := DecodeGrantRules(raw)
	if err != nil {
		return grantState{}, err
	}
	if rules.Dropped {
		if err := g.rewriteRow(ctx, ruleKey, rules.Encode); err != nil {
			return grantState{}, err
		}
	}
	return grantState{grants: grants.Current, rules: rules.Current}, nil
}

func (g *Grants) rewriteRow(ctx context.Context, key string, encode func() (string, error)) error {
	encoded, err := encode()
	if err != nil {
		return err
	}
	return g.settings.SettingSet(ctx, key, encoded)
}

func (g *Grants) stateFor(ctx context.Context) (*grantState, error) {
	ownerID, err := owner.ID(ctx, g.shared)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stateForLocked(ctx, ownerID)
}

func (g *Grants) stateForLocked(ctx context.Context, ownerID string) (*grantState, error) {
	if entry, ok := g.states[ownerID]; ok {
		return entry, nil
	}
	entry, err := g.loadGrants(ctx)
	if err != nil {
		return nil, err
	}
	g.states[ownerID] = &entry
	return &entry, nil
}

func (g *Grants) Reload(ctx context.Context) error {
	ownerID, err := owner.ID(ctx, g.shared)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, err := g.loadGrants(ctx)
	if err != nil {
		// Never keep serving a cache that a sync apply may have just revoked: drop it so the
		// next access reloads from storage and fails closed while storage is unreadable.
		delete(g.states, ownerID)
		return err
	}
	g.states[ownerID] = &entry
	return nil
}

func (g *Grants) authorizeMutation(ctx context.Context) error {
	if g.mutationValidator != nil {
		return g.mutationValidator(ctx)
	}
	return nil
}

func (g *Grants) authorizeTarget(ctx context.Context, deviceID string) error {
	if g.targetValidator != nil {
		return g.targetValidator(ctx, deviceID)
	}
	return nil
}

func (g *Grants) Grant(ctx context.Context, deviceID string, kinds []GrantKind) (DeviceGrant, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return DeviceGrant{}, ErrGrantDeviceRequired
	}
	if len(kinds) == 0 {
		return DeviceGrant{}, msg.New("A device authorization requires at least one kind")
	}
	if err := g.authorizeMutation(ctx); err != nil {
		return DeviceGrant{}, err
	}
	if err := g.authorizeTarget(ctx, deviceID); err != nil {
		return DeviceGrant{}, err
	}
	seen := make(map[GrantKind]struct{}, len(kinds))
	normalized := make([]GrantKind, 0, len(kinds))
	for _, kind := range kinds {
		parsed, err := ParseGrantKinds([]string{string(kind)})
		if err != nil {
			return DeviceGrant{}, err
		}
		if _, ok := seen[parsed[0]]; ok {
			continue
		}
		seen[parsed[0]] = struct{}{}
		normalized = append(normalized, parsed[0])
	}
	ownerID, err := owner.ID(ctx, g.shared)
	if err != nil {
		return DeviceGrant{}, err
	}
	grant := DeviceGrant{DeviceID: deviceID, Kinds: normalized, Permanent: true, UpdatedAt: g.now().UnixMilli()}
	g.mu.Lock()
	entry, err := g.stateForLocked(ctx, ownerID)
	if err != nil {
		g.mu.Unlock()
		return DeviceGrant{}, err
	}
	if grant.UpdatedAt, err = nextGrantTime(ctx, g.settings, AIGrantSyncDevicePrefix+deviceID, grant.UpdatedAt, entry.grants[deviceID].UpdatedAt); err != nil {
		g.mu.Unlock()
		return DeviceGrant{}, err
	}
	grant = grant.Renewed()
	next := entry.grantSet().Clone()
	next.Current[deviceID] = grant
	if err := g.persistLocked(ctx, next); err != nil {
		g.mu.Unlock()
		return DeviceGrant{}, err
	}
	entry.grants = next.Current
	g.mu.Unlock()
	g.emitAudit(ctx, GrantAuditEvent{Action: "grant", DeviceID: deviceID, Kinds: normalized})
	return grant, nil
}

func (g *Grants) Revoke(ctx context.Context, deviceID string) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return ErrGrantDeviceRequired
	}
	if err := g.authorizeMutation(ctx); err != nil {
		return err
	}
	if err := g.authorizeTarget(ctx, deviceID); err != nil {
		return err
	}
	ownerID, err := owner.ID(ctx, g.shared)
	if err != nil {
		return err
	}
	g.mu.Lock()
	entry, err := g.stateForLocked(ctx, ownerID)
	if err != nil {
		g.mu.Unlock()
		return err
	}
	previous, current := entry.grants[deviceID]
	if !current {
		g.mu.Unlock()
		return nil
	}
	next := entry.grantSet().Clone()
	delete(next.Current, deviceID)
	if err := g.persistLocked(ctx, next); err != nil {
		g.mu.Unlock()
		return err
	}
	entry.grants = next.Current
	g.mu.Unlock()
	if err := recordAIGrantTombstone(ctx, g.settings, AIGrantSyncDevicePrefix+deviceID, previous.UpdatedAt); err != nil {
		return err
	}
	g.emitAudit(ctx, GrantAuditEvent{Action: "revoke", DeviceID: deviceID})
	return nil
}

func (g *Grants) AddRule(ctx context.Context, deviceID, action, pattern string, scope RuleScope, expiresAt time.Time) (GrantRule, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return GrantRule{}, ErrRuleDeviceRequired
	}
	pattern = strings.TrimSpace(pattern)
	scope = scope.normalized()
	if err := ValidateRuleScope(action, pattern, scope); err != nil {
		return GrantRule{}, err
	}
	if err := g.authorizeMutation(ctx); err != nil {
		return GrantRule{}, err
	}
	if err := g.authorizeTarget(ctx, deviceID); err != nil {
		return GrantRule{}, err
	}
	var expiresAtMS int64
	if !expiresAt.IsZero() {
		expiresAtMS = expiresAt.UnixMilli()
		if expiresAtMS <= g.now().UnixMilli() {
			return GrantRule{}, ErrRuleExpiryInvalid
		}
	}
	ownerID, err := owner.ID(ctx, g.shared)
	if err != nil {
		return GrantRule{}, err
	}
	g.mu.Lock()
	entry, err := g.stateForLocked(ctx, ownerID)
	if err != nil {
		g.mu.Unlock()
		return GrantRule{}, err
	}
	now := g.now().UnixMilli()
	next := append([]GrantRule(nil), entry.rules...)
	for index, existing := range next {
		if existing.DeviceID != deviceID || existing.Action != action || existing.Path != pattern ||
			!slices.Equal(existing.Kinds, scope.Kinds) || !slices.Equal(existing.Programs, scope.Programs) ||
			existing.Unattended != scope.Unattended {
			// Scope fields are part of the identity: they decide the sync object prefix, which must stay fixed per ID.
			continue
		}
		existing.ExpiresAt = expiresAtMS
		existing.UpdatedAt = max(now, existing.UpdatedAt+1)
		existing = existing.Renewed()
		next[index] = existing
		if err := g.persistRulesLocked(ctx, entry, next); err != nil {
			g.mu.Unlock()
			return GrantRule{}, err
		}
		entry.rules = next
		g.mu.Unlock()
		g.emitAudit(ctx, GrantAuditEvent{Action: "rule_grant", DeviceID: deviceID, Operation: action, RuleID: existing.ID, RulePath: pattern})
		return existing, nil
	}
	rule := GrantRule{ID: g.newID(), DeviceID: deviceID, Action: action, Path: pattern, Kinds: scope.Kinds, Programs: scope.Programs, Unattended: scope.Unattended, ExpiresAt: expiresAtMS, CreatedAt: now, UpdatedAt: now}.Renewed()
	next = append(next, rule)
	if err := g.persistRulesLocked(ctx, entry, next); err != nil {
		g.mu.Unlock()
		return GrantRule{}, err
	}
	entry.rules = next
	g.mu.Unlock()
	g.emitAudit(ctx, GrantAuditEvent{Action: "rule_grant", DeviceID: deviceID, Operation: action, RuleID: rule.ID, RulePath: pattern})
	return rule, nil
}

func (g *Grants) RevokeRule(ctx context.Context, ruleID string) error {
	ruleID = strings.TrimSpace(ruleID)
	if ruleID == "" {
		return ErrRuleIDRequired
	}
	if err := g.authorizeMutation(ctx); err != nil {
		return err
	}
	ownerID, err := owner.ID(ctx, g.shared)
	if err != nil {
		return err
	}
	g.mu.Lock()
	entry, err := g.stateForLocked(ctx, ownerID)
	if err != nil {
		g.mu.Unlock()
		return err
	}
	next := entry.ruleSet().Clone()
	var previous GrantRule
	found := false
	for i, rule := range next.Current {
		if rule.ID == ruleID {
			previous, found = rule, true
			next.Current = append(next.Current[:i], next.Current[i+1:]...)
			break
		}
	}
	if !found {
		g.mu.Unlock()
		return nil
	}
	if err := g.authorizeTarget(ctx, previous.DeviceID); err != nil {
		g.mu.Unlock()
		return err
	}
	if err := g.persistRuleSetLocked(ctx, next); err != nil {
		g.mu.Unlock()
		return err
	}
	entry.rules = next.Current
	g.mu.Unlock()
	if err := recordAIGrantTombstone(ctx, g.settings, RuleSyncObjectID(previous), previous.UpdatedAt); err != nil {
		return err
	}
	g.emitAudit(ctx, GrantAuditEvent{Action: "rule_revoke", DeviceID: previous.DeviceID, Operation: previous.Action, RuleID: previous.ID, RulePath: previous.Path})
	return nil
}

func (g *Grants) Rules(ctx context.Context) ([]GrantRule, error) {
	entry, err := g.stateFor(ctx)
	if err != nil {
		return nil, err
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	result := append([]GrantRule(nil), entry.rules...)
	return result, nil
}

func matchRule(entry *grantState, now time.Time, deviceID, action, path string, ruling Ruling, unattendedOnly bool) (GrantRule, bool) {
	for _, rule := range entry.rules {
		if unattendedOnly && !rule.Unattended {
			continue
		}
		if rule.DeviceID == deviceID && !rule.Expired(now) && rule.Covers(action, path, ruling) {
			return rule, true
		}
	}
	return GrantRule{}, false
}

func (g *Grants) persistRulesLocked(ctx context.Context, entry *grantState, rules []GrantRule) error {
	set := entry.ruleSet()
	set.Current = rules
	return g.persistRuleSetLocked(ctx, set)
}

func (g *Grants) persistRuleSetLocked(ctx context.Context, set GrantRuleSet) error {
	encoded, err := set.Encode()
	if err != nil {
		return err
	}
	return g.settings.SettingSet(ctx, GrantRulesSettingKeyForUser(ctx), encoded)
}

func (s *grantState) grantSet() DeviceGrantSet {
	return DeviceGrantSet{Current: s.grants}
}

func (s *grantState) ruleSet() GrantRuleSet {
	return GrantRuleSet{Current: s.rules}
}

// Get returns the effective grant for the device.
func (g *Grants) Get(ctx context.Context, deviceID string) (DeviceGrant, bool, error) {
	entry, err := g.stateFor(ctx)
	if err != nil {
		return DeviceGrant{}, false, err
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	grant, ok := entry.grants[deviceID]
	if !ok {
		return DeviceGrant{}, false, nil
	}
	grant.Kinds = append([]GrantKind(nil), grant.Kinds...)
	return grant, true, nil
}

func (g *Grants) List(ctx context.Context) ([]DeviceGrant, error) {
	entry, err := g.stateFor(ctx)
	if err != nil {
		return nil, err
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	result := make([]DeviceGrant, 0, len(entry.grants))
	for _, grant := range entry.grants {
		grant.Kinds = append([]GrantKind(nil), grant.Kinds...)
		result = append(result, grant)
	}
	return result, nil
}

func (g *Grants) Evaluate(ctx context.Context, config Config, ruling Ruling, memory *Memory, deviceID, operation, runID string) Decision {
	return g.EvaluateResource(ctx, config, ruling, memory, deviceID, operation, runID, Resource{})
}

func (g *Grants) EvaluateResource(ctx context.Context, config Config, ruling Ruling, memory *Memory, deviceID, operation, runID string, resource Resource) Decision {
	if ruling.Risk == Forbidden {
		return Decision{Action: ActionDeny, Ruling: ruling, Reason: ruling.Reason}
	}
	// The production classification is resolved from the request owner and the
	// real target asset through the owner's configured list, never from
	// client claims; a resolver failure denies visibly instead of letting a
	// production target pass as unclassified.
	if deviceID != "" && resource.Environment == "" && g.environmentResolver != nil {
		environment, err := g.environmentResolver(ctx, deviceID)
		if err != nil {
			return Decision{Action: ActionDeny, Ruling: ruling, Reason: err.Error()}
		}
		if environment != "" {
			production, err := IsProductionEnvironment(ctx, g.settings, environment)
			if err != nil {
				return Decision{Action: ActionDeny, Ruling: ruling, Reason: err.Error()}
			}
			resource.Environment = environment
			resource.Production = production
		}
	}
	if AlwaysAskFrom(ctx) {
		return DecideResource(config, ruling, nil, resource)
	}
	if ruling.Risk != NeedsConfirm || deviceID == "" || ruling.AlwaysAsk() {
		return DecideResource(config, ruling, memory, resource)
	}
	// Terminal output decides when an event-triggered run starts, so no rule
	// or device grant authorizes it, not even a rule that allows scheduled
	// unattended runs.
	if EventTriggeredFrom(ctx) {
		return DecideResource(config, ruling, memory, resource)
	}
	mode := config.Normalized().Mode
	// Read-only never consults rules or device grants; production targets are
	// never covered by long-term authorization.
	if mode == ReadOnly || resource.ProductionTarget() {
		return DecideResource(config, ruling, memory, resource)
	}
	entry, err := g.stateFor(ctx)
	if err != nil {
		return Decision{Action: ActionDeny, Ruling: ruling, Reason: err.Error()}
	}
	action := resource.Action
	if action == "" {
		action = operation
	}
	g.mu.RLock()
	rule, ruleOK := matchRule(entry, g.now(), deviceID, action, resource.Path, ruling, mode == Unattended)
	grant, grantOK := entry.grants[deviceID]
	grant.Kinds = append([]GrantKind(nil), grant.Kinds...)
	g.mu.RUnlock()
	grantCovers := grantOK && mode != Unattended && grant.Covers(OperationGrantKind(operation)) && Rememberable(ruling)
	if ruleOK || grantCovers {
		if err := g.authorizeTarget(ctx, deviceID); err != nil {
			return Decision{Action: ActionDeny, Ruling: ruling, Reason: err.Error()}
		}
	}
	if ruleOK {
		g.emitAudit(ctx, GrantAuditEvent{Action: "use_rule", DeviceID: deviceID, Operation: action, RunID: runID, RuleID: rule.ID, RulePath: rule.Path})
		reason := msg.T("Path rule authorization")
		if !RuleActionNeedsPath(rule.Action) {
			reason = msg.T("Authorization rules")
		}
		return Decision{Action: ActionAllow, Ruling: ruling, Reason: reason, Authorization: &AuthorizationBinding{Kind: "rule", DeviceID: deviceID, RuleID: rule.ID, Generation: rule.generation}}
	}
	if grantCovers {
		g.emitAudit(ctx, GrantAuditEvent{Action: "use", DeviceID: deviceID, Kinds: grant.Kinds, Operation: operation, RunID: runID})
		return Decision{Action: ActionAllow, Ruling: ruling, Reason: msg.T("Long-term device authorization"), Authorization: &AuthorizationBinding{Kind: "grant", DeviceID: deviceID, Generation: grant.generation}}
	}
	return DecideResource(config, ruling, memory, resource)
}

// RevalidateAuthorization is the admission linearization point for an
// automatic grant or rule. A successful return admits the call; a revoke that
// completes first removes or advances the exact record and rejects the old
// decision. The registry excludes explicit one-time HITL from this automatic
// authorization check while retaining its outcome evidence.
func (g *Grants) RevalidateAuthorization(ctx context.Context, binding *AuthorizationBinding) error {
	if binding == nil {
		return nil
	}
	if binding.Generation == "" {
		return msg.New("The automatic authorization has no generation binding. Evaluate again.")
	}
	if err := g.authorizeTarget(ctx, binding.DeviceID); err != nil {
		return err
	}
	ownerID, err := owner.ID(ctx, g.shared)
	if err != nil {
		return err
	}
	for {
		entry, err := g.stateFor(ctx)
		if err != nil {
			return err
		}
		if g.revalidationAfterState != nil {
			g.revalidationAfterState()
		}
		valid := false
		g.mu.RLock()
		if g.states[ownerID] != entry {
			g.mu.RUnlock()
			continue
		}
		switch binding.Kind {
		case "grant":
			grant, ok := entry.grants[binding.DeviceID]
			valid = ok && grant.generation == binding.Generation
		case "rule":
			for _, rule := range entry.rules {
				if rule.ID == binding.RuleID && rule.DeviceID == binding.DeviceID {
					valid = rule.generation == binding.Generation && !rule.Expired(g.now())
					break
				}
			}
		}
		g.mu.RUnlock()
		if !valid {
			return msg.New("The automatic authorization was revoked or changed. Evaluate again.")
		}
		return nil
	}
}

func (g *Grants) persistLocked(ctx context.Context, set DeviceGrantSet) error {
	encoded, err := set.Encode()
	if err != nil {
		return err
	}
	return g.settings.SettingSet(ctx, DeviceGrantsSettingKeyForUser(ctx), encoded)
}

func cloneGrantMap(grants map[string]DeviceGrant) map[string]DeviceGrant {
	result := make(map[string]DeviceGrant, len(grants)+1)
	for id, grant := range grants {
		grant.Kinds = append([]GrantKind(nil), grant.Kinds...)
		result[id] = grant
	}
	return result
}

func (g *Grants) emitAudit(ctx context.Context, event GrantAuditEvent) {
	if g.audit != nil {
		_ = g.audit(ctx, event)
	}
}
