//go:build !android && !ios

package mcpserver

// Supported reports whether this build can serve MCP clients. Mobile apps do not run the server.
const Supported = true
