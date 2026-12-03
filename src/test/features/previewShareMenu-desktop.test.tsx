/** @vitest-environment jsdom */
// Desktop preview links: PreviewShareMenu dispatches by TRANSPORT - creation goes through the preview_share_create
// relay (showing the backend-assembled url), list/revoke go through remoteSharingApi filtered by the shell id of the
// active relay of the current tab; the "allow control" checkbox follows the relay's canWrite (the server relays control
// since stage C1; this replaced the earlier pin that the checkbox is always disabled on desktop) and its value is sent as
// write; mobile adds a foreground hint; the login-gating hook of the TerminalPane entry returns false on logged-out desktop
// (hiding the entry).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { clickButton, flush, flushMacrotask, flushUntil, mountWithClient, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    status: vi.fn(),
    create: vi.fn(),
    active: vi.fn(),
    previewLinks: vi.fn(),
    revokePreviewLink: vi.fn(),
    mobile: false,
  };
});

vi.mock("../../app/platform", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/platform")>();
  return { ...actual, isMobile: () => mocks.mobile };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, syncApi: { ...actual.syncApi, status: mocks.status } };
});
vi.mock("../../ipc/remoteApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/remoteApi")>();
  return {
    ...actual,
    remotePreviewApi: { ...actual.remotePreviewApi, create: mocks.create, active: mocks.active },
    remoteSharingApi: {
      ...actual.remoteSharingApi,
      previewLinks: mocks.previewLinks,
      revokePreviewLink: mocks.revokePreviewLink,
    },
  };
});

import { PreviewShareMenu } from "../../features/sharing/PreviewShareMenu";
import { usePreviewShareEnabled } from "../../features/terminal/TerminalPane";

const NOW = Date.now();

function linkOn(sessionId: string, id: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    owner_id: "u-1",
    session_id: sessionId,
    created_at: NOW - 60_000,
    expires_at: NOW + 3_600_000,
    ...overrides,
  };
}

let mounted: MountedView | undefined;

beforeEach(() => {
  mocks.status.mockResolvedValue({
    configured: true,
    loggedIn: true,
    username: "alice",
    userId: "u-1",
    head: "h-1",
    seq: 0,
    verifiedAt: 0,
    lastError: "",
  });
  mocks.create.mockResolvedValue({
    token: "tok-1",
    url: "https://sync.example.com/share/preview/tok-1",
    sessionId: "shell-1",
    write: false,
    canWrite: true,
  });
  mocks.active.mockResolvedValue({ sessionId: "shell-1", canWrite: true });
  mocks.previewLinks.mockResolvedValue({ links: [] });
  mocks.revokePreviewLink.mockResolvedValue({ ok: true });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  mocks.mobile = false;
  vi.clearAllMocks();
});

// settle waits until the menu has listed links `times` times (once on open, again after each create) and the
// resulting updates have rendered, so no list update lands after the test.
async function settle(times = 1): Promise<void> {
  await flushUntil(() => mocks.previewLinks.mock.calls.length >= times);
  await flush();
}

// createLink clicks 「创建链接」 inside one async act, so the create call's continuation renders within it.
async function createLink(container: HTMLElement): Promise<void> {
  const button = [...container.querySelectorAll("button")].find((candidate) => candidate.textContent?.trim() === "创建链接");
  expect(button).toBeDefined();
  await act(async () => {
    button!.click();
    await flushMacrotask();
  });
}

function allowControlCheckbox(container: HTMLElement): HTMLInputElement {
  const checkbox = [...container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')].find((candidate) =>
    candidate.closest("label")?.textContent?.includes("允许控制"),
  );
  expect(checkbox).toBeDefined();
  return checkbox!;
}

function mountMenu(): HTMLDivElement {
  mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
  clickButton(mounted.container, "预览链接");
  return mounted.container;
}

