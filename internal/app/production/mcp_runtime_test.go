package production

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/privacy"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/db"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver/mcphttp"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpTestRuntime struct {
	runtime  *mcpRuntime
	database *store.Store
	pending  chan mcpserver.Approval
	mu       sync.Mutex
	assets   map[string]string
	scopes   []tools.Scope
	// dockerLogs records the container each docker_logs call read; dockerActs the action each docker_control ran.
	dockerLogs []string
	dockerActs []string
	// containers is what docker_ps reports; logsFail makes docker_logs fail with an error naming the container.
	containers []tools.Container
	logsFail   bool
	// alwaysAsk records whether each docker_ps call ran without standing authorizations.
	alwaysAsk []bool
	// revoked names the tokens revoked while their call waited.
	revoked map[string]bool
	// sideEffects records every terminal write, tab creation and database query.
	sideEffects []string
}

// mcpTerminal and mcpDatabase record what a call would change.
type mcpTerminal struct{ h *mcpTestRuntime }

func (m mcpTerminal) note(effect string) {
	m.h.mu.Lock()
	m.h.sideEffects = append(m.h.sideEffects, effect)
	m.h.mu.Unlock()
}

func (m mcpTerminal) Snapshot(context.Context, string) (tools.Screen, error) {
	return tools.Screen{}, nil
}
func (m mcpTerminal) Write(_ context.Context, tab string, data []byte) error {
	m.note("write " + tab + " " + string(data))
	return nil
}
func (m mcpTerminal) Create(_ context.Context, session string, _ tools.CreateTerminalOptions) (tools.CreatedTab, error) {
	m.note("create " + session)
	return tools.CreatedTab{TabID: "tab-new"}, nil
}

type mcpDatabase struct{ mcpTerminal }

func (m mcpDatabase) Tables(context.Context, string, string) ([]string, error) { return nil, nil }
func (m mcpDatabase) Describe(context.Context, string, string, string) (db.TableDescribe, error) {
	return db.TableDescribe{}, nil
}
func (m mcpDatabase) Query(_ context.Context, _ string, statement string, _ uint64, _ time.Duration) (db.QueryResult, error) {
	m.note("query " + statement)
	return db.QueryResult{}, nil
}
func (m mcpDatabase) RedisScan(context.Context, string, uint64, string, uint64) (db.RedisScanResult, error) {
	return db.RedisScanResult{}, nil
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
	h := &mcpTestRuntime{database: database, pending: make(chan mcpserver.Approval, 8), assets: map[string]string{}, revoked: map[string]bool{}}
	deps.DockerPS = func(ctx context.Context, _ string) ([]tools.Container, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.alwaysAsk = append(h.alwaysAsk, guard.AlwaysAskFrom(ctx))
		return slices.Clone(h.containers), nil
	}
	deps.DockerLogs = func(_ context.Context, _ string, container string, _ int, _ string) (string, error) {
		h.mu.Lock()
		h.dockerLogs = append(h.dockerLogs, container)
		fail := h.logsFail
		h.mu.Unlock()
		if fail {
			return "", fmt.Errorf("no such container: %s", container)
		}
		return "log line of " + container, nil
	}
	deps.DockerExec = func(_ context.Context, _ string, _ string, command string) (tools.ExecResult, error) {
		return tools.ExecResult{Output: "ran " + command}, nil
	}
	deps.Terminal = mcpTerminal{h: h}
	deps.Database = mcpDatabase{mcpTerminal{h: h}}
	deps.DockerAct = func(_ context.Context, _ string, _ string, action string) error {
		h.mu.Lock()
		h.dockerActs = append(h.dockerActs, action)
		h.mu.Unlock()
		return nil
	}
	runtime := &mcpRuntime{registry: tools.NewRegistry(deps), guard: guardManager, settings: database, memories: map[string]*guard.Memory{}, maskings: map[string]*mcpMasking{}, audit: database.AuditInsert}
	runtime.requestAsset = func(_ context.Context, scope tools.Scope, tool string, args json.RawMessage) (string, error) {
		if tool == "asset_update" {
			var target struct {
				AssetID string `json:"asset_id"`
			}
			_ = json.Unmarshal(args, &target)
			return target.AssetID, nil
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if scope.SessionID != "" {
			return h.assets["session:"+scope.SessionID], nil
		}
		return h.assets[tool], nil
	}
	runtime.validateScope = func(_ context.Context, scope tools.Scope) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.scopes = append(h.scopes, scope)
		if scope.SessionID == "gone" {
			return errors.New("the session does not exist")
		}
		return nil
	}
	runtime.connections = func(context.Context) []db.OpenConnection {
		return []db.OpenConnection{{ConnID: "conn-1", AssetID: "db-asset", Kind: "postgres"}}
	}
	runtime.environment = func(_ context.Context, assetID string) ([]string, error) {
		if assetID == "prod-asset" {
			return []string{"production"}, nil
		}
		return nil, nil
	}
	runtime.tokens = mcpserver.NewTokens(database, nil)
	runtime.tokenExists = func(_ context.Context, id string) (bool, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return !h.revoked[id], nil
	}
	runtime.approvals = mcpserver.NewApprovals(time.Minute, nil, func(_ string, pending []mcpserver.Approval) {
		if len(pending) > 0 {
			h.pending <- pending[len(pending)-1]
		}
	})
	runtime.server = mcphttp.New(runtime.tokens, runtime.approvals, runtime, "test")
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
	mcpserver.CallResult
	err error
}

