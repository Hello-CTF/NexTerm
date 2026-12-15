package production

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver/mcphttp"
	"github.com/Hello-CTF/NexTerm/internal/server"
	"github.com/Hello-CTF/NexTerm/internal/session"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
	"github.com/Hello-CTF/NexTerm/internal/transport/local"
	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpServerHarness runs the browser-mode server with its MCP endpoint, two accounts and their tokens.
type mcpServerHarness struct {
	database *store.Store
	accounts *account.Accounts
	runtime  *mcpRuntime
	http     *httptest.Server
	alice    *account.User
	bob      *account.User
}

func newMCPServerHarness(t *testing.T, approvalTTL time.Duration) *mcpServerHarness {
	t.Helper()
	ctx := context.Background()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	accounts := account.New(database.GORM())
	alice, err := accounts.CreateUser(ctx, "alice", "", "synthetic-password-1")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := accounts.CreateUser(ctx, "bob", "", "synthetic-password-1")
	if err != nil {
		t.Fatal(err)
	}
	guardManager, err := guard.NewManager(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []*account.User{alice, bob} {
		ownerCtx := ipc.WithUserID(ctx, user.ID)
		if err := guardManager.Set(ownerCtx, guard.Config{Mode: guard.ReadWrite}); err != nil {
			t.Fatal(err)
		}
		host := "10.0.0.1"
		if _, err := database.AssetCreate(ownerCtx, store.AssetInput{Kind: "ssh", Name: user.Username + "-host", Host: &host}); err != nil {
			t.Fatal(err)
		}
	}
	deps := tools.WithStore(tools.Dependencies{}, database, nil)
	deps.Assets = tools.NewStoreAssetAdmin(database, func(context.Context) {})
	deps.DockerPS = func(context.Context, string) ([]tools.Container, error) { return []tools.Container{}, nil }
	broker := server.NewEventBroker()
	runtime := &mcpRuntime{
		registry: tools.NewRegistry(deps), guard: guardManager, settings: database, memories: map[string]*guard.Memory{}, maskings: map[string]*mcpMasking{},
		audit: database.AuditInsert, serverMode: true,
	}
	runtime.requestAsset = func(_ context.Context, _ tools.Scope, tool string, args json.RawMessage) (string, error) {
		return mcpRequestAssetForTest(tool, args), nil
	}
	runtime.validateScope = func(context.Context, tools.Scope) error { return errors.New("no host-bound targets in this test") }
	runtime.environment = func(context.Context, string) ([]string, error) { return nil, nil }
	runtime.dbTokens = mcpserver.NewDBTokens(database.GORM(), nil)
	runtime.tokens = runtime.dbTokens
	runtime.tokenExists = runtime.tokens.Exists
	runtime.approvals = mcpserver.NewApprovals(approvalTTL, nil, func(ownerID string, pending []mcpserver.Approval) {
		_ = ipc.Emit(ipc.WithEventOwner(context.Background(), ownerID), broker, ipc.TopicMCPApprovals, newMCPApprovalsDTO(pending))
	})
	handler, err := mcphttp.NewHandler(mcpserver.HandlerConfig{Authenticate: runtime.authenticate, Approvals: runtime.approvals, Executor: runtime, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	runtime.handler = handler
	dispatcher := ipc.NewDispatcher()
	if err := registerMCPCommands(dispatcher, runtime); err != nil {
		t.Fatal(err)
	}
	transport, err := server.New(server.Config{
		Options:    server.Options{Listen: "127.0.0.1:0", Auth: server.AuthOn, DataDir: t.TempDir()},
		Dispatcher: dispatcher,
		Accounts:   accounts,
		Events:     broker,
		Channels: server.ChannelBinderFunc(func(string) (server.ChannelReceiver, error) {
			return nil, errors.New("no channels in this test")
		}),
		MCP: &ServerMCP{runtime: runtime},
		AuditFunc: func(ctx context.Context, source, kind string, payload map[string]any) error {
			return database.AuditInsert(ctx, store.AuditInput{Source: source, Kind: kind, Payload: payload})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(transport.Handler())
	t.Cleanup(func() {
		// Open MCP streams end with their sessions, so the test server can close.
		_ = runtime.Shutdown(context.Background())
		httpServer.CloseClientConnections()
		httpServer.Close()
		_ = transport.Close()
	})
	if err := accounts.SetMCPEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	return &mcpServerHarness{database: database, accounts: accounts, runtime: runtime, http: httpServer, alice: alice, bob: bob}
}

func mcpRequestAssetForTest(tool string, args json.RawMessage) string {
	if tool != "asset_update" {
		return ""
	}
	var target struct {
		AssetID string `json:"asset_id"`
	}
	_ = json.Unmarshal(args, &target)
	return target.AssetID
}

func (h *mcpServerHarness) token(t *testing.T, user *account.User, name string, scope mcpserver.TokenScope) (string, mcpserver.TokenInfo) {
	t.Helper()
	secret, info, err := h.runtime.dbTokens.Create(context.Background(), user.ID, mcpserver.TokenSpec{Name: name, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	return secret, info
}

func (h *mcpServerHarness) connect(t *testing.T, secret string) (*mcp.ClientSession, error) {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "server-test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: h.http.URL + mcpserver.Path, MaxRetries: -1, HTTPClient: &http.Client{Transport: mcpBearer(secret)}}, nil)
	if err == nil {
		t.Cleanup(func() { _ = session.Close() })
	}
	return session, err
}

// probe sends an MCP initialize request with the secret and returns the status and the body the client reads.
func (h *mcpServerHarness) probe(t *testing.T, secret string) (int, string) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"probe","version":"1"}}}`
	request, err := http.NewRequest(http.MethodPost, h.http.URL+mcpserver.Path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var text strings.Builder
	_, _ = io.Copy(&text, io.LimitReader(response.Body, 4096))
	return response.StatusCode, text.String()
}

// refused asserts a request with the secret is refused with the status and a body naming the reason.
func (h *mcpServerHarness) refused(t *testing.T, secret string, status int, reason string) {
	t.Helper()
	got, body := h.probe(t, secret)
	if got != status || !strings.Contains(body, reason) {
		t.Fatalf("probe = %d %q, want %d naming %q", got, body, status, reason)
	}
}

func (h *mcpServerHarness) mustConnect(t *testing.T, secret string) *mcp.ClientSession {
	t.Helper()
	session, err := h.connect(t, secret)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func callText(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) (string, bool, error) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", false, err
	}
	var text strings.Builder
	for _, content := range result.Content {
		if part, ok := content.(*mcp.TextContent); ok {
			text.WriteString(part.Text)
		}
	}
	return text.String(), result.IsError, nil
}

// login issues a browser login session for the user and returns its cookie and CSRF token.
func (h *mcpServerHarness) login(t *testing.T, user *account.User) (*http.Cookie, string) {
	t.Helper()
	token, session, err := h.accounts.IssueSession(context.Background(), user.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	csrf, err := h.accounts.CSRFToken(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: "nexterm_session", Value: token}, csrf
}

func (h *mcpServerHarness) rpc(t *testing.T, cookie *http.Cookie, csrf, command string, args any) ipc.Response {
	t.Helper()
	body, err := json.Marshal(map[string]any{"cmd": command, "args": args})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, h.http.URL+"/rpc", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-NexTerm-CSRF", csrf)
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var decoded ipc.Response
	if err := json.NewDecoder(response.Body).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

// events opens the user's event stream and returns the MCP approval lists it receives.
func (h *mcpServerHarness) events(t *testing.T, cookie *http.Cookie) <-chan []mcpserver.Approval {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	header := http.Header{}
	header.Add("Cookie", cookie.String())
	connection, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.http.URL, "http")+"/ws/events", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	received := make(chan []mcpserver.Approval, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, data, err := connection.Read(ctx)
			if err != nil {
				return
			}
			var event struct {
				Event   string          `json:"event"`
				Payload mcpApprovalsDTO `json:"payload"`
			}
			if json.Unmarshal(data, &event) != nil || event.Event != string(ipc.TopicMCPApprovals) {
				continue
			}
			pending := make([]mcpserver.Approval, 0, len(event.Payload.Pending))
			for _, approval := range event.Payload.Pending {
				pending = append(pending, mcpserver.Approval(approval))
			}
			received <- pending
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = connection.CloseNow()
		<-done
	})
	// The stream counts as open once the server tracks it.
	deadline := time.Now().Add(5 * time.Second)
	for !h.runtime.accounts.Load().Present(h.userOf(cookie)) {
		if time.Now().After(deadline) {
			t.Fatal("the event stream did not open")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return received
}

func (h *mcpServerHarness) userOf(cookie *http.Cookie) string {
	identity, err := h.accounts.CheckSession(context.Background(), cookie.Value)
	if err != nil {
		return ""
	}
	return identity.UserID
}

func TestMCPServerRunsEachCallAsTheTokensAccount(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	aliceSecret, _ := h.token(t, h.alice, "claude", mcpserver.ScopeReadOnly)
	bobSecret, _ := h.token(t, h.bob, "claude", mcpserver.ScopeReadOnly)
	for _, test := range []struct {
		secret, own, other string
	}{{aliceSecret, "alice-host", "bob-host"}, {bobSecret, "bob-host", "alice-host"}} {
		session := h.mustConnect(t, test.secret)
		text, isError, err := callText(t, session, "list_assets", map[string]any{})
		if err != nil || isError {
			t.Fatalf("list_assets = %q, %v, %v", text, isError, err)
		}
		if !strings.Contains(text, test.own) || strings.Contains(text, test.other) {
			t.Fatalf("list_assets of %s = %s", test.own, text)
		}
	}
	source, kind := "ai", "mcp_call"
	rows, err := h.database.AuditQuery(ipc.WithUserID(context.Background(), h.alice.ID), store.AuditQuery{Source: &source, Kind: &kind, Limit: 10})
	if err != nil || len(rows) != 1 {
		t.Fatalf("alice's audit rows = %d, %v", len(rows), err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(rows[0].PayloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["userId"] != h.alice.ID || payload["token"] != "claude" || payload["client"] != "server-test" {
		t.Fatalf("audit payload = %+v", payload)
	}
}

func TestMCPServerScopeLimitsTheCall(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	secret, _ := h.token(t, h.alice, "reader", mcpserver.ScopeReadOnly)
	session := h.mustConnect(t, secret)
	text, isError, err := callText(t, session, "asset_create", map[string]any{"kind": "ssh", "name": "from-mcp", "host": "10.0.0.9"})
	if err != nil || !isError {
		t.Fatalf("read-only asset_create = %q, %v, %v", text, isError, err)
	}
	rows, err := h.database.AssetList(ipc.WithUserID(context.Background(), h.alice.ID), false)
	if err != nil || len(rows) != 1 {
		t.Fatalf("alice's assets = %d, %v", len(rows), err)
	}
}

func TestMCPServerRefusesBlockedAccountsAndKeepsTokensAcrossSignOut(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	ctx := context.Background()
	secret, _ := h.token(t, h.alice, "claude", mcpserver.ScopeReadOnly)
	session := h.mustConnect(t, secret)

	// Signing out everywhere ends login sessions, not tokens.
	if _, err := h.accounts.RevokeUserSessions(ctx, h.alice.ID, ""); err != nil {
		t.Fatal(err)
	}
	h.accounts.BumpEpoch(h.alice.ID)
	if _, isError, err := callText(t, session, "list_assets", map[string]any{}); err != nil || isError {
		t.Fatalf("after signing out everywhere: %v, %v", isError, err)
	}

	// Two-factor authentication required by the administrator locks an account without it.
	if err := h.accounts.SetMFARequired(ctx, true); err != nil {
		t.Fatal(err)
	}
	h.refused(t, secret, http.StatusUnauthorized, "two-factor")
	if err := h.accounts.SetMFARequired(ctx, false); err != nil {
		t.Fatal(err)
	}

	// Disabling the account ends its open session at once and refuses new ones.
	if err := h.accounts.SetUserDisabled(ctx, h.alice.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, isError, err := callText(t, session, "list_assets", map[string]any{}); err == nil && !isError {
		t.Fatal("a disabled account's session still calls tools")
	}
	h.refused(t, secret, http.StatusUnauthorized, "disabled")
	if err := h.accounts.SetUserDisabled(ctx, h.alice.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.connect(t, secret); err != nil {
		t.Fatalf("connect after enabling again = %v", err)
	}

	// A pending password reset blocks the tokens too.
	if err := h.accounts.AdminResetUser(ctx, h.alice.ID); err != nil {
		t.Fatal(err)
	}
	h.refused(t, secret, http.StatusUnauthorized, "password reset")

	// Deleting an account removes its tokens.
	bobSecret, _ := h.token(t, h.bob, "claude", mcpserver.ScopeReadOnly)
	if _, err := h.accounts.BeginDeleteUser(ctx, h.bob.ID, ""); err != nil {
		t.Fatal(err)
	}
	h.refused(t, bobSecret, http.StatusUnauthorized, "being deleted")
	if err := h.accounts.PurgeUser(ctx, h.bob.ID); err != nil {
		t.Fatal(err)
	}
	if listed, err := h.runtime.dbTokens.ListAll(ctx); err != nil || len(listed) != 1 {
		t.Fatalf("tokens after deleting bob = %+v, %v", listed, err)
	}
}

func TestMCPServerSwitchAndAdminRevoke(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	ctx := context.Background()
	secret, info := h.token(t, h.alice, "claude", mcpserver.ScopeReadOnly)
	session := h.mustConnect(t, secret)

	if err := h.accounts.SetMCPEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	h.refused(t, secret, http.StatusForbidden, "turned off")
	if _, _, err := callText(t, session, "list_assets", map[string]any{}); err == nil {
		t.Fatal("an open session kept calling after MCP was turned off")
	}
	if err := h.accounts.SetMCPEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	session = h.mustConnect(t, secret)
	revoked, err := (&ServerMCP{runtime: h.runtime}).AdminRevoke(ctx, info.ID)
	if err != nil || revoked.OwnerID != h.alice.ID || revoked.ID != info.ID {
		t.Fatalf("admin revoke = %+v, %v", revoked, err)
	}
	if _, _, err := callText(t, session, "list_assets", map[string]any{}); err == nil {
		t.Fatal("a revoked token's session kept calling")
	}
	if _, err := h.connect(t, secret); err == nil {
		t.Fatal("a revoked token connected")
	}
}

func TestMCPServerAsksOnlyTheTokensAccount(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	secret, _ := h.token(t, h.alice, "claude", mcpserver.ScopeOperate)
	aliceCookie, aliceCSRF := h.login(t, h.alice)
	bobCookie, bobCSRF := h.login(t, h.bob)
	aliceEvents := h.events(t, aliceCookie)
	bobEvents := h.events(t, bobCookie)
	session := h.mustConnect(t, secret)

	type callResult struct {
		text    string
		isError bool
		err     error
	}
	done := make(chan callResult, 1)
	go func() {
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "asset_create", Arguments: map[string]any{"kind": "ssh", "name": "from-mcp", "host": "10.0.0.9"}})
		if err != nil {
			done <- callResult{err: err}
			return
		}
		text, _ := result.Content[0].(*mcp.TextContent)
		done <- callResult{text: text.Text, isError: result.IsError}
	}()
	var pending []mcpserver.Approval
	select {
	case pending = <-aliceEvents:
	case <-time.After(10 * time.Second):
		t.Fatal("alice was not asked")
	}
	if len(pending) != 1 || pending[0].Tool != "asset_create" || pending[0].TokenName != "claude" {
		t.Fatalf("alice's approvals = %+v", pending)
	}
	select {
	case other := <-bobEvents:
		t.Fatalf("bob heard alice's approvals: %+v", other)
	default:
	}
	// Bob can neither list nor answer alice's approval.
	if listed := h.rpc(t, bobCookie, bobCSRF, "mcp_approval_list", map[string]any{}); !listed.OK || strings.Contains(string(mustJSON(t, listed.Data)), pending[0].ID) {
		t.Fatalf("bob's approval list = %+v", listed)
	}
	if answered := h.rpc(t, bobCookie, bobCSRF, "mcp_approval_answer", map[string]any{"id": pending[0].ID, "allow": true}); answered.OK {
		t.Fatalf("bob answered alice's approval: %+v", answered)
	}
	if answered := h.rpc(t, aliceCookie, aliceCSRF, "mcp_approval_answer", map[string]any{"id": pending[0].ID, "allow": true}); !answered.OK {
		t.Fatalf("alice's answer = %+v", answered)
	}
	result := <-done
	if result.err != nil || result.isError {
		t.Fatalf("allowed call = %+v", result)
	}
	rows, err := h.database.AssetList(ipc.WithUserID(context.Background(), h.alice.ID), false)
	if err != nil || len(rows) != 2 {
		t.Fatalf("alice's assets = %d, %v", len(rows), err)
	}
	if rows, err := h.database.AssetList(ipc.WithUserID(context.Background(), h.bob.ID), false); err != nil || len(rows) != 1 {
		t.Fatalf("bob's assets = %d, %v", len(rows), err)
	}
}

func TestMCPServerRefusesWhenNoBrowserSessionAnswers(t *testing.T) {
	h := newMCPServerHarness(t, 50*time.Millisecond)
	secret, _ := h.token(t, h.alice, "claude", mcpserver.ScopeOperate)
	session := h.mustConnect(t, secret)
	text, isError, err := callText(t, session, "asset_create", map[string]any{"kind": "ssh", "name": "from-mcp", "host": "10.0.0.9"})
	if err != nil || !isError || !strings.Contains(text, "No NexTerm browser session") {
		t.Fatalf("unanswered call = %q, %v, %v", text, isError, err)
	}
}

func TestMCPServerCommandsActForTheSignedInAccount(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	aliceCookie, aliceCSRF := h.login(t, h.alice)
	bobCookie, bobCSRF := h.login(t, h.bob)
	created := h.rpc(t, aliceCookie, aliceCSRF, "mcp_token_create", map[string]any{"name": "laptop", "scope": "full", "expiresAt": time.Now().Add(time.Hour).UnixMilli()})
	if !created.OK {
		t.Fatalf("create = %+v", created)
	}
	var secret mcpTokenSecretDTO
	if err := json.Unmarshal(mustJSON(t, created.Data), &secret); err != nil {
		t.Fatal(err)
	}
	if !secret.State.Server || !secret.State.Config.Enabled || len(secret.State.Tokens) != 1 || secret.Token.ExpiresAt == 0 {
		t.Fatalf("state = %+v", secret)
	}
	if state := h.rpc(t, bobCookie, bobCSRF, "mcp_server_get", map[string]any{}); !state.OK || strings.Contains(string(mustJSON(t, state.Data)), secret.Token.ID) {
		t.Fatalf("bob's state = %+v", state)
	}
	for _, command := range []string{"mcp_token_rotate", "mcp_token_revoke"} {
		if result := h.rpc(t, bobCookie, bobCSRF, command, map[string]any{"id": secret.Token.ID}); result.OK {
			t.Fatalf("bob ran %s on alice's token", command)
		}
	}
	if result := h.rpc(t, aliceCookie, aliceCSRF, "mcp_server_set", map[string]any{"enabled": false}); result.OK {
		t.Fatal("an account turned the server's MCP endpoint off")
	}
	if _, err := h.connect(t, secret.Secret); err != nil {
		t.Fatalf("connect with the created token = %v", err)
	}
	if result := h.rpc(t, aliceCookie, aliceCSRF, "mcp_token_revoke", map[string]any{"id": secret.Token.ID}); !result.OK {
		t.Fatalf("revoke = %+v", result)
	}
	if _, err := h.connect(t, secret.Secret); err == nil {
		t.Fatal("a revoked token connected")
	}
}

func TestMCPServerCannotTargetAnotherAccountsSession(t *testing.T) {
	h := newMCPServerHarness(t, time.Minute)
	sessions := session.NewManager(session.Config{
		Connector: session.ConnectorFunc(func(context.Context, session.Asset, uint64) (base.Transport, error) {
			return local.NewWithConfig(local.Config{}), nil
		}),
		Terminals: session.TerminalFactoryFunc(func(session.TerminalConfig) (session.TerminalState, error) {
			return scopeForeignTabTerminal{}, nil
		}),
	})
	t.Cleanup(func() { _ = sessions.Close() })
	connected := map[string]string{}
	for _, user := range []*account.User{h.alice, h.bob} {
		ctx := ipc.WithUserID(context.Background(), user.ID)
		asset, err := createLocalFixtureAsset(ctx, h.database, store.AssetInput{Kind: "local", Name: user.Username + "-local"})
		if err != nil {
			t.Fatal(err)
		}
		opened, err := sessions.Connect(ctx, session.Asset{ID: asset.ID, Kind: session.KindLocal})
		if err != nil {
			t.Fatal(err)
		}
		connected[user.ID] = opened.ID
	}
	validator := productionScopeValidatorWith(sessions, h.database, nil, false)
	refusals := make(chan error, 4)
	h.runtime.validateScope = func(ctx context.Context, scope tools.Scope) error {
		err := validator.ValidateScope(ctx, scope)
		refusals <- err
		return err
	}
	secret, _ := h.token(t, h.alice, "claude", mcpserver.ScopeReadOnly)
	mcpSession := h.mustConnect(t, secret)

	if _, isError, err := callText(t, mcpSession, "docker_ps", map[string]any{"session_id": connected[h.bob.ID]}); err != nil || !isError {
		t.Fatalf("docker_ps on bob's session = %v, %v", isError, err)
	}
	if refused := <-refusals; refused == nil {
		t.Fatal("alice's token was allowed to target bob's session")
	}
	_, _, _ = callText(t, mcpSession, "docker_ps", map[string]any{"session_id": connected[h.alice.ID]})
	if refused := <-refusals; refused != nil {
		t.Fatalf("alice's own session was refused: %v", refused)
	}
}
