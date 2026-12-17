/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { act } from "react";
import { flush, flushUntil, mount, type MountedView } from "./reactTestUtils";
import type { McpStateDTO } from "../../ipc/mcpApi";

const mocks = vi.hoisted(() => ({
  get: vi.fn(),
  set: vi.fn(),
  createToken: vi.fn(),
  rotateToken: vi.fn(),
  revokeToken: vi.fn(),
  approvals: vi.fn(),
  answer: vi.fn(),
  ask: vi.fn(),
  copy: vi.fn(),
  listeners: new Map<string, (payload: unknown) => void>(),
}));

vi.mock("../../ipc/mcpApi", () => ({
  mcpApi: {
    get: mocks.get,
    set: mocks.set,
    createToken: mocks.createToken,
    rotateToken: mocks.rotateToken,
    revokeToken: mocks.revokeToken,
    approvals: mocks.approvals,
    answer: mocks.answer,
  },
}));
vi.mock("../../ui/copyWithToast", () => ({ copyTextWithToast: mocks.copy }));
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});
vi.mock("../../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/events")>();
  return {
    ...actual,
    listenEvent: (topic: string, handler: (payload: unknown) => void) => {
      mocks.listeners.set(topic, handler);
      return Promise.resolve(() => mocks.listeners.delete(topic));
    },
  };
});

import { McpServerCard, claudeCommand } from "../../features/settings/McpServerCard";
import { McpApprovalHost } from "../../features/mcp/McpApprovalHost";
import { useAuth } from "../../features/auth/store";

const SIGNED_IN = {
  id: "u-alice",
  username: "alice",
  display_name: "",
  role: "user" as const,
  state: "active" as const,
  must_change_password: false,
  mfa_enabled: false,
  created_at: 1,
  updated_at: 1,
  last_login_at: 1,
};

let mounted: MountedView | undefined;

const off: McpStateDTO = {
  supported: true,
  config: { enabled: false, address: "127.0.0.1", port: 47821 },
  status: { running: false },
  tokens: [],
  rotationGraceSeconds: 600,
};

const running: McpStateDTO = {
  ...off,
  config: { ...off.config, enabled: true },
  status: {
    running: true,
    address: "127.0.0.1",
    port: 47821,
    url: "http://127.0.0.1:47821/mcp",
  },
};

const text = () => mounted?.container.textContent ?? "";

