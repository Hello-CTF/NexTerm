package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Caller identifies who makes a tool call: the token that authenticated the request, the client's own name from
// the MCP handshake, and the MCP session.
type Caller struct {
	TokenID    string
	TokenName  string
	Scope      TokenScope
	ClientName string
	SessionID  string
}

// Executor runs the tools; the application supplies it.
type Executor interface {
	// Tools lists the tools offered to clients.
	Tools(ctx context.Context) ([]tools.Schema, error)
	// Call runs one tool call. A tool failure is a failed Output, not an error.
	Call(ctx context.Context, caller Caller, name string, args json.RawMessage) (tools.Output, error)
	// SessionClosed releases what the executor kept for an MCP session.
	SessionClosed(sessionID string)
}

// Status is the state of the server as the settings show it.
type ServerStatus struct {
	Running bool   `json:"running"`
	Address string `json:"address,omitempty"`
	Port    int    `json:"port,omitempty"`
	URL     string `json:"url,omitempty"`
	Error   string `json:"error,omitempty"`
}

// sessionIdleTimeout closes MCP sessions a client stopped using.
const sessionIdleTimeout = 30 * time.Minute

// Server runs the MCP endpoint on the configured address and restarts it when the configuration changes.
type Server struct {
	tokens   *Tokens
	executor Executor
	version  string

	mu       sync.Mutex
	config   ServerConfig
	status   ServerStatus
	http     *http.Server
	served   chan struct{}
	sessions *mcp.StreamableHTTPHandler
}

func NewServer(tokens *Tokens, executor Executor, version string) *Server {
	if version == "" {
		version = "dev"
	}
	return &Server{tokens: tokens, executor: executor, version: version}
}

// Apply stops the running endpoint and, when the configuration is on, starts it again on the configured address.
// A failure to listen is reported in the status and never returned as a startup error. Port 0 picks a free port.
func (s *Server) Apply(ctx context.Context, config ServerConfig) ServerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
	s.config = config
	s.status = ServerStatus{}
	if !config.Enabled {
		return s.status
	}
	if config.Address != AddressLoopback && config.Address != AddressAll {
		s.status.Error = "invalid address"
		return s.status
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(config.Address, strconv.Itoa(config.Port)))
	if err != nil {
		s.status.Error = err.Error()
		return s.status
	}
	handler, sessions, err := s.handler(ctx, config)
	if err != nil {
		_ = listener.Close()
		s.status.Error = err.Error()
		return s.status
	}
	port := listener.Addr().(*net.TCPAddr).Port
	// No write timeout: a call can wait minutes for the user's confirmation.
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("MCP server stopped", "error", err)
		}
	}()
	s.http, s.served, s.sessions = server, served, sessions
	host := config.Address
	if host == AddressAll {
		host = AddressLoopback
	}
	s.status = ServerStatus{Running: true, Address: config.Address, Port: port, URL: "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + Path}
	return s.status
}

// Status returns the current state.
func (s *Server) Status() ServerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Close stops the endpoint.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
	s.status = ServerStatus{}
}

func (s *Server) stopLocked() {
	if s.http == nil {
		return
	}
	// Open streams end with the server; calls in flight see their request context end and stop waiting.
	_ = s.http.Close()
	<-s.served
	s.http, s.served, s.sessions = nil, nil, nil
}

func (s *Server) handler(ctx context.Context, config ServerConfig) (http.Handler, *mcp.StreamableHTTPHandler, error) {
	server := mcp.NewServer(&mcp.Implementation{Name: "nexterm", Title: "NexTerm", Version: s.version}, &mcp.ServerOptions{
		Instructions: "NexTerm tools for terminals and assets. Calls run under the NexTerm user's AI permission settings; operations that need confirmation wait until the user allows or denies them in the NexTerm app.",
		InitializedHandler: func(_ context.Context, request *mcp.InitializedRequest) {
			session := request.Session
			go func() {
				_ = session.Wait()
				s.executor.SessionClosed(session.ID())
			}()
		},
	})
	schemas, err := s.executor.Tools(ctx)
	if err != nil {
		return nil, nil, err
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
	mux.Handle(Path, checkOrigin(authenticated))
	return mux, sessions, nil
}

func (s *Server) verify(ctx context.Context, secret string, _ *http.Request) (*auth.TokenInfo, error) {
	token, stops, err := s.tokens.Verify(ctx, secret)
	if err != nil {
		if errors.Is(err, ErrInvalidToken) {
			return nil, auth.ErrInvalidToken
		}
		return nil, err
	}
	if stops.IsZero() {
		// The token does not expire; the transport still needs a deadline, and every request verifies again.
		stops = time.Now().Add(time.Hour)
	}
	// UserID binds an MCP session to the token that opened it, so another token cannot take it over.
	return &auth.TokenInfo{UserID: token.ID, Expiration: stops, Scopes: []string{string(token.Scope)}, Extra: map[string]any{"name": token.Name}}, nil
}

func (s *Server) call(ctx context.Context, request *mcp.CallToolRequest, name string) (*mcp.CallToolResult, error) {
	caller := Caller{}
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
			caller.Scope = TokenScope(info.Scopes[0])
		}
	}
	if caller.TokenID == "" {
		return nil, auth.ErrInvalidToken
	}
	var args json.RawMessage
	if request.Params != nil {
		args = request.Params.Arguments
	}
	output, err := s.executor.Call(ctx, caller, name, args)
	if err != nil {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
	}
	return toolResult(output), nil
}

// toolResult hands the client the result the assistant's model reads: the tool's JSON result, whose text is the
// model text when the tool set one.
func toolResult(output tools.Output) *mcp.CallToolResult {
	text := output.Text
	if output.ModelText != "" {
		output.Text, output.ModelText = output.ModelText, ""
	}
	if encoded, err := json.Marshal(output); err == nil {
		text = string(encoded)
	}
	return &mcp.CallToolResult{IsError: !output.OK, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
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
