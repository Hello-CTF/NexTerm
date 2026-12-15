package production

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpTestRuntime struct {
	runtime  *mcpRuntime
	database *store.Store
	pending  chan mcpserver.Approval
	mu       sync.Mutex
	assets   map[string]string
}

func newMCPTestRuntime(t *testing.T, mode guard.Mode) *mcpTestRuntime {
	t.Helper()
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	guardManager, err := guard.NewManager(ctx, database, guard.WithShared(true))
	if err != nil {
		t.Fatal(err)
	}
	if err := guardManager.Set(ctx, guard.Config{Mode: mode}); err != nil {
		t.Fatal(err)
	}
	deps := tools.WithStore(tools.Dependencies{}, database, nil)
	deps.Assets = tools.NewStoreAssetAdmin(database, func(context.Context) {})
	// Confirmations need asset evidence; asset_create stands in for a call bound to a lab asset.
	h := &mcpTestRuntime{database: database, pending: make(chan mcpserver.Approval, 8), assets: map[string]string{"asset_create": "lab-asset"}}
	runtime := &mcpRuntime{registry: tools.NewRegistry(deps), guard: guardManager, settings: database, memories: map[string]*guard.Memory{}, audit: database.AuditInsert}
	runtime.requestAsset = func(_ context.Context, tool string, _ json.RawMessage) (string, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.assets[tool], nil
	}
	runtime.environment = func(_ context.Context, assetID string) ([]string, error) {
		if assetID == "prod-asset" {
			return []string{"production"}, nil
		}
		return nil, nil
	}
	runtime.tokens = mcpserver.NewTokens(database, nil)
	runtime.approvals = mcpserver.NewApprovals(time.Minute, nil, func(pending []mcpserver.Approval) {
		if len(pending) > 0 {
			h.pending <- pending[len(pending)-1]
		}
	})
	runtime.server = mcpserver.NewServer(runtime.tokens, runtime, "test")
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })
	h.runtime = runtime
	return h
}

