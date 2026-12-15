package mcphttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sessionIdleTimeout closes MCP sessions a client stopped using.
const sessionIdleTimeout = 30 * time.Minute

const (
	// maxRequestBytes bounds one request body.
	maxRequestBytes = 4 << 20
	// requestReadTimeout bounds reading a request, body included; the response may stream for much longer.
	requestReadTimeout = 30 * time.Second
	// MaxCallsPerToken bounds the tool calls of one token that run at the same time; MaxCallsPerOwner bounds those of
	// all of one account's tokens on the browser-mode server.
	MaxCallsPerToken = 8
	MaxCallsPerOwner = 16
)

var errTooManyCalls = msg.New("Too many calls of this client are running; try again when one has finished")

// Handler serves MCP clients on an HTTP server it does not own: the desktop's own listener, or the browser-mode
// server's mux.
type Handler struct {
	config   mcpserver.HandlerConfig
	mcp      *mcp.Server
	sessions *mcp.StreamableHTTPHandler
	http     http.Handler

	// callsMu guards the running calls and the token and owner each session belongs to.
	callsMu       sync.Mutex
	calls         map[string]int
	ownerCalls    map[string]int
	running       map[*runningCall]struct{}
	sessionTokens map[string]sessionToken
}

type sessionToken struct {
	tokenID string
	ownerID string
}

// runningCall ends one tool call: the SDK runs calls on the session and closing a session waits for them, so the
// handler cancels them itself when it stops or their token is revoked.
type runningCall struct {
	tokenID string
	ownerID string
	cancel  context.CancelFunc
}

// sessionCloseWait bounds how long a stop waits for sessions whose calls ignore their cancellation.
const sessionCloseWait = 5 * time.Second

var _ mcpserver.Handler = (*Handler)(nil)

// NewHandler is the mcpserver.NewHandler the browser-mode server injects.
func NewHandler(config mcpserver.HandlerConfig) (mcpserver.Handler, error) {
	return newHandler(context.Background(), config)
}

func newHandler(ctx context.Context, config mcpserver.HandlerConfig) (*Handler, error) {
	if config.Version == "" {
		config.Version = "dev"
	}
	h := &Handler{config: config, calls: map[string]int{}, ownerCalls: map[string]int{}, running: map[*runningCall]struct{}{}, sessionTokens: map[string]sessionToken{}}
	server := mcp.NewServer(&mcp.Implementation{Name: "nexterm", Title: "NexTerm", Version: config.Version}, &mcp.ServerOptions{
		Instructions: mcpserver.Instructions,
	})
	server.AddReceivingMiddleware(h.trackSession)
	schemas, err := config.Executor.Tools(ctx)
	if err != nil {
		return nil, err
	}
	for _, schema := range schemas {
		name := schema.Name
		server.AddTool(&mcp.Tool{Name: name, Description: schema.Description, InputSchema: schema.Parameters}, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return h.call(ctx, request, name)
		})
	}
	h.mcp = server
	// The SDK refuses a non-loopback Host on a loopback connection against DNS rebinding. The desktop keeps that; the
	// browser-mode server runs behind a reverse proxy on a loopback address and checks Host and Origin itself.
	h.sessions = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		SessionTimeout: sessionIdleTimeout, DisableLocalhostProtection: !config.LoopbackOrigins,
	})
	// The bearer secret is checked before the body is read: an unauthenticated client gets nothing buffered.
	var handler http.Handler = auth.RequireBearerToken(h.verify, nil)(readRequest(h.sessions))
	if config.LoopbackOrigins {
		handler = checkOrigin(handler)
	}
	h.http = handler
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.http.ServeHTTP(w, r) }