describe("PreviewShareMenu desktop dispatch", () => {
  it("creates through the preview_share_create relay and displays the backend-assembled URL", async () => {
    const container = mountMenu();
    await settle();
    await createLink(container);
    await flushUntil(
      () => container.querySelector<HTMLInputElement>('input[aria-label="预览链接"]')?.value === "https://sync.example.com/share/preview/tok-1",
    );
    expect(mocks.create).toHaveBeenCalledWith("tab-1", 3_600_000, false);
    await settle(2);
  });

  it("sends write when control is allowed and the server relays it", async () => {
    const container = mountMenu();
    await settle();
    const checkbox = allowControlCheckbox(container);
    expect(checkbox.disabled).toBe(false);
    expect(container.textContent).not.toContain("所连接的服务器版本过旧，暂不支持远程控制");
    act(() => checkbox.click());
    await createLink(container);
    expect(mocks.create).toHaveBeenCalledWith("tab-1", 3_600_000, true);
    await settle(2);
  });

  it("disables the allow-control checkbox with the hint when the server cannot relay control", async () => {
    mocks.active.mockResolvedValue({ sessionId: "shell-1", canWrite: false });
    const container = mountMenu();
    await flushUntil(() => container.textContent?.includes("所连接的服务器版本过旧，暂不支持远程控制") === true);
    await settle();
    const checkbox = allowControlCheckbox(container);
    expect(checkbox.disabled).toBe(true);
    expect(checkbox.checked).toBe(false);
  });

  it("disables control once a create shows the server cannot relay it", async () => {
    mocks.create.mockResolvedValue({
      token: "tok-1",
      url: "https://sync.example.com/share/preview/tok-1",
      sessionId: "shell-1",
      write: false,
      canWrite: false,
    });
    const container = mountMenu();
    await settle();
    // The list refresh after the create fails, so only the create result can disable control.
    mocks.active.mockRejectedValue(new Error("offline"));
    act(() => allowControlCheckbox(container).click());
    await createLink(container);
    await flushUntil(() => container.textContent?.includes("所连接的服务器版本过旧，暂不支持远程控制") === true);
    expect(mocks.create).toHaveBeenCalledWith("tab-1", 3_600_000, true);
    expect(allowControlCheckbox(container).disabled).toBe(true);
    await flushUntil(() => mocks.active.mock.calls.length >= 2);
    await flush();
  });

  it("tells mobile users that relay links work only in the foreground", async () => {
    mocks.mobile = true;
    const container = mountMenu();
    await settle();
    expect(container.textContent).toContain("在手机上，预览链接仅在应用位于前台时可用");
  });

  it("does not show the foreground hint on desktop computers", async () => {
    const container = mountMenu();
    await settle();
    expect(container.textContent).not.toContain("在手机上，预览链接仅在应用位于前台时可用");
  });

  it("filters the list by the active relay shell ID for the current tab and revokes through remoteSharingApi", async () => {
    mocks.previewLinks.mockResolvedValue({
      links: [
        linkOn("shell-1", "l-1"),
        linkOn("shell-2", "l-2"),
        linkOn("shell-1", "l-3", { revoked_at: NOW - 1_000 }),
        linkOn("shell-1", "l-4", { expires_at: NOW - 1_000 }),
        linkOn("tab-1", "l-5", { device_id: "dev-1", revoked_at: NOW - 1_000 }),
        linkOn("tab-1", "l-6"),
      ],
    });
    const container = mountMenu();
    await flushUntil(() => container.textContent?.includes("进行中的预览") === true);
    const revokes = [...container.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "撤销链接");
    expect(revokes).toHaveLength(1);
    expect(mocks.active).toHaveBeenCalledWith("tab-1");

    clickButton(container, "撤销链接");
    await flushUntil(() => mocks.revokePreviewLink.mock.calls.length === 1);
    expect(mocks.revokePreviewLink).toHaveBeenCalledWith("l-1");
    await flushUntil(() => mocks.previewLinks.mock.calls.length >= 2);
  });

  it("lists device links by the tab ID and says they outlive the desktop instead of the foreground hint", async () => {
    mocks.mobile = true;
    mocks.active.mockResolvedValue({ sessionId: "tab-1", canWrite: true, mode: "device" });
    mocks.previewLinks.mockResolvedValue({
      links: [linkOn("tab-1", "l-1", { device_id: "dev-1" }), linkOn("shell-1", "l-2")],
    });
    const container = mountMenu();
    await flushUntil(() => container.textContent?.includes("进行中的预览") === true);
    await flush();
    expect(container.textContent).toContain("该终端由设备托管：关闭桌面后链接仍可使用");
    expect(container.textContent).not.toContain("在手机上，预览链接仅在应用位于前台时可用");
    expect(container.textContent).not.toContain("无人在场时访客可直接输入");
    expect([...container.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "撤销链接")).toHaveLength(1);
    // A link found after a restart has no token here, so no URL is offered for it.
    expect(container.querySelector('input[aria-label="预览链接"]')).toBeNull();

    act(() => allowControlCheckbox(container).click());
    expect(container.textContent).toContain("无人在场时访客可直接输入");
  });

  it("makes no device claim for a device terminal before it has a device link", async () => {
    mocks.mobile = true;
    mocks.active.mockResolvedValue({ sessionId: "tab-1", canWrite: true, mode: "relay" });
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("tab-1", "l-1", { device_id: "dev-1", revoked_at: NOW - 1_000 })] });
    const container = mountMenu();
    await settle();
    // Neither claim holds before the create decides between device and relay.
    expect(container.textContent).not.toContain("该终端由设备托管：关闭桌面后链接仍可使用");
    expect(container.textContent).not.toContain("在手机上，预览链接仅在应用位于前台时可用");
  });

  it("shows the device hint for a listed device link before the backend reports device mode", async () => {
    mocks.active.mockResolvedValue({ sessionId: "tab-1", canWrite: true, mode: "relay" });
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("tab-1", "l-1", { device_id: "dev-1" })] });
    const container = mountMenu();
    await flushUntil(() => container.textContent?.includes("进行中的预览") === true);
    await flush();
    expect(container.textContent).toContain("该终端由设备托管：关闭桌面后链接仍可使用");
  });

  it("switches to the device hints after a device-mode create", async () => {
    mocks.active.mockResolvedValueOnce({ canWrite: true, mode: "relay" }).mockResolvedValue({ sessionId: "tab-1", canWrite: true, mode: "device" });
    mocks.create.mockResolvedValue({
      token: "tok-d",
      url: "https://sync.example.com/share/preview/tok-d",
      sessionId: "tab-1",
      write: true,
      canWrite: true,
      mode: "device",
    });
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("tab-1", "l-1", { device_id: "dev-1", permission: "read_write" })] });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    const open = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "预览链接")!;
    await act(async () => {
      open.click();
      await flushUntil(() => mocks.active.mock.calls.length >= 1);
      await flush();
    });
    expect(container.textContent).not.toContain("该终端由设备托管：关闭桌面后链接仍可使用");
    act(() => allowControlCheckbox(container).click());
    await createLink(container);
    await flushUntil(
      () => container.querySelector<HTMLInputElement>('input[aria-label="预览链接"]')?.value === "https://sync.example.com/share/preview/tok-d",
    );
    expect(mocks.create).toHaveBeenCalledWith("tab-1", 3_600_000, true);
    await settle(1);
    expect(container.textContent).toContain("该终端由设备托管：关闭桌面后链接仍可使用");
    await flushUntil(() => container.textContent?.includes("无人在场时访客可直接输入") === true);
  });

  it("keeps the tab's live device links listed next to a fallback relay's", async () => {
    mocks.previewLinks.mockResolvedValue({
      links: [linkOn("shell-1", "l-1"), linkOn("tab-1", "l-2", { device_id: "dev-1" }), linkOn("tab-2", "l-3", { device_id: "dev-1" })],
    });
    const container = mountMenu();
    await flushUntil(() => container.textContent?.includes("进行中的预览") === true);
    await flush();
    expect([...container.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "撤销链接")).toHaveLength(2);
  });

  it("lists no links when the current tab has no active relay", async () => {
    mocks.active.mockResolvedValue({});
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("shell-9", "l-9")] });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    const open = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "预览链接")!;
    await act(async () => {
      open.click();
      await flushUntil(() => mocks.active.mock.calls.length >= 1);
      await flush();
    });
    expect(mocks.previewLinks).not.toHaveBeenCalled();
    expect(container.textContent?.includes("进行中的预览")).toBe(false);
  });
});

describe("TerminalPane read-only preview login gate", () => {
  function GateProbe() {
    const enabled = usePreviewShareEnabled();
    return <span>{enabled ? "on" : "off"}</span>;
  }

  it("returns true for a logged-in desktop session", async () => {
    mounted = mountWithClient(createElement(GateProbe));
    await flushUntil(() => mounted!.container.textContent === "on");
  });

  it("returns false for a logged-out desktop session and hides the entry", async () => {
    mocks.status.mockResolvedValue({ configured: false, loggedIn: false, seq: 0, verifiedAt: 0, lastError: "" });
    mounted = mountWithClient(createElement(GateProbe));
    await flushUntil(() => mounted!.container.textContent === "off");
  });
});
