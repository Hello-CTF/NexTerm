package mcphttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeExecutor struct {
	mu     sync.Mutex
	calls  []mcpserver.Caller
	closed []string
	// approvals is what "confirm" waits on; ended receives the error of every "block" and "confirm" call that ended.
	approvals *mcpserver.Approvals
	started   chan string
	ended     chan error
}

func (f *fakeExecutor) Tools(context.Context) ([]tools.Schema, error) {
	return []tools.Schema{
		{Name: "list_assets", Description: "List assets", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "send_keys", Description: "Send keys", Parameters: map[string]any{"type": "object", "properties": map[string]any{"keys": map[string]any{"type": "string"}}}},
		{Name: "block", Description: "Run until the call ends", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "confirm", Description: "Wait for the user", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
	}, nil
}

func (f *fakeExecutor) Call(ctx context.Context, caller mcpserver.Caller, name string, args json.RawMessage) (mcpserver.CallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, caller)
	f.mu.Unlock()
	switch name {
	case "block":
		f.started <- name
		<-ctx.Done()
		f.ended <- ctx.Err()
		return mcpserver.CallResult{Text: "ended", IsError: true}, nil
	case "confirm":
		f.started <- name
		_, err := f.approvals.Ask(ctx, mcpserver.Approval{TokenID: caller.TokenID, TokenName: caller.TokenName, Tool: name})
		f.ended <- err
		return mcpserver.CallResult{Text: "refused", IsError: true}, nil
	}
	if name == "send_keys" {
		return mcpserver.ModelResult(tools.Output{OK: false, Text: "denied"}), nil
	}
	return mcpserver.ModelResult(tools.Output{OK: true, Text: "assets: " + string(args)}), nil
}

func newFakeExecutor() *fakeExecutor {
	return &fakeExecutor{approvals: mcpserver.NewApprovals(time.Minute, nil, nil), started: make(chan string, 64), ended: make(chan error, 64)}
}

func (f *fakeExecutor) SessionClosed(sessionID string) {
	f.mu.Lock()
	f.closed = append(f.closed, sessionID)
	f.mu.Unlock()
}

type serverHarness struct {
	server   *Server
	tokens   *mcpserver.Tokens
	clock    *testClock
	executor *fakeExecutor
	status   mcpserver.ServerStatus
}

func newServerHarness(t *testing.T) *serverHarness {
	t.Helper()
	clock := &testClock{now: time.Now()}
	h := &serverHarness{tokens: mcpserver.NewTokens(newMemorySettings(), clock.Now), clock: clock, executor: newFakeExecutor()}
	h.server = NewServer(h.tokens, h.executor.approvals, h.executor, "test")
	h.status = h.server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: mcpserver.AddressLoopback, Port: 0})
	if !h.status.Running {
		t.Fatalf("server did not start: %+v", h.status)
	}
	t.Cleanup(h.server.Close)
	return h
}

func (h *serverHarness) token(t *testing.T, name string) (string, mcpserver.TokenInfo) {
	t.Helper()
	secret, info, err := h.tokens.Create(context.Background(), "", mcpserver.TokenSpec{Name: name, Scope: mcpserver.ScopeOperate})
	if err != nil {
		t.Fatal(err)
	}
	return secret, info
}

// post sends an MCP initialize request and returns the HTTP status.
func (h *serverHarness) post(t *testing.T, headers map[string]string) int {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"probe","version":"1"}}}`
	request, err := http.NewRequest(http.MethodPost, h.status.URL, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	for key, value := range headers {
		if key == "Host" {
			request.Host = value
			continue
		}
		request.Header.Set(key, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func TestServerRequiresAValidToken(t *testing.T) {
	h := newServerHarness(t)
	secret, info := h.token(t, "claude")
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + secret}); status != http.StatusOK {
		t.Fatalf("valid token status = %d", status)
	}
	for name, headers := range map[string]map[string]string{
		"missing":    {},
		"not bearer": {"Authorization": "Basic " + secret},
		"wrong":      {"Authorization": "Bearer nxm_wrong"},
	} {
		if status := h.post(t, headers); status != http.StatusUnauthorized {
			t.Errorf("%s token status = %d, want 401", name, status)
		}
	}
	fresh, _, err := h.tokens.Rotate(context.Background(), "", info.ID, mcpserver.RotationGrace)
	if err != nil {
		t.Fatal(err)
	}
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + secret}); status != http.StatusOK {
		t.Fatalf("rotated token within grace status = %d", status)
	}
	h.clock.advance(mcpserver.RotationGrace + time.Second)
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + secret}); status != http.StatusUnauthorized {
		t.Fatalf("rotated token after grace status = %d, want 401", status)
	}
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + fresh}); status != http.StatusOK {
		t.Fatalf("new token status = %d", status)
	}
	if err := h.tokens.Revoke(context.Background(), "", info.ID); err != nil {
		t.Fatal(err)
	}
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + fresh}); status != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", status)
	}
}

// Revoking a token, the call limits and the masking all hang on the MCP session, so the protocol revision without
// sessions must stay refused; clients then negotiate down to a revision that has them.
func TestServerRefusesSessionlessCalls(t *testing.T) {
	h := newServerHarness(t)
	secret, _ := h.token(t, "claude")
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_assets","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"probe","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`
	request, err := http.NewRequest(http.MethodPost, h.status.URL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Authorization": "Bearer " + secret,
		"Mcp-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "list_assets",
	} {
		request.Header.Set(key, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(answer), "-32022") {
		t.Fatalf("sessionless call = %d %s", response.StatusCode, answer)
	}
	h.executor.mu.Lock()
	defer h.executor.mu.Unlock()
	if len(h.executor.calls) != 0 {
		t.Fatalf("sessionless call ran: %+v", h.executor.calls)
	}
}