// trackSession remembers which token and owner a session belongs to from its first request, initialize included, so
// revoking the token or blocking the account closes it even before it calls a tool. It forgets the session and lets
// the executor release what the session kept once the session ends.
func (h *Handler) trackSession(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
		session, _ := request.GetSession().(*mcp.ServerSession)
		extra := request.GetExtra()
		if session != nil && session.ID() != "" && extra != nil && extra.TokenInfo != nil {
			owner, _ := extra.TokenInfo.Extra["owner"].(string)
			h.callsMu.Lock()
			_, known := h.sessionTokens[session.ID()]
			if !known {
				h.sessionTokens[session.ID()] = sessionToken{tokenID: extra.TokenInfo.UserID, ownerID: owner}
			}
			h.callsMu.Unlock()
			if !known {
				go func() {
					_ = session.Wait()
					h.callsMu.Lock()
					delete(h.sessionTokens, session.ID())
					h.callsMu.Unlock()
					h.config.Executor.SessionClosed(session.ID())
				}()
			}
		}
		return next(ctx, method, request)
	}
}

// CloseToken ends what a revoked token still has open: its confirmations are refused and its sessions closed, which
// ends their calls in flight. Requests with the token fail authentication already.
func (h *Handler) CloseToken(tokenID string) {
	if h.config.Approvals != nil {
		h.config.Approvals.RefuseToken(tokenID)
	}
	h.closeSelected(func(token sessionToken) bool { return token.tokenID == tokenID })
}

// CloseOwner ends what an account's tokens still have open, when the account may no longer use them.
func (h *Handler) CloseOwner(ownerID string) {
	if h.config.Approvals != nil {
		h.config.Approvals.RefuseOwner(ownerID)
	}
	h.closeSelected(func(token sessionToken) bool { return token.ownerID == ownerID })
}

// CloseAll ends every session and call, and refuses every confirmation they wait for.
func (h *Handler) CloseAll() {
	if h.config.Approvals != nil {
		h.config.Approvals.Stop()
	}
	h.cancelCalls(func(*runningCall) bool { return true })
	closeSessions(h.mcp, func(string) bool { return true })
}

func (h *Handler) closeSelected(selected func(sessionToken) bool) {
	h.cancelCalls(func(call *runningCall) bool {
		return selected(sessionToken{tokenID: call.tokenID, ownerID: call.ownerID})
	})
	h.callsMu.Lock()
	closing := map[string]bool{}
	for session, token := range h.sessionTokens {
		if selected(token) {
			closing[session] = true
		}
	}
	h.callsMu.Unlock()
	if len(closing) > 0 {
		closeSessions(h.mcp, func(id string) bool { return closing[id] })
	}
}

// cancelCalls cancels the selected running calls.
func (h *Handler) cancelCalls(selected func(*runningCall) bool) {
	h.callsMu.Lock()
	defer h.callsMu.Unlock()
	for call := range h.running {
		if selected(call) {
			call.cancel()
		}
	}
}

// closeSessions closes the selected sessions, waiting a bounded time for calls that ignore their cancellation.
func closeSessions(server *mcp.Server, selected func(string) bool) {
	var wait sync.WaitGroup
	for session := range server.Sessions() {
		if selected(session.ID()) {
			wait.Go(func() { _ = session.Close() })
		}
	}
	done := make(chan struct{})
	go func() {
		wait.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(sessionCloseWait):
		slog.Warn("MCP sessions did not close in time")
	}
}

func (h *Handler) verify(ctx context.Context, secret string, _ *http.Request) (*auth.TokenInfo, error) {
	token, stops, err := h.config.Authenticate(ctx, secret)
	if err != nil {
		if errors.Is(err, mcpserver.ErrInvalidToken) {
			if err == mcpserver.ErrInvalidToken {
				mcpserver.NoteRejectedToken(ctx)
				return nil, auth.ErrInvalidToken
			}
			// The secret is valid but its owner may not use it now; the client learns why.
			return nil, fmt.Errorf("%w: %s", auth.ErrInvalidToken, strings.TrimPrefix(err.Error(), mcpserver.ErrInvalidToken.Error()+": "))
		}
		// The caller is not authenticated yet: the cause stays in the log.
		slog.Warn("MCP token verification failed", "error", err)
		return nil, errVerifyFailed
	}
	if stops.IsZero() {
		// The token does not expire; the transport still needs a deadline, and every request verifies again.
		stops = time.Now().Add(time.Hour)
	}
	// UserID binds an MCP session to the token that opened it, so another token cannot take it over.
	return &auth.TokenInfo{UserID: token.ID, Expiration: stops, Scopes: []string{string(token.Scope)}, Extra: map[string]any{"name": token.Name, "owner": token.OwnerID}}, nil
}

