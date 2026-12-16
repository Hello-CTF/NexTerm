/** @vitest-environment jsdom */
// WEB preview links: PreviewShareMenu dispatch keeps the previewApi direct connection - creation via
// createPreviewLink (sessionId is the tabId, default write:false read-only, checking "allow control"
// sends write:true, the choice resets to view only after success), the URL is assembled with previewPublicUrl, the list filters
// directly by tabId and shows read-only/controllable badges by permission, revoke goes through revokePreviewLink;
// the desktop relay entry is not touched.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, clickButton, flush, flushUntil, mountWithClient, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  createPreviewLink: vi.fn(),
  listPreviewLinks: vi.fn(),
  revokePreviewLink: vi.fn(),
  remoteCreate: vi.fn(),
  remoteActive: vi.fn(),
}));

vi.mock("../../features/sharing/previewApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../features/sharing/previewApi")>();
  return {
    ...actual,
    createPreviewLink: mocks.createPreviewLink,
    listPreviewLinks: mocks.listPreviewLinks,
    revokePreviewLink: mocks.revokePreviewLink,
  };
});
vi.mock("../../ipc/remoteApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/remoteApi")>();
  return {
    ...actual,
    remotePreviewApi: { ...actual.remotePreviewApi, create: mocks.remoteCreate, active: mocks.remoteActive },
  };
});

import { PreviewShareMenu } from "../../features/sharing/PreviewShareMenu";

const NOW = Date.now();

let mounted: MountedView | undefined;

beforeEach(() => {
  mocks.createPreviewLink.mockResolvedValue({
    id: "pl-1",
    owner_id: "u-1",
    session_id: "tab-1",
    created_at: NOW,
    expires_at: NOW + 3_600_000,
    token: "tok-web",
  });
  mocks.listPreviewLinks.mockResolvedValue({ links: [] });
  mocks.revokePreviewLink.mockResolvedValue({ ok: true });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.clearAllMocks();
});

