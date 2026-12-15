package production

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/hitl"
	"github.com/Hello-CTF/NexTerm/internal/ai/privacy"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/db"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/version"
)

// mcpConsoleScope is the scope of MCP calls that name their target in their own arguments: like the AI console it
// is bound to no host. Host-bound tools take an explicit session, connection or tab and run in that host's scope.
var mcpConsoleScope = tools.Scope{Kind: tools.ScopeKindConsole}

// mcpSchemaScope names placeholder targets so the host-bound tools are listed; no call runs in it.
var mcpSchemaScope = tools.Scope{SessionID: "mcp-schema", TabID: "mcp-schema", ConnID: "mcp-schema"}

// mcpConnectionsTool lists the open database connections, the targets of the database tools. The assistant does not
// need it: its conversation is bound to a connection.
const mcpConnectionsTool = "database_connections"

// mcpRuntime serves the assistant's tools to external MCP clients. On the desktop the local user owns every call and
// the runtime runs its own listener; on the browser-mode server every token belongs to an account, every call runs as
// that account, and the server mounts the handler on its own mux.
type mcpRuntime struct {
	services  *ProductionServices
	registry  *tools.Registry
	guard     *guard.Manager
	settings  mcpserver.SettingStore
	tokens    mcpserver.TokenStore
	approvals *mcpserver.Approvals
	// server is the desktop's listener; nil on the browser-mode server.
	server mcpserver.Endpoint

	// serverMode is set on the browser-mode server: dbTokens keeps the accounts' tokens, handler serves /mcp, and
	// accounts (bound once the account service exists) checks the token's account on every request and call.
	serverMode bool
	dbTokens   *mcpserver.DBTokens
	handler    mcpserver.Handler
	accounts   atomic.Pointer[mcpserver.AccountBinding]

	// validateScope authorizes the target of a host-bound call like an assistant conversation's binding.
	validateScope func(ctx context.Context, scope tools.Scope) error
	// requestAsset resolves the asset a confirming call acts on; environment resolves the production environment
	// names that asset's confirmation must type back.
	requestAsset func(ctx context.Context, scope tools.Scope, tool string, args json.RawMessage) (string, error)
	environment  func(ctx context.Context, assetID string) ([]string, error)
	audit        func(ctx context.Context, input store.AuditInput) error
	// connections lists the open database connections; nil without the database service.
	connections func(ctx context.Context) []db.OpenConnection
	// tokenExists reports whether a token was not revoked meanwhile.
	tokenExists func(ctx context.Context, id string) (bool, error)
	// privacy returns the owner's AI data masking for the conversation in ctx, nil while it is off.
	privacy func(ctx context.Context) (*privacy.Exchange, error)

	mu       sync.Mutex
	memories map[string]*guard.Memory
	maskings map[string]*mcpMasking
}

// newMCPRuntime returns nil where the server is not offered: mobile builds, builds that inject no endpoint and builds
// without the AI runtime.
func newMCPRuntime(services *ProductionServices) *mcpRuntime {
	if !mcpserver.Supported || services.Store == nil || services.aiTools == nil || services.Guard == nil {
		return nil
	}
	if services.desktop && services.mcpEndpoint == nil || !services.desktop && services.mcpHandler == nil {
		return nil
	}
	runtime := &mcpRuntime{services: services, registry: services.aiTools, guard: services.Guard, settings: services.Store, memories: map[string]*guard.Memory{}, maskings: map[string]*mcpMasking{}}
	validator := productionScopeValidator(services)
	runtime.validateScope = validator.ValidateScope
	runtime.requestAsset = func(ctx context.Context, scope tools.Scope, tool string, args json.RawMessage) (string, error) {
		return mcpRequestAsset(ctx, services, scope, tool, args)
	}
	runtime.environment = aiRequiredEnvironmentNames(services)
	runtime.audit = services.Store.AuditInsert
	if services.Database != nil {
		runtime.connections = services.Database.Connections
	}
	if services.Privacy != nil {
		runtime.privacy = services.Privacy.Exchange
	}
	// Each account hears only about its own approvals; the desktop's events carry no owner.
	runtime.approvals = mcpserver.NewApprovals(mcpserver.ApprovalTTL, nil, func(ownerID string, pending []mcpserver.Approval) {
		ctx := context.Background()
		if ownerID != "" {
			ctx = ipc.WithEventOwner(ctx, ownerID)
		}
		_ = ipc.Emit(ctx, services.Events, ipc.TopicMCPApprovals, newMCPApprovalsDTO(pending))
	})
	if services.desktop {
		runtime.tokens = mcpserver.NewTokens(services.Store, nil)
		runtime.tokenExists = runtime.tokens.Exists
		runtime.server = services.mcpEndpoint(runtime.tokens, runtime.approvals, runtime, version.Version)
		return runtime
	}
	runtime.serverMode = true
	runtime.dbTokens = mcpserver.NewDBTokens(services.Store.GORM(), nil)
	runtime.tokens = runtime.dbTokens
	runtime.tokenExists = runtime.tokens.Exists
	handler, err := services.mcpHandler(mcpserver.HandlerConfig{Authenticate: runtime.authenticate, Approvals: runtime.approvals, Executor: runtime, Version: version.Version})
	if err != nil {
		slog.Warn("MCP endpoint unavailable", "error", err)
		return nil
	}
	runtime.handler = handler
	return runtime
}