func (h *Handler) call(ctx context.Context, request *mcp.CallToolRequest, name string) (*mcp.CallToolResult, error) {
	caller := mcpserver.Caller{}
	if request.Session != nil {
		caller.SessionID = request.Session.ID()
		if params := request.Session.InitializeParams(); params != nil && params.ClientInfo != nil {
			caller.ClientName = params.ClientInfo.Name
		}
	}
	if request.Extra != nil && request.Extra.TokenInfo != nil {
		info := request.Extra.TokenInfo
		caller.TokenID = info.UserID
		caller.TokenName, _ = info.Extra["name"].(string)
		caller.OwnerID, _ = info.Extra["owner"].(string)
		if len(info.Scopes) > 0 {
			caller.Scope = mcpserver.TokenScope(info.Scopes[0])
		}
	}
	if caller.TokenID == "" {
		return nil, auth.ErrInvalidToken
	}
	ctx, call, ok := h.startCall(ctx, caller)
	if !ok {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: errTooManyCalls.Error()}}}, nil
	}
	defer h.endCall(call)
	var args json.RawMessage
	if request.Params != nil {
		args = request.Params.Arguments
	}
	result, err := h.config.Executor.Call(ctx, caller, name, args)
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{IsError: result.IsError, Content: []mcp.Content{&mcp.TextContent{Text: result.Text}}}, nil
}

// errVerifyFailed is all an unauthenticated caller learns about a failure to check its token.
var errVerifyFailed = errors.New("token verification failed")

// startCall counts a call against its token's and its account's limits and makes it cancellable.
func (h *Handler) startCall(ctx context.Context, caller mcpserver.Caller) (context.Context, *runningCall, bool) {
	h.callsMu.Lock()
	defer h.callsMu.Unlock()
	if h.calls[caller.TokenID] >= MaxCallsPerToken || caller.OwnerID != "" && h.ownerCalls[caller.OwnerID] >= MaxCallsPerOwner {
		return ctx, nil, false
	}
	h.calls[caller.TokenID]++
	if caller.OwnerID != "" {
		h.ownerCalls[caller.OwnerID]++
	}
	ctx, cancel := context.WithCancel(ctx)
	call := &runningCall{tokenID: caller.TokenID, ownerID: caller.OwnerID, cancel: cancel}
	h.running[call] = struct{}{}
	return ctx, call, true
}

func (h *Handler) endCall(call *runningCall) {
	call.cancel()
	h.callsMu.Lock()
	defer h.callsMu.Unlock()
	delete(h.running, call)
	if h.calls[call.tokenID]--; h.calls[call.tokenID] <= 0 {
		delete(h.calls, call.tokenID)
	}
	if call.ownerID != "" {
		if h.ownerCalls[call.ownerID]--; h.ownerCalls[call.ownerID] <= 0 {
			delete(h.ownerCalls, call.ownerID)
		}
	}
}

// Server runs the MCP endpoint on the desktop's configured address and restarts it when the configuration changes.
type Server struct {
	tokens    mcpserver.TokenStore
	approvals *mcpserver.Approvals
	executor  mcpserver.Executor
	version   string

	mu      sync.Mutex
	config  mcpserver.ServerConfig
	status  mcpserver.ServerStatus
	http    *http.Server
	served  chan struct{}
	handler *Handler
}

