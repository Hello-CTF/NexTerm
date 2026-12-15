package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeExecutor struct {
	mu     sync.Mutex
	calls  []Caller
	closed []string
}

func (f *fakeExecutor) Tools(context.Context) ([]tools.Schema, error) {
	return []tools.Schema{
		{Name: "list_assets", Description: "List assets", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "send_keys", Description: "Send keys", Parameters: map[string]any{"type": "object", "properties": map[string]any{"keys": map[string]any{"type": "string"}}}},
	}, nil
}

func (f *fakeExecutor) Call(_ context.Context, caller Caller, name string, args json.RawMessage) (CallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, caller)
	f.mu.Unlock()
	if name == "send_keys" {
		return ModelResult(tools.Output{OK: false, Text: "denied"}), nil
	}
	return ModelResult(tools.Output{OK: true, Text: "assets: " + string(args)}), nil
}

func (f *fakeExecutor) SessionClosed(sessionID string) {
	f.mu.Lock()
	f.closed = append(f.closed, sessionID)
	f.mu.Unlock()
}

type serverHarness struct {
	server   *Server
	tokens   *Tokens
	clock    *testClock
	executor *fakeExecutor
	status   ServerStatus
}

func newServerHarness(t *testing.T) *serverHarness {
	t.Helper()
	clock := &testClock{now: time.Now()}
	h := &serverHarness{tokens: NewTokens(newMemorySettings(), clock.Now), clock: clock, executor: &fakeExecutor{}}
	h.server = NewServer(h.tokens, h.executor, "test")
	h.status = h.server.Apply(context.Background(), ServerConfig{Enabled: true, Address: AddressLoopback, Port: 0})
	if !h.status.Running {
		t.Fatalf("server did not start: %+v", h.status)
	}
	t.Cleanup(h.server.Close)
	return h
}

func (h *serverHarness) token(t *testing.T, name string) (string, TokenInfo) {
	t.Helper()
	secret, info, err := h.tokens.Create(context.Background(), name, ScopeOperate)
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
	fresh, _, err := h.tokens.Rotate(context.Background(), info.ID, RotationGrace)
	if err != nil {
		t.Fatal(err)
	}
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + secret}); status != http.StatusOK {
		t.Fatalf("rotated token within grace status = %d", status)
	}
	h.clock.advance(RotationGrace + time.Second)
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + secret}); status != http.StatusUnauthorized {
		t.Fatalf("rotated token after grace status = %d, want 401", status)
	}
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + fresh}); status != http.StatusOK {
		t.Fatalf("new token status = %d", status)
	}
	if err := h.tokens.Revoke(context.Background(), info.ID); err != nil {
		t.Fatal(err)
	}
	if status := h.post(t, map[string]string{"Authorization": "Bearer " + fresh}); status != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", status)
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
	if h.status.Address != AddressLoopback || !strings.HasPrefix(h.status.URL, "http://127.0.0.1:") {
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
	h := &serverHarness{tokens: NewTokens(newMemorySettings(), clock.Now), clock: clock, executor: &fakeExecutor{}}
	h.server = NewServer(h.tokens, h.executor, "test")
	h.status = h.server.Apply(context.Background(), ServerConfig{Enabled: true, Address: AddressAll, Port: 0})
	if !h.status.Running {
		t.Fatalf("server did not start: %+v", h.status)
	}
	t.Cleanup(h.server.Close)
	secret, _ := h.token(t, "remote")
	h.status.URL = "http://" + net.JoinHostPort(lan.String(), strconv.Itoa(h.status.Port)) + Path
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
	if strings.Join(names, ",") != "list_assets,send_keys" {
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
	calls := append([]Caller(nil), h.executor.calls...)
	h.executor.mu.Unlock()
	if len(calls) != 2 || calls[0].TokenID != info.ID || calls[0].TokenName != "claude" || calls[0].ClientName != "test-client" || calls[0].SessionID == "" || calls[0].Scope != ScopeOperate {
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
		if len(closed) == 1 && closed[0] == sessionID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("closed sessions = %v, want %s", closed, sessionID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestServerDisabledAndInvalidConfigsDoNotListen(t *testing.T) {
	server := NewServer(NewTokens(newMemorySettings(), nil), &fakeExecutor{}, "test")
	t.Cleanup(server.Close)
	if status := server.Apply(context.Background(), ServerConfig{Enabled: false, Address: AddressLoopback, Port: 0}); status.Running || status.Error != "" {
		t.Fatalf("disabled status = %+v", status)
	}
	if status := server.Apply(context.Background(), ServerConfig{Enabled: true, Address: "192.0.2.1", Port: 0}); status.Running || status.Error == "" {
		t.Fatalf("foreign address status = %+v", status)
	}
	// A port in use is reported, never fatal.
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	if status := server.Apply(context.Background(), ServerConfig{Enabled: true, Address: AddressLoopback, Port: port}); status.Running || status.Error == "" {
		t.Fatalf("busy port status = %+v", status)
	}
}

// TestServerLifecycleRace starts, restarts and stops the server from several goroutines while clients probe it.
func TestServerLifecycleRace(t *testing.T) {
	server := NewServer(NewTokens(newMemorySettings(), nil), &fakeExecutor{}, "test")
	defer server.Close()
	var wait sync.WaitGroup
	for worker := range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for round := range 5 {
				switch (worker + round) % 3 {
				case 0:
					status := server.Apply(context.Background(), ServerConfig{Enabled: true, Address: AddressLoopback, Port: 0})
					if status.Running {
						if response, err := http.Post(status.URL, "application/json", strings.NewReader("{}")); err == nil {
							_ = response.Body.Close()
						}
					}
				case 1:
					server.Apply(context.Background(), ServerConfig{Enabled: false})
				default:
					server.Close()
				}
				_ = server.Status()
			}
		}()
	}
	wait.Wait()
	final := server.Apply(context.Background(), ServerConfig{Enabled: true, Address: AddressLoopback, Port: 0})
	if !final.Running {
		t.Fatalf("final start = %+v", final)
	}
	restarted := server.Apply(context.Background(), ServerConfig{Enabled: true, Address: AddressLoopback, Port: final.Port})
	if !restarted.Running || restarted.Port != final.Port {
		t.Fatalf("restart on the same port = %+v", restarted)
	}
	server.Close()
	if status := server.Status(); status.Running {
		t.Fatalf("status after close = %+v", status)
	}
	if connection, err := net.DialTimeout("tcp4", net.JoinHostPort(AddressLoopback, strconv.Itoa(final.Port)), time.Second); err == nil {
		_ = connection.Close()
		t.Fatal("the closed server still accepts connections")
	}
}