func TestServerRejectsBrowserOrigins(t *testing.T) {
	h := newServerHarness(t)
	secret, _ := h.token(t, "claude")
	bearer := "Bearer " + secret
	for _, origin := range []string{"https://evil.example", "http://attacker.localhost.example:8080", "null", "file://"} {
		if status := h.post(t, map[string]string{"Authorization": bearer, "Origin": origin}); status != http.StatusForbidden {
			t.Errorf("origin %q status = %d, want 403", origin, status)
		}
	}
	// Without a token a foreign origin is still refused before anything else.
	if status := h.post(t, map[string]string{"Origin": "https://evil.example"}); status != http.StatusForbidden {
		t.Errorf("foreign origin without token status = %d, want 403", status)
	}
	for _, origin := range []string{"http://localhost:6274", "http://127.0.0.1:3000"} {
		if status := h.post(t, map[string]string{"Authorization": bearer, "Origin": origin}); status != http.StatusOK {
			t.Errorf("loopback origin %q status = %d, want 200", origin, status)
		}
	}
	// A rebound host name pointing at the loopback listener is refused.
	if status := h.post(t, map[string]string{"Authorization": bearer, "Host": "rebind.example:80"}); status == http.StatusOK {
		t.Errorf("foreign Host header accepted")
	}
}

func TestServerBindsOnlyTheLoopbackInterface(t *testing.T) {
	h := newServerHarness(t)
	if h.status.Address != mcpserver.AddressLoopback || !strings.HasPrefix(h.status.URL, "http://127.0.0.1:") {
		t.Fatalf("status = %+v", h.status)
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, address := range addresses {
		ip, _, err := net.ParseCIDR(address.String())
		if err != nil || ip.To4() == nil || ip.IsLoopback() {
			continue
		}
		checked++
		connection, err := net.DialTimeout("tcp4", net.JoinHostPort(ip.String(), strconv.Itoa(h.status.Port)), time.Second)
		if err == nil {
			_ = connection.Close()
			t.Errorf("the loopback server accepted a connection on %s", ip)
		}
	}
	if checked == 0 {
		t.Log("no non-loopback IPv4 address to probe")
	}
}

// A server on all interfaces answers a client that reaches it through a network address, with that address as Host.
func TestServerOnAllInterfacesAcceptsNetworkClients(t *testing.T) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var lan net.IP
	for _, address := range addresses {
		if ip, _, err := net.ParseCIDR(address.String()); err == nil && ip.To4() != nil && !ip.IsLoopback() {
			lan = ip
			break
		}
	}
	if lan == nil {
		t.Skip("no non-loopback IPv4 address to reach the server through")
	}
	clock := &testClock{now: time.Now()}
	h := &serverHarness{tokens: mcpserver.NewTokens(newMemorySettings(), clock.Now), clock: clock, executor: newFakeExecutor()}
	h.server = NewServer(h.tokens, h.executor.approvals, h.executor, "test")
	h.status = h.server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: mcpserver.AddressAll, Port: 0})
	if !h.status.Running {
		t.Fatalf("server did not start: %+v", h.status)
	}
	t.Cleanup(h.server.Close)
	secret, _ := h.token(t, "remote")
	h.status.URL = "http://" + net.JoinHostPort(lan.String(), strconv.Itoa(h.status.Port)) + mcpserver.Path
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + secret}); status != http.StatusOK {
		t.Fatalf("network client status = %d, want 200", status)
	}
	if status := h.post(t, map[string]string{}); status != http.StatusUnauthorized {
		t.Fatalf("network client without token status = %d, want 401", status)
	}
}

