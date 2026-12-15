import { call } from "./commands";
import type {
  Approval,
  McpApprovalsDTO,
  McpStateDTO,
  McpTokenSecretDTO,
  ServerConfig,
  TokenInfo,
} from "./generated/types";

export type {
  Approval as McpApproval,
  McpApprovalsDTO,
  McpStateDTO,
  McpTokenSecretDTO,
  ServerConfig as McpServerConfig,
  TokenInfo as McpTokenInfo,
};

export type McpTokenScope = "read_only" | "operate" | "full";

// The MCP server runs on the desktop only; elsewhere the state reports supported = false.
export const mcpApi = {
  get: () => call("mcp_server_get", {}),
  set: (config: ServerConfig) => call("mcp_server_set", { ...config }),
  createToken: (name: string, scope: McpTokenScope) =>
    call("mcp_token_create", { name, scope }),
  rotateToken: (id: string) => call("mcp_token_rotate", { id }),
  revokeToken: (id: string) => call("mcp_token_revoke", { id }),
  approvals: () => call("mcp_approval_list", {}),
  answer: (id: string, allow: boolean, environmentNames?: string[]) =>
    call("mcp_approval_answer", { id, allow, environmentNames }),
};
