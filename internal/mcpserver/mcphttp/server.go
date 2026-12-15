package mcphttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	// MaxCallsPerToken bounds the tool calls of one token that run at the same time.
	MaxCallsPerToken = 8
)

var errTooManyCalls = msg.New("Too many calls of this client are running; try again when one has finished")

// Server runs the MCP endpoint on the configured address and restarts it when the configuration changes.
type Server struct {
	tokens    *mcpserver.Tokens
	approvals *mcpserver.Approvals
	executor  mcpserver.Executor
	version   string

	mu       sync.Mutex
	config   mcpserver.ServerConfig
	status   mcpserver.ServerStatus
	http     *http.Server
	served   chan struct{}
	mcp      *mcp.Server
	sessions *mcp.StreamableHTTPHandler

	// callsMu guards the running calls and the token each session belongs to.
	callsMu       sync.Mutex
	calls         map[string]int
	running       map[*runningCall]struct{}
	sessionTokens map[string]string
}

// runningCall ends one tool call: the SDK runs calls on the session and closing a session waits for them, so the
// server cancels them itself when it stops or their token is revoked.
type runningCall struct {
	tokenID string
	cancel  context.CancelFunc
}

// sessionCloseWait bounds how long a stop waits for sessions whose calls ignore their cancellation.
const sessionCloseWait = 5 * time.Second

// New returns a stopped endpoint; it is the mcpserver.NewEndpoint the desktop injects.
func New(tokens *mcpserver.Tokens, approvals *mcpserver.Approvals, executor mcpserver.Executor, version string) mcpserver.Endpoint {
	return NewServer(tokens, approvals, executor, version)
}

// NewServer returns a stopped server. approvals (optional) holds the confirmations its calls wait for; they are
// refused whenever the server stops or restarts.
func NewServer(tokens *mcpserver.Tokens, approvals *mcpserver.Approvals, executor mcpserver.Executor, version string) *Server {
	if version == "" {
		version = "dev"
	}
	return &Server{tokens: tokens, approvals: approvals, executor: executor, version: version, calls: map[string]int{}, running: map[*runningCall]struct{}{}, sessionTokens: map[string]string{}}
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
	handler, server, sessions, err := s.handler(ctx, config)
	if err != nil {
		_ = listener.Close()
		s.status.Error = err.Error()
		return s.status
	}
	port := listener.Addr().(*net.TCPAddr).Port
	// No write timeout: a call can wait minutes for the user's confirmation and a stream stays open. The read timeout
	// covers the request, which the handler reads in full before the response starts.
	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: requestReadTimeout, IdleTimeout: 2 * time.Minute}
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("MCP server stopped", "error", err)
		}
	}()
	s.http, s.served, s.mcp, s.sessions = httpServer, served, server, sessions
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
	s.cancelCalls("")
	closeSessions(s.mcp, func(string) bool { return true })
	_ = s.http.Close()
	<-s.served
	s.http, s.served, s.mcp, s.sessions = nil, nil, nil, nil
}

// CloseToken ends what a revoked token still has open: its confirmations are refused and its sessions closed, which
// ends their calls in flight. Requests with the token fail authentication already.
func (s *Server) CloseToken(tokenID string) {
	if s.approvals != nil {
		s.approvals.RefuseToken(tokenID)
	}
	s.cancelCalls(tokenID)
	s.callsMu.Lock()
	closing := map[string]bool{}
	for session, token := range s.sessionTokens {
		if token == tokenID {
			closing[session] = true
		}
	}
	s.callsMu.Unlock()
	s.mu.Lock()
	server := s.mcp
	s.mu.Unlock()
	if server != nil && len(closing) > 0 {
		closeSessions(server, func(id string) bool { return closing[id] })
	}
}

// cancelCalls cancels the running calls of a token, or every running call for an empty token.
func (s *Server) cancelCalls(tokenID string) {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	for call := range s.running {
		if tokenID == "" || call.tokenID == tokenID {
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

func (s *Server) handler(ctx context.Context, config mcpserver.ServerConfig) (http.Handler, *mcp.Server, *mcp.StreamableHTTPHandler, error) {
	server := mcp.NewServer(&mcp.Implementation{Name: "nexterm", Title: "NexTerm", Version: s.version}, &mcp.ServerOptions{
		Instructions: mcpserver.Instructions,
		InitializedHandler: func(_ context.Context, request *mcp.InitializedRequest) {
			session := request.Session
			go func() {
				_ = session.Wait()
				s.callsMu.Lock()
				delete(s.sessionTokens, session.ID())
				s.callsMu.Unlock()
				s.executor.SessionClosed(session.ID())
			}()
		},
	})
	schemas, err := s.executor.Tools(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, schema := range schemas {
		name := schema.Name
		server.AddTool(&mcp.Tool{Name: name, Description: schema.Description, InputSchema: schema.Parameters}, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return s.call(ctx, request, name)
		})
	}
	sessions := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{SessionTimeout: sessionIdleTimeout})
	authenticated := auth.RequireBearerToken(s.verify, nil)(sessions)
	mux := http.NewServeMux()
	mux.Handle(mcpserver.Path, checkOrigin(readRequest(authenticated)))
	return mux, server, sessions, nil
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

func (s *Server) verify(ctx context.Context, secret string, _ *http.Request) (*auth.TokenInfo, error) {
	token, stops, err := s.tokens.Verify(ctx, secret)
	if err != nil {
		if errors.Is(err, mcpserver.ErrInvalidToken) {
			return nil, auth.ErrInvalidToken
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
	return &auth.TokenInfo{UserID: token.ID, Expiration: stops, Scopes: []string{string(token.Scope)}, Extra: map[string]any{"name": token.Name}}, nil
}

func (s *Server) call(ctx context.Context, request *mcp.CallToolRequest, name string) (*mcp.CallToolResult, error) {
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
		if len(info.Scopes) > 0 {
			caller.Scope = mcpserver.TokenScope(info.Scopes[0])
		}
	}
	if caller.TokenID == "" {
		return nil, auth.ErrInvalidToken
	}
	ctx, call, ok := s.startCall(ctx, caller)
	if !ok {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: errTooManyCalls.Error()}}}, nil
	}
	defer s.endCall(call)
	var args json.RawMessage
	if request.Params != nil {
		args = request.Params.Arguments
	}
	result, err := s.executor.Call(ctx, caller, name, args)
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{IsError: result.IsError, Content: []mcp.Content{&mcp.TextContent{Text: result.Text}}}, nil
}

// errVerifyFailed is all an unauthenticated caller learns about a failure to check its token.
var errVerifyFailed = errors.New("token verification failed")

// startCall counts a call against its token's limit, makes it cancellable and remembers which token the session
// belongs to.
func (s *Server) startCall(ctx context.Context, caller mcpserver.Caller) (context.Context, *runningCall, bool) {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	if caller.SessionID != "" {
		s.sessionTokens[caller.SessionID] = caller.TokenID
	}
	if s.calls[caller.TokenID] >= MaxCallsPerToken {
		return ctx, nil, false
	}
	s.calls[caller.TokenID]++
	ctx, cancel := context.WithCancel(ctx)
	call := &runningCall{tokenID: caller.TokenID, cancel: cancel}
	s.running[call] = struct{}{}
	return ctx, call, true
}

func (s *Server) endCall(call *runningCall) {
	call.cancel()
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	delete(s.running, call)
	if s.calls[call.tokenID]--; s.calls[call.tokenID] <= 0 {
		delete(s.calls, call.tokenID)
	}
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
