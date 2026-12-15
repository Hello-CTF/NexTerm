/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, flushUntil, mount, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  settingsGet: vi.fn(),
  settingsPut: vi.fn(),
  mcpTokens: vi.fn(),
  mcpTokenRevoke: vi.fn(),
  ask: vi.fn(),
}));

vi.mock("../../ipc/authApi", async (importOriginal) => {
  const original = await importOriginal<typeof import("../../ipc/authApi")>();
  return {
    ...original,
    adminApi: {
      settingsGet: mocks.settingsGet,
      settingsPut: mocks.settingsPut,
      mcpTokens: mocks.mcpTokens,
      mcpTokenRevoke: mocks.mcpTokenRevoke,
    },
  };
});
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));

import { McpAdminCard } from "../../features/settings/McpAdminCard";
import { useAuth } from "../../features/auth/store";

const ADMIN = {
  id: "u-admin",
  username: "root",
  display_name: "",
  role: "superadmin" as const,
  state: "active" as const,
  must_change_password: false,
  mfa_enabled: false,
  created_at: 1,
  updated_at: 1,
  last_login_at: 1,
};

const SETTINGS = {
  registration_open: true,
  mfa_required: false,
  mcp_available: true,
  mcp_enabled: true,
};
const TOKENS = [
  {
    id: "t1",
    ownerId: "u-alice",
    ownerUsername: "alice",
    name: "laptop",
    scope: "full",
    createdAt: 1,
    lastUsedAt: 2,
  },
  {
    id: "t2",
    ownerId: "u-bob",
    ownerUsername: "bob",
    name: "ci",
    scope: "read_only",
    createdAt: 1,
  },
];

let mounted: MountedView | undefined;
const text = () => mounted?.container.textContent ?? "";

function button(scope: Element, label: string): HTMLButtonElement {
  const found = [...scope.querySelectorAll("button")].find(
    (b) => b.textContent?.trim() === label,
  );
  if (!found) throw new Error(`button missing: ${label}`);
  return found;
}

beforeEach(() => {
  for (const fn of Object.values(mocks)) fn.mockReset();
  mocks.settingsGet.mockResolvedValue(SETTINGS);
  mocks.mcpTokens.mockResolvedValue({ tokens: TOKENS });
  mocks.ask.mockResolvedValue(true);
  useAuth.setState({ user: ADMIN });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("McpAdminCard", () => {
  it("renders nothing for an account that is not a super administrator", async () => {
    useAuth.setState({ user: { ...ADMIN, role: "user" } });
    mounted = mount(createElement(McpAdminCard));
    await flush();
    expect(mocks.mcpTokens).not.toHaveBeenCalled();
    expect(
      mounted.container.querySelector("[data-setting='mcp-admin']"),
    ).toBeNull();
  });

  it("renders nothing where the server offers no MCP endpoint", async () => {
    mocks.settingsGet.mockResolvedValue({ ...SETTINGS, mcp_available: false });
    mounted = mount(createElement(McpAdminCard));
    await flush();
    expect(
      mounted.container.querySelector("[data-setting='mcp-admin']"),
    ).toBeNull();
  });

  it("lists every account's tokens without secrets and revokes one after confirmation", async () => {
    mocks.mcpTokenRevoke.mockResolvedValue({ ok: true });
    mounted = mount(createElement(McpAdminCard));
    await flushUntil(
      () => !!mounted!.container.querySelector("[data-mcp-admin-token='t1']"),
    );
    const row = mounted.container.querySelector("[data-mcp-admin-token='t1']")!;
    expect(row.textContent).toContain("alice");
    expect(row.textContent).toContain("laptop");
    expect(text()).toContain("bob");
    expect(text()).not.toContain("nxm_");
    await act(async () => {
      button(row, "Revoke").click();
    });
    await flushUntil(() => mocks.mcpTokenRevoke.mock.calls.length === 1);
    expect(mocks.mcpTokenRevoke).toHaveBeenCalledWith("t1");
    expect(String(mocks.ask.mock.calls[0][0])).toContain("alice");
    await flushUntil(
      () => !mounted!.container.querySelector("[data-mcp-admin-token='t1']"),
    );
    expect(
      mounted.container.querySelector("[data-mcp-admin-token='t2']"),
    ).not.toBeNull();
  });

  it("turns MCP off for every account after confirmation and keeps the registration switch", async () => {
    mocks.settingsPut.mockResolvedValue({ ...SETTINGS, mcp_enabled: false });
    mounted = mount(createElement(McpAdminCard));
    await flushUntil(
      () => !!mounted!.container.querySelector("[data-setting='mcp-admin']"),
    );
    const toggle = mounted.container.querySelector<HTMLInputElement>(
      'input[aria-label="Allow MCP clients on this server"]',
    )!;
    expect(toggle.checked).toBe(true);
    await act(async () => {
      toggle.click();
    });
    await flushUntil(() => mocks.settingsPut.mock.calls.length === 1);
    expect(mocks.ask).toHaveBeenCalled();
    expect(mocks.settingsPut).toHaveBeenCalledWith({
      registrationOpen: true,
      mcpEnabled: false,
    });
    await flushUntil(() => !toggle.checked);
  });

  it("keeps MCP on when the administrator declines", async () => {
    mocks.ask.mockResolvedValue(false);
    mounted = mount(createElement(McpAdminCard));
    await flushUntil(
      () => !!mounted!.container.querySelector("[data-setting='mcp-admin']"),
    );
    await act(async () => {
      mounted!.container
        .querySelector<HTMLInputElement>(
          'input[aria-label="Allow MCP clients on this server"]',
        )!
        .click();
    });
    await flush();
    expect(mocks.settingsPut).not.toHaveBeenCalled();
  });
});