// New returns a stopped endpoint; it is the mcpserver.NewEndpoint the desktop injects.
func New(tokens mcpserver.TokenStore, approvals *mcpserver.Approvals, executor mcpserver.Executor, version string) mcpserver.Endpoint {
	return NewServer(tokens, approvals, executor, version)
}

// NewServer returns a stopped server. approvals (optional) holds the confirmations its calls wait for; they are
// refused whenever the server stops or restarts.
func NewServer(tokens mcpserver.TokenStore, approvals *mcpserver.Approvals, executor mcpserver.Executor, version string) *Server {
	return &Server{tokens: tokens, approvals: approvals, executor: executor, version: version}
}

// Apply stops the running endpoint and, when the configuration is on, starts it again on the configured address.
// A failure to listen is reported in the status and never returned as a startup error. Port 0 picks a free port.
func (s *Server) Apply(ctx context.Context, config mcpserver.ServerConfig) mcpserver.ServerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
	s.config = config
	s.status = mcpserver.ServerStatus{}
	if !config.Enabled {
		return s.status
	}
	if config.Address != mcpserver.AddressLoopback && config.Address != mcpserver.AddressAll {
		s.status.Error = "invalid address"
		return s.status
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(config.Address, strconv.Itoa(config.Port)))
	if err != nil {
		s.status.Error = err.Error()
		return s.status
	}
	handler, err := newHandler(ctx, mcpserver.HandlerConfig{Authenticate: s.tokens.Verify, Approvals: s.approvals, Executor: s.executor, Version: s.version, LoopbackOrigins: true})
	if err != nil {
		_ = listener.Close()
		s.status.Error = err.Error()
		return s.status
	}
	mux := http.NewServeMux()
	mux.Handle(mcpserver.Path, handler)
	port := listener.Addr().(*net.TCPAddr).Port
	// No write timeout: a call can wait minutes for the user's confirmation and a stream stays open. The read timeout
	// covers the request, which the handler reads in full before the response starts.
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: requestReadTimeout, IdleTimeout: 2 * time.Minute}
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("MCP server stopped", "error", err)
		}
	}()
	s.http, s.served, s.handler = httpServer, served, handler
	host := config.Address
	if host == mcpserver.AddressAll {
		host = mcpserver.AddressLoopback
	}
	s.status = mcpserver.ServerStatus{Running: true, Address: config.Address, Port: port, URL: "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + mcpserver.Path}
	return s.status
}

// Status returns the current state.
func (s *Server) Status() mcpserver.ServerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Close stops the endpoint.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
	s.status = mcpserver.ServerStatus{}
}

func (s *Server) stopLocked() {
	// Calls waiting for the user are refused whether or not the endpoint was running.
	if s.approvals != nil {
		s.approvals.Stop()
	}
	if s.http == nil {
		return
	}
	// Tool calls run on their MCP session, not on the HTTP request: they are cancelled, their sessions closed, and
	// closing the HTTP server ends the open streams.
	s.handler.CloseAll()
	_ = s.http.Close()
	<-s.served
	s.http, s.served, s.handler = nil, nil, nil
}

// CloseToken ends what a revoked token still has open.
func (s *Server) CloseToken(tokenID string) {
	s.mu.Lock()
	handler := s.handler
	s.mu.Unlock()
	if handler != nil {
		handler.CloseToken(tokenID)
	} else if s.approvals != nil {
		s.approvals.RefuseToken(tokenID)
	}
}

// readRequest reads a request body in full, at most maxRequestBytes, within the server's read timeout, then lifts
// the read deadline so a response may stream as long as the call takes.
func readRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
			if err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
					return
				}
				http.Error(w, "request not readable", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
		next.ServeHTTP(w, r)
	})
}

// checkOrigin refuses requests from web pages: an Origin header is accepted only from the machine itself (a local
// tool such as an inspector), so a page on another site cannot drive the server through the user's browser.
func checkOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && !loopbackOrigin(origin) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func loopbackOrigin(origin string) bool {
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
