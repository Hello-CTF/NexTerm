//go:build !android && !ios

package main

import (
	"github.com/Hello-CTF/NexTerm/internal/mcpserver"
	"github.com/Hello-CTF/NexTerm/internal/mcpserver/mcphttp"
)

// mcpEndpoint serves the AI tools to MCP clients; only desktop builds link the MCP SDK.
func mcpEndpoint() mcpserver.NewEndpoint { return mcphttp.New }