func connect(t *testing.T, url, secret string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	httpClient := &http.Client{Transport: bearerTransport{secret: secret}}
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: httpClient, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

type bearerTransport struct{ secret string }

func (b bearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+b.secret)
	return http.DefaultTransport.RoundTrip(request)
}

func TestServerListsAndCallsToolsWithTheCaller(t *testing.T) {
	h := newServerHarness(t)
	secret, info := h.token(t, "claude")
	session := connect(t, h.status.URL, secret)
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	if strings.Join(names, ",") != "block,confirm,list_assets,send_keys" {
		t.Fatalf("tools = %v", names)
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_assets", Arguments: map[string]any{"query": "web"}})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if result.IsError || !strings.Contains(text, `"ok":true`) || !strings.Contains(text, "web") {
		t.Fatalf("result = %+v %s", result, text)
	}
	failed, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "send_keys", Arguments: map[string]any{"keys": "ls"}})
	if err != nil || !failed.IsError {
		t.Fatalf("failed call = %+v, %v", failed, err)
	}
	h.executor.mu.Lock()
	calls := append([]mcpserver.Caller(nil), h.executor.calls...)
	h.executor.mu.Unlock()
	if len(calls) != 2 || calls[0].TokenID != info.ID || calls[0].TokenName != "claude" || calls[0].ClientName != "test-client" || calls[0].SessionID == "" || calls[0].Scope != mcpserver.ScopeOperate {
		t.Fatalf("callers = %+v", calls)
	}
	sessionID := calls[0].SessionID
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.executor.mu.Lock()
		closed := append([]string(nil), h.executor.closed...)
		h.executor.mu.Unlock()
		// The client's server/discover probe has a short session of its own, which closes too.
		if slices.Contains(closed, sessionID) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("closed sessions = %v, want %s", closed, sessionID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestServerDisabledAndInvalidConfigsDoNotListen(t *testing.T) {
	server := NewServer(mcpserver.NewTokens(newMemorySettings(), nil), nil, newFakeExecutor(), "test")
	t.Cleanup(server.Close)
	if status := server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: false, Address: mcpserver.AddressLoopback, Port: 0}); status.Running || status.Error != "" {
		t.Fatalf("disabled status = %+v", status)
	}
	if status := server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: "192.0.2.1", Port: 0}); status.Running || status.Error == "" {
		t.Fatalf("foreign address status = %+v", status)
	}
	// A port in use is reported, never fatal.
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	if status := server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: mcpserver.AddressLoopback, Port: port}); status.Running || status.Error == "" {
		t.Fatalf("busy port status = %+v", status)
	}
}

// TestServerLifecycleRace starts, restarts and stops the server from several goroutines while clients probe it.
func TestServerLifecycleRace(t *testing.T) {
	server := NewServer(mcpserver.NewTokens(newMemorySettings(), nil), nil, newFakeExecutor(), "test")
	defer server.Close()
	var wait sync.WaitGroup
	for worker := range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for round := range 5 {
				switch (worker + round) % 3 {
				case 0:
					status := server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: mcpserver.AddressLoopback, Port: 0})
					if status.Running {
						if response, err := http.Post(status.URL, "application/json", strings.NewReader("{}")); err == nil {
							_ = response.Body.Close()
						}
					}
				case 1:
					server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: false})
				default:
					server.Close()
				}
				_ = server.Status()
			}
		}()
	}
	wait.Wait()
	final := server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: mcpserver.AddressLoopback, Port: 0})
	if !final.Running {
		t.Fatalf("final start = %+v", final)
	}
	restarted := server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: mcpserver.AddressLoopback, Port: final.Port})
	if !restarted.Running || restarted.Port != final.Port {
		t.Fatalf("restart on the same port = %+v", restarted)
	}
	server.Close()
	if status := server.Status(); status.Running {
		t.Fatalf("status after close = %+v", status)
	}
	if connection, err := net.DialTimeout("tcp4", net.JoinHostPort(mcpserver.AddressLoopback, strconv.Itoa(final.Port)), time.Second); err == nil {
		_ = connection.Close()
		t.Fatal("the closed server still accepts connections")
	}
}

// startBlocked starts a call of tool and waits until it runs.
func startBlocked(t *testing.T, h *serverHarness, session *mcp.ClientSession, tool string) chan *mcp.CallToolResult {
	t.Helper()
	done := make(chan *mcp.CallToolResult, 1)
	go func() {
		result, _ := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{}})
		done <- result
	}()
	select {
	case <-h.executor.started:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not start", tool)
	}
	return done
}

