package production

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/hitl"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/version"
)

// mcpConsoleScope is the scope every MCP call runs in: like the AI console it is bound to no host, so each call
// names its terminal, session or asset explicitly and is authorized for that target.
var mcpConsoleScope = tools.Scope{Kind: tools.ScopeKindConsole}

// mcpRuntime serves the assistant's tools to external MCP clients on the desktop. The local user owns every call.
type mcpRuntime struct {
	services  *ProductionServices
	registry  *tools.Registry
	guard     *guard.Manager
	settings  mcpserver.SettingStore
	tokens    *mcpserver.Tokens
	approvals *mcpserver.Approvals
	server    *mcpserver.Server

	// requestAsset resolves the asset a confirming call acts on; environment resolves the production environment
	// names that asset's confirmation must type back.
	requestAsset func(ctx context.Context, tool string, args json.RawMessage) (string, error)
	environment  func(ctx context.Context, assetID string) ([]string, error)
	audit        func(ctx context.Context, input store.AuditInput) error

	mu       sync.Mutex
	memories map[string]*guard.Memory
}

// newMCPRuntime returns nil where the server is not offered: mobile builds, the browser-mode server and builds
// without the AI runtime.
func newMCPRuntime(services *ProductionServices) *mcpRuntime {
	if !mcpserver.Supported || !services.desktop || services.Store == nil || services.aiTools == nil || services.Guard == nil {
		return nil
	}
	runtime := &mcpRuntime{services: services, registry: services.aiTools, guard: services.Guard, settings: services.Store, memories: map[string]*guard.Memory{}}
	runtime.requestAsset = func(ctx context.Context, tool string, args json.RawMessage) (string, error) {
		return mcpRequestAsset(ctx, services, tool, args)
	}
	runtime.environment = aiRequiredEnvironmentNames(services)
	runtime.audit = services.Store.AuditInsert
	runtime.tokens = mcpserver.NewTokens(services.Store, nil)
	runtime.approvals = mcpserver.NewApprovals(mcpserver.ApprovalTTL, nil, func(pending []mcpserver.Approval) {
		_ = ipc.Emit(context.Background(), services.Events, ipc.TopicMCPApprovals, mcpApprovalsDTO{Pending: pending})
	})
	runtime.server = mcpserver.NewServer(runtime.tokens, runtime, version.Version)
	return runtime
}

// mcpRequestAsset resolves the asset a confirming MCP call acts on exactly like the assistant's console.
func mcpRequestAsset(ctx context.Context, services *ProductionServices, tool string, args json.RawMessage) (string, error) {
	return aiRequestAsset(ctx, services, mcpConsoleScope, tool, args)
}

func (r *mcpRuntime) Tools(ctx context.Context) ([]tools.Schema, error) {
	return r.execution("", mcpserver.ScopeOperate).ExternalSchemas(ctx)
}

func (r *mcpRuntime) execution(sessionID string, scope mcpserver.TokenScope) *tools.Execution {
	return &tools.Execution{
		JobID: "mcp:" + sessionID, Registry: r.registry, Scope: mcpConsoleScope, Memory: r.memory(sessionID),
		Permission: guard.Config{Mode: guard.ReadOnly},
		// Read at every call, so a permission change or a token's scope applies at once.
		PermissionSource: func(ctx context.Context) (guard.Config, error) { return r.permission(ctx, scope) },
	}
}