describe("PreviewShareMenu WEB dispatch", () => {
  it("creates directly through previewApi and builds the public URL with previewPublicUrl, defaulting write to false", async () => {
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    const open = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Preview link")!;
    await act(async () => {
      open.click();
      await flush();
    });
    expect(container.querySelector('button[aria-label="Preview link validity"]')).not.toBeNull();
    clickButton(container, "Create link");
    await flushUntil(
      () => container.querySelector<HTMLInputElement>('input[aria-label="Preview link"]')?.value === `${window.location.origin}/share/preview/tok-web`,
    );
    await flushUntil(() => mocks.listPreviewLinks.mock.calls.length >= 2);
    await flush();
    expect(mocks.createPreviewLink).toHaveBeenCalledWith({ sessionId: "tab-1", ttlMs: 3_600_000, write: false });
    expect(mocks.remoteCreate).not.toHaveBeenCalled();
    // The copy hint is empty until a copy happens, and an empty hint must not leave blank space under the URL.
    const hint = container.querySelector<HTMLElement>('input[aria-label="Preview link"]')!.closest("div.rounded-md")!.querySelector("p[aria-live]")!;
    expect(hint.textContent).toBe("");
    expect(hint.className).toContain("empty:hidden");
    expect(hint.className).not.toContain("min-h-4");
  });

  it("sends write:true after checking allow control and resets the choice to view only after success", async () => {
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    const open = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Preview link")!;
    await act(async () => {
      open.click();
      await flush();
    });
    await flushUntil(() => container.querySelector('button[aria-label="Preview link validity"]') !== null);
    const checkbox = [...container.querySelectorAll<HTMLInputElement>('input[type="radio"]')].find((candidate) =>
      candidate.closest("label")?.textContent?.includes("Allow control"),
    );
    expect(checkbox).toBeDefined();
    expect(checkbox!.disabled).toBe(false);
    expect(checkbox!.checked).toBe(false);
    click(checkbox!);
    expect(checkbox!.checked).toBe(true);
    clickButton(container, "Create link");
    await flushUntil(
      () => container.querySelector<HTMLInputElement>('input[aria-label="Preview link"]')?.value === `${window.location.origin}/share/preview/tok-web`,
    );
    await flushUntil(() => mocks.listPreviewLinks.mock.calls.length >= 2);
    await flush();
    expect(mocks.createPreviewLink).toHaveBeenCalledWith({ sessionId: "tab-1", ttlMs: 3_600_000, write: true });
    expect(checkbox!.checked).toBe(false);
  });

  it("shows read-only or controllable badges for active links by permission, defaulting missing or unknown values to read-only", async () => {
    mocks.listPreviewLinks.mockResolvedValue({
      links: [
        {
          id: "l-1",
          owner_id: "u-1",
          session_id: "tab-1",
          created_at: NOW - 60_000,
          expires_at: NOW + 3_600_000,
          permission: "read_write",
        },
        { id: "l-2", owner_id: "u-1", session_id: "tab-1", created_at: NOW - 60_000, expires_at: NOW + 3_600_000 },
        {
          id: "l-3",
          owner_id: "u-1",
          session_id: "tab-1",
          created_at: NOW - 60_000,
          expires_at: NOW + 3_600_000,
          permission: "owner",
        },
      ],
    });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    const open = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Preview link")!;
    await act(async () => {
      open.click();
      await flush();
    });
    await flushUntil(() => container.textContent?.includes("Active previews") === true);
    const badges = [...container.querySelectorAll("span")].map((span) => span.textContent?.trim());
    expect(badges.filter((text) => text === "Can control")).toHaveLength(1);
    expect(badges.filter((text) => text === "View only")).toHaveLength(2);
  });

  it("asks for the permission before the create button", async () => {
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    clickButton(container, "Preview link");
    await flush();
    const radios = [...container.querySelectorAll<HTMLInputElement>('input[type="radio"]')];
    expect(radios.map((radio) => [radio.closest("label")?.textContent, radio.checked])).toEqual([
      ["View only", true],
      ["Allow control", false],
    ]);
    const create = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Create link")!;
    expect(radios[1].compareDocumentPosition(create) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("shows permission, viewers, time left and a copy button on the link it created", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    try {
      mocks.listPreviewLinks
        .mockResolvedValueOnce({ links: [] })
        .mockResolvedValue({
          links: [{ id: "pl-1", owner_id: "u-1", session_id: "tab-1", created_at: NOW, expires_at: Date.now() + 30 * 60_000 + 30_000, permission: "read" }],
        });
      mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01", viewerCount: 2 }));
      const container = mounted.container;
      clickButton(container, "Preview link");
      await flush();
      clickButton(container, "Create link");
      await flushUntil(() => container.querySelector("[data-preview-link]") !== null);
      const row = container.querySelector("[data-preview-link]")!;
      expect(row.textContent).toContain("View only");
      expect(row.querySelector("[data-preview-link-viewers]")?.textContent).toBe("2 watching");
      const expiry = row.querySelector("[data-preview-link-expiry]");
      expect(expiry?.textContent).toBe("Expires in 31 minutes");
      expect(expiry?.getAttribute("title")).toBeTruthy();
      await act(async () => {
        (row.querySelector("[data-preview-link-copy]") as HTMLButtonElement).click();
        await flush();
      });
      expect(writeText).toHaveBeenCalledWith(`${window.location.origin}/share/preview/tok-web`);
    } finally {
      Reflect.deleteProperty(navigator, "clipboard");
    }
  });

  it("shows one tab-wide viewer count when the tab has several links", async () => {
    mocks.listPreviewLinks.mockResolvedValue({
      links: [
        { id: "l-1", owner_id: "u-1", session_id: "tab-1", created_at: NOW, expires_at: NOW + 3_600_000 },
        { id: "l-2", owner_id: "u-1", session_id: "tab-1", created_at: NOW, expires_at: NOW + 3_600_000 },
      ],
    });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01", viewerCount: 3 }));
    const container = mounted.container;
    clickButton(container, "Preview link");
    await flushUntil(() => container.querySelectorAll("[data-preview-link]").length === 2);
    const counts = [...container.querySelectorAll("[data-preview-link-viewers]")];
    expect(counts.map((count) => count.textContent)).toEqual(["3 watching"]);
    expect(counts[0].closest("[data-preview-link]")).toBeNull();
  });

  it("offers no copy button for a link whose token this panel never saw", async () => {
    mocks.listPreviewLinks.mockResolvedValue({
      links: [{ id: "l-1", owner_id: "u-1", session_id: "tab-1", created_at: NOW, expires_at: NOW + 3_600_000 }],
    });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    clickButton(container, "Preview link");
    await flushUntil(() => container.querySelector("[data-preview-link]") !== null);
    expect(container.querySelector("[data-preview-link-copy]")).toBeNull();
  });

  it("asks before revoking while viewers are connected", async () => {
    mocks.listPreviewLinks.mockResolvedValue({
      links: [{ id: "l-1", owner_id: "u-1", session_id: "tab-1", created_at: NOW, expires_at: NOW + 3_600_000 }],
    });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01", viewerCount: 1 }));
    const container = mounted.container;
    clickButton(container, "Preview link");
    await flushUntil(() => container.querySelector("[data-preview-link]") !== null);
    clickButton(container, "Revoke link");
    await flush();
    expect(mocks.revokePreviewLink).not.toHaveBeenCalled();
    expect(container.textContent).toContain("Revoking disconnects anyone watching through this link.");
    clickButton(container, "Cancel");
    await flush();
    expect(container.querySelector("[data-preview-revoke-confirm]")).toBeNull();
    expect(mocks.revokePreviewLink).not.toHaveBeenCalled();

    clickButton(container, "Revoke link");
    await flush();
    await act(async () => {
      (container.querySelector("[data-preview-revoke-confirm]") as HTMLButtonElement).click();
      await flushUntil(() => mocks.revokePreviewLink.mock.calls.length === 1);
    });
    expect(mocks.revokePreviewLink).toHaveBeenCalledWith("l-1");
  });

  it("says revoking may disconnect viewers when the terminal has several links", async () => {
    mocks.listPreviewLinks.mockResolvedValue({
      links: [
        { id: "l-1", owner_id: "u-1", session_id: "tab-1", created_at: NOW, expires_at: NOW + 3_600_000 },
        { id: "l-2", owner_id: "u-1", session_id: "tab-1", created_at: NOW, expires_at: NOW + 3_600_000 },
      ],
    });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01", viewerCount: 1 }));
    const container = mounted.container;
    clickButton(container, "Preview link");
    await flushUntil(() => container.querySelectorAll("[data-preview-link]").length === 2);
    click(container.querySelector('[data-preview-link="l-1"] button:last-child')!);
    await flush();
    expect(container.textContent).toContain("Revoking may disconnect viewers.");
    expect(container.textContent).not.toContain("through this link");
    expect(mocks.revokePreviewLink).not.toHaveBeenCalled();
  });

  it("filters the list directly by tabId without querying desktop relay state", async () => {
    mocks.listPreviewLinks.mockResolvedValue({
      links: [
        { id: "l-1", owner_id: "u-1", session_id: "tab-1", created_at: NOW - 60_000, expires_at: NOW + 3_600_000 },
        { id: "l-2", owner_id: "u-1", session_id: "tab-2", created_at: NOW - 60_000, expires_at: NOW + 3_600_000 },
      ],
    });
    mounted = mountWithClient(createElement(PreviewShareMenu, { tabId: "tab-1", sessionName: "web-01" }));
    const container = mounted.container;
    const open = [...container.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Preview link")!;
    await act(async () => {
      open.click();
      await flush();
    });
    await flushUntil(() => container.textContent?.includes("Active previews") === true);
    const revokes = [...container.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "Revoke link");
    expect(revokes).toHaveLength(1);
    expect(mocks.remoteActive).not.toHaveBeenCalled();

    await act(async () => {
      revokes[0].click();
      await flushUntil(() => mocks.revokePreviewLink.mock.calls.length === 1);
      await flushUntil(() => mocks.listPreviewLinks.mock.calls.length >= 2);
      await flush();
    });
    expect(mocks.revokePreviewLink).toHaveBeenCalledWith("l-1");
  });
});
