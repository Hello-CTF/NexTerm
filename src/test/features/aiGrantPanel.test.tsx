/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import type { Asset } from "../../ipc/commands";
import { click, clickButton, flush, flushUntil, mount, setInputValue, chooseSelectOption, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  web: false,
  assetList: vi.fn(),
  fleetDevices: vi.fn(),
  grantList: vi.fn(),
  grantSet: vi.fn(),
  grantRevoke: vi.fn(),
  ruleList: vi.fn(),
  ruleSet: vi.fn(),
  ruleRevoke: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../features/fleet/clients", () => ({
  fleetClient: () => ({ devices: mocks.fleetDevices }),
}));

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: { list: mocks.assetList },
    sessionApi: {},
    terminalApi: {},
    dbApi: {},
    vaultApi: {},
  };
});
vi.mock("../../ipc/grantApi", () => ({
  grantApi: {
    list: mocks.grantList,
    set: mocks.grantSet,
    revoke: mocks.grantRevoke,
    ruleList: mocks.ruleList,
    ruleSet: mocks.ruleSet,
    ruleRevoke: mocks.ruleRevoke,
  },
}));
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});
vi.mock("../../ipc/env", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/env")>();
  return { ...actual, get WEB() { return mocks.web; } };
});

import { GrantPanel } from "../../features/ai/GrantPanel";
import { useUi } from "../../app/store";
import { useAuth } from "../../features/auth/store";
import type { AccountUser } from "../../ipc/authApi";

function asset(id: string, name: string, kind = "ssh"): Asset {
  return {
    id,
    groupId: null,
    kind: kind as Asset["kind"],
    name,
    host: "10.0.0.1",
    port: 22,
    username: "root",
    authKind: null,
    keyPath: null,
    credId: null,
    options: {},
    tags: "",
    note: "",
    sort: 0,
    createdAt: 1,
    updatedAt: 1,
    deletedAt: null,
    builtin: false,
  };
}

const ASSETS = [asset("asset-1", "生产 Web"), asset("asset-2", "Databases", "mysql")];

function accountOf(role: AccountUser["role"]): AccountUser {
  return {
    id: "u-1",
    username: "alice",
    display_name: "",
    role,
    state: "active",
    must_change_password: false,
    mfa_enabled: false,
    created_at: 1,
    updated_at: 1,
    last_login_at: 0,
  };
}

let view: MountedView | null = null;

const ASSETS_WITH_MANY = [
  ...ASSETS,
  asset("asset-3", "dev-k1"),
  asset("asset-4", "dev-m4"),
  asset("asset-5", "oirush-be"),
];

function text(): string {
  return view!.container.textContent ?? "";
}