// permission is the user's AI permission, limited by the token's scope.
func (r *mcpRuntime) permission(ctx context.Context, scope mcpserver.TokenScope) (guard.Config, error) {
	config, err := r.guard.Snapshot(ctx)
	if err != nil {
		return guard.Config{}, err
	}
	config, err = r.guard.WithDeviceMode(ctx, config, tools.ResolveGrantDeviceID(ctx, r.registry, mcpConsoleScope))
	if err != nil {
		return guard.Config{}, err
	}
	switch scope {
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
	r.mu.Unlock()
	r.registry.Release("mcp:" + sessionID)
}

// Call runs one MCP tool call like an assistant call in the console and records it in the audit log with the
// token and client that made it.
func (r *mcpRuntime) Call(ctx context.Context, caller mcpserver.Caller, name string, args json.RawMessage) (tools.Output, error) {
	started := time.Now()
	callID := "mcp-" + ids.New()
	ctx = tools.WithNotifyOwner(ctx, "")
	confirmation := ""
	decide := func(ctx context.Context, info tools.Interaction) (hitl.ResumeValue, error) {
		answer, err := r.confirm(ctx, caller, info)
		switch {
		case err != nil:
			confirmation = "failed"
		case answer.Decision == string(hitl.DecisionAllow):
			confirmation = "allowed"
		default:
			confirmation = "denied"
		}
		return answer, err
	}
	output, err := r.execution(caller.SessionID, caller.Scope).InvokeExternal(ctx, callID, name, args, decide)
	r.record(ctx, caller, callID, name, output, err, confirmation, time.Since(started))
	return output, err
}

// confirm asks the user in the app. It carries the checks the assistant's confirmation applies: a production target
// needs its environment names typed back, and the target must still be the same asset when the user answers.
func (r *mcpRuntime) confirm(ctx context.Context, caller mcpserver.Caller, info tools.Interaction) (hitl.ResumeValue, error) {
	args := json.RawMessage(info.Args)
	asset, err := r.requestAsset(ctx, info.Tool, args)
	if err == nil && strings.TrimSpace(asset) == "" {
		// Like the assistant's confirmations, a request without asset evidence cannot be bound to what it acts on.
		err = hitl.ErrAssetUnknown
	}
	if err != nil {
		return hitl.ResumeValue{}, msg.Errorf("Could not identify the target of the operation; it was not run: %w", err)
	}
	required := info.RequiredEnvironmentNames
	if len(required) == 0 {
		required, err = r.environment(ctx, asset)
		if err != nil {
			return hitl.ResumeValue{}, msg.Errorf("Could not identify the target of the operation; it was not run: %w", err)
		}
	}
	answer, err := r.approvals.Ask(ctx, mcpserver.Approval{
		TokenName: caller.TokenName, ClientName: caller.ClientName, Tool: info.Tool, Risk: info.Risk, Rendered: info.Rendered,
		Reason: info.Reason, Detail: info.Detail, Commands: info.Commands, RequiredEnvironmentNames: required,
	})
	if err != nil {
		return hitl.ResumeValue{}, err
	}
	if !answer.Allow {
		return hitl.ResumeValue{Decision: string(hitl.DecisionDeny)}, nil
	}
	current, err := r.requestAsset(ctx, info.Tool, args)
	if err != nil || current != asset {
		return hitl.ResumeValue{}, msg.New("The target of the operation changed while it waited for confirmation; it was not run")
	}
	return hitl.ResumeValue{Decision: string(hitl.DecisionAllow), EnvironmentNames: answer.EnvironmentNames}, nil
}

// record writes one audit row per call, also for calls that were refused or never confirmed. Arguments are not
// stored here; a call that ran is also recorded by the tool itself with its redacted arguments under job mcp:<session>.
func (r *mcpRuntime) record(ctx context.Context, caller mcpserver.Caller, callID, name string, output tools.Output, callErr error, confirmation string, duration time.Duration) {
	payload := map[string]any{
		"tool": name, "callId": callID, "tokenId": caller.TokenID, "token": caller.TokenName, "client": caller.ClientName,
		"session": caller.SessionID, "scope": string(caller.Scope), "ok": callErr == nil && output.OK,
	}
	if confirmation != "" {
		payload["confirmation"] = confirmation
	}
	if callErr != nil {
		payload["error"] = callErr.Error()
	} else if !output.OK {
		payload["error"] = output.Text
	}
	exitCode := int32(output.ExitCode)
	durationMS := duration.Milliseconds()
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = r.audit(writeCtx, store.AuditInput{Source: "ai", Kind: "mcp_call", Payload: payload, ExitCode: &exitCode, DurationMS: &durationMS})
}

func (r *mcpRuntime) Start(ctx context.Context) error {
	r.server.Apply(ctx, mcpserver.LoadConfig(ctx, r.settings))
	return nil
}

func (r *mcpRuntime) Shutdown(context.Context) error {
	r.approvals.Stop()
	r.server.Close()
	return nil
}

type mcpStateDTO struct {
	Supported bool                   `json:"supported"`
	Config    mcpserver.ServerConfig `json:"config"`
	Status    mcpserver.ServerStatus `json:"status"`
	Tokens    []mcpserver.TokenInfo  `json:"tokens"`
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
}

type mcpTokenRequest struct {
	ID string `json:"id"`
}

// mcpTokenSecretDTO carries a new secret once; it is never readable again.
type mcpTokenSecretDTO struct {
	Secret string              `json:"secret"`
	Token  mcpserver.TokenInfo `json:"token"`
	State  mcpStateDTO         `json:"state"`
}

type mcpApprovalsDTO struct {
	Pending []mcpserver.Approval `json:"pending"`
}

type mcpApprovalAnswerRequest struct {
	ID               string   `json:"id"`
	Allow            bool     `json:"allow"`
	EnvironmentNames []string `json:"environmentNames,omitempty"`
}

func (r *mcpRuntime) state(ctx context.Context) (mcpStateDTO, error) {
	tokens, err := r.tokens.List(ctx)
	if err != nil {
		return mcpStateDTO{}, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Failed to read the MCP tokens: %s", err.Error()), err)
	}
	return mcpStateDTO{Supported: true, Config: mcpserver.LoadConfig(ctx, r.settings), Status: r.server.Status(), Tokens: tokens, RotationGraceSeconds: int(mcpserver.RotationGrace / time.Second)}, nil
}

// registerMCPCommands exposes the MCP server settings. Where the server is not offered only the state command
// exists, and it reports the server as unsupported so the settings hide it.
func registerMCPCommands(dispatcher *ipc.Dispatcher, runtime *mcpRuntime) error {
	if err := ipc.Register(dispatcher, "mcp_server_get", func(ctx context.Context, _ *ipc.Call, _ struct{}) (mcpStateDTO, error) {
		if runtime == nil {
			return mcpStateDTO{Config: mcpserver.DefaultConfig(), Tokens: []mcpserver.TokenInfo{}}, nil
		}
		return runtime.state(ctx)
	}); err != nil || runtime == nil {
		return err
	}
	registrations := []func() error{
		func() error {
			return ipc.Register(dispatcher, "mcp_server_set", func(ctx context.Context, _ *ipc.Call, input mcpConfigRequest) (mcpStateDTO, error) {
				if _, err := mcpserver.ServerConfig(input).Normalize(); err != nil {
					return mcpStateDTO{}, ipc.BadParam(err)
				}
				config, err := mcpserver.SaveConfig(ctx, runtime.settings, mcpserver.ServerConfig(input))
				if err != nil {
					return mcpStateDTO{}, ipc.WrapError(ipc.CodeDB, msg.Sprintf("Failed to save the MCP server settings: %s", err.Error()), err)
				}
				if !config.Enabled {
					runtime.approvals.Stop()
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
				secret, token, err := runtime.tokens.Create(ctx, input.Name, scope)
				if err != nil {
					return mcpTokenSecretDTO{}, ipc.BadParam(err)
				}
				return runtime.secretResult(ctx, secret, token)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "mcp_token_rotate", func(ctx context.Context, _ *ipc.Call, input mcpTokenRequest) (mcpTokenSecretDTO, error) {
				secret, token, err := runtime.tokens.Rotate(ctx, input.ID, mcpserver.RotationGrace)
				if err != nil {
					return mcpTokenSecretDTO{}, ipc.BadParam(err)
				}
				return runtime.secretResult(ctx, secret, token)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "mcp_token_revoke", func(ctx context.Context, _ *ipc.Call, input mcpTokenRequest) (mcpStateDTO, error) {
				if err := runtime.tokens.Revoke(ctx, input.ID); err != nil {
					return mcpStateDTO{}, ipc.BadParam(err)
				}
				return runtime.state(ctx)
			})
		},
		func() error {
			return ipc.Register(dispatcher, "mcp_approval_list", func(context.Context, *ipc.Call, struct{}) (mcpApprovalsDTO, error) {
				return mcpApprovalsDTO{Pending: runtime.approvals.List()}, nil
			})
		},
		func() error {
			return ipc.Register(dispatcher, "mcp_approval_answer", func(_ context.Context, _ *ipc.Call, input mcpApprovalAnswerRequest) (mcpApprovalsDTO, error) {
				if err := runtime.approvals.Answer(input.ID, mcpserver.ApprovalAnswer{Allow: input.Allow, EnvironmentNames: input.EnvironmentNames}); err != nil {
					return mcpApprovalsDTO{}, ipc.BadParam(err)
				}
				return mcpApprovalsDTO{Pending: runtime.approvals.List()}, nil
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

func (r *mcpRuntime) secretResult(ctx context.Context, secret string, token mcpserver.TokenInfo) (mcpTokenSecretDTO, error) {
	state, err := r.state(ctx)
	if err != nil {
		return mcpTokenSecretDTO{}, err
	}
	return mcpTokenSecretDTO{Secret: secret, Token: token, State: state}, nil
}

func mcpModule(services *ProductionServices) Module {
	runtime := newMCPRuntime(services)
	module := Module{Name: "mcp", RegisterCommands: func(dispatcher *ipc.Dispatcher) error {
		return registerMCPCommands(dispatcher, runtime)
	}}
	if runtime != nil {
		module.Component = ComponentFuncs{StartFunc: runtime.Start, ShutdownFunc: runtime.Shutdown}
	}
	return module
}