// errMCPAccountsUnbound refuses requests before the server bound its account service.
var errMCPAccountsUnbound = mcpserver.RefuseAccount("MCP is not available on this server")

// errMCPTurnedOff refuses calls once the administrator turned MCP off, also those whose request passed the switch
// just before.
var errMCPTurnedOff = mcpserver.RefuseAccount("MCP is turned off on this server")

// checkOwner reports whether the token's account may use MCP now, and its role. The administrator's switch is read
// again with it.
func (r *mcpRuntime) checkOwner(ctx context.Context, ownerID string) (string, error) {
	binding := r.accounts.Load()
	if binding == nil || binding.Check == nil {
		return "", errMCPAccountsUnbound
	}
	if ownerID == "" {
		return "", mcpserver.ErrInvalidToken
	}
	if binding.Enabled != nil {
		enabled, err := binding.Enabled(ctx)
		if err != nil {
			return "", err
		}
		if !enabled {
			return "", errMCPTurnedOff
		}
	}
	return binding.Check(ctx, ownerID)
}

// authenticate verifies a server token and its account on every request: a disabled, deleted, reset-pending or
// two-factor-locked account's tokens stop working at once.
func (r *mcpRuntime) authenticate(ctx context.Context, secret string) (mcpserver.Token, time.Time, error) {
	token, stops, err := r.dbTokens.Verify(ctx, secret)
	if err != nil {
		return mcpserver.Token{}, time.Time{}, err
	}
	if _, err := r.checkOwner(ctx, token.OwnerID); err != nil {
		return mcpserver.Token{}, time.Time{}, err
	}
	return token, stops, nil
}

// ownerContext runs a server call as the token's account: its assets, sessions, permissions, masking and production
// guard. Resources a call opens check again, after connecting, that the token and the account are still usable.
func (r *mcpRuntime) ownerContext(ctx context.Context, caller mcpserver.Caller) (context.Context, error) {
	role, err := r.checkOwner(ctx, caller.OwnerID)
	if err != nil {
		return nil, err
	}
	ctx = ipc.WithUserID(ctx, caller.OwnerID)
	ctx = ipc.WithRole(ctx, role)
	ctx = ipc.WithEventOwner(ctx, caller.OwnerID)
	return ipc.WithAccountSessionCheck(ctx, func(checkCtx context.Context) error {
		exists, err := r.tokens.Exists(checkCtx, caller.TokenID)
		if err != nil {
			return err
		}
		if !exists {
			return ipc.NewError(ipc.CodeForbidden, msg.T("The MCP token was revoked"))
		}
		if _, err := r.checkOwner(checkCtx, caller.OwnerID); err != nil {
			return ipc.WrapError(ipc.CodeForbidden, msg.T("The MCP token's account can no longer use MCP"), err)
		}
		return nil
	}), nil
}

// owner is the account an MCP command acts for: none on the desktop, the signed-in account on the server.
func (r *mcpRuntime) owner(ctx context.Context) (string, error) {
	if !r.serverMode {
		return "", nil
	}
	if userID, ok := ipc.UserIDFromContext(ctx); ok {
		return userID, nil
	}
	return "", ipc.NewError(ipc.CodeForbidden, msg.T("MCP tokens need a signed-in account"))
}

// closeToken ends what a revoked token still has open.
func (r *mcpRuntime) closeToken(tokenID string) {
	if r.serverMode {
		r.handler.CloseToken(tokenID)
		return
	}
	r.server.CloseToken(tokenID)
}

// mcpRequestAsset resolves the asset a confirming MCP call acts on like the assistant does for the same scope. An
// asset update acts on the asset its arguments name.
func mcpRequestAsset(ctx context.Context, services *ProductionServices, scope tools.Scope, tool string, args json.RawMessage) (string, error) {
	if tool == "asset_update" {
		var target struct {
			AssetID string `json:"asset_id"`
		}
		if err := json.Unmarshal(args, &target); err != nil {
			return "", err
		}
		return strings.TrimSpace(target.AssetID), nil
	}
	return aiRequestAsset(ctx, services, scope, tool, args)
}

func (r *mcpRuntime) Tools(ctx context.Context) ([]tools.Schema, error) {
	schemas, err := r.execution("", mcpserver.ScopeOperate, mcpConsoleScope).ExternalSchemas(ctx)
	if err != nil {
		return nil, err
	}
	targeted, err := r.execution("", mcpserver.ScopeOperate, mcpSchemaScope).ExternalTargetedSchemas(ctx)
	if err != nil {
		return nil, err
	}
	schemas = append(schemas, targeted...)
	if r.connections != nil {
		schemas = append(schemas, tools.Schema{
			Name:        mcpConnectionsTool,
			Description: "List the database connections open in NexTerm: conn_id, the database asset_id (empty for an inline connection) and kind. Pass conn_id to db_list_tables, db_describe, db_query and redis_scan. Connections are opened by the user in NexTerm.",
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		})
	}
	return schemas, nil
}