func waitEnded(t *testing.T, h *serverHarness, what string) error {
	t.Helper()
	select {
	case err := <-h.executor.ended:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: the call kept running", what)
		return nil
	}
}

func TestRestartAndCloseEndCallsInFlight(t *testing.T) {
	h := newServerHarness(t)
	secret, _ := h.token(t, "claude")
	session := connect(t, h.status.URL, secret)
	defer session.Close()
	startBlocked(t, h, session, "block")
	startBlocked(t, h, session, "confirm")
	// A restart on the same configuration ends both: the session's call and the confirmation it waits for.
	h.status = h.server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: mcpserver.AddressLoopback, Port: 0})
	first, second := waitEnded(t, h, "restart"), waitEnded(t, h, "restart")
	if first == nil || second == nil {
		t.Fatalf("calls ended without an error: %v, %v", first, second)
	}
	if pending := h.executor.approvals.List(""); len(pending) != 0 {
		t.Fatalf("approvals still waiting after restart: %+v", pending)
	}
	session = connect(t, h.status.URL, secret)
	defer session.Close()
	startBlocked(t, h, session, "block")
	h.server.Close()
	if err := waitEnded(t, h, "close"); err == nil {
		t.Fatal("the call ended without an error")
	}
}

func TestRevokingATokenEndsItsCallsAndConfirmations(t *testing.T) {
	h := newServerHarness(t)
	secret, info := h.token(t, "claude")
	otherSecret, _ := h.token(t, "other")
	session := connect(t, h.status.URL, secret)
	defer session.Close()
	other := connect(t, h.status.URL, otherSecret)
	defer other.Close()
	startBlocked(t, h, session, "confirm")
	startBlocked(t, h, session, "block")
	startBlocked(t, h, other, "confirm")
	if err := h.tokens.Revoke(context.Background(), "", info.ID); err != nil {
		t.Fatal(err)
	}
	h.server.CloseToken(info.ID)
	for range 2 {
		if err := waitEnded(t, h, "revoke"); err == nil {
			t.Fatal("a call of the revoked token ended without an error")
		}
	}
	pending := h.executor.approvals.List("")
	if len(pending) != 1 || pending[0].TokenName != "other" {
		t.Fatalf("pending after revoke = %+v", pending)
	}
	h.server.Close()
}

func TestServerLimitsRequestsAndCalls(t *testing.T) {
	h := newServerHarness(t)
	secret, _ := h.token(t, "claude")
	huge := bytes.Repeat([]byte("a"), maxRequestBytes+1)
	request, err := http.NewRequest(http.MethodPost, h.status.URL, bytes.NewReader(huge))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request status = %d", response.StatusCode)
	}
	session := connect(t, h.status.URL, secret)
	for range MaxCallsPerToken {
		startBlocked(t, h, session, "block")
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_assets", Arguments: map[string]any{}})
	if err != nil || !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "Too many calls") {
		t.Fatalf("call over the limit = %+v, %v", result, err)
	}
	// Another token is not held back by this one's calls.
	otherSecret, _ := h.token(t, "other")
	other := connect(t, h.status.URL, otherSecret)
	if result, err := other.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_assets", Arguments: map[string]any{}}); err != nil || result.IsError {
		t.Fatalf("other token = %+v, %v", result, err)
	}
	h.server.Close()
	_ = session.Close()
	_ = other.Close()
}

type memorySettings struct {
	mu     sync.Mutex
	values map[string]string
}

func newMemorySettings() *memorySettings { return &memorySettings{values: map[string]string{}} }

func (s *memorySettings) SettingGet(_ context.Context, key string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[key]
	return value, ok, nil
}

func (s *memorySettings) SettingSet(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[key] = value
	return nil
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type failingSettings struct{ memorySettings }

func (*failingSettings) SettingGet(context.Context, string) (string, bool, error) {
	return "", false, errors.New("database at /secret/path is locked")
}

func TestTokenStoreErrorsStayOutOfResponses(t *testing.T) {
	server := NewServer(mcpserver.NewTokens(&failingSettings{}, nil), nil, newFakeExecutor(), "test")
	t.Cleanup(server.Close)
	status := server.Apply(context.Background(), mcpserver.ServerConfig{Enabled: true, Address: mcpserver.AddressLoopback, Port: 0})
	request, err := http.NewRequest(http.MethodPost, status.URL, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer nxm_anything")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode == http.StatusOK || strings.Contains(string(body), "secret") || strings.Contains(string(body), "locked") {
		t.Fatalf("status %d body %q", response.StatusCode, body)
	}
}
