import { call } from "./commands";
import type { McpApproval, McpApprovalsDTO, McpServerConfig, McpStateDTO, McpTokenInfo, McpTokenSecretDTO } from "./generated/types";

export type { McpApproval, McpApprovalsDTO, McpServerConfig, McpStateDTO, McpTokenInfo, McpTokenSecretDTO };

export type McpTokenScope = "read_only" | "operate" | "full";

// The desktop runs its own MCP server; the browser-mode server serves each signed-in account's tokens (state.server).
// Elsewhere the state reports supported = false.
export const mcpApi = {
  get: () => call("mcp_server_get", {}),
  set: (config: McpServerConfig) => call("mcp_server_set", { ...config }),
  createToken: (name: string, scope: McpTokenScope, expiresAt?: number) => call("mcp_token_create", expiresAt ? { name, scope, expiresAt } : { name, scope }),
  rotateToken: (id: string) => call("mcp_token_rotate", { id }),
  revokeToken: (id: string) => call("mcp_token_revoke", { id }),
  approvals: () => call("mcp_approval_list", {}),
  answer: (id: string, allow: boolean, environmentNames?: string[]) => call("mcp_approval_answer", { id, allow, environmentNames }),
};
