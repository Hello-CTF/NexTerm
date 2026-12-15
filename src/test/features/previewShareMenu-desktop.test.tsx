/** @vitest-environment jsdom */
// Desktop preview links: PreviewShareMenu dispatches by TRANSPORT - creation goes through the preview_share_create
// relay (showing the backend-assembled url), list/revoke go through remoteSharingApi filtered by the shell id of the
// active relay of the current tab; the "allow control" option is enabled (the server relays control since stage C1)
// and its value is sent as write; mobile adds a foreground hint; the login-gating hook of the TerminalPane entry returns false on logged-out desktop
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
    linkId: "l-new",
    token: "tok-1",
    url: "https://sync.example.com/share/preview/tok-1",
    sessionId: "shell-1",
    write: false,
    mode: "relay",
  });
  mocks.active.mockResolvedValue({ sessionId: "shell-1", mode: "relay" });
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
  const button = [...container.querySelectorAll("button")].find((candidate) => candidate.textContent?.trim() === "Create link");
  expect(button).toBeDefined();
  await act(async () => {
    button!.click();
    await flushMacrotask();
  });
}

function allowControlOption(container: HTMLElement): HTMLInputElement {
  const checkbox = [...container.querySelectorAll<HTMLInputElement>('input[type="radio"]')].find((candidate) =>
    candidate.closest("label")?.textContent?.includes("Allow control"),
  );
  expect(checkbox).toBeDefined();
  return checkbox!;
}

function mountMenu(): HTMLDivElement {
  mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
  clickButton(mounted.container, "Preview link");
  return mounted.container;
}

