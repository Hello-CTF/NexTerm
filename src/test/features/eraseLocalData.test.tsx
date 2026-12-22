/** @vitest-environment jsdom */
// "Sign out and erase local data": a two-step confirmation, then the backend schedules the erase, the webview storage
// is cleared and a desktop app restarts, while a mobile app erases in place and loads the page that asks to reopen it;
// a failed server sign-out and skipped steps are shown.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, flush, mount, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    prepare: vi.fn(),
    restart: vi.fn(),
    reload: vi.fn(),
    ask: vi.fn(),
    promptText: vi.fn(),
    messageBox: vi.fn(),
    mobile: vi.fn(() => false),
  };
});

vi.mock("../../ipc/localEraseApi", () => ({ localEraseApi: { prepare: mocks.prepare, restart: mocks.restart, reload: mocks.reload } }));
vi.mock("../../ui/dialogs", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/dialogs")>()),
  ask: mocks.ask,
  promptText: mocks.promptText,
  messageBox: mocks.messageBox,
}));
vi.mock("../../app/platform", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../app/platform")>()),
  isMobile: mocks.mobile,
}));

import { EraseLocalDataCard } from "../../features/settings/EraseLocalDataCard";
import { APP_INDEXED_DATABASES, eraseWebviewStorage } from "../../features/settings/eraseWebviewStorage";

let mounted: MountedView | undefined;

function eraseButton(): HTMLButtonElement {
  const button = document.querySelector<HTMLButtonElement>('[data-testid="erase-local-data"]');
  if (!button) throw new Error("erase button not found");
  return button;
}

function seedStorage() {
  localStorage.setItem("nexterm.layout.v1", "{}");
  localStorage.setItem("nexterm:fleet-health:v1:p", "{}");
  localStorage.setItem("device-mode", "phone");
  sessionStorage.setItem("nexterm.session", "1");
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.mobile.mockReturnValue(false);
  localStorage.clear();
  sessionStorage.clear();
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
});