func (h *mcpTestRuntime) assetCount(t *testing.T) int {
	t.Helper()
	rows, err := h.database.AssetList(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func (h *mcpTestRuntime) auditPayloads(t *testing.T) []map[string]any {
	t.Helper()
	source, kind := "ai", "mcp_call"
	rows, err := h.database.AuditQuery(context.Background(), store.AuditQuery{Source: &source, Kind: &kind, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	result := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var payload map[string]any
		if err := json.Unmarshal([]byte(row.PayloadJSON), &payload); err != nil {
			t.Fatal(err)
		}
		result = append(result, payload)
	}
	return result
}

type mcpCallResult struct {
	output tools.Output
	err    error
}

func (h *mcpTestRuntime) callAsync(caller mcpserver.Caller, name, args string) chan mcpCallResult {
	done := make(chan mcpCallResult, 1)
	go func() {
		output, err := h.runtime.Call(context.Background(), caller, name, json.RawMessage(args))
		done <- mcpCallResult{output: output, err: err}
	}()
	return done
}

var mcpTestCaller = mcpserver.Caller{TokenID: "token-1", TokenName: "claude", Scope: mcpserver.ScopeOperate, ClientName: "claude-code", SessionID: "session-1"}

const mcpAssetCreateArgs = `{"kind":"ssh","name":"from-mcp","host":"10.0.0.9"}`

func TestMCPCallAsksInTheAppAndAudits(t *testing.T) {
	for _, test := range []struct {
		name         string
		allow        bool
		created      int
		confirmation string
	}{
		{name: "allowed", allow: true, created: 1, confirmation: "allowed"},
		{name: "denied", confirmation: "denied"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newMCPTestRuntime(t, guard.ReadWrite)
			done := h.callAsync(mcpTestCaller, "asset_create", mcpAssetCreateArgs)
			pending := <-h.pending
			if pending.Tool != "asset_create" || pending.TokenName != "claude" || pending.ClientName != "claude-code" || pending.Rendered == "" {
				t.Fatalf("approval = %+v", pending)
			}
			if err := h.runtime.approvals.Answer(pending.ID, mcpserver.ApprovalAnswer{Allow: test.allow}); err != nil {
				t.Fatal(err)
			}
			result := <-done
			if result.err != nil || result.output.OK != test.allow {
				t.Fatalf("call = %+v", result)
			}
			if count := h.assetCount(t); count != test.created {
				t.Fatalf("assets = %d, want %d", count, test.created)
			}
			payloads := h.auditPayloads(t)
			if len(payloads) != 1 {
				t.Fatalf("audit rows = %+v", payloads)
			}
			payload := payloads[0]
			if payload["tool"] != "asset_create" || payload["token"] != "claude" || payload["tokenId"] != "token-1" || payload["client"] != "claude-code" || payload["confirmation"] != test.confirmation || payload["ok"] != test.allow {
				t.Fatalf("audit payload = %+v", payload)
			}
			if strings.Contains(fmtJSON(t, payload), "from-mcp") {
				t.Fatalf("the MCP audit row stores raw arguments: %+v", payload)
			}
		})
	}
}

func fmtJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestMCPReadOnlyTokenNeverAsksAndIsAudited(t *testing.T) {
	h := newMCPTestRuntime(t, guard.FullAccess)
	caller := mcpTestCaller
	caller.Scope = mcpserver.ScopeReadOnly
	result := <-h.callAsync(caller, "asset_create", mcpAssetCreateArgs)
	if result.err != nil || result.output.OK {
		t.Fatalf("read-only call = %+v", result)
	}
	select {
	case pending := <-h.pending:
		t.Fatalf("a read-only token asked for confirmation: %+v", pending)
	default:
	}
	if h.assetCount(t) != 0 {
		t.Fatal("a read-only token created an asset")
	}
	payloads := h.auditPayloads(t)
	if len(payloads) != 1 || payloads[0]["ok"] != false || payloads[0]["scope"] != "read_only" {
		t.Fatalf("audit = %+v", payloads)
	}
}

func TestMCPOperateTokenStillAsksUnderFullAccess(t *testing.T) {
	h := newMCPTestRuntime(t, guard.FullAccess)
	done := h.callAsync(mcpTestCaller, "asset_create", mcpAssetCreateArgs)
	pending := <-h.pending
	if err := h.runtime.approvals.Answer(pending.ID, mcpserver.ApprovalAnswer{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; result.output.OK {
		t.Fatalf("denied call ran: %+v", result)
	}
}

func TestMCPProductionTargetNeedsEnvironmentNamesAndAStableTarget(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	h.assets["asset_create"] = "prod-asset"
	done := h.callAsync(mcpTestCaller, "asset_create", mcpAssetCreateArgs)
	pending := <-h.pending
	if !slices.Equal(pending.RequiredEnvironmentNames, []string{"production"}) {
		t.Fatalf("required names = %v", pending.RequiredEnvironmentNames)
	}
	if err := h.runtime.approvals.Answer(pending.ID, mcpserver.ApprovalAnswer{Allow: true}); err == nil {
		t.Fatal("allowed a production target without typing its environment")
	}
	// The target changes while the user confirms: the call must not run.
	h.mu.Lock()
	h.assets["asset_create"] = "other-asset"
	h.mu.Unlock()
	if err := h.runtime.approvals.Answer(pending.ID, mcpserver.ApprovalAnswer{Allow: true, EnvironmentNames: []string{"production"}}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; result.output.OK || h.assetCount(t) != 0 {
		t.Fatalf("call on a changed target = %+v", result)
	}
	if payloads := h.auditPayloads(t); len(payloads) != 1 || payloads[0]["confirmation"] != "failed" {
		t.Fatalf("audit = %+v", payloads)
	}
}

func TestMCPCallWithoutAssetEvidenceIsRefusedWithoutAsking(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	h.mu.Lock()
	delete(h.assets, "asset_create")
	h.mu.Unlock()
	result := <-h.callAsync(mcpTestCaller, "asset_create", mcpAssetCreateArgs)
	if result.output.OK || h.assetCount(t) != 0 {
		t.Fatalf("call without asset evidence = %+v", result)
	}
	select {
	case pending := <-h.pending:
		t.Fatalf("asked for a call that cannot be bound to an asset: %+v", pending)
	default:
	}
	if payloads := h.auditPayloads(t); len(payloads) != 1 || payloads[0]["confirmation"] != "failed" || payloads[0]["ok"] != false {
		t.Fatalf("audit = %+v", payloads)
	}
}

func TestMCPToolListOverHTTPLeavesOutConversationTools(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	secret, _, err := h.runtime.tokens.Create(context.Background(), "claude", mcpserver.ScopeOperate)
	if err != nil {
		t.Fatal(err)
	}
	status := h.runtime.server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: mcpserver.AddressLoopback, Port: 0})
	if !status.Running {
		t.Fatalf("status = %+v", status)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: status.URL, MaxRetries: -1, HTTPClient: &http.Client{Transport: mcpBearer(secret)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	for _, want := range []string{"list_assets", "asset_get", "asset_create", "asset_update"} {
		if !slices.Contains(names, want) {
			t.Errorf("tools lack %s: %v", want, names)
		}
	}
	for _, banned := range []string{"ask_user", "todo_write", "exit_plan_mode", "operation_result", "send_reminder", "schedule_job", "terminal_subscribe", "exec_commands", "read_file"} {
		if slices.Contains(names, banned) {
			t.Errorf("tools offer %s: %v", banned, names)
		}
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_assets", Arguments: map[string]any{}})
	if err != nil || result.IsError {
		t.Fatalf("list_assets = %+v, %v", result, err)
	}
	if payloads := h.auditPayloads(t); len(payloads) != 1 || payloads[0]["tool"] != "list_assets" || payloads[0]["token"] != "claude" || payloads[0]["client"] != "test" {
		t.Fatalf("audit = %+v", payloads)
	}
}

type mcpBearer string

func (b mcpBearer) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(request)
}
