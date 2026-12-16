/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, flush, mountWithClient, waitForRendered, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    getPermission: vi.fn(),
    vaultStatus: vi.fn(),
    trayGet: vi.fn(),
    traySet: vi.fn(),
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    aiApi: { getPermission: mocks.getPermission, setPermission: vi.fn(), testProvider: vi.fn() },
    vaultApi: {
      status: mocks.vaultStatus,
      initDpapi: vi.fn(),
      initMaster: vi.fn(),
      unlock: vi.fn(),
      changePassword: vi.fn(),
      setAutoLock: vi.fn(),
    },
    desktopTrayApi: { get: mocks.trayGet, set: mocks.traySet },
    assetApi: { auditQuery: vi.fn().mockResolvedValue([]) },
  };
});
vi.mock("../../ui/dialogs", () => ({ ask: vi.fn(), promptText: vi.fn() }));
vi.mock("../../features/settings/MemoryCard", () => ({ MemoryCard: () => null }));
vi.mock("../../features/settings/KnownHostsCard", () => ({ KnownHostsCard: () => null }));
vi.mock("../../features/settings/SyncCard", () => ({ SyncCard: () => null }));
vi.mock("../../features/ai/ModelPanel", () => ({ ModelManager: () => null }));

import { SettingsView } from "../../features/settings/SettingsView";
import { setWindowsPlatform } from "../../app/platform";
import { getTerminalPrefs, registerAccountPreferenceStore } from "../../app/preferences";
import { useUi } from "../../app/store";

let mounted: MountedView | undefined;

function openTerminalAdvanced(): void {
  const toggle = document.querySelector<HTMLButtonElement>('button[data-advanced-toggle="terminal-advanced"]');
  if (!toggle) throw new Error("terminal advanced toggle not found");
  if (toggle.getAttribute("aria-expanded") === "false") click(toggle);
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  registerAccountPreferenceStore(null);
  setWindowsPlatform(true);
  mocks.getPermission.mockResolvedValue({ mode: "read_write", dangerRules: [] });
  mocks.vaultStatus.mockResolvedValue({ initialized: true, mode: "dpapi", unlocked: true, autoLockMinutes: 0 });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  setWindowsPlatform(false);
  registerAccountPreferenceStore(null);
});

describe("web tray settings platform gate", () => {
  it("does not render or invoke desktop-only tray commands", async () => {
    mounted = mountWithClient(createElement(SettingsView));
    await flush();
    await flush();

    expect(mounted.container.textContent).not.toContain("Minimize to tray when closing the window");
    expect(mocks.trayGet).not.toHaveBeenCalled();
    expect(mocks.traySet).not.toHaveBeenCalled();
  });
});

describe("default terminal mode settings", () => {
  it("saves the selected default and renders the effective account value", async () => {
    const put = vi.fn().mockResolvedValue(undefined);
    registerAccountPreferenceStore({ getView: async () => ({ defaults: {}, overrides: { "terminal.defaultMode": "durable" } }), putOverrides: put, deleteOverrides: async () => {} });
    mounted = mountWithClient(createElement(SettingsView));
    await flush();
    const group = mounted.container.querySelector('[aria-label="Default terminal mode"]');
    const regular = [...(group?.querySelectorAll("button") ?? [])].find((button) => button.textContent === "Temporary terminal");
    if (!regular) throw new Error("Regular terminal option not found");
    click(regular);
    await waitForRendered(() => expect(regular.getAttribute("aria-pressed")).toBe("true"));

    expect(put).toHaveBeenCalledWith({ "terminal.defaultMode": "regular" });
    expect(getTerminalPrefs().defaultMode).toBe("regular");
  });

  it("reports a failed save and keeps the previous mode selected", async () => {
    const toast = vi.fn();
    useUi.setState({ pushToast: toast });
    registerAccountPreferenceStore({ getView: async () => ({ defaults: {}, overrides: { "terminal.defaultMode": "durable" } }), putOverrides: async () => { throw new Error("Save failed"); }, deleteOverrides: async () => {} });
    mounted = mountWithClient(createElement(SettingsView));
    await flush();
    const group = mounted.container.querySelector('[aria-label="Default terminal mode"]');
    const regular = [...(group?.querySelectorAll("button") ?? [])].find((button) => button.textContent === "Temporary terminal");
    if (!regular) throw new Error("Regular terminal option not found");
    click(regular);
    await waitForRendered(() => expect(toast).toHaveBeenCalledWith("error", "Failed to save the default terminal mode: Save failed"));

    expect(regular.getAttribute("aria-pressed")).toBe("false");
    expect(getTerminalPrefs().defaultMode).toBe("durable");
  });
});

