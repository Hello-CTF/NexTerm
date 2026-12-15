//go:build android || ios

package main

import "github.com/Hello-CTF/NexTerm/internal/mcpserver"

// mcpEndpoint is nil on mobile: the apps do not serve MCP clients.
func mcpEndpoint() mcpserver.NewEndpoint { return nil }
