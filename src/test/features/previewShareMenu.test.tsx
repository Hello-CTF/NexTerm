/** @vitest-environment jsdom */
// PreviewShareMenu creation entry: create a preview link, show and copy the public URL on the spot, list in-progress
// previews and revoke them. Read-only by default (stated in the description copy); the token appears only once, in the creation response.
import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { mount, flush, clickButton, type MountedView } from "./reactTestUtils";
import { PreviewShareMenu } from "../../features/sharing/PreviewShareMenu";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return { fetch: vi.fn() };
});

const TAB_ID = "tab-42";

function respond(payload: unknown, status = 200) {
  return { ok: status >= 200 && status < 300, status, text: async () => JSON.stringify(payload) };
}

function queueResponses(...payloads: unknown[]): Array<Record<string, unknown>> {
  const bodies: Array<Record<string, unknown>> = [];
  let index = 0;
  mocks.fetch.mockImplementation(async (_url: string, init: RequestInit) => {
    if (init.body) bodies.push(JSON.parse(String(init.body)) as Record<string, unknown>);
    const payload = payloads[Math.min(index, payloads.length - 1)];
    index += 1;
    return respond(payload);
  });
  return bodies;
}

import { setCsrfToken } from "../../ipc/authApi";

function urlField(view: MountedView): HTMLInputElement | null {
  return view.container.querySelector<HTMLInputElement>('input[aria-label="Preview link"]');
}

let mounted: MountedView | undefined;

async function mountMenu(): Promise<MountedView> {
  const view = mount(createElement(PreviewShareMenu, { tabId: TAB_ID, sessionName: "prod" }));
  mounted = view;
  await flush();
  clickButton(view.container, "Preview link");
  await flush();
  return view;
}

beforeEach(() => {
  vi.clearAllMocks();
  setCsrfToken("csrf-1", "tag-1");
  vi.stubGlobal("fetch", mocks.fetch);
});

afterEach(() => {
  if (mounted?.container.isConnected) mounted.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
});

describe("PreviewShareMenu", () => {
  it("creates a preview link and shows the public URL once", async () => {
    const bodies = queueResponses(
      { links: [] },
      { id: "lnk-1", session_id: TAB_ID, token: "one-shot-token", created_at: 1, expires_at: Date.now() + 3_600_000 },
      { links: [] },
    );
    const view = await mountMenu();
    expect(view.container.textContent).toContain("Read-only by default");
    expect(view.container.textContent).toContain("viewers cannot type");
    clickButton(view.container, "Create link");
    await flush();
    expect(bodies[0]).toMatchObject({ session_id: TAB_ID });
    expect(urlField(view)?.value).toBe(`${window.location.origin}/share/preview/one-shot-token`);
    expect(urlField(view)?.readOnly).toBe(true);
  });

  it("lists active previews for the tab and revokes them", async () => {
    queueResponses(
      {
        links: [
          { id: "lnk-1", session_id: TAB_ID, created_at: 1, expires_at: Date.now() + 3_600_000 },
          { id: "lnk-2", session_id: "other-tab", created_at: 1, expires_at: Date.now() + 3_600_000 },
          { id: "lnk-3", session_id: TAB_ID, created_at: 1, expires_at: Date.now() - 1000 },
        ],
      },
      { ok: true },
      { links: [] },
    );
    const view = await mountMenu();
    await flush();
    expect(view.container.textContent).toContain("Active previews");
    expect(view.container.textContent).not.toContain("one-shot-token");
    const revokeCallsBefore = mocks.fetch.mock.calls.filter((call) => String(call[0]).includes("/revoke")).length;
    clickButton(view.container, "Revoke link");
    await flush();
    const revokeCalls = mocks.fetch.mock.calls.filter((call) => String(call[0]).includes("/revoke"));
    expect(revokeCalls.length).toBe(revokeCallsBefore + 1);
    expect(String(revokeCalls[0]?.[0])).toContain("/share/previews/lnk-1/revoke");
  });

  it("closes on outside pointer down but not on inside pointer down", async () => {
    queueResponses({ links: [] });
    const view = await mountMenu();
    const select = view.container.querySelector('button[aria-label="Preview link validity"]');
    expect(select).not.toBeNull();
    act(() => {
      select?.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
    });
    expect(view.container.textContent).toContain("Create link");
    act(() => {
      document.body.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
    });
    expect(view.container.textContent).not.toContain("Create link");
    view.unmount();
  });

  it("surfaces create errors inline", async () => {
    mocks.fetch
      .mockImplementationOnce(async () => respond({ links: [] }))
      .mockImplementationOnce(async () => respond({ ok: false, error: { code: "forbidden", message: "terminal does not belong to this user" } }, 403));
    const view = await mountMenu();
    clickButton(view.container, "Create link");
    await flush();
    expect(view.container.textContent).toContain("terminal does not belong to this user");
    expect(urlField(view)).toBeNull();
  });

  it("exposes the panel as a dialog and reflects it on the trigger", async () => {
    queueResponses({ links: [] });
    const view = await mountMenu();
    const trigger = view.container.querySelector<HTMLButtonElement>("button[title='Create preview link']")!;
    expect(trigger.getAttribute("aria-haspopup")).toBe("dialog");
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    const dialog = view.container.querySelector('[role="dialog"]');
    expect(dialog?.getAttribute("aria-label")).toBe("Create preview link");
    expect(trigger.getAttribute("aria-controls")).toBe(dialog?.id);
    clickButton(view.container, "Preview link");
    await flush();
    expect(view.container.querySelector('[role="dialog"]')).toBeNull();
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    view.unmount();
  });

  it("shows the full session name as a tooltip in the intro", async () => {
    queueResponses({ links: [] });
    const longName = "a-very-long-session-name-that-would-not-fit-in-the-panel";
    const view = mount(createElement(PreviewShareMenu, { tabId: TAB_ID, sessionName: longName }));
    await flush();
    clickButton(view.container, "Preview link");
    await flush();
    const name = view.container.querySelector(`[role="dialog"] [title="${longName}"]`);
    expect(name?.textContent).toBe(longName);
    view.unmount();
  });

  it("closes on Escape, but an Escape that closes the TTL list leaves the panel open", async () => {
    queueResponses({ links: [] });
    const view = await mountMenu();
    const select = view.container.querySelector<HTMLButtonElement>('button[aria-label="Preview link validity"]')!;
    act(() => {
      select.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    });
    expect(select.getAttribute("aria-expanded")).toBe("true");
    act(() => {
      select.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(select.getAttribute("aria-expanded")).toBe("false");
    expect(view.container.querySelector('[role="dialog"]')).not.toBeNull();
    act(() => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(view.container.querySelector('[role="dialog"]')).toBeNull();
    view.unmount();
  });

  it("announces the copy result in a live region beside the copy button", async () => {
    queueResponses(
      { links: [] },
      { id: "lnk-1", session_id: TAB_ID, token: "copy-token", created_at: 1, expires_at: Date.now() + 3_600_000 },
      { links: [] },
    );
    const writeText = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    const view = await mountMenu();
    clickButton(view.container, "Create link");
    await flush();
    const copyButton = clickButton(view.container, "Copy link");
    await flush();
    expect(writeText).toHaveBeenCalledWith(`${window.location.origin}/share/preview/copy-token`);
    const live = copyButton.closest("div")?.parentElement?.querySelector('[aria-live="polite"]');
    expect(live?.textContent).toBe("Link copied");
    view.unmount();
    Reflect.deleteProperty(navigator, "clipboard");
  });
});
