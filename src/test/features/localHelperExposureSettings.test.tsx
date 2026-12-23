/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Profiler, act, createElement } from "react";

const mocks = vi.hoisted(() => {
  // The setting exists only in the desktop app, where the login state comes from the shared desktop sync store.
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    ask: vi.fn(),
    getExposure: vi.fn(),
    setExposure: vi.fn(),
    syncStatus: vi.fn(),
  };
});
vi.mock("../../ipc/env", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/env")>()),
  DESKTOP: true,
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask, askChoiceRemember: vi.fn() }));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), {
    localHelperApi: { getExposure: mocks.getExposure, setExposure: mocks.setExposure },
    syncApi: { status: mocks.syncStatus },
  });
});

import { LocalHelperExposureSettings } from "../../features/settings/LocalHelperExposureSettings";
import { useUi } from "../../app/store";
import { resetDesktopSyncAccessForTest } from "../../features/auth/syncStatusAccess";
import { flush, mount } from "./reactTestUtils";
import { SETTINGS_SECTIONS, searchSettings } from "../../features/settings/settingsIndex";

function searchFindsExposure(): boolean {
  return searchSettings("Expose local terminals", SETTINGS_SECTIONS).some(
    (result) => result.kind === "item" && result.itemId === "local-helper-exposure",
  );
}

function checkbox(container: HTMLElement): HTMLInputElement | null {
  return container.querySelector<HTMLInputElement>('input[aria-label="Expose local terminals to server accounts"]');
}

beforeEach(() => {
  vi.resetAllMocks();
  resetDesktopSyncAccessForTest();
  mocks.syncStatus.mockResolvedValue({ loggedIn: true });
  useUi.setState({ toasts: [] });
});