func (r *mcpRuntime) execution(sessionID string, tokenScope mcpserver.TokenScope, scope tools.Scope) *tools.Execution {
	return &tools.Execution{
		JobID: "mcp:" + sessionID, Registry: r.registry, Scope: scope, Memory: r.memory(sessionID),
		Permission: guard.Config{Mode: guard.ReadOnly},
		// Read at every call, so a permission change or a token's scope applies at once.
		PermissionSource: func(ctx context.Context) (guard.Config, error) { return r.permission(ctx, tokenScope, scope) },
	}
}

// permission is the user's AI permission, limited by the token's scope.
func (r *mcpRuntime) permission(ctx context.Context, tokenScope mcpserver.TokenScope, scope tools.Scope) (guard.Config, error) {
	config, err := r.guard.Snapshot(ctx)
	if err != nil {
		return guard.Config{}, err
	}
	config, err = r.guard.WithDeviceMode(ctx, config, tools.ResolveGrantDeviceID(ctx, r.registry, scope))
	if err != nil {
		return guard.Config{}, err
	}
	switch tokenScope {
	case mcpserver.ScopeFull:
	case mcpserver.ScopeOperate:
		if config.Mode == guard.FullAccess || config.Mode == guard.Silent {
			config.Mode = guard.ReadWrite
		}
	default:
		config.Mode = guard.ReadOnly
	}
	return config.Normalized(), nil
}