describe("EraseLocalDataCard", () => {
  it("does nothing when the warning is dismissed", async () => {
    mocks.ask.mockResolvedValue(false);
    seedStorage();
    mounted = mount(createElement(EraseLocalDataCard));
    click(eraseButton());
    await flush();
    expect(mocks.promptText).not.toHaveBeenCalled();
    expect(mocks.prepare).not.toHaveBeenCalled();
    expect(localStorage.getItem("nexterm.layout.v1")).toBe("{}");
  });

  it("refuses a confirmation word that does not match", async () => {
    mocks.ask.mockResolvedValue(true);
    mocks.promptText.mockResolvedValue("erase please");
    seedStorage();
    mounted = mount(createElement(EraseLocalDataCard));
    click(eraseButton());
    await flush();
    expect(mocks.prepare).not.toHaveBeenCalled();
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("nothing was erased");
    expect(localStorage.length).toBe(3);
  });

  it("schedules the erase, clears the webview storage, reports a failed server sign-out and restarts", async () => {
    mocks.ask.mockResolvedValue(true);
    mocks.promptText.mockResolvedValue(" ERASE ");
    seedStorage();
    let storageAtPrepare = -1;
    mocks.prepare.mockImplementation(async () => {
      storageAtPrepare = localStorage.length;
      return { remoteSignOut: "failed", remoteError: "server unreachable", skipped: ["Local persistent terminals could not be ended: busy"], canRestart: true };
    });
    // The interface may save state again while the notes are open.
    mocks.messageBox.mockImplementation(async () => localStorage.setItem("nexterm.layout.v1", "{}"));
    mocks.restart.mockResolvedValue({});
    mounted = mount(createElement(EraseLocalDataCard));
    click(eraseButton());
    await flush();
    await flush();

    expect(storageAtPrepare).toBe(3);
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);
    const notice = String(mocks.messageBox.mock.calls[0]?.[0]);
    expect(notice).toContain("server unreachable");
    expect(notice).toContain("Local persistent terminals could not be ended: busy");
    expect(mocks.restart).toHaveBeenCalledTimes(1);
    expect(mocks.messageBox.mock.invocationCallOrder[0]).toBeLessThan(mocks.restart.mock.invocationCallOrder[0]);
  });

  it("keeps the webview storage when the backend refuses", async () => {
    mocks.ask.mockResolvedValue(true);
    mocks.promptText.mockResolvedValue("ERASE");
    seedStorage();
    mocks.prepare.mockRejectedValue({ code: "forbidden", message: "Erasing local data is only available to the person using this device" });
    mounted = mount(createElement(EraseLocalDataCard));
    click(eraseButton());
    await flush();
    await flush();
    expect(localStorage.getItem("nexterm.layout.v1")).toBe("{}");
    expect(mocks.restart).not.toHaveBeenCalled();
    expect(document.querySelector('[role="alert"]')).not.toBeNull();
  });

  it("asks for a manual restart when the build cannot relaunch itself", async () => {
    mocks.ask.mockResolvedValue(true);
    mocks.promptText.mockResolvedValue("ERASE");
    mocks.prepare.mockResolvedValue({ remoteSignOut: "revoked", canRestart: false });
    mocks.messageBox.mockResolvedValue(undefined);
    mounted = mount(createElement(EraseLocalDataCard));
    click(eraseButton());
    await flush();
    await flush();
    expect(String(mocks.messageBox.mock.calls[0]?.[0])).toContain("Close and reopen NexTerm");
    expect(mocks.restart).not.toHaveBeenCalled();
  });

  describe.each([
    ["Android", "Mozilla/5.0 (Linux; Android 16; Pixel 9) AppleWebKit/537.36 Chrome/140.0 Mobile", "public Downloads folder are kept", "NexTerm then closes"],
    ["iPhone", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15", "Files app are kept", "close NexTerm and open it again"],
    ["iPad", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15", "Files app are kept", "close NexTerm and open it again"],
  ])("on %s", (_name, userAgent, kept, ending) => {
    beforeEach(() => {
      mocks.mobile.mockReturnValue(true);
      vi.spyOn(navigator, "userAgent", "get").mockReturnValue(userAgent);
      mocks.ask.mockResolvedValue(true);
      mocks.promptText.mockResolvedValue("ERASE");
      seedStorage();
    });
    afterEach(() => vi.restoreAllMocks());

    it("erases in place and then loads the page that asks to reopen the app", async () => {
      mocks.prepare.mockResolvedValue({ remoteSignOut: "failed", remoteError: "server unreachable", canRestart: true });
      mocks.messageBox.mockResolvedValue(undefined);
      mocks.restart.mockResolvedValue({});
      mounted = mount(createElement(EraseLocalDataCard));
      click(eraseButton());
      await flush();
      await flush();
      const warning = String(mocks.ask.mock.calls[0]?.[0]);
      expect(warning).toContain(kept);
      expect(warning).toContain(ending);
      expect(warning).not.toContain("restarts");
      expect(String(mocks.messageBox.mock.calls[0]?.[0])).toContain("server unreachable");
      expect(localStorage.length).toBe(0);
      expect(mocks.restart).toHaveBeenCalledExactlyOnceWith({
        lang: "en",
        title: "This device's data was erased",
        body: expect.stringContaining("open it again"),
        incomplete: expect.stringContaining("could not be deleted yet"),
      });
      expect(mocks.reload).toHaveBeenCalledTimes(1);
      expect(mocks.restart.mock.invocationCallOrder[0]).toBeLessThan(mocks.reload.mock.invocationCallOrder[0]);
    });

    it("says how to finish when the erase did not complete", async () => {
      mocks.prepare.mockResolvedValue({ remoteSignOut: "none", canRestart: true });
      mocks.restart.mockRejectedValue({ code: "internal", message: "bridge lost" });
      mounted = mount(createElement(EraseLocalDataCard));
      click(eraseButton());
      await flush();
      await flush();
      expect(document.querySelector('[role="alert"]')?.textContent).toContain("Close and reopen NexTerm");
      expect(mocks.reload).not.toHaveBeenCalled();
    });

    it("changes nothing when the word does not match", async () => {
      mocks.promptText.mockResolvedValue("no");
      mounted = mount(createElement(EraseLocalDataCard));
      click(eraseButton());
      await flush();
      expect(mocks.prepare).not.toHaveBeenCalled();
      expect(localStorage.length).toBe(3);
    });
  });
});

describe("eraseWebviewStorage", () => {
  it("deletes the listed and the known IndexedDB databases", async () => {
    const deleted: string[] = [];
    vi.stubGlobal("indexedDB", {
      databases: vi.fn(async () => [{ name: "other-db", version: 1 }]),
      deleteDatabase: vi.fn((name: string) => {
        deleted.push(name);
        const request: { onsuccess?: () => void; onerror?: () => void; onblocked?: () => void } = {};
        queueMicrotask(() => request.onsuccess?.());
        return request;
      }),
    });
    seedStorage();
    expect(await eraseWebviewStorage()).toEqual([]);
    expect(deleted.sort()).toEqual([...APP_INDEXED_DATABASES, "other-db"].sort());
    expect(localStorage.length).toBe(0);
  });

  it("reports a database that could not be deleted", async () => {
    vi.stubGlobal("indexedDB", {
      deleteDatabase: vi.fn(() => {
        const request: { onerror?: () => void } = {};
        queueMicrotask(() => request.onerror?.());
        return request;
      }),
    });
    expect(await eraseWebviewStorage()).toEqual(APP_INDEXED_DATABASES.map((name) => `IndexedDB ${name}`));
  });
});
