package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
)

// Caller identifies who makes a tool call: the token that authenticated the request, the client's own name from
// the MCP handshake, and the MCP session.
type Caller struct {
	TokenID string
	// OwnerID is the account the token belongs to; empty on the desktop, where the local user owns every token.
	OwnerID    string
	TokenName  string
	Scope      TokenScope
	ClientName string
	SessionID  string
}

// Executor runs the tools; the application supplies it.
type Executor interface {
	// Tools lists the tools offered to clients.
	Tools(ctx context.Context) ([]tools.Schema, error)
	// Call runs one tool call and returns what the client reads. A tool failure is an error result, not an error;
	// the executor hides private values in the result before the client sees it.
	Call(ctx context.Context, caller Caller, name string, args json.RawMessage) (CallResult, error)
	// SessionClosed releases what the executor kept for an MCP session.
	SessionClosed(sessionID string)
}

// CallResult is what a client reads back from one tool call.
type CallResult struct {
	Text    string
	IsError bool
}

// ServerStatus is the state of the server as the settings show it.
type ServerStatus struct {
	Running bool   `json:"running"`
	Address string `json:"address,omitempty"`
	Port    int    `json:"port,omitempty"`
	URL     string `json:"url,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Instructions tells clients how the tools behave, including the privacy placeholders the assistant's model is told
// about.
const Instructions = "NexTerm tools for terminals, hosts, databases and assets. Calls run under the NexTerm user's AI permission settings; operations that need confirmation wait until the user allows or denies them in the NexTerm app. Host-bound tools take the target explicitly: session_id from terminal_list, conn_id from database_connections, tab_id from terminal_list or terminal_create. " +
	"When AI data masking is on, private values in results are replaced by placeholders such as <PRIVATE_EMAIL_...> and <SECRET_...>; the original values stay in NexTerm. Preserve each placeholder exactly when referencing that value, including in tool arguments. Do not infer, modify, or decode them."

// ModelResult is the result the assistant's model reads for a tool output: the tool's JSON result, whose text is the
// model text when the tool set one.
func ModelResult(output tools.Output) CallResult {
	text := output.Text
	if output.ModelText != "" {
		output.Text, output.ModelText = output.ModelText, ""
	}
	if encoded, err := EncodeJSON(output); err == nil {
		text = encoded
	}
	return CallResult{Text: text, IsError: !output.OK}
}

// EncodeJSON encodes a result for a client without HTML escaping, so text such as placeholders reads as written.
func EncodeJSON(value any) (string, error) {
	var buffer strings.Builder
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buffer.String(), "\n"), nil
}

// Endpoint is the desktop's own HTTP listener serving MCP clients. It lives in mcphttp, which links the MCP SDK; the
// desktop injects it (and the browser-mode server injects a NewHandler), so mobile builds stay without the SDK.
type Endpoint interface {
	// Apply stops the endpoint and starts it again when the configuration is on; calls in flight end.
	Apply(ctx context.Context, config ServerConfig) ServerStatus
	Status() ServerStatus
	Close()
	// CloseToken ends what a revoked token still has open.
	CloseToken(tokenID string)
}

// NewEndpoint builds an endpoint; approvals (optional) are refused whenever it stops or restarts.
type NewEndpoint func(tokens TokenStore, approvals *Approvals, executor Executor, version string) Endpoint

// Authenticate verifies a bearer secret: the token it opens and when it stops working (zero when it does not).
// A secret that opens nothing, or whose owner may not use it, is ErrInvalidToken.
type Authenticate func(ctx context.Context, secret string) (Token, time.Time, error)

// HandlerConfig configures an MCP handler mounted on an existing HTTP server.
type HandlerConfig struct {
	Authenticate Authenticate
	// Approvals (optional) holds the confirmations the calls wait for.
	Approvals *Approvals
	Executor  Executor
	Version   string
	// LoopbackOrigins accepts an Origin header only from the machine itself. The browser-mode server leaves it off
	// because its transport guard already admits only its own and the allowed origins.
	LoopbackOrigins bool
}

// Handler serves MCP clients at Path on an HTTP server it does not own.
type Handler interface {
	http.Handler
	// CloseToken ends what a revoked token still has open: its confirmations, calls and sessions.
	CloseToken(tokenID string)
	// CloseOwner ends what an account's tokens still have open.
	CloseOwner(ownerID string)
	// CloseAll ends every session and call; later requests are served again.
	CloseAll()
}

// NewHandler builds a handler; the browser-mode server injects it.
type NewHandler func(config HandlerConfig) (Handler, error)

// AccountBinding is what the browser-mode server tells the MCP runtime about its accounts.
type AccountBinding struct {
	// Check reports whether an account may use its tokens now and returns its role. A refusal wraps ErrInvalidToken
	// with the reason the client reads (see RefuseAccount).
	Check func(ctx context.Context, ownerID string) (role string, err error)
	// Enabled reports the administrator's switch for the server's MCP endpoint.
	Enabled func(ctx context.Context) (bool, error)
	// Present reports whether an account has an app session open to answer confirmations in.
	Present func(ownerID string) bool
}

// RefuseAccount is a Check refusal: the token is valid, but its account may not use it now.
func RefuseAccount(reason string) error { return fmt.Errorf("%w: %s", ErrInvalidToken, reason) }

// ErrAccountGone marks the refusal of an account that no longer exists or is being deleted: nothing is written in
// its name, since its rows are going away.
var ErrAccountGone = errors.New("the account is gone")

// RefuseGoneAccount is a Check refusal for an account that no longer exists or is being deleted.
func RefuseGoneAccount(reason string) error { return goneRefusal{reason: reason} }

type goneRefusal struct{ reason string }

func (e goneRefusal) Error() string { return ErrInvalidToken.Error() + ": " + e.reason }

func (e goneRefusal) Is(target error) bool {
	return target == ErrInvalidToken || target == ErrAccountGone
}

type rejectedTokenKey struct{}

// WithRejectedToken returns a request context whose handler calls rejected when the request's bearer secret opens no
// token, so the server can throttle and record guessing by client address. A refused account is not a rejection.
func WithRejectedToken(ctx context.Context, rejected func()) context.Context {
	return context.WithValue(ctx, rejectedTokenKey{}, rejected)
}

// NoteRejectedToken reports a secret that opened no token to the hook of WithRejectedToken, if any.
func NoteRejectedToken(ctx context.Context) {
	if rejected, ok := ctx.Value(rejectedTokenKey{}).(func()); ok && rejected != nil {
		rejected()
	}
}