describe("local terminal exposure setting", () => {
  it("renders nothing where exposure is unsupported", async () => {
    mocks.getExposure.mockResolvedValue({ enabled: false, state: "unavailable", reason: "This environment cannot expose the local terminal to the server" });
    const view = mount(createElement(LocalHelperExposureSettings));
    try {
      await flush();
      expect(mocks.getExposure).toHaveBeenCalled();
      expect(checkbox(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  it("stays out of the way while no account is logged in, unless exposure is still on", async () => {
    mocks.syncStatus.mockResolvedValue({ loggedIn: false });
    mocks.getExposure.mockResolvedValue({ enabled: false, state: "off" });
    const off = mount(createElement(LocalHelperExposureSettings));
    try {
      await flush();
      expect(checkbox(off.container)).toBeNull();
      // Settings search and the jump palette must not link to a setting that is not shown.
      expect(searchFindsExposure()).toBe(false);
    } finally {
      off.unmount();
    }
    mocks.getExposure.mockResolvedValue({ enabled: true, state: "unavailable", reason: "Not signed in to a server account; the local terminal is not exposed" });
    const on = mount(createElement(LocalHelperExposureSettings));
    try {
      await flush();
      expect(checkbox(on.container)?.checked).toBe(true);
      expect(searchFindsExposure()).toBe(true);
      expect(on.container.textContent).toContain("Not signed in to a server account");
    } finally {
      on.unmount();
    }
  });

  it("turns exposure on only after the user confirms", async () => {
    mocks.getExposure.mockResolvedValue({ enabled: false, state: "off" });
    mocks.setExposure.mockResolvedValue({ enabled: true, state: "connecting", deviceId: "desk-1" });
    mocks.ask.mockResolvedValueOnce(false).mockResolvedValueOnce(true);
    const view = mount(createElement(LocalHelperExposureSettings));
    try {
      await flush();
      expect(checkbox(view.container)).not.toBeNull();
      expect(checkbox(view.container)?.checked).toBe(false);

      await act(async () => checkbox(view.container)!.click());
      await flush();
      expect(mocks.setExposure).not.toHaveBeenCalled();
      // The confirmation states what is handed over and what turning it off does not undo.
      const confirmation = String(mocks.ask.mock.calls[0][0]);
      for (const part of ["arbitrary commands", "administrators", "AI assistant", "batch runs", "only means the sharing feature is unavailable", "Background sessions", "locking the credential vault does not stop exposure", "reports"]) {
        expect(confirmation).toContain(part);
      }

      await act(async () => checkbox(view.container)!.click());
      await flush();
      expect(mocks.setExposure).toHaveBeenCalledWith(true);
      expect(checkbox(view.container)?.checked).toBe(true);
      expect(view.container.querySelector("[data-local-helper-exposure]")?.getAttribute("data-local-helper-exposure")).toBe("connecting");
    } finally {
      view.unmount();
    }
  });

  it("turns exposure off without asking and shows why it stopped", async () => {
    mocks.getExposure.mockResolvedValue({ enabled: true, state: "online", deviceId: "desk-1" });
    mocks.setExposure.mockResolvedValue({ enabled: false, state: "revoked", reason: "服务端已撤销此设备" });
    const view = mount(createElement(LocalHelperExposureSettings));
    try {
      await flush();
      expect(checkbox(view.container)?.checked).toBe(true);
      await act(async () => checkbox(view.container)!.click());
      await flush();
      expect(mocks.ask).not.toHaveBeenCalled();
      expect(mocks.setExposure).toHaveBeenCalledWith(false);
      expect(view.container.textContent).toContain("服务端已撤销此设备");
    } finally {
      view.unmount();
    }
  });

  it("reports a refused change and keeps the backend's status", async () => {
    mocks.getExposure.mockResolvedValue({ enabled: false, state: "off" });
    mocks.setExposure.mockRejectedValue(new Error("Sign in to a server account in the sync settings first"));
    mocks.ask.mockResolvedValue(true);
    const view = mount(createElement(LocalHelperExposureSettings));
    try {
      await flush();
      expect(checkbox(view.container)).not.toBeNull();
      await act(async () => checkbox(view.container)!.click());
      await flush();
      expect(checkbox(view.container)?.checked).toBe(false);
      expect(useUi.getState().toasts.some((toast) => toast.text.includes("Sign in to a server account in the sync settings first"))).toBe(true);
    } finally {
      view.unmount();
    }
  });
});

describe("local terminal exposure polling", () => {
  let renders = 0;
  const setting = (visible: boolean) =>
    createElement(Profiler, { id: "exposure", onRender: () => { renders += 1; } }, createElement(LocalHelperExposureSettings, { visible }));
  const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });

  beforeEach(() => { vi.useFakeTimers(); });
  afterEach(() => { vi.useRealTimers(); });

  it("reads once while hidden, for settings search, and polls only while shown", async () => {
    mocks.getExposure.mockResolvedValue({ enabled: true, state: "online" });
    const view = mount(setting(false));
    try {
      await wait(0);
      expect(searchFindsExposure()).toBe(true);
      await wait(20_000);
      expect(mocks.getExposure).toHaveBeenCalledTimes(1);

      act(() => view.root.render(setting(true)));
      await wait(0);
      expect(mocks.getExposure).toHaveBeenCalledTimes(2);
      await wait(10_000);
      expect(mocks.getExposure).toHaveBeenCalledTimes(4);

      act(() => view.root.render(setting(false)));
      await wait(20_000);
      expect(mocks.getExposure).toHaveBeenCalledTimes(4);
    } finally {
      view.unmount();
    }
  });

  it("renders only when the status changed", async () => {
    mocks.getExposure.mockImplementation(async () => ({ enabled: true, state: "connecting" }));
    const view = mount(setting(true));
    try {
      await wait(5000);
      const settled = renders;
      await wait(15_000);
      expect(renders).toBe(settled);
      mocks.getExposure.mockImplementation(async () => ({ enabled: true, state: "connecting", reason: "The server refused" }));
      await wait(5000);
      expect(view.container.textContent).toContain("The server refused");
    } finally {
      view.unmount();
    }
  });

  it.each([
    ["exposure is unsupported", () => mocks.getExposure.mockResolvedValue({ enabled: false, state: "unavailable" })],
    ["the status cannot be read", () => mocks.getExposure.mockRejectedValue(new Error("unsupported"))],
  ])("stops for good where %s", async (_case, answer) => {
    answer();
    const view = mount(setting(true));
    try {
      await wait(20_000);
      act(() => view.root.render(setting(false)));
      act(() => view.root.render(setting(true)));
      await wait(20_000);
      expect(mocks.getExposure).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  });
});