// ok reports a call that ran and succeeded.
func (r mcpCallResult) ok() bool { return r.err == nil && !r.IsError }

func (h *mcpTestRuntime) callAsync(caller mcpserver.Caller, name, args string) chan mcpCallResult {
	done := make(chan mcpCallResult, 1)
	go func() {
		result, err := h.runtime.Call(context.Background(), caller, name, json.RawMessage(args))
		done <- mcpCallResult{CallResult: result, err: err}
	}()
	return done
}

func (h *mcpTestRuntime) call(t *testing.T, name, args string) mcpCallResult {
	t.Helper()
	select {
	case result := <-h.callAsync(mcpTestCaller, name, args):
		return result
	case pending := <-h.pending:
		t.Fatalf("%s asked for confirmation: %+v", name, pending)
		return mcpCallResult{}
	}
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
			if err := h.runtime.approvals.Answer("", pending.ID, mcpserver.ApprovalAnswer{Allow: test.allow}); err != nil {
				t.Fatal(err)
			}
			result := <-done
			if result.ok() != test.allow {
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
	if result.ok() {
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
	if err := h.runtime.approvals.Answer("", pending.ID, mcpserver.ApprovalAnswer{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; result.ok() {
		t.Fatalf("denied call ran: %+v", result)
	}
}

const mcpDockerStopArgs = `{"session_id":"s1","container_id":"web","action":"stop"}`

func TestMCPProductionTargetNeedsEnvironmentNamesAndAStableTarget(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	h.assets["session:s1"] = "prod-asset"
	done := h.callAsync(mcpTestCaller, "docker_control", mcpDockerStopArgs)
	pending := <-h.pending
	if !slices.Equal(pending.RequiredEnvironmentNames, []string{"production"}) {
		t.Fatalf("required names = %v", pending.RequiredEnvironmentNames)
	}
	if err := h.runtime.approvals.Answer("", pending.ID, mcpserver.ApprovalAnswer{Allow: true}); err == nil {
		t.Fatal("allowed a production target without typing its environment")
	}
	// The session's asset changes while the user confirms: the call must not run.
	h.mu.Lock()
	h.assets["session:s1"] = "other-asset"
	h.mu.Unlock()
	if err := h.runtime.approvals.Answer("", pending.ID, mcpserver.ApprovalAnswer{Allow: true, EnvironmentNames: []string{"production"}}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; result.ok() || len(h.dockerActs) != 0 {
		t.Fatalf("call on a changed target = %+v, acts %v", result, h.dockerActs)
	}
	if payloads := h.auditPayloads(t); len(payloads) != 1 || payloads[0]["confirmation"] != "failed" {
		t.Fatalf("audit = %+v", payloads)
	}
}

func TestMCPHostCallWithoutAssetEvidenceIsRefusedWithoutAsking(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	result := h.call(t, "docker_control", mcpDockerStopArgs)
	if result.ok() || len(h.dockerActs) != 0 {
		t.Fatalf("call without asset evidence = %+v", result)
	}
	if payloads := h.auditPayloads(t); len(payloads) != 1 || payloads[0]["confirmation"] != "failed" || payloads[0]["ok"] != false {
		t.Fatalf("audit = %+v", payloads)
	}
}

func TestMCPHostToolsRunOnTheNamedTarget(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	h.assets["session:s1"] = "lab-asset"
	if result := h.call(t, "docker_logs", `{"container_id":"web"}`); result.ok() || !strings.Contains(result.Text, "session_id") {
		t.Fatalf("call without session_id = %+v", result)
	}
	if result := h.call(t, "docker_logs", `{"session_id":"gone","container_id":"web"}`); result.ok() {
		t.Fatalf("call on an unknown session = %+v", result)
	}
	if len(h.dockerLogs) != 0 {
		t.Fatalf("docker_logs ran without a valid target: %v", h.dockerLogs)
	}
	if result := h.call(t, "docker_logs", `{"session_id":"s1","container_id":"web"}`); !result.ok() || !strings.Contains(result.Text, "log line") {
		t.Fatalf("docker_logs = %+v", result)
	}
	if !slices.Equal(h.dockerLogs, []string{"web"}) || h.scopes[len(h.scopes)-1] != (tools.Scope{SessionID: "s1"}) {
		t.Fatalf("logs %v scopes %+v", h.dockerLogs, h.scopes)
	}
	// A confirming host call asks in the app and runs once allowed.
	done := h.callAsync(mcpTestCaller, "docker_control", mcpDockerStopArgs)
	pending := <-h.pending
	if pending.Tool != "docker_control" || len(pending.RequiredEnvironmentNames) != 0 {
		t.Fatalf("approval = %+v", pending)
	}
	if err := h.runtime.approvals.Answer("", pending.ID, mcpserver.ApprovalAnswer{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; !result.ok() || !slices.Equal(h.dockerActs, []string{"stop"}) {
		t.Fatalf("docker_control = %+v, acts %v", result, h.dockerActs)
	}
	if result := h.call(t, mcpConnectionsTool, `{}`); !result.ok() || !strings.Contains(result.Text, "conn-1") {
		t.Fatalf("connections = %+v", result)
	}
}

func TestMCPAssetUpdateShowsTheChangeAndProductionNeedsNames(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	done := h.callAsync(mcpTestCaller, "asset_create", mcpAssetCreateArgs)
	pending := <-h.pending
	if pending.PreviewTitle == "" || !strings.Contains(pending.PreviewAfter, "10.0.0.9") || pending.PreviewBefore != "" || len(pending.RequiredEnvironmentNames) != 0 {
		t.Fatalf("create approval = %+v", pending)
	}
	if err := h.runtime.approvals.Answer("", pending.ID, mcpserver.ApprovalAnswer{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; !result.ok() {
		t.Fatalf("create = %+v", result)
	}
	rows, err := h.database.AssetList(context.Background(), false)
	if err != nil || len(rows) != 1 {
		t.Fatalf("assets = %v, %v", rows, err)
	}
	created := h.call(t, "asset_get", `{"asset_id":"`+rows[0].ID+`"}`)
	var version int64
	for _, line := range strings.Split(created.Text, "\\n") {
		if _, err := fmt.Sscanf(strings.TrimSpace(line), "version: %d", &version); err == nil {
			break
		}
	}
	h.runtime.environment = func(_ context.Context, assetID string) ([]string, error) {
		if assetID == rows[0].ID {
			return []string{"production"}, nil
		}
		return nil, nil
	}
	update := fmt.Sprintf(`{"asset_id":%q,"expected_version":%d,"host":"10.0.0.10"}`, rows[0].ID, version)
	done = h.callAsync(mcpTestCaller, "asset_update", update)
	pending = <-h.pending
	if !strings.Contains(pending.PreviewBefore, "10.0.0.9") || !strings.Contains(pending.PreviewAfter, "10.0.0.10") || !slices.Equal(pending.RequiredEnvironmentNames, []string{"production"}) {
		t.Fatalf("update approval = %+v (asset_get %q)", pending, created.Text)
	}
	if err := h.runtime.approvals.Answer("", pending.ID, mcpserver.ApprovalAnswer{Allow: true, EnvironmentNames: []string{"production"}}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; !result.ok() {
		t.Fatalf("update = %+v", result)
	}
}

// privacyDetector finds the given values, like the local privacy model finds private data.
type privacyDetector []string

func (d privacyDetector) Detect(_ context.Context, text string) ([]privacy.Span, error) {
	var spans []privacy.Span
	for _, value := range d {
		for offset := 0; offset < len(text); {
			at := strings.Index(text[offset:], value)
			if at < 0 {
				break
			}
			at += offset
			spans = append(spans, privacy.Span{Start: at, End: at + len(value), Label: "common_secret", Score: 1})
			offset = at + len(value)
		}
	}
	return spans, nil
}

// failingDetector fails on text containing its trigger, or on every text without one.
type failingDetector struct{ trigger string }

func (d failingDetector) Detect(_ context.Context, text string) ([]privacy.Span, error) {
	if d.trigger == "" || strings.Contains(text, d.trigger) {
		return nil, errors.New("model broke")
	}
	return nil, nil
}

func TestMCPResultsAreMaskedAndPlaceholdersRestored(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	h.containers = []tools.Container{{ID: "c1", Name: "alice-db.internal", Image: "postgres", State: "running"}}
	h.runtime.privacy = func(ctx context.Context) (*privacy.Exchange, error) {
		if privacy.ConversationID(ctx) != "mcp:session-1" {
			t.Errorf("masking scope = %q", privacy.ConversationID(ctx))
		}
		return privacy.NewScopedExchange(privacyDetector{"alice-db.internal"}, [32]byte{7})
	}
	listed := h.call(t, "docker_ps", `{"session_id":"s1"}`)
	if !listed.ok() || strings.Contains(listed.Text, "alice-db.internal") || !strings.Contains(listed.Text, "<SECRET_") {
		t.Fatalf("docker_ps result reached the client unmasked: %+v", listed)
	}
	start := strings.Index(listed.Text, "<SECRET_")
	placeholder := listed.Text[start : start+strings.Index(listed.Text[start:], ">")+1]
	if result := h.call(t, "docker_logs", `{"session_id":"s1","container_id":"`+placeholder+`"}`); !result.ok() {
		t.Fatalf("docker_logs = %+v", result)
	}
	if !slices.Equal(h.dockerLogs, []string{"alice-db.internal"}) {
		t.Fatalf("the placeholder was not restored for the tool: %v", h.dockerLogs)
	}
	// Masking switched off keeps the session's placeholders working but no longer masks.
	h.runtime.privacy = func(context.Context) (*privacy.Exchange, error) { return nil, nil }
	if result := h.call(t, "docker_ps", `{"session_id":"s1"}`); !strings.Contains(result.Text, "alice-db.internal") {
		t.Fatalf("masking off = %+v", result)
	}
}

func TestMCPMaskingFailureFailsClosed(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	h.containers = []tools.Container{{ID: "c1", Name: "private-name", Image: "postgres", State: "running"}}
	h.runtime.privacy = func(context.Context) (*privacy.Exchange, error) { return nil, errors.New("no model chosen") }
	if result := h.call(t, "docker_logs", `{"session_id":"s1","container_id":"web"}`); result.ok() || len(h.dockerLogs) != 0 {
		t.Fatalf("a call ran although masking failed: %+v, logs %v", result, h.dockerLogs)
	}
	h.runtime.privacy = func(context.Context) (*privacy.Exchange, error) {
		return privacy.NewScopedExchange(failingDetector{}, [32]byte{8})
	}
	if result := h.call(t, "docker_logs", `{"session_id":"s1","container_id":"web"}`); result.ok() || len(h.dockerLogs) != 0 {
		t.Fatalf("a call ran although the privacy model failed: %+v, logs %v", result, h.dockerLogs)
	}
	// The model fails only on the result: the call ran, and its result is withheld.
	h.runtime.privacy = func(context.Context) (*privacy.Exchange, error) {
		return privacy.NewScopedExchange(failingDetector{trigger: "private-name"}, [32]byte{9})
	}
	result := h.call(t, "docker_ps", `{"session_id":"s1"}`)
	if !result.IsError || strings.Contains(result.Text, "private-name") || !strings.Contains(result.Text, "withheld") {
		t.Fatalf("an unmasked result reached the client: %+v", result)
	}
	payloads := h.auditPayloads(t)
	if len(payloads) != 3 {
		t.Fatalf("audit = %+v", payloads)
	}
}

func TestMCPToolListOverHTTPLeavesOutConversationTools(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	secret, _, err := h.runtime.tokens.Create(context.Background(), "", mcpserver.TokenSpec{Name: "claude", Scope: mcpserver.ScopeOperate})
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
	for _, want := range []string{"list_assets", "asset_get", "asset_create", "asset_update", "docker_ps", "docker_logs", "docker_control", mcpConnectionsTool} {
		if !slices.Contains(names, want) {
			t.Errorf("tools lack %s: %v", want, names)
		}
	}
	for _, banned := range []string{"ask_user", "todo_write", "exit_plan_mode", "operation_result", "send_reminder", "schedule_job", "list_scheduled_jobs", "terminal_subscribe"} {
		if slices.Contains(names, banned) {
			t.Errorf("tools offer %s: %v", banned, names)
		}
	}
	for _, tool := range listed.Tools {
		if tool.Name != "docker_ps" {
			continue
		}
		schema, _ := json.Marshal(tool.InputSchema)
		if !strings.Contains(string(schema), `"required":["session_id"]`) {
			t.Errorf("docker_ps schema does not require session_id: %s", schema)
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

func TestMCPRestoredValuesAreMaskedAgainWhereverTheyEcho(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	h.containers = []tools.Container{{ID: "c1", Name: "PASSWORD=hunter22secret", Image: "postgres", State: "running"}}
	h.assets["session:s1"] = "lab-asset"
	h.runtime.privacy = func(context.Context) (*privacy.Exchange, error) {
		return privacy.NewScopedExchange(contextDetector{}, [32]byte{3})
	}
	reader := mcpTestCaller
	reader.Scope = mcpserver.ScopeReadOnly
	call := func(caller mcpserver.Caller, name, args string) mcpCallResult {
		t.Helper()
		select {
		case result := <-h.callAsync(caller, name, args):
			return result
		case pending := <-h.pending:
			t.Fatalf("%s asked: %+v", name, pending)
			return mcpCallResult{}
		}
	}
	listed := call(reader, "docker_ps", `{"session_id":"s1"}`)
	if strings.Contains(listed.Text, "hunter22secret") || !strings.Contains(listed.Text, "<SECRET_") {
		t.Fatalf("docker_ps = %+v", listed)
	}
	start := strings.Index(listed.Text, "<SECRET_")
	placeholder := listed.Text[start : start+strings.Index(listed.Text[start:], ">")+1]
	// The tool gets the real value, and its echo out of the PASSWORD= context is masked again.
	echoed := call(reader, "docker_logs", `{"session_id":"s1","container_id":"`+placeholder+`"}`)
	if !slices.Contains(h.dockerLogs, "hunter22secret") || strings.Contains(echoed.Text, "hunter22secret") || !strings.Contains(echoed.Text, placeholder) {
		t.Fatalf("docker_logs echo = %+v (tool got %v)", echoed, h.dockerLogs)
	}
	// The same holds for an error text naming the value.
	h.mu.Lock()
	h.logsFail = true
	h.mu.Unlock()
	failed := call(reader, "docker_logs", `{"session_id":"s1","container_id":"`+placeholder+`"}`)
	if strings.Contains(failed.Text, "hunter22secret") || !strings.Contains(failed.Text, placeholder) {
		t.Fatalf("docker_logs error = %+v", failed)
	}
	for _, payload := range h.auditPayloads(t) {
		if strings.Contains(fmtJSON(t, payload), "hunter22secret") {
			t.Fatalf("an audit row keeps the secret: %+v", payload)
		}
	}
	// A command echoing the value, confirmed in the app, is masked too.
	done := h.callAsync(mcpTestCaller, "docker_exec", `{"session_id":"s1","container_id":"c1","cmd":"echo `+placeholder+`"}`)
	pending := <-h.pending
	if err := h.runtime.approvals.Answer("", pending.ID, mcpserver.ApprovalAnswer{Allow: true}); err != nil {
		t.Fatal(err)
	}
	executed := <-done
	if !executed.ok() || strings.Contains(executed.Text, "hunter22secret") || !strings.Contains(executed.Text, "ran echo "+placeholder) {
		t.Fatalf("docker_exec echo = %+v", executed)
	}
}

// contextDetector finds a secret only right after PASSWORD=, like a model that needs context.
type contextDetector struct{}

func (contextDetector) Detect(_ context.Context, text string) ([]privacy.Span, error) {
	var spans []privacy.Span
	for offset := 0; ; {
		at := strings.Index(text[offset:], "PASSWORD=")
		if at < 0 {
			return spans, nil
		}
		start := offset + at + len("PASSWORD=")
		end := start
		for end < len(text) && strings.IndexByte(" \"\n\\", text[end]) < 0 {
			end++
		}
		if end > start {
			spans = append(spans, privacy.Span{Start: start, End: end, Label: "common_secret", Score: 1})
		}
		offset = end
	}
}

func TestMCPReadOnlyTokenCannotChangeTerminalsOrDatabases(t *testing.T) {
	h := newMCPTestRuntime(t, guard.FullAccess)
	h.assets["session:s1"] = "lab-asset"
	reader := mcpTestCaller
	reader.Scope = mcpserver.ScopeReadOnly
	for _, call := range []struct{ name, args string }{
		{"send_keys", `{"tab_id":"tab-1","keys":"rm -rf /\n"}`},
		{"terminal_create", `{"asset_id":"lab-asset"}`},
		{"terminal_create", `{"session_id":"s1"}`},
		{"db_query", `{"conn_id":"conn-1","sql":"DELETE FROM users"}`},
	} {
		select {
		case result := <-h.callAsync(reader, call.name, call.args):
			if result.ok() {
				t.Errorf("read-only %s %s ran: %+v", call.name, call.args, result)
			}
		case pending := <-h.pending:
			t.Fatalf("read-only %s asked instead of refusing: %+v", call.name, pending)
		}
	}
	if len(h.sideEffects) != 0 {
		t.Fatalf("read-only calls changed something: %v", h.sideEffects)
	}
}

func TestMCPOperateTokensIgnoreStandingAuthorizations(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	for _, scope := range []mcpserver.TokenScope{mcpserver.ScopeOperate, mcpserver.ScopeReadOnly, mcpserver.ScopeFull} {
		caller := mcpTestCaller
		caller.Scope = scope
		if result := <-h.callAsync(caller, "docker_ps", `{"session_id":"s1"}`); !result.ok() {
			t.Fatalf("%s docker_ps = %+v", scope, result)
		}
	}
	if !slices.Equal(h.alwaysAsk, []bool{true, true, false}) {
		t.Fatalf("always-ask per scope = %v, want operate and read-only only", h.alwaysAsk)
	}
}

func TestMCPCallDoesNotRunWhenItsTokenWasRevokedWhileItWaited(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	h.assets["session:s1"] = "lab-asset"
	done := h.callAsync(mcpTestCaller, "docker_control", mcpDockerStopArgs)
	pending := <-h.pending
	if pending.TokenID != mcpTestCaller.TokenID {
		t.Fatalf("approval token = %q", pending.TokenID)
	}
	h.mu.Lock()
	h.revoked[mcpTestCaller.TokenID] = true
	h.mu.Unlock()
	if err := h.runtime.approvals.Answer("", pending.ID, mcpserver.ApprovalAnswer{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; result.ok() || len(h.dockerActs) != 0 {
		t.Fatalf("a revoked token's call ran: %+v, acts %v", result, h.dockerActs)
	}
}

func TestMCPSessionMaskingForgetsTheOldestValuesTogether(t *testing.T) {
	h := newMCPTestRuntime(t, guard.ReadWrite)
	h.assets["session:s1"] = "lab-asset"
	h.runtime.privacy = func(context.Context) (*privacy.Exchange, error) {
		return privacy.NewScopedExchange(contextDetector{}, [32]byte{4})
	}
	h.runtime.masking(mcpTestCaller.SessionID).maxValues = 1
	reader := mcpTestCaller
	reader.Scope = mcpserver.ScopeReadOnly
	call := func(name, args string) mcpCallResult {
		t.Helper()
		select {
		case result := <-h.callAsync(reader, name, args):
			return result
		case pending := <-h.pending:
			t.Fatalf("%s asked: %+v", name, pending)
			return mcpCallResult{}
		}
	}
	placeholderOf := func(text string) string {
		t.Helper()
		start := strings.Index(text, "<SECRET_")
		if start < 0 {
			t.Fatalf("no placeholder in %s", text)
		}
		return text[start : start+strings.Index(text[start:], ">")+1]
	}
	h.mu.Lock()
	h.containers = []tools.Container{{ID: "c1", Name: "PASSWORD=firstsecret1", Image: "postgres", State: "running"}}
	h.mu.Unlock()
	old := placeholderOf(call("docker_ps", `{"session_id":"s1"}`).Text)
	h.mu.Lock()
	h.containers = []tools.Container{{ID: "c2", Name: "PASSWORD=secondsecret2", Image: "postgres", State: "running"}}
	h.mu.Unlock()
	held := placeholderOf(call("docker_ps", `{"session_id":"s1"}`).Text)
	if held == old {
		t.Fatalf("both values share %s", held)
	}
	// The evicted placeholder no longer restores: it stays a literal placeholder, which is no container ID.
	evicted := call("docker_logs", `{"session_id":"s1","container_id":"`+old+`"}`)
	if evicted.ok() || strings.Contains(evicted.Text, "firstsecret1") {
		t.Fatalf("evicted placeholder = %+v", evicted)
	}
	// The held one restores and its echo is masked again.
	echoed := call("docker_logs", `{"session_id":"s1","container_id":"`+held+`"}`)
	h.mu.Lock()
	logs := append([]string(nil), h.dockerLogs...)
	h.mu.Unlock()
	if slices.Contains(logs, "firstsecret1") || !slices.Equal(logs, []string{"secondsecret2"}) {
		t.Fatalf("tool got %v", logs)
	}
	if strings.Contains(echoed.Text, "secondsecret2") || !strings.Contains(echoed.Text, held) {
		t.Fatalf("held echo = %+v", echoed)
	}
}