function button(label: string): HTMLButtonElement {
  const found = [...(mounted?.container.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === label);
  if (!found) throw new Error(`button missing: ${label}`);
  return found;
}

function toggle(): HTMLInputElement {
  return mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Turn on the MCP server"]')!;
}

function setValue(element: HTMLInputElement | HTMLSelectElement, value: string) {
  const prototype = element instanceof HTMLSelectElement ? HTMLSelectElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(prototype, "value")!.set!.call(element, value);
  element.dispatchEvent(
    new Event(element instanceof HTMLSelectElement ? "change" : "input", {
      bubbles: true,
    }),
  );
}

beforeEach(() => {
  for (const fn of [mocks.get, mocks.set, mocks.createToken, mocks.rotateToken, mocks.revokeToken, mocks.approvals, mocks.answer, mocks.ask, mocks.copy]) fn.mockReset();
  mocks.listeners.clear();
  mocks.ask.mockResolvedValue(true);
  mocks.copy.mockResolvedValue(true);
  // The tests run as the browser version, where the approvals belong to the signed-in account.
  useAuth.setState({ user: SIGNED_IN });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("McpServerCard", () => {
  it("renders nothing where the server is not offered", async () => {
    mocks.get.mockResolvedValue({ ...off, supported: false });
    mounted = mount(createElement(McpServerCard));
    await flush();
    expect(mounted.container.querySelector("[data-setting='mcp-server']")).toBeNull();
  });

  it("renders nothing when the command is missing", async () => {
    mocks.get.mockRejectedValue(new Error("unknown command"));
    mounted = mount(createElement(McpServerCard));
    await flush();
    expect(mounted.container.querySelector("[data-setting='mcp-server']")).toBeNull();
  });

  it("turns the server on and shows the URL and the Claude Code command", async () => {
    mocks.get.mockResolvedValue(off);
    mocks.set.mockResolvedValue(running);
    mounted = mount(createElement(McpServerCard));
    await flushUntil(() => !!mounted!.container.querySelector("[data-setting='mcp-server']"));
    expect(toggle().checked).toBe(false);
    await act(async () => {
      toggle().click();
    });
    await flushUntil(() => mocks.set.mock.calls.length === 1);
    expect(mocks.set).toHaveBeenCalledWith({
      enabled: true,
      address: "127.0.0.1",
      port: 47821,
    });
    await flushUntil(() => text().includes("http://127.0.0.1:47821/mcp"));
    expect(mounted.container.querySelector("[data-mcp-command]")?.textContent).toBe(claudeCommand("http://127.0.0.1:47821/mcp", "<token>"));
    // Loopback needs no warning.
    expect(mocks.ask).not.toHaveBeenCalled();
  });

  it("warns before listening on all interfaces and keeps the setting when declined", async () => {
    mocks.get.mockResolvedValue(off);
    mounted = mount(createElement(McpServerCard));
    await flushUntil(() => !!mounted!.container.querySelector("[data-setting='mcp-server']"));
    await act(async () => {
      setValue(mounted!.container.querySelector<HTMLSelectElement>('select[aria-label="Listen address"]')!, "0.0.0.0");
    });
    expect(mounted.container.querySelector("[data-mcp-all-interfaces]")).not.toBeNull();
    mocks.ask.mockResolvedValueOnce(false);
    await act(async () => {
      toggle().click();
    });
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.set).not.toHaveBeenCalled();

    mocks.set.mockResolvedValue({
      ...running,
      config: { ...running.config, address: "0.0.0.0" },
      status: { ...running.status, address: "0.0.0.0" },
    });
    await act(async () => {
      toggle().click();
    });
    await flushUntil(() => mocks.set.mock.calls.length === 1);
    expect(mocks.set).toHaveBeenCalledWith({
      enabled: true,
      address: "0.0.0.0",
      port: 47821,
    });
  });

  it("shows a port conflict reported by the backend", async () => {
    mocks.get.mockResolvedValue({
      ...off,
      config: { ...off.config, enabled: true },
      status: { running: false, error: "address already in use" },
    });
    mounted = mount(createElement(McpServerCard));
    await flushUntil(() => text().includes("address already in use"));
    expect(text()).toContain("Not running");
  });

  it("creates a token, shows its secret once in the command and hides it when done", async () => {
    mocks.get.mockResolvedValue(running);
    const token = {
      id: "t1",
      name: "Claude Code",
      scope: "operate",
      createdAt: 1,
    };
    mocks.createToken.mockResolvedValue({
      secret: "nxm_secret",
      token,
      state: { ...running, tokens: [token] },
    });
    mounted = mount(createElement(McpServerCard));
    await flushUntil(() => text().includes("No tokens yet"));
    await act(async () => {
      setValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Token name"]')!, "Claude Code");
    });
    await act(async () => {
      button("Create token").click();
    });
    await flushUntil(() => mocks.createToken.mock.calls.length === 1);
    expect(mocks.createToken).toHaveBeenCalledWith("Claude Code", "operate");
    await flushUntil(() => !!mounted!.container.querySelector("[data-mcp-secret]"));
    expect(mounted.container.querySelector("[data-mcp-command]")?.textContent).toBe(claudeCommand("http://127.0.0.1:47821/mcp", "nxm_secret"));
    expect(text()).toContain("Never used");
    await act(async () => {
      button("Copy token").click();
    });
    expect(mocks.copy).toHaveBeenCalledWith("nxm_secret", "Copied");
    await act(async () => {
      button("Done").click();
    });
    expect(mounted.container.querySelector("[data-mcp-secret]")).toBeNull();
    expect(text()).not.toContain("nxm_secret");
  });

  it("rotates and revokes a token after confirmation", async () => {
    const token = {
      id: "t1",
      name: "cursor",
      scope: "read_only",
      createdAt: 1,
      lastUsedAt: 1_700_000_000_000,
    };
    mocks.get.mockResolvedValue({ ...running, tokens: [token] });
    mocks.rotateToken.mockResolvedValue({
      secret: "nxm_new",
      token: { ...token, previousUntil: 1_700_000_600_000 },
      state: {
        ...running,
        tokens: [{ ...token, previousUntil: 1_700_000_600_000 }],
      },
    });
    mocks.revokeToken.mockResolvedValue(running);
    mounted = mount(createElement(McpServerCard));
    await flushUntil(() => !!mounted!.container.querySelector("[data-mcp-token='cursor']"));
    expect(text()).toContain("Last used");

    mocks.ask.mockResolvedValueOnce(false);
    await act(async () => {
      button("Rotate").click();
    });
    await flush();
    expect(mocks.rotateToken).not.toHaveBeenCalled();
    await act(async () => {
      button("Rotate").click();
    });
    await flushUntil(() => !!mounted!.container.querySelector("[data-mcp-secret]"));
    expect(mocks.rotateToken).toHaveBeenCalledWith("t1");
    expect(text()).toContain("Previous secret works until");

    await act(async () => {
      button("Revoke").click();
    });
    await flushUntil(() => !mounted!.container.querySelector("[data-mcp-token='cursor']"));
    expect(mocks.revokeToken).toHaveBeenCalledWith("t1");
    expect(mounted.container.querySelector("[data-mcp-secret]")).toBeNull();
  });
});

describe("McpServerCard on the browser-mode server", () => {
  const serverState: McpStateDTO = {
    supported: true,
    server: true,
    config: { enabled: true, address: "", port: 0 },
    status: { running: true },
    tokens: [{ id: "t1", name: "laptop", scope: "full", createdAt: 1, expiresAt: Date.now() + 86_400_000 }],
    rotationGraceSeconds: 600,
  };

  it("shows the account's tokens and the server's own address without listener settings", async () => {
    mocks.get.mockResolvedValue(serverState);
    mounted = mount(createElement(McpServerCard));
    await flushUntil(() => !!mounted!.container.querySelector("[data-setting='mcp-server']"));
    expect(toggle()).toBeNull();
    expect(mounted.container.querySelector('input[aria-label="Port"]')).toBeNull();
    const url = `${window.location.origin}/mcp`;
    expect(mounted.container.querySelector("[data-mcp-url]")?.textContent).toBe(url);
    expect(mounted.container.querySelector("[data-mcp-command]")?.textContent).toBe(claudeCommand(url, "<token>"));
    expect(mounted.container.querySelector("[data-mcp-token='laptop']")?.textContent).toContain("Expires");
  });

  it("creates a token with the chosen expiry", async () => {
    mocks.get.mockResolvedValue({ ...serverState, tokens: [] });
    const token = { id: "t2", name: "ci", scope: "operate", createdAt: 1, expiresAt: Date.now() + 30 * 86_400_000 };
    mocks.createToken.mockResolvedValue({ secret: "nxm_secret", token, state: { ...serverState, tokens: [token] } });
    mounted = mount(createElement(McpServerCard));
    await flushUntil(() => text().includes("No tokens yet"));
    await act(async () => {
      setValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Token name"]')!, "ci");
      setValue(mounted!.container.querySelector<HTMLSelectElement>('select[aria-label="Token expiry"]')!, "30");
    });
    const before = Date.now();
    await act(async () => {
      button("Create token").click();
    });
    await flushUntil(() => mocks.createToken.mock.calls.length === 1);
    const [name, scope, expiresAt] = mocks.createToken.mock.calls[0] as [string, string, number];
    expect([name, scope]).toEqual(["ci", "operate"]);
    expect(expiresAt).toBeGreaterThanOrEqual(before + 30 * 86_400_000);
    expect(expiresAt).toBeLessThanOrEqual(Date.now() + 30 * 86_400_000);
  });

  it("says when the administrator turned MCP off", async () => {
    mocks.get.mockResolvedValue({ ...serverState, config: { ...serverState.config, enabled: false }, status: { running: false } });
    mounted = mount(createElement(McpServerCard));
    await flushUntil(() => text().includes("Turned off by the administrator"));
    expect(mounted.container.querySelector("[data-mcp-url]")).toBeNull();
  });
});

describe("McpApprovalHost", () => {
  const approval = {
    id: "a1",
    tokenId: "t1",
    tokenName: "claude",
    clientName: "claude-code",
    tool: "send_keys",
    risk: "needs_confirm",
    rendered: "send_keys: ls",
    createdAt: 1,
    expiresAt: 2,
  };

  it("asks nothing in the browser until an account is signed in", async () => {
    useAuth.setState({ user: null });
    mocks.approvals.mockResolvedValue({ pending: [approval] });
    mounted = mount(createElement(McpApprovalHost));
    await flush();
    expect(mocks.approvals).not.toHaveBeenCalled();
    expect(mounted.container.querySelector("[data-mcp-approval]")).toBeNull();
  });

  it("shows a pending request and answers it once", async () => {
    mocks.approvals.mockResolvedValue({ pending: [approval] });
    mocks.answer.mockResolvedValue({ pending: [] });
    mounted = mount(createElement(McpApprovalHost));
    await flushUntil(() => !!mounted!.container.querySelector("[data-mcp-approval='a1']"));
    expect(text()).toContain("claude (claude-code)");
    expect(text()).toContain("send_keys: ls");
    await act(async () => {
      button("Deny").click();
    });
    await flushUntil(() => !mounted!.container.querySelector("[data-mcp-approval]"));
    expect(mocks.answer).toHaveBeenCalledWith("a1", false, undefined);
  });

  it("shows the reason in the interface language", async () => {
    const i18n = await import("../../i18n");
    const zhServer = (await import("../../i18n/locales/zh-CN/server.json")).default as Record<string, string>;
    i18n.applyLocale("zh-CN", i18n.ENGLISH_UI, zhServer);
    try {
      mocks.approvals.mockResolvedValue({ pending: [{ ...approval, reason: "Matches a custom dangerous rule" }] });
      mounted = mount(createElement(McpApprovalHost));
      await flushUntil(() => !!mounted!.container.querySelector("[data-mcp-approval='a1']"));
      expect(text()).toContain(zhServer["Matches a custom dangerous rule"]);
    } finally {
      i18n.applyLocale("en", i18n.ENGLISH_UI, {});
    }
  });

  it("shows what an asset update changes", async () => {
    mocks.approvals.mockResolvedValue({
      pending: [{ ...approval, tool: "asset_update", previewTitle: "Asset web (asset_id=a1)", previewBefore: "host: 10.0.0.9", previewAfter: "host: 10.0.0.10" }],
    });
    mounted = mount(createElement(McpApprovalHost));
    await flushUntil(() => !!mounted!.container.querySelector("[data-mcp-preview]"));
    expect(text()).toContain("Asset web (asset_id=a1)");
    expect(mounted.container.querySelector("[data-mcp-before]")?.textContent).toBe("host: 10.0.0.9");
    expect(mounted.container.querySelector("[data-mcp-after]")?.textContent).toBe("host: 10.0.0.10");
  });

  it("follows the pending list from events and needs the environment names for production", async () => {
    mocks.approvals.mockResolvedValue({ pending: [] });
    mocks.answer.mockResolvedValue({ pending: [] });
    mounted = mount(createElement(McpApprovalHost));
    await flushUntil(() => mocks.listeners.has("mcp://approvals"));
    expect(mounted.container.querySelector("[data-mcp-approval]")).toBeNull();
    await act(async () => {
      mocks.listeners.get("mcp://approvals")!({
        pending: [{ ...approval, requiredEnvironmentNames: ["production"] }],
      });
    });
    await flushUntil(() => !!mounted!.container.querySelector("[data-mcp-approval='a1']"));
    expect(button("Allow once").disabled).toBe(true);
    await act(async () => {
      setValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Environment names"]')!, "production");
    });
    expect(button("Allow once").disabled).toBe(false);
    await act(async () => {
      button("Allow once").click();
    });
    await flushUntil(() => mocks.answer.mock.calls.length === 1);
    expect(mocks.answer).toHaveBeenCalledWith("a1", true, ["production"]);
    await act(async () => {
      mocks.listeners.get("mcp://approvals")!({ pending: [] });
    });
    expect(mounted.container.querySelector("[data-mcp-approval]")).toBeNull();
  });
});
