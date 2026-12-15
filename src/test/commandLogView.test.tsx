/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { clickButton, flush, flushUntil as flushUntilBase, mount, chooseSelectOption, setInputValue, type MountedView } from "./features/reactTestUtils";

async function flushUntil(predicate: () => boolean, maxTicks = 60): Promise<void> {
  await flush();
  await flushUntilBase(predicate, maxTicks);
  await flush();
}
import type { CommandEntryDto } from "../ipc/types";
import type { AccountUser } from "../ipc/authApi";
import { AuditView } from "../features/settings/AuditView";
import { useAuth } from "../features/auth/store";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    auditQuery: vi.fn(),
    auditCount: vi.fn(),
    commandQuery: vi.fn(),
    commandCount: vi.fn(),
    assetList: vi.fn(),
  };
});

vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    assetApi: {
      auditQuery: mocks.auditQuery,
      auditCount: mocks.auditCount,
      commandQuery: mocks.commandQuery,
      commandCount: mocks.commandCount,
      list: mocks.assetList,
    },
  };
});

const ASSET = {
  id: "a-1",
  groupId: null,
  kind: "ssh",
  name: "web-01",
  host: "127.0.0.1",
  port: 22,
  username: "deploy",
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

function makeRows(): CommandEntryDto[] {
  return [
    {
      id: 3,
      sessionId: "s-1",
      tabId: "t-1",
      assetId: "a-1",
      userId: "u-1",
      command: "[root@web-01 ~]# systemctl status nginx",
      source: "terminal",
      exitCode: 0,
      startedAt: 1700000000000,
      finishedAt: 1700000001000,
    },
    {
      id: 2,
      sessionId: "s-2",
      tabId: "t-2",
      assetId: "a-2",
      userId: null,
      command: "Get-Service Winmgmt",
      source: "exec",
      exitCode: 1,
      startedAt: 1700000002000,
      finishedAt: 1700000002500,
    },
    {
      id: 1,
      sessionId: "s-1",
      tabId: "t-1",
      assetId: "a-1",
      userId: null,
      command: "[root@web-01 ~]# tail -f /var/log/nginx/error.log",
      source: "terminal",
      exitCode: null,
      startedAt: 1700000003000,
      finishedAt: 1700000003600,
    },
  ];
}

function text(container: ParentNode): string {
  return container.textContent ?? "";
}

let mounted: MountedView | undefined;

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

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useAuth.setState({ user: null });
  mocks.assetList.mockResolvedValue([ASSET]);
  mocks.auditCount.mockResolvedValue({ total: 0 });
  mocks.auditQuery.mockResolvedValue([]);
  mocks.commandCount.mockResolvedValue({ total: 3 });
  mocks.commandQuery.mockResolvedValue(makeRows());
});

afterEach(async () => {
  await flush();
  mounted?.unmount();
  mounted = undefined;
  await flush();
});

