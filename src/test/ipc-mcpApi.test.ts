import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ call: vi.fn() }));
vi.mock("../ipc/commands", async () => {
  const { createFakeApi } = await import("./helpers/createFakeApi");
  return createFakeApi({ call: mocks.call });
});

import { mcpApi, type McpServerConfig } from "../ipc/mcpApi";

describe("mcpApi", () => {
  beforeEach(() => {
    mocks.call.mockReset();
    mocks.call.mockResolvedValue({});
  });

  it("sends each MCP operation as its typed command with its arguments", async () => {
    const config = { enabled: true, address: "127.0.0.1", port: 47821 } as unknown as McpServerConfig;
    await mcpApi.get();
    await mcpApi.set(config);
    await mcpApi.createToken("laptop", "operate");
    await mcpApi.createToken("ci", "read_only", 1_900_000_000_000);
    await mcpApi.rotateToken("tok-1");
    await mcpApi.revokeToken("tok-2");
    await mcpApi.approvals();
    await mcpApi.answer("ap-1", true, ["prod"]);
    await mcpApi.answer("ap-2", false);

    expect(mocks.call.mock.calls).toEqual([
      ["mcp_server_get", {}],
      ["mcp_server_set", { ...config }],
      ["mcp_token_create", { name: "laptop", scope: "operate" }],
      ["mcp_token_create", { name: "ci", scope: "read_only", expiresAt: 1_900_000_000_000 }],
      ["mcp_token_rotate", { id: "tok-1" }],
      ["mcp_token_revoke", { id: "tok-2" }],
      ["mcp_approval_list", {}],
      ["mcp_approval_answer", { id: "ap-1", allow: true, environmentNames: ["prod"] }],
      ["mcp_approval_answer", { id: "ap-2", allow: false, environmentNames: undefined }],
    ]);
  });

  it("does not let the caller's config object be mutated by the request", async () => {
    const config = { enabled: false, address: "0.0.0.0", port: 1 } as unknown as McpServerConfig;
    await mcpApi.set(config);
    const sent = mocks.call.mock.calls[0][1];
    expect(sent).toEqual(config);
    expect(sent).not.toBe(config);
  });
});