func (r *mcpRuntime) memory(sessionID string) *guard.Memory {
	if sessionID == "" {
		return guard.NewMemory()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	memory := r.memories[sessionID]
	if memory == nil {
		memory = guard.NewMemory()
		r.memories[sessionID] = memory
	}
	return memory
}

func (r *mcpRuntime) SessionClosed(sessionID string) {
	r.mu.Lock()
	delete(r.memories, sessionID)
	delete(r.maskings, sessionID)
	r.mu.Unlock()
	r.registry.Release("mcp:" + sessionID)
}

// mcpMasking keeps what masking replaced in an MCP session's results. Every call's exchange starts from it, so a
// placeholder the client passes back restores to its value and that value is replaced again wherever it shows up in
// a later result, even where the detector would not find it out of context.
type mcpMasking struct {
	mu         sync.Mutex
	dictionary *privacy.Exchange
	// order lists the held placeholders oldest first, with bytes their values' total size.
	order []string
	sizes map[string]int
	bytes int
	// maxValues and maxBytes override the session bounds in tests.
	maxValues, maxBytes int
}

// An MCP session keeps at most mcpMaskingMaxValues replaced values and mcpMaskingMaxBytes of them; the oldest go
// first, and a forgotten value neither restores nor is masked again.
const (
	mcpMaskingMaxValues = 4096
	mcpMaskingMaxBytes  = 4 << 20
)

// begin seeds a call's exchange with the session's replaced values.
func (m *mcpMasking) begin(exchange *privacy.Exchange) error {
	if m == nil || exchange == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return exchange.Inherit(m.dictionary)
}

// restore maps placeholders back while masking is off, so a client still holding one gets its value.
func (m *mcpMasking) restore(args json.RawMessage) (json.RawMessage, error) {
	if m == nil || len(args) == 0 {
		return args, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dictionary == nil {
		return args, nil
	}
	restored, err := m.dictionary.RestoreJSON(string(args))
	return json.RawMessage(restored), err
}

// keep adds what a finished call replaced to the session.
func (m *mcpMasking) keep(exchange *privacy.Exchange) error {
	if m == nil || exchange == nil || !exchange.Redacted() {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dictionary == nil {
		m.dictionary = exchange
	} else if err := m.dictionary.Inherit(exchange); err != nil {
		return err
	}
	m.track()
	return nil
}

// track records the placeholders a call added and forgets the oldest beyond the session's bounds.
func (m *mcpMasking) track() {
	if m.sizes == nil {
		m.sizes = map[string]int{}
	}
	held := m.dictionary.Held()
	added := make([]string, 0)
	for placeholder := range held {
		if _, known := m.sizes[placeholder]; !known {
			added = append(added, placeholder)
		}
	}
	slices.Sort(added)
	for _, placeholder := range added {
		m.order = append(m.order, placeholder)
		m.sizes[placeholder] = held[placeholder]
		m.bytes += held[placeholder]
	}
	maxValues, maxBytes := mcpMaskingMaxValues, mcpMaskingMaxBytes
	if m.maxValues > 0 {
		maxValues = m.maxValues
	}
	if m.maxBytes > 0 {
		maxBytes = m.maxBytes
	}
	evict := 0
	for evict < len(m.order) && (len(m.order)-evict > maxValues || m.bytes > maxBytes) {
		m.bytes -= m.sizes[m.order[evict]]
		delete(m.sizes, m.order[evict])
		evict++
	}
	if evict > 0 {
		m.dictionary.Forget(m.order[:evict]...)
		m.order = slices.Delete(m.order, 0, evict)
	}
}

func (r *mcpRuntime) masking(sessionID string) *mcpMasking {
	if sessionID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	masking := r.maskings[sessionID]
	if masking == nil {
		masking = &mcpMasking{}
		r.maskings[sessionID] = masking
	}
	return masking
}

// maskResult replaces private values in what the client reads: each string of a JSON result separately, so escaped
// characters never hide a value, and plain text as it is.
func maskResult(ctx context.Context, exchange *privacy.Exchange, text string) (string, error) {
	if !json.Valid([]byte(text)) {
		return exchange.Protect(ctx, text)
	}
	masked, err := privacy.TransformJSON(text, func(value string) (string, error) { return exchange.Protect(ctx, value) })
	if err != nil {
		return "", err
	}
	// Placeholders reach the client as written, not as \u003c escapes it would have to decode to pass them back.
	decoder := json.NewDecoder(strings.NewReader(masked))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", err
	}
	return mcpserver.EncodeJSON(value)
}

// Call runs one MCP tool call like an assistant call, records it in the audit log with the token and client that made
// it, and masks private values in the result like the assistant's requests to its model, following the owner's
// current masking settings. Masking fails closed: when it is on and does not work, the call does not run, or its
// result is withheld.
func (r *mcpRuntime) Call(ctx context.Context, caller mcpserver.Caller, name string, args json.RawMessage) (mcpserver.CallResult, error) {
	started := time.Now()
	callID := "mcp-" + ids.New()
	if r.serverMode {
		owned, err := r.ownerContext(ctx, caller)
		if err != nil {
			refusal := msg.Errorf("The token's account cannot use MCP now, so the tool call was not run: %w", err)
			if errors.Is(err, mcpserver.ErrAccountGone) {
				// Nothing is written in the name of an account whose rows are being deleted.
				slog.Info("MCP call of a deleted account refused", "user", caller.OwnerID, "token", caller.TokenID, "tool", name)
			} else {
				// The refused call is recorded in its account's audit log like the calls that ran.
				r.record(ipc.WithUserID(ctx, caller.OwnerID), caller, callID, name, tools.Output{}, refusal, "", time.Since(started), nil)
			}
			return mcpserver.CallResult{Text: refusal.Error(), IsError: true}, nil
		}
		ctx = owned
	}
	ctx = tools.WithNotifyOwner(ctx, caller.OwnerID)
	confirmation := ""
	var exchange *privacy.Exchange
	var err error
	if r.privacy != nil {
		exchange, err = r.privacy(privacy.WithConversation(ctx, "mcp:"+caller.SessionID))
	}
	masking := r.masking(caller.SessionID)
	if err == nil && exchange != nil {
		err = masking.begin(exchange)
		if err == nil && len(args) > 0 {
			var restored string
			restored, err = exchange.RestoreJSON(string(args))
			args = json.RawMessage(restored)
		}
		if err == nil && len(args) > 0 {
			// The arguments go back into the client's context like a tool call in the assistant's next request.
			_, err = exchange.ProtectJSON(ctx, string(args))
		}
	} else if err == nil {
		args, err = masking.restore(args)
	}
	if err != nil {
		failure := msg.Errorf("AI data masking failed, so the tool call was not run: %w", err)
		r.record(ctx, caller, callID, name, tools.Output{}, failure, "", time.Since(started), exchange)
		return mcpserver.CallResult{Text: failure.Error(), IsError: true}, nil
	}
	output, err := r.run(ctx, caller, callID, name, args, &confirmation)
	r.record(ctx, caller, callID, name, output, err, confirmation, time.Since(started), exchange)
	result := mcpserver.ModelResult(output)
	if err != nil {
		result = mcpserver.CallResult{Text: err.Error(), IsError: true}
	}
	if exchange != nil {
		text, maskErr := maskResult(ctx, exchange, result.Text)
		if maskErr == nil {
			maskErr = masking.keep(exchange)
		}
		if maskErr != nil {
			return mcpserver.CallResult{Text: msg.Errorf("AI data masking failed, so the result of the tool call was withheld: %w", maskErr).Error(), IsError: true}, nil
		}
		result.Text = text
	}
	return result, nil
}

// run resolves the call's scope and runs it. Host-bound tools run in the scope of the target their arguments name,
// authorized like an assistant conversation's binding.
func (r *mcpRuntime) run(ctx context.Context, caller mcpserver.Caller, callID, name string, args json.RawMessage, confirmation *string) (tools.Output, error) {
	if name == mcpConnectionsTool && r.connections != nil {
		listed := r.connections(ctx)
		if listed == nil {
			listed = []db.OpenConnection{}
		}
		encoded, err := json.Marshal(map[string]any{"connections": listed})
		if err != nil {
			return tools.Output{}, err
		}
		return tools.OK(string(encoded)), nil
	}
	if caller.Scope != mcpserver.ScopeFull {
		// Rules, device grants and session approvals the user made for the assistant never answer for an operate
		// token: everything that needs confirmation is asked. A full token follows the AI permission settings.
		ctx = guard.WithAlwaysAsk(ctx)
	}
	scope := mcpConsoleScope
	if _, targeted := tools.ExternalTargetOf(name); targeted {
		var err error
		scope, args, err = tools.ExternalTargetScope(name, args)
		if err != nil {
			return tools.Fail(err), nil
		}
		if err := r.validateScope(ctx, scope); err != nil {
			return tools.Fail(err), nil
		}
	}
	decide := func(ctx context.Context, info tools.Interaction) (hitl.ResumeValue, error) {
		answer, err := r.confirm(ctx, caller, scope, info)
		switch {
		case err != nil:
			*confirmation = "failed"
		case answer.Decision == string(hitl.DecisionAllow):
			*confirmation = "allowed"
		default:
			*confirmation = "denied"
		}
		return answer, err
	}
	return r.execution(caller.SessionID, caller.Scope, scope).InvokeExternal(ctx, callID, name, args, decide)
}

// mcpUnboundConfirmations are the confirming tools that act on no existing asset, so their confirmation binds none:
// a new asset is written exactly as the dialog shows it.
var mcpUnboundConfirmations = map[string]bool{"asset_create": true}

// confirm asks the user in the app. It carries the checks the assistant's confirmation applies: a production target
// needs its environment names typed back, and the target must still be the same asset when the user answers. Only
// one-time answers exist, so a confirmation is never remembered for later calls.
func (r *mcpRuntime) confirm(ctx context.Context, caller mcpserver.Caller, scope tools.Scope, info tools.Interaction) (hitl.ResumeValue, error) {
	args := json.RawMessage(info.Args)
	asset, err := r.requestAsset(ctx, scope, info.Tool, args)
	if err == nil && strings.TrimSpace(asset) == "" && !mcpUnboundConfirmations[info.Tool] {
		// Like the assistant's confirmations, a request without asset evidence cannot be bound to what it acts on.
		err = hitl.ErrAssetUnknown
	}
	if err != nil {
		return hitl.ResumeValue{}, msg.Errorf("Could not identify the target of the operation; it was not run: %w", err)
	}
	required := info.RequiredEnvironmentNames
	if len(required) == 0 && asset != "" {
		required, err = r.environment(ctx, asset)
		if err != nil {
			return hitl.ResumeValue{}, msg.Errorf("Could not identify the target of the operation; it was not run: %w", err)
		}
	}
	approval := mcpserver.Approval{
		OwnerID: caller.OwnerID, TokenID: caller.TokenID, TokenName: caller.TokenName, ClientName: caller.ClientName, Tool: info.Tool, Risk: info.Risk, Rendered: info.Rendered,
		Reason: info.Reason, Detail: info.Detail, Commands: info.Commands, RequiredEnvironmentNames: required,
	}
	if info.Preview != nil {
		approval.PreviewTitle, approval.PreviewBefore, approval.PreviewAfter = info.Preview.Path, info.Preview.Before, info.Preview.After
	}
	answer, err := r.approvals.Ask(ctx, approval)
	if err != nil {
		return hitl.ResumeValue{}, err
	}
	if !answer.Allow {
		return hitl.ResumeValue{Decision: string(hitl.DecisionDeny)}, nil
	}
	if exists, err := r.tokenExists(ctx, caller.TokenID); err != nil || !exists {
		return hitl.ResumeValue{}, msg.New("The token was revoked before the user confirmed the operation; it was not run")
	}
	if r.serverMode {
		// The account may have been blocked, or MCP turned off, while the call waited.
		if _, err := r.checkOwner(ctx, caller.OwnerID); err != nil {
			return hitl.ResumeValue{}, msg.Errorf("The token's account cannot use MCP now, so the tool call was not run: %w", err)
		}
	}
	current, err := r.requestAsset(ctx, scope, info.Tool, args)
	if err != nil || current != asset {
		return hitl.ResumeValue{}, msg.New("The target of the operation changed while it waited for confirmation; it was not run")
	}
	return hitl.ResumeValue{Decision: string(hitl.DecisionAllow), EnvironmentNames: answer.EnvironmentNames}, nil
}

// record writes one audit row per call, also for calls that were refused or never confirmed. Arguments are not
// stored here; a call that ran is also recorded by the tool itself with its redacted arguments under job mcp:<session>.
func (r *mcpRuntime) record(ctx context.Context, caller mcpserver.Caller, callID, name string, output tools.Output, callErr error, confirmation string, duration time.Duration, exchange *privacy.Exchange) {
	payload := map[string]any{
		"tool": name, "callId": callID, "tokenId": caller.TokenID, "token": caller.TokenName, "client": caller.ClientName,
		"session": caller.SessionID, "scope": string(caller.Scope), "ok": callErr == nil && output.OK,
	}
	if caller.OwnerID != "" {
		payload["userId"] = caller.OwnerID
	}
	if confirmation != "" {
		payload["confirmation"] = confirmation
	}
	if callErr != nil {
		payload["error"] = mcpAuditExcerpt(ctx, exchange, callErr.Error())
	} else if !output.OK {
		payload["error"] = mcpAuditExcerpt(ctx, exchange, output.Text)
	}
	exitCode := int32(output.ExitCode)
	durationMS := duration.Milliseconds()
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = r.audit(writeCtx, store.AuditInput{Source: "ai", Kind: "mcp_call", Payload: payload, ExitCode: &exitCode, DurationMS: &durationMS})
}

// mcpAuditErrorRunes bounds the error excerpt an audit row keeps, like the assistant's operation outcomes.
const mcpAuditErrorRunes = 1000

// mcpAuditExcerpt is the error text an audit row keeps: secrets redacted, masked like the client's copy, and
// shortened.
func mcpAuditExcerpt(ctx context.Context, exchange *privacy.Exchange, text string) string {
	text = tools.RedactText(text)
	if exchange != nil {
		masked, err := exchange.Protect(ctx, text)
		if err != nil {
			return "<withheld: masking failed>"
		}
		text = masked
	}
	excerpt := []rune(text)
	if len(excerpt) > mcpAuditErrorRunes {
		excerpt = append(excerpt[:mcpAuditErrorRunes], '…')
	}
	return string(excerpt)
}

func (r *mcpRuntime) Start(ctx context.Context) error {
	if r.serverMode {
		return nil
	}
	r.server.Apply(ctx, mcpserver.LoadConfig(ctx, r.settings))
	return nil
}

func (r *mcpRuntime) Shutdown(context.Context) error {
	if r.serverMode {
		r.handler.CloseAll()
		return nil
	}
	r.server.Close()
	return nil
}

type mcpStateDTO struct {
	Supported bool `json:"supported"`
	// Server is set on the browser-mode server: the tokens are the signed-in account's, the administrator turns the
	// endpoint on (config.enabled) and it is served at /mcp on the server's own address.
	Server bool            `json:"server,omitempty"`
	Config mcpServerConfig `json:"config"`
	Status mcpServerStatus `json:"status"`
	Tokens []mcpTokenInfo  `json:"tokens"`
	// RotationGraceSeconds is how long a rotated token's previous secret keeps working.
	RotationGraceSeconds int `json:"rotationGraceSeconds"`
}

type mcpConfigRequest struct {
	Enabled bool   `json:"enabled"`
	Address string `json:"address"`
	Port    int    `json:"port"`
}

type mcpTokenCreateRequest struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
	// ExpiresAt (unix milliseconds, optional) is when the token stops working; zero never expires.
	ExpiresAt int64 `json:"expiresAt,omitempty"`
}

type mcpTokenRequest struct {
	ID string `json:"id"`
}

// mcpTokenSecretDTO carries a new secret once; it is never readable again.
type mcpTokenSecretDTO struct {
	Secret string       `json:"secret"`
	Token  mcpTokenInfo `json:"token"`
	State  mcpStateDTO  `json:"state"`
}

type mcpApprovalsDTO struct {
	Pending []mcpApproval `json:"pending"`
}

// The interface names of the server's types say they belong to MCP.
type (
	mcpApproval     mcpserver.Approval
	mcpTokenInfo    mcpserver.TokenInfo
	mcpServerConfig mcpserver.ServerConfig
	mcpServerStatus mcpserver.ServerStatus
)

func newMCPApprovalsDTO(pending []mcpserver.Approval) mcpApprovalsDTO {
	result := mcpApprovalsDTO{Pending: make([]mcpApproval, 0, len(pending))}
	for _, approval := range pending {
		result.Pending = append(result.Pending, mcpApproval(approval))
	}
	return result
}

func newMCPTokenInfos(tokens []mcpserver.TokenInfo) []mcpTokenInfo {
	result := make([]mcpTokenInfo, 0, len(tokens))
	for _, token := range tokens {
		result = append(result, mcpTokenInfo(token))
	}
	return result
}

type mcpApprovalAnswerRequest struct {
	ID               string   `json:"id"`
	Allow            bool     `json:"allow"`
	EnvironmentNames []string `json:"environmentNames,omitempty"`
}

func (r *mcpRuntime) state(ctx context.Context) (mcpStateDTO, error) {
	owner, err := r.owner(ctx)
	if err != nil {
		return mcpStateDTO{}, err
	}
	tokens, err := r.tokens.List(ctx, owner)
	if err != nil {
		return mcpStateDTO{}, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Failed to read the MCP tokens: %s", err.Error()), err)
	}
	if r.serverMode {
		enabled := false
		if binding := r.accounts.Load(); binding != nil && binding.Enabled != nil {
			if enabled, err = binding.Enabled(ctx); err != nil {
				return mcpStateDTO{}, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Failed to read the MCP tokens: %s", err.Error()), err)
			}
		}
		return mcpStateDTO{
			Supported: true, Server: true, Config: mcpServerConfig{Enabled: enabled}, Status: mcpServerStatus{Running: enabled},
			Tokens: newMCPTokenInfos(tokens), RotationGraceSeconds: int(mcpserver.RotationGrace / time.Second),
		}, nil
	}
	return mcpStateDTO{Supported: true, Config: mcpServerConfig(mcpserver.LoadConfig(ctx, r.settings)), Status: mcpServerStatus(r.server.Status()), Tokens: newMCPTokenInfos(tokens), RotationGraceSeconds: int(mcpserver.RotationGrace / time.Second)}, nil
}

// registerMCPCommands exposes the MCP server settings. Where the server is not offered only the state command
// exists, and it reports the server as unsupported so the settings hide it.
func registerMCPCommands(dispatcher *ipc.Dispatcher, runtime *mcpRuntime) error {
	if err := ipc.Register(dispatcher, "mcp_server_get", func(ctx context.Context, _ *ipc.Call, _ struct{}) (mcpStateDTO, error) {
		if runtime == nil || runtime.serverMode && !runtime.accountReady(ctx) {
			return mcpStateDTO{Config: mcpServerConfig(mcpserver.DefaultConfig()), Tokens: []mcpTokenInfo{}}, nil
		}
		return runtime.state(ctx)
	}); err != nil || runtime == nil {
		return err
	}
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "mcp_server_set", func(ctx context.Context, _ *ipc.Call, input mcpConfigRequest) (mcpStateDTO, error) {
				if runtime.serverMode {
					return mcpStateDTO{}, ipc.NewError(ipc.CodeForbidden, msg.T("The administrator turns MCP on or off for this server"))
				}
				if _, err := mcpserver.ServerConfig(input).Normalize(); err != nil {
					return mcpStateDTO{}, ipc.BadParam(err)
				}
				config, err := mcpserver.SaveConfig(ctx, runtime.settings, mcpserver.ServerConfig(input))
				if err != nil {
					return mcpStateDTO{}, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Failed to save the MCP server settings: %s", err.Error()), err)
				}
				runtime.server.Apply(ctx, config)
				return runtime.state(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "mcp_token_create", func(ctx context.Context, _ *ipc.Call, input mcpTokenCreateRequest) (mcpTokenSecretDTO, error) {
				scope, ok := mcpserver.ParseScope(input.Scope)
				if !ok {
					return mcpTokenSecretDTO{}, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("Unknown token scope %q", input.Scope))
				}
				owner, err := runtime.owner(ctx)
				if err != nil {
					return mcpTokenSecretDTO{}, err
				}
				secret, token, err := runtime.tokens.Create(ctx, owner, mcpserver.TokenSpec{Name: input.Name, Scope: scope, ExpiresAt: input.ExpiresAt})
				if err != nil {
					return mcpTokenSecretDTO{}, ipc.BadParam(err)
				}
				runtime.auditToken(ctx, owner, "mcp_token_create", token)
				return runtime.secretResult(ctx, secret, token)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "mcp_token_rotate", func(ctx context.Context, _ *ipc.Call, input mcpTokenRequest) (mcpTokenSecretDTO, error) {
				owner, err := runtime.owner(ctx)
				if err != nil {
					return mcpTokenSecretDTO{}, err
				}
				secret, token, err := runtime.tokens.Rotate(ctx, owner, input.ID, mcpserver.RotationGrace)
				if err != nil {
					return mcpTokenSecretDTO{}, ipc.BadParam(err)
				}
				runtime.auditToken(ctx, owner, "mcp_token_rotate", token)
				return runtime.secretResult(ctx, secret, token)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "mcp_token_revoke", func(ctx context.Context, _ *ipc.Call, input mcpTokenRequest) (mcpStateDTO, error) {
				owner, err := runtime.owner(ctx)
				if err != nil {
					return mcpStateDTO{}, err
				}
				revoked := mcpserver.TokenInfo{ID: input.ID}
				if runtime.serverMode {
					if listed, err := runtime.tokens.List(ctx, owner); err == nil {
						for _, token := range listed {
							if token.ID == input.ID {
								revoked = token
							}
						}
					}
				}
				if err := runtime.tokens.Revoke(ctx, owner, input.ID); err != nil {
					return mcpStateDTO{}, ipc.BadParam(err)
				}
				runtime.closeToken(input.ID)
				runtime.auditToken(ctx, owner, "mcp_token_revoke", revoked)
				return runtime.state(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "mcp_approval_list", func(ctx context.Context, _ *ipc.Call, _ struct{}) (mcpApprovalsDTO, error) {
				owner, err := runtime.owner(ctx)
				if err != nil {
					return mcpApprovalsDTO{}, err
				}
				return newMCPApprovalsDTO(runtime.approvals.List(owner)), nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "mcp_approval_answer", func(ctx context.Context, _ *ipc.Call, input mcpApprovalAnswerRequest) (mcpApprovalsDTO, error) {
				// Only the account a call runs as answers it; anyone else, an administrator included, finds nothing.
				owner, err := runtime.owner(ctx)
				if err != nil {
					return mcpApprovalsDTO{}, err
				}
				if err := runtime.approvals.Answer(owner, input.ID, mcpserver.ApprovalAnswer{Allow: input.Allow, EnvironmentNames: input.EnvironmentNames}); err != nil {
					return mcpApprovalsDTO{}, ipc.BadParam(err)
				}
				return newMCPApprovalsDTO(runtime.approvals.List(owner)), nil
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

// auditToken records a change an account made to its own server token: which token, never its secret. The desktop
// keeps its tokens local and records nothing.
func (r *mcpRuntime) auditToken(ctx context.Context, ownerID, kind string, token mcpserver.TokenInfo) {
	if !r.serverMode {
		return
	}
	payload := map[string]any{"actor_id": ownerID, "target_user_id": ownerID, "token_id": token.ID}
	if token.Name != "" {
		payload["token"] = token.Name
		payload["scope"] = string(token.Scope)
	}
	if token.ExpiresAt != 0 {
		payload["expires_at"] = token.ExpiresAt
	}
	writeCtx, cancel := context.WithTimeout(ipc.WithUserID(context.WithoutCancel(ctx), ownerID), 5*time.Second)
	defer cancel()
	if err := r.audit(writeCtx, store.AuditInput{Source: "auth", Kind: kind, Payload: payload}); err != nil {
		slog.Warn("write MCP token audit record", "kind", kind, "error", err)
	}
}

func (r *mcpRuntime) secretResult(ctx context.Context, secret string, token mcpserver.TokenInfo) (mcpTokenSecretDTO, error) {
	state, err := r.state(ctx)
	if err != nil {
		return mcpTokenSecretDTO{}, err
	}
	return mcpTokenSecretDTO{Secret: secret, Token: mcpTokenInfo(token), State: state}, nil
}

func mcpModule(services *ProductionServices) Module {
	runtime := newMCPRuntime(services)
	if runtime != nil && runtime.serverMode {
		services.serverMCP = &ServerMCP{runtime: runtime}
	}
	module := Module{Name: "mcp", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
		return registerMCPCommands(dispatcher, runtime)
	}}
	if runtime != nil {
		module.Component = ComponentFuncs{StartFunc: runtime.Start, ShutdownFunc: runtime.Shutdown}
	}
	return module
}

// accountReady reports whether a server command has an account to act for and the server bound its accounts.
func (r *mcpRuntime) accountReady(ctx context.Context) bool {
	_, signedIn := ipc.UserIDFromContext(ctx)
	return signedIn && r.accounts.Load() != nil
}

// ServerMCP is the browser-mode server's MCP endpoint: the server mounts it at /mcp, binds its accounts, and closes
// an account's sessions when the account may no longer use them.
type ServerMCP struct {
	runtime *mcpRuntime
}

// ServerMCP returns the server's MCP endpoint; nil on the desktop and where MCP is not offered.
func (s *ProductionServices) ServerMCP() *ServerMCP { return s.serverMCP }

// Bind supplies the account checks; requests are refused until it is called.
func (m *ServerMCP) Bind(binding mcpserver.AccountBinding) {
	m.runtime.approvals.SetPresence(binding.Present)
	m.runtime.accounts.Store(&binding)
}

func (m *ServerMCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.runtime.handler.ServeHTTP(w, r)
}

// CloseOwner ends what an account's tokens still have open.
func (m *ServerMCP) CloseOwner(ownerID string) { m.runtime.handler.CloseOwner(ownerID) }

// CloseAll ends every session and call, when the administrator turns MCP off.
func (m *ServerMCP) CloseAll() { m.runtime.handler.CloseAll() }

// AdminTokens lists every account's tokens without their secrets or hashes.
func (m *ServerMCP) AdminTokens(ctx context.Context) ([]mcpserver.OwnedToken, error) {
	return m.runtime.dbTokens.ListAll(ctx)
}

// AdminRevoke revokes any account's token, ends what it has open and returns what it was.
func (m *ServerMCP) AdminRevoke(ctx context.Context, id string) (mcpserver.OwnedToken, error) {
	token, err := m.runtime.dbTokens.RevokeAny(ctx, id)
	if err != nil {
		return mcpserver.OwnedToken{}, err
	}
	m.runtime.handler.CloseToken(id)
	return token, nil
}

// RevokeOwner revokes every token of an account and ends what they have open, when its credentials change or an
// administrator disables or resets it.
func (m *ServerMCP) RevokeOwner(ctx context.Context, ownerID string) (int, error) {
	revoked, err := m.runtime.dbTokens.RevokeOwner(ctx, ownerID)
	m.runtime.handler.CloseOwner(ownerID)
	return revoked, err
}