describe("AuditView command view", () => {
  it("loads with command_query after switching to command view, renders commands/sources/exit codes, and preserves OSC 133 coverage notes", async () => {
    mounted = mount(createElement(AuditView));
    await flushUntil(() => mocks.auditQuery.mock.calls.length > 0);
    await flush();

    clickButton(mounted.container, "Commands");
    await flushUntil(() => mounted!.container.querySelectorAll("tbody tr").length === 3);

    expect(mocks.commandQuery).toHaveBeenCalledWith({ assetId: undefined, userId: undefined, sessionId: undefined, limit: 100, offset: 0 });
    const body = text(mounted.container);
    expect(body).toContain("Command log");
    expect(body).toContain("[root@web-01 ~]# systemctl status nginx");
    expect(body).toContain("Get-Service Winmgmt");
    expect(body).toContain("web-01");
    expect(body).toContain("u-1");
    expect(body).toContain("s-1");
    const badges = [...mounted.container.querySelectorAll("tbody .nx-badge")].map((b) => b.textContent);
    expect(badges).toContain("Terminal");
    expect(badges).toContain("Run");
    expect(body).toContain("✓ 0");
    expect(body).toContain("✗ 1");
    expect(body).toContain("—");
    expect(body).toContain("Only sessions with OSC 133 shell integration are recorded");
    expect(body).toContain("3 in total");
  });

  it("passes device/user/session filters to command_query and command_count", async () => {
    mounted = mount(createElement(AuditView));
    await flushUntil(() => mocks.auditQuery.mock.calls.length > 0);
    await flush();
    clickButton(mounted.container, "Commands");
    await flushUntil(() => mounted!.container.querySelectorAll("tbody tr").length === 3);

    chooseSelectOption(mounted.container, "Filter by device", "web-01");
    await flushUntil(() => mocks.commandQuery.mock.calls.length >= 2);
    expect(mocks.commandQuery).toHaveBeenLastCalledWith({ assetId: "a-1", userId: undefined, sessionId: undefined, limit: 100, offset: 0 });
    expect(mocks.commandCount).toHaveBeenLastCalledWith({ assetId: "a-1", userId: undefined, sessionId: undefined });

    const userInput = mounted.container.querySelector<HTMLInputElement>('input[aria-label="Filter by user"]');
    if (!userInput) throw new Error("User filter input did not appear");
    setInputValue(userInput, "u-1");
    await flushUntil(() => mocks.commandQuery.mock.calls.length >= 3);
    expect(mocks.commandQuery).toHaveBeenLastCalledWith({ assetId: "a-1", userId: "u-1", sessionId: undefined, limit: 100, offset: 0 });

    const sessionInput = mounted.container.querySelector<HTMLInputElement>('input[aria-label="Filter by session"]');
    if (!sessionInput) throw new Error("Session filter input did not appear");
    setInputValue(sessionInput, "s-1");
    await flushUntil(() => mocks.commandQuery.mock.calls.length >= 4);
    expect(mocks.commandQuery).toHaveBeenLastCalledWith({ assetId: "a-1", userId: "u-1", sessionId: "s-1", limit: 100, offset: 0 });
    expect(mocks.commandCount).toHaveBeenLastCalledWith({ assetId: "a-1", userId: "u-1", sessionId: "s-1" });
  });

  it("shows coverage limitations and errors accurately in empty and failed states", async () => {
    mocks.commandCount.mockResolvedValue({ total: 0 });
    mocks.commandQuery.mockResolvedValue([]);
    mounted = mount(createElement(AuditView));
    await flushUntil(() => mocks.auditQuery.mock.calls.length > 0);
    await flush();
    clickButton(mounted.container, "Commands");
    await flushUntil(() => text(mounted!.container).includes("No records yet"));
    expect(text(mounted.container)).toContain("Only commands run in shells with OSC 133 integration enabled are recorded");
    expect(text(mounted.container)).toContain("Command text comes from the screen line");

    mocks.commandQuery.mockRejectedValue(new Error("Network interrupted"));
    clickButton(mounted.container, "Refresh");
    await flushUntil(() => text(mounted!.container).includes("Failed to load command records"));
    expect(text(mounted.container)).toContain("Network interrupted");
  });

  it("does not offer user filtering or include userId in queries for non-superadmin users (enforced by the server)", async () => {
    useAuth.setState({ user: accountOf("user") });
    mounted = mount(createElement(AuditView));
    await flushUntil(() => mocks.auditQuery.mock.calls.length > 0);
    await flush();
    clickButton(mounted.container, "Commands");
    await flushUntil(() => mounted!.container.querySelectorAll("tbody tr").length === 3);

    expect(mounted.container.querySelector('input[aria-label="Filter by user"]')).toBeNull();
    expect(mocks.commandQuery).toHaveBeenCalledWith({ assetId: undefined, userId: undefined, sessionId: undefined, limit: 100, offset: 0 });
    expect(mocks.commandCount).toHaveBeenCalledWith({ assetId: undefined, userId: undefined, sessionId: undefined });
  });

  it("keeps user filtering for superadmin users", async () => {
    useAuth.setState({ user: accountOf("superadmin") });
    mounted = mount(createElement(AuditView));
    await flushUntil(() => mocks.auditQuery.mock.calls.length > 0);
    await flush();
    clickButton(mounted.container, "Commands");
    await flushUntil(() => mounted!.container.querySelectorAll("tbody tr").length === 3);

    expect(mounted.container.querySelector('input[aria-label="Filter by user"]')).not.toBeNull();
  });

  it("switches back from command view to audit view", async () => {
    mounted = mount(createElement(AuditView));
    await flushUntil(() => mocks.auditQuery.mock.calls.length > 0);
    await flush();
    clickButton(mounted.container, "Commands");
    await flushUntil(() => mounted!.container.querySelectorAll("tbody tr").length === 3);

    clickButton(mounted.container, "Audit");
    await flushUntil(() => text(mounted!.container).includes("Audit log"));
    expect(mocks.auditQuery.mock.calls.length).toBeGreaterThan(0);
    expect(mounted.container.querySelector('input[aria-label="Filter by user"]')).toBeNull();
  });
});