function checkbox(label: string): HTMLInputElement {
  const input = view!.container.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`);
  if (!input) throw new Error(`checkbox not found: ${label}`);
  return input;
}

async function toggle(label: string): Promise<void> {
  click(checkbox(label));
  await flush();
  await flush();
}

async function mountPanel(currentAssetId?: string): Promise<void> {
  view = mount(createElement(GrantPanel, { currentAssetId }));
  await flushUntil(() => !text().includes("Reading authorizations…"));
  await flush();
}

afterEach(async () => {
  await flush();
  view?.unmount();
  view = null;
});

beforeEach(() => {
  vi.clearAllMocks();
  mocks.web = false;
  mocks.assetList.mockResolvedValue(ASSETS_WITH_MANY);
  mocks.fleetDevices.mockResolvedValue({ devices: [] });
  mocks.grantList.mockResolvedValue([]);
  mocks.ruleList.mockResolvedValue([]);
  mocks.grantSet.mockImplementation((deviceId: string, kinds: string[]) => Promise.resolve({ deviceId, kinds, updatedAt: 1 }));
  mocks.grantRevoke.mockResolvedValue(undefined);
  mocks.ruleRevoke.mockResolvedValue(undefined);
  mocks.ask.mockResolvedValue(true);
  useUi.setState({ pushToast: mocks.toast });
  useAuth.setState({ user: null });
});

describe("GrantPanel lists only what matters", () => {
  it("renders when the backend returns null lists", async () => {
    mocks.fleetDevices.mockResolvedValue({ devices: null });
    mocks.grantList.mockResolvedValue(null);
    mocks.ruleList.mockResolvedValue(null);
    await mountPanel("asset-1");
    expect(text()).toContain("Current host");
    expect(text()).not.toContain("Could not read grants");
  });

  it("shows the current host and authorized hosts, never every asset", async () => {
    mocks.grantList.mockResolvedValue([{ deviceId: "asset-4", kinds: ["session_exec"], updatedAt: 1 }]);
    await mountPanel("asset-1");
    expect(text()).toContain("Current host");
    expect(text()).toContain("生产 Web");
    expect(text()).toContain("dev-m4");
    expect(text()).toContain("Run commands");
    expect(text()).not.toContain("dev-k1");
    expect(text()).not.toContain("oirush-be");
  });

  it("finds another host through search and grants it", async () => {
    await mountPanel();
    expect(text()).toContain("No other hosts have confirmation-free authorization enabled.");
    const search = view!.container.querySelector<HTMLInputElement>('input[aria-label="Search hosts to authorize"]')!;
    setInputValue(search, "oirush");
    await flush();
    expect(text()).not.toContain("dev-k1");
    expect(view!.container.querySelector('[role="option"], [role="listbox"]')).toBeNull();
    clickButton(view!.container, "oirush-beSSH");
    await flush();
    const cancel = view!.container.querySelector<HTMLButtonElement>('button[aria-label="Deselect oirush-be"]');
    expect(cancel).not.toBeNull();
    await toggle("oirush-be: Run commands without confirmation");
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.grantSet).toHaveBeenCalledWith("asset-5", ["session_exec"]);
    expect(text()).toContain("Authorized hosts1");
  });

  it("does not offer revoked fleet devices and keys devices by device/<id>", async () => {
    mocks.fleetDevices.mockResolvedValue({
      devices: [
        { id: "d1", name: "edge-live", revoked_at: 0 },
        { id: "d2", name: "edge-gone", revoked_at: 5 },
      ],
    });
    await mountPanel("device/d1");
    expect(text()).toContain("edge-live");
    await toggle("edge-live: Run commands without confirmation");
    expect(mocks.grantSet).toHaveBeenCalledWith("device/d1", ["session_exec"]);
    const search = view!.container.querySelector<HTMLInputElement>('input[aria-label="Search hosts to authorize"]')!;
    setInputValue(search, "edge");
    await flush();
    expect(text()).not.toContain("edge-gone");
  });
});

describe("GrantPanel remote desktops", () => {
  it("does not offer rdp or vnc assets as grant targets", async () => {
    mocks.assetList.mockResolvedValue([asset("a1", "web-1"), asset("r1", "win-desktop", "rdp"), asset("v1", "vnc-box", "vnc")]);
    await mountPanel("a1");
    const search = view!.container.querySelector<HTMLInputElement>('input[aria-label="Search hosts to authorize"]')!;
    setInputValue(search, "win");
    await flush();
    expect(text()).not.toContain("win-desktop");
    setInputValue(search, "vnc");
    await flush();
    expect(text()).not.toContain("vnc-box");
  });
});

describe("GrantPanel switches", () => {
  it("asks before enabling and does nothing when canceled", async () => {
    mocks.ask.mockResolvedValueOnce(false);
    await mountPanel("asset-1");
    await toggle("生产 Web: Run commands without confirmation");
    const prompt = String(mocks.ask.mock.calls[0][0]);
    expect(prompt).not.toContain("also applies in read-only mode");
    expect(prompt).toContain("High-risk, forbidden, read-only, scheduled, and production operations are excluded.");
    expect(prompt).toContain("this NexTerm instance");
    expect(mocks.grantSet).not.toHaveBeenCalled();
  });

  it("adds kinds one at a time and keeps the others when one is turned off", async () => {
    await mountPanel("asset-1");
    await toggle("生产 Web: Run commands without confirmation");
    await toggle("生产 Web: Terminal input without confirmation");
    expect(mocks.grantSet).toHaveBeenLastCalledWith("asset-1", ["session_exec", "terminal_write"]);
    mocks.ask.mockClear();
    await toggle("生产 Web: Run commands without confirmation");
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.grantSet).toHaveBeenLastCalledWith("asset-1", ["terminal_write"]);
  });

  it("revokes the grant when the last kind is turned off, without asking", async () => {
    mocks.grantList.mockResolvedValue([{ deviceId: "asset-1", kinds: ["session_exec"], updatedAt: 1 }]);
    await mountPanel("asset-1");
    expect(checkbox("生产 Web: Run commands without confirmation").checked).toBe(true);
    await toggle("生产 Web: Run commands without confirmation");
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.grantRevoke).toHaveBeenCalledWith("asset-1");
    expect(checkbox("生产 Web: Run commands without confirmation").checked).toBe(false);
  });

  it("offers only database queries for database assets and no path rules", async () => {
    await mountPanel("asset-2");
    expect(view!.container.querySelector('input[aria-label="Databases: Database query without confirmation"]')).not.toBeNull();
    expect(view!.container.querySelector('input[aria-label="Databases: Run commands without confirmation"]')).toBeNull();
    expect(text()).not.toContain("Add path rule");
    await toggle("Databases: Database query without confirmation");
    expect(mocks.grantSet).toHaveBeenCalledWith("asset-2", ["db_query"]);
  });

  it("surfaces a failed grant and leaves the switch off", async () => {
    mocks.grantSet.mockRejectedValueOnce(new Error("资产不属于当前账号"));
    await mountPanel("asset-1");
    await toggle("生产 Web: Run commands without confirmation");
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("资产不属于当前账号"));
    expect(checkbox("生产 Web: Run commands without confirmation").checked).toBe(false);
  });
});

describe("GrantPanel rules", () => {
  it("lists rules with their expiry and revokes one without asking", async () => {
    const now = Date.now();
    mocks.ruleList.mockResolvedValue([
      { id: "r1", deviceId: "asset-1", action: "edit_file", path: "/etc/nginx/**", expiresAt: 0, createdAt: 1 },
      { id: "r2", deviceId: "asset-1", action: "exec_commands", path: "", expiresAt: now - 1000, createdAt: 1 },
    ]);
    await mountPanel("asset-1");
    expect(text()).toContain("Modify files /etc/nginx/**");
    expect(text()).toContain("Permanent");
    expect(text()).toContain("Expired");
    click(view!.container.querySelector<HTMLButtonElement>('button[aria-label="Revoke rule: Modify files /etc/nginx/**"]')!);
    await flush();
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.ruleRevoke).toHaveBeenCalledWith("r1");
  });

  it("confirms scope and a one-day default expiry before adding a rule", async () => {
    mocks.ruleSet.mockImplementation((deviceId: string, action: string, path: string, expiresAt: number) =>
      Promise.resolve({ id: "r9", deviceId, action, path, expiresAt, createdAt: 1 }),
    );
    await mountPanel("asset-1");
    clickButton(view!.container, "Add path rule");
    await flush();
    const add = [...view!.container.querySelectorAll("button")].find((b) => b.textContent === "Add")!;
    expect(add.disabled).toBe(true);
    setInputValue(view!.container.querySelector<HTMLInputElement>('input[aria-label="Rule path scope"]')!, "/var/www/**");
    await flush();
    click(add);
    await flush();
    await flush();
    expect(mocks.ask.mock.calls[0][0]).toContain("Scope: Modify files /var/www/**");
    expect(mocks.ask.mock.calls[0][0]).toContain("Valid for: 1 day");
    const [, action, path, expiresAt] = mocks.ruleSet.mock.calls[0];
    expect([action, path]).toEqual(["edit_file", "/var/www/**"]);
    expect(expiresAt).toBeGreaterThan(Date.now());
    expect(text()).toContain("Modify files /var/www/**");
  });

  it("offers only file rules; command rules cannot be added by hand", async () => {
    await mountPanel("asset-1");
    clickButton(view!.container, "Add path rule");
    await flush();
    const trigger = view!.container.querySelector<HTMLElement>('[aria-label="Rule actions"]');
    expect(trigger?.textContent).toContain("Modify files");
    expect(() => chooseSelectOption(view!.container, "Rule actions", "Run commands")).toThrow();
    expect(() => chooseSelectOption(view!.container, "Rule actions", "Send keys")).toThrow();
    chooseSelectOption(view!.container, "Rule actions", "Write files");
    await flush();
    expect(view!.container.querySelector('input[aria-label="Rule path scope"]')).not.toBeNull();
  });

  it("passes unattended only when the scheduled-task box is ticked, and says so in the confirmation", async () => {
    mocks.ruleSet.mockImplementation((deviceId: string, action: string, path: string, expiresAt: number, unattended: boolean) =>
      Promise.resolve({ id: "r7", deviceId, action, path, expiresAt, unattended, createdAt: 1 }),
    );
    await mountPanel("asset-1");
    clickButton(view!.container, "Add path rule");
    await flush();
    expect(checkbox("Allow scheduled jobs to use this rule").checked).toBe(false);
    setInputValue(view!.container.querySelector<HTMLInputElement>('input[aria-label="Rule path scope"]')!, "/srv/**");
    await flush();
    click(checkbox("Allow scheduled jobs to use this rule"));
    await flush();
    click([...view!.container.querySelectorAll("button")].find((b) => b.textContent === "Add")!);
    await flush();
    await flush();
    expect(String(mocks.ask.mock.calls[0][0])).toContain("Matching actions will also be allowed automatically when scheduled tasks run.");
    expect(String(mocks.ask.mock.calls[0][0])).not.toContain("also applies in read-only mode");
    expect(mocks.ruleSet.mock.calls[0][4]).toBe(true);
    expect(text()).toContain("Scheduled tasks allowed");
  });

  it("passes unattended=false by default", async () => {
    mocks.ruleSet.mockImplementation((deviceId: string, action: string, path: string, expiresAt: number) =>
      Promise.resolve({ id: "r6", deviceId, action, path, expiresAt, createdAt: 1 }),
    );
    await mountPanel("asset-1");
    clickButton(view!.container, "Add path rule");
    await flush();
    setInputValue(view!.container.querySelector<HTMLInputElement>('input[aria-label="Rule path scope"]')!, "/srv/**");
    await flush();
    click([...view!.container.querySelectorAll("button")].find((b) => b.textContent === "Add")!);
    await flush();
    await flush();
    expect(mocks.ruleSet.mock.calls[0][4]).toBe(false);
    expect(String(mocks.ask.mock.calls[0][0])).not.toContain("also be allowed automatically when scheduled tasks run");
  });

  it("shows readable labels for kinds and programs of a scoped command rule", async () => {
    mocks.ruleList.mockResolvedValue([
      { id: "k1", deviceId: "asset-1", action: "exec_commands", path: "", kinds: ["service", "program", "weird_kind"], programs: ["git", "make"], unattended: true, expiresAt: 0, createdAt: 1 },
    ]);
    await mountPanel("asset-1");
    expect(text()).toContain("Service and system settings changes");
    expect(text()).toContain("git, make");
    expect(text()).toContain("weird_kind");
    expect(text()).toContain("Scheduled tasks allowed");
  });

  it("revokes a host's grant and every rule together", async () => {
    mocks.grantList.mockResolvedValue([{ deviceId: "asset-4", kinds: ["session_exec", "terminal_write"], updatedAt: 1 }]);
    mocks.ruleList.mockResolvedValue([{ id: "r1", deviceId: "asset-4", action: "edit_file", path: "/etc/**", expiresAt: 0, createdAt: 1 }]);
    await mountPanel();
    expect(text()).toContain("Run commands, Terminal input, 1 rule");
    clickButton(view!.container, "Revoke");
    await flush();
    await flush();
    expect(mocks.grantRevoke).toHaveBeenCalledWith("asset-4");
    expect(mocks.ruleRevoke).toHaveBeenCalledWith("r1");
    expect(text()).not.toContain("dev-m4");
  });

  it("renders the original id when a rule references an unknown host", async () => {
    mocks.ruleList.mockResolvedValue([{ id: "r1", deviceId: "device/gone", action: "exec_commands", path: "", expiresAt: 0, createdAt: 1 }]);
    await mountPanel();
    expect(text()).toContain("device/gone");
  });
});

describe("GrantPanel scope and loading", () => {
  it("states the instance-wide scope without an account and the account scope with one", async () => {
    await mountPanel();
    expect(text()).toContain("The authorization applies to all sessions of this NexTerm instance.");
    view!.unmount();
    useAuth.setState({ user: accountOf("user") });
    await mountPanel();
    expect(text()).toContain("The authorization applies to the current account only.");
  });

  it("shows load errors and retries", async () => {
    mocks.grantList.mockRejectedValueOnce(new Error("network down"));
    await mountPanel();
    expect(text()).toContain("Could not read grants: network down");
    clickButton(view!.container, "Retry");
    await flushUntil(() => text().includes("Authorized hosts"));
  });

  it("keeps asset targets when fleet devices fail to load", async () => {
    mocks.fleetDevices.mockRejectedValue(new Error("fleet offline"));
    await mountPanel("asset-1");
    expect(text()).toContain("生产 Web");
    expect(text()).not.toContain("Could not read grants");
  });
});

describe("GrantPanel records", () => {
  it("lists only current grants and offers no legacy section or clear action", async () => {
    mocks.grantList.mockResolvedValue([{ deviceId: "asset-1", kinds: ["session_exec"], permanent: true, updatedAt: 1 }]);
    await mountPanel("asset-1");
    expect(checkbox("生产 Web: Run commands without confirmation").checked).toBe(true);
    expect(text().toLowerCase()).not.toContain("legacy");
    expect(text()).not.toContain("1.3.0");
    expect(view!.container.querySelector('[aria-label="Legacy grants"]')).toBeNull();
    expect(Array.from(view!.container.querySelectorAll("button")).some((b) => b.textContent === "Clear")).toBe(false);
    await toggle("生产 Web: Terminal input without confirmation");
    expect(mocks.ask.mock.calls[0][0]).not.toContain("Replace");
  });
});
