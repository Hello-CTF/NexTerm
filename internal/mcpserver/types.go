package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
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

// Endpoint is the HTTP endpoint serving MCP clients. It lives in mcphttp, which only the desktop binary links, so the
// MCP SDK stays out of the browser-mode server and mobile builds.
type Endpoint interface {
	// Apply stops the endpoint and starts it again when the configuration is on; calls in flight end.
	Apply(ctx context.Context, config ServerConfig) ServerStatus
	Status() ServerStatus
	Close()
	// CloseToken ends what a revoked token still has open.
	CloseToken(tokenID string)
}

// NewEndpoint builds an endpoint; approvals (optional) are refused whenever it stops or restarts.
type NewEndpoint func(tokens *Tokens, approvals *Approvals, executor Executor, version string) Endpoint