describe("terminal GPU acceleration settings", () => {
  it("saves the selected mode to the account and updates the hint", async () => {
    const put = vi.fn().mockResolvedValue(undefined);
    registerAccountPreferenceStore({ getView: async () => ({ defaults: {}, overrides: {} }), putOverrides: put, deleteOverrides: async () => {} });
    mounted = mountWithClient(createElement(SettingsView));
    await flush();
    openTerminalAdvanced();
    const group = mounted.container.querySelector('[aria-label="Terminal GPU acceleration"]');
    const buttons = [...(group?.querySelectorAll("button") ?? [])];
    expect(buttons.find((button) => button.textContent === "Auto")?.getAttribute("aria-pressed")).toBe("true");
    const off = buttons.find((button) => button.textContent === "Close");
    if (!off) throw new Error("GPU off option not found");
    click(off);
    await waitForRendered(() => expect(off.getAttribute("aria-pressed")).toBe("true"));

    expect(put).toHaveBeenCalledWith({ "terminal.gpuAcceleration": "off" });
    expect(getTerminalPrefs().gpuAcceleration).toBe("off");
    expect(mounted.container.textContent).toContain("Always use compatibility rendering");
  });
});

describe("terminal link activation settings", () => {
  it("defaults to modifier-click and saves plain click to the account", async () => {
    const put = vi.fn().mockResolvedValue(undefined);
    registerAccountPreferenceStore({ getView: async () => ({ defaults: {}, overrides: {} }), putOverrides: put, deleteOverrides: async () => {} });
    mounted = mountWithClient(createElement(SettingsView));
    await flush();
    expect(mounted.container.querySelector('[aria-label="How links open"]')).toBeNull();
    openTerminalAdvanced();
    const group = mounted.container.querySelector('[aria-label="How links open"]');
    const buttons = [...(group?.querySelectorAll("button") ?? [])];
    expect(buttons.find((button) => button.textContent === "Ctrl/Cmd+click")?.getAttribute("aria-pressed")).toBe("true");
    const plain = buttons.find((button) => button.textContent === "Click");
    if (!plain) throw new Error("plain click option not found");
    click(plain);
    await waitForRendered(() => expect(plain.getAttribute("aria-pressed")).toBe("true"));

    expect(put).toHaveBeenCalledWith({ "terminal.linkActivation": "click" });
    expect(getTerminalPrefs().linkActivation).toBe("click");
  });
});

describe("multi-line paste confirmation setting", () => {
  it("shows the account mode and saves the chosen mode to the account", async () => {
    const put = vi.fn().mockResolvedValue(undefined);
    registerAccountPreferenceStore({
      getView: async () => ({ defaults: {}, overrides: { "terminal.confirmMultilinePaste": "never" } }),
      putOverrides: put,
      deleteOverrides: async () => {},
    });
    mounted = mountWithClient(createElement(SettingsView));
    await flush();
    const label = mounted.container.querySelector<HTMLLabelElement>('label[data-setting="terminal-confirm-multiline-paste"]');
    const select = label ? mounted.container.querySelector<HTMLButtonElement>(`#${CSS.escape(label.htmlFor)}`) : null;
    if (!select) throw new Error("multi-line paste select not found");
    await waitForRendered(() => expect(select.textContent).toContain("Never confirm"));
    click(select);
    expect([...mounted.container.querySelectorAll('[role="option"]')].map((option) => option.textContent)).toEqual([
      "Confirm when the program has not enabled bracketed paste",
      "Confirm every time",
      "Never confirm",
    ]);

    click(mounted.container.querySelector('[role="option"]')!);
    await waitForRendered(() => expect(select.textContent).toContain("Confirm when the program has not enabled bracketed paste"));
    expect(put).toHaveBeenCalledWith({ "terminal.confirmMultilinePaste": "unbracketed" });
    expect(getTerminalPrefs().confirmMultilinePaste).toBe("unbracketed");
  });
});

describe("durable terminal history limit", () => {
  it("is shown under the terminal advanced settings once an account is signed in", async () => {
    registerAccountPreferenceStore({ getView: async () => ({ defaults: {}, overrides: {} }), putOverrides: vi.fn().mockResolvedValue(undefined), deleteOverrides: async () => {} });
    mounted = mountWithClient(createElement(SettingsView));
    await flush();
    openTerminalAdvanced();
    await waitForRendered(() =>
      expect(mounted!.container.querySelector('button[aria-label="Persistent terminal history limit"][aria-haspopup="listbox"]')).not.toBeNull(),
    );
  });
});