describe("PreviewShareMenu desktop dispatch", () => {
  it("creates through the preview_share_create relay and displays the backend-assembled URL", async () => {
    const container = mountMenu();
    await settle();
    await createLink(container);
    await flushUntil(
      () => container.querySelector<HTMLInputElement>('input[aria-label="Preview link"]')?.value === "https://sync.example.com/share/preview/tok-1",
    );
    expect(mocks.create).toHaveBeenCalledWith("tab-1", 3_600_000, false);
    await settle(2);
  });

  it("sends write when control is allowed and the server relays it", async () => {
    const container = mountMenu();
    await settle();
    const checkbox = allowControlOption(container);
    expect(checkbox.disabled).toBe(false);
    act(() => checkbox.click());
    await createLink(container);
    expect(mocks.create).toHaveBeenCalledWith("tab-1", 3_600_000, true);
    await settle(2);
  });

  it("tells mobile users that relay links work only in the foreground", async () => {
    mocks.mobile = true;
    const container = mountMenu();
    await settle();
    expect(container.textContent).toContain("On mobile, the preview link works only while the app is in the foreground");
  });

  it("does not show the foreground hint on desktop computers", async () => {
    const container = mountMenu();
    await settle();
    expect(container.textContent).not.toContain("On mobile, the preview link works only while the app is in the foreground");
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
    await flushUntil(() => container.textContent?.includes("Active previews") === true);
    const revokes = [...container.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "Revoke link");
    expect(revokes).toHaveLength(1);
    expect(mocks.active).toHaveBeenCalledWith("tab-1");

    clickButton(container, "Revoke link");
    await flushUntil(() => mocks.revokePreviewLink.mock.calls.length === 1);
    expect(mocks.revokePreviewLink).toHaveBeenCalledWith("l-1");
    await flushUntil(() => mocks.previewLinks.mock.calls.length >= 2);
  });

  it("lists device links by the tab ID and says they outlive the desktop instead of the foreground hint", async () => {
    mocks.mobile = true;
    mocks.active.mockResolvedValue({ sessionId: "tab-1", mode: "device" });
    mocks.previewLinks.mockResolvedValue({
      links: [linkOn("tab-1", "l-1", { device_id: "dev-1" }), linkOn("shell-1", "l-2")],
    });
    const container = mountMenu();
    await flushUntil(() => container.textContent?.includes("Active previews") === true);
    await flush();
    expect(container.textContent).toContain("This terminal is hosted by the device: the link keeps working after you close the desktop app");
    expect(container.textContent).not.toContain("On mobile, the preview link works only while the app is in the foreground");
    expect(container.textContent).not.toContain("When no one is at the terminal, guests can type directly");
    expect([...container.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "Revoke link")).toHaveLength(1);
    // A link found after a restart has no token here, so no URL is offered for it.
    expect(container.querySelector('input[aria-label="Preview link"]')).toBeNull();

    act(() => allowControlOption(container).click());
    expect(container.textContent).toContain("When no one is at the terminal, guests can type directly");
  });

  it("makes no device claim for a device terminal before it has a device link", async () => {
    mocks.mobile = true;
    mocks.active.mockResolvedValue({ sessionId: "tab-1", mode: "relay" });
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("tab-1", "l-1", { device_id: "dev-1", revoked_at: NOW - 1_000 })] });
    const container = mountMenu();
    await settle();
    // Neither claim holds before the create decides between device and relay.
    expect(container.textContent).not.toContain("This terminal is hosted by the device: the link keeps working after you close the desktop app");
    expect(container.textContent).not.toContain("On mobile, the preview link works only while the app is in the foreground");
  });

  it("shows the device hint for a listed device link before the backend reports device mode", async () => {
    mocks.active.mockResolvedValue({ sessionId: "tab-1", mode: "relay" });
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("tab-1", "l-1", { device_id: "dev-1" })] });
    const container = mountMenu();
    await flushUntil(() => container.textContent?.includes("Active previews") === true);
    await flush();
    expect(container.textContent).toContain("This terminal is hosted by the device: the link keeps working after you close the desktop app");
  });

  it("switches to the device hints after a device-mode create", async () => {
    mocks.active.mockResolvedValueOnce({ mode: "relay" }).mockResolvedValue({ sessionId: "tab-1", mode: "device" });
    mocks.create.mockResolvedValue({
      linkId: "l-1",
      token: "tok-d",
      url: "https://sync.example.com/share/preview/tok-d",
      sessionId: "tab-1",
      write: true,
      mode: "device",
    });
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("tab-1", "l-1", { device_id: "dev-1", permission: "read_write" })] });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    const open = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Preview link")!;
    await act(async () => {
      open.click();
      await flushUntil(() => mocks.active.mock.calls.length >= 1);
      await flush();
    });
    expect(container.textContent).not.toContain("This terminal is hosted by the device: the link keeps working after you close the desktop app");
    act(() => allowControlOption(container).click());
    await createLink(container);
    await flushUntil(
      () => container.querySelector<HTMLInputElement>('input[aria-label="Preview link"]')?.value === "https://sync.example.com/share/preview/tok-d",
    );
    expect(mocks.create).toHaveBeenCalledWith("tab-1", 3_600_000, true);
    await settle(1);
    expect(container.textContent).toContain("This terminal is hosted by the device: the link keeps working after you close the desktop app");
    await flushUntil(() => container.textContent?.includes("When no one is at the terminal, guests can type directly") === true);
  });

  it("offers copy on the link whose id the create returned, with the URL the create returned", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    try {
      mocks.previewLinks.mockResolvedValueOnce({ links: [linkOn("shell-1", "l-old")] }).mockResolvedValue({ links: [linkOn("shell-1", "l-old"), linkOn("shell-1", "l-new")] });
      const container = mountMenu();
      await settle();
      await createLink(container);
      await settle(2);
      await flushUntil(() => container.querySelector("[data-preview-link-copy]") !== null);
      expect(container.querySelector('[data-preview-link="l-old"] [data-preview-link-copy]')).toBeNull();
      await act(async () => {
        container.querySelector<HTMLButtonElement>('[data-preview-link="l-new"] [data-preview-link-copy]')!.click();
        await flush();
      });
      expect(writeText).toHaveBeenCalledWith("https://sync.example.com/share/preview/tok-1");
    } finally {
      Reflect.deleteProperty(navigator, "clipboard");
    }
  });

  it("puts the URL of a create that reused the existing link on that link, never on a link listed later", async () => {
    // The relay returns the live link for a repeated create with the same TTL and permission: the list adds nothing.
    mocks.create.mockResolvedValue({ linkId: "l-1", token: "tok-1", url: "https://sync.example.com/share/preview/tok-1", sessionId: "shell-1", write: false, mode: "relay" });
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("shell-1", "l-1")] });
    const container = mountMenu();
    await settle();
    await createLink(container);
    await settle(2);
    await flushUntil(() => container.querySelector('[data-preview-link="l-1"] [data-preview-link-copy]') !== null);

    // A link created elsewhere shows up on the next list; it gets no copy and the reused link keeps its own.
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("shell-1", "l-1"), linkOn("shell-1", "l-2")] });
    clickButton(container, "Preview link");
    clickButton(container, "Preview link");
    await settle(3);
    await flushUntil(() => container.querySelector('[data-preview-link="l-2"]') !== null);
    expect(container.querySelector('[data-preview-link="l-2"] [data-preview-link-copy]')).toBeNull();
    expect(container.querySelector('[data-preview-link="l-1"] [data-preview-link-copy]')).not.toBeNull();
  });

  it("keeps the tab's live device links listed next to a fallback relay's", async () => {
    mocks.previewLinks.mockResolvedValue({
      links: [linkOn("shell-1", "l-1"), linkOn("tab-1", "l-2", { device_id: "dev-1" }), linkOn("tab-2", "l-3", { device_id: "dev-1" })],
    });
    const container = mountMenu();
    await flushUntil(() => container.textContent?.includes("Active previews") === true);
    await flush();
    expect([...container.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "Revoke link")).toHaveLength(2);
  });

  it("lists no links when the current tab has no active relay", async () => {
    mocks.active.mockResolvedValue({});
    mocks.previewLinks.mockResolvedValue({ links: [linkOn("shell-9", "l-9")] });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    const open = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Preview link")!;
    await act(async () => {
      open.click();
      await flushUntil(() => mocks.active.mock.calls.length >= 1);
      await flush();
    });
    expect(mocks.previewLinks).not.toHaveBeenCalled();
    expect(container.textContent?.includes("Active previews")).toBe(false);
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
