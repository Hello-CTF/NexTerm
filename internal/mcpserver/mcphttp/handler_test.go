package mcphttp

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// accountHandler serves a handler the way the browser-mode server mounts it: no loopback Origin check of its own,
// tokens owned by accounts, and a hook counting secrets that open nothing.
type accountHandler struct {
	handler  *Handler
	executor *fakeExecutor
	http     *httptest.Server
	rejected atomic.Int32
}

// accountTokens maps each secret to its token; "blocked" is a valid secret whose account may not use it.
var accountTokens = map[string]mcpserver.Token{
	"nxm_a1": {ID: "a1", OwnerID: "alice", Name: "a1", Scope: mcpserver.ScopeOperate},
	"nxm_a2": {ID: "a2", OwnerID: "alice", Name: "a2", Scope: mcpserver.ScopeOperate},
	"nxm_a3": {ID: "a3", OwnerID: "alice", Name: "a3", Scope: mcpserver.ScopeOperate},
	"nxm_b1": {ID: "b1", OwnerID: "bob", Name: "b1", Scope: mcpserver.ScopeOperate},
}

func newAccountHandler(t *testing.T, loopbackOrigins bool) *accountHandler {
	t.Helper()
	h := &accountHandler{executor: newFakeExecutor()}
	handler, err := newHandler(context.Background(), mcpserver.HandlerConfig{
		Authenticate: func(_ context.Context, secret string) (mcpserver.Token, time.Time, error) {
			if secret == "nxm_blocked" {
				return mcpserver.Token{}, time.Time{}, mcpserver.RefuseAccount("the token's account is disabled")
			}
			token, ok := accountTokens[secret]
			if !ok {
				return mcpserver.Token{}, time.Time{}, mcpserver.ErrInvalidToken
			}
			return token, time.Time{}, nil
		},
		Approvals: h.executor.approvals, Executor: h.executor, Version: "test", LoopbackOrigins: loopbackOrigins,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = handler
	h.http = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(mcpserver.WithRejectedToken(r.Context(), func() { h.rejected.Add(1) })))
	}))
	t.Cleanup(func() {
		handler.CloseAll()
		h.http.CloseClientConnections()
		h.http.Close()
	})
	return h
}

func (h *accountHandler) initialize(t *testing.T, host, secret string, body []byte) (int, string) {
	t.Helper()
	if body == nil {
		body = []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"probe","version":"1"}}}`)
	}
	request, err := http.NewRequest(http.MethodPost, h.http.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		request.Host = host
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var text strings.Builder
	_, _ = io.Copy(&text, response.Body)
	return response.StatusCode, text.String()
}

func (h *accountHandler) sessions() int {
	count := 0
	for range h.handler.mcp.Sessions() {
		count++
	}
	return count
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHandlerServesAProxiedHostOnTheServerOnly(t *testing.T) {
	// The browser-mode server listens on loopback behind a reverse proxy, which passes the public Host on.
	server := newAccountHandler(t, false)
	if status, body := server.initialize(t, "nexterm.example.com", "nxm_a1", nil); status != http.StatusOK {
		t.Fatalf("proxied request on the server = %d %q", status, body)
	}
	// The desktop's own listener keeps refusing a foreign Host on loopback against DNS rebinding.
	desktop := newAccountHandler(t, true)
	if status, _ := desktop.initialize(t, "nexterm.example.com", "nxm_a1", nil); status != http.StatusForbidden {
		t.Fatalf("foreign Host on the desktop = %d", status)
	}
	if status, _ := desktop.initialize(t, "", "nxm_a1", nil); status != http.StatusOK {
		t.Fatalf("loopback Host on the desktop = %d", status)
	}
}

func TestHandlerAuthenticatesBeforeReadingTheBody(t *testing.T) {
	h := newAccountHandler(t, false)
	huge := bytes.Repeat([]byte("a"), maxRequestBytes+1)
	if status, _ := h.initialize(t, "", "nxm_unknown", huge); status != http.StatusUnauthorized {
		t.Fatalf("an unknown secret with an oversized body = %d, want 401 before the body is read", status)
	}
	if got := h.rejected.Load(); got != 1 {
		t.Fatalf("rejections after an unknown secret = %d", got)
	}
	// A valid secret whose account may not use it now is refused with the reason, and is no guess.
	if status, body := h.initialize(t, "", "nxm_blocked", nil); status != http.StatusUnauthorized || !strings.Contains(body, "disabled") {
		t.Fatalf("a blocked account = %d %q", status, body)
	}
	if got := h.rejected.Load(); got != 1 {
		t.Fatalf("a blocked account counted as a rejected secret: %d", got)
	}
	if status, _ := h.initialize(t, "", "nxm_a1", huge); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("an authenticated oversized request = %d", status)
	}
}

func TestHandlerLimitsTheCallsOfAnAccount(t *testing.T) {
	h := newAccountHandler(t, false)
	harness := &serverHarness{executor: h.executor}
	first := connect(t, h.http.URL, "nxm_a1")
	defer first.Close()
	second := connect(t, h.http.URL, "nxm_a2")
	defer second.Close()
	for range MaxCallsPerOwner / 2 {
		startBlocked(t, harness, first, "block")
		startBlocked(t, harness, second, "block")
	}
	// A third token of the same account has no call of its own running, and is still held back.
	third := connect(t, h.http.URL, "nxm_a3")
	defer third.Close()
	result, err := third.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_assets", Arguments: map[string]any{}})
	if err != nil || !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "Too many calls") {
		t.Fatalf("a call over the account's limit = %+v, %v", result, err)
	}
	// Another account is not held back.
	other := connect(t, h.http.URL, "nxm_b1")
	defer other.Close()
	if result, err := other.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_assets", Arguments: map[string]any{}}); err != nil || result.IsError {
		t.Fatalf("another account = %+v, %v", result, err)
	}
	h.handler.CloseOwner("alice")
	for range MaxCallsPerOwner {
		if err := waitEnded(t, harness, "close owner"); err == nil {
			t.Fatal("a call of the blocked account ended without an error")
		}
	}
}

func TestHandlerClosesSessionsThatNeverCalledATool(t *testing.T) {
	h := newAccountHandler(t, false)
	alice := connect(t, h.http.URL, "nxm_a1")
	defer alice.Close()
	aliceOther := connect(t, h.http.URL, "nxm_a2")
	defer aliceOther.Close()
	bob := connect(t, h.http.URL, "nxm_b1")
	defer bob.Close()
	waitFor(t, "three sessions", func() bool { return h.sessions() == 3 })

	h.handler.CloseToken("a2")
	waitFor(t, "the revoked token's session to close", func() bool { return h.sessions() == 2 })
	h.handler.CloseOwner("alice")
	waitFor(t, "the blocked account's session to close", func() bool { return h.sessions() == 1 })
	if _, err := bob.ListTools(context.Background(), nil); err != nil {
		t.Fatalf("another account's session = %v", err)
	}
}
