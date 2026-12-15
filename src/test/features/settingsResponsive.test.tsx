/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, clickButton, flush, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    getPermission: vi.fn(),
    setPermission: vi.fn(),
    testProvider: vi.fn(),
    vaultStatus: vi.fn(),
    auditQuery: vi.fn(),
    ask: vi.fn(),
    promptText: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    aiApi: {
      getPermission: mocks.getPermission,
      setPermission: mocks.setPermission,
      testProvider: mocks.testProvider,
    },
    vaultApi: {
      status: mocks.vaultStatus,
      initDpapi: vi.fn(),
      initMaster: vi.fn(),
      changePassword: vi.fn(),
    },
    assetApi: {
      auditQuery: mocks.auditQuery,
    },
  };
});
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask, promptText: mocks.promptText }));
vi.mock("../../features/settings/MemoryCard", () => ({ MemoryCard: () => null }));
vi.mock("../../features/settings/KnownHostsCard", () => ({ KnownHostsCard: () => null }));
vi.mock("../../features/settings/SyncCard", () => ({ SyncCard: () => null }));
vi.mock("../../features/ai/ModelPanel", () => ({ ModelManager: () => null }));

import { SettingsView } from "../../features/settings/SettingsView";
import { AuditView } from "../../features/settings/AuditView";
import { useUi } from "../../app/store";
import { KEYBINDING_ACTIONS } from "../../app/keybindings";
import { UI_FONT_PRESETS, getInputPrefs, setSelectionAutoCopy } from "../../app/preferences";
import { setWindowsPlatform } from "../../app/platform";

const PERMISSIONS = { mode: "read_write" as const, dangerRules: ["kubectl delete"] };
const VAULT = { initialized: true, mode: "dpapi" as const, unlocked: true, autoLockMinutes: 0 };

function keyDown(target: EventTarget, key: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
  act(() => {
    target.dispatchEvent(event);
  });
  return event;
}

let mounted: MountedView | undefined;

function withClient(node: React.ReactElement): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  useUi.setState({ pushToast: mocks.toast });
  mocks.getPermission.mockResolvedValue(PERMISSIONS);
  mocks.vaultStatus.mockResolvedValue(VAULT);
  mocks.auditQuery.mockResolvedValue([]);
  mocks.testProvider.mockResolvedValue({ modelsOk: true, chatOk: true });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("SettingsView responsive structure", () => {
  it("keeps horizontal chips on narrow screens and uses a left TOC with independently scrolling content on wide screens", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const nav = mounted.container.querySelector<HTMLElement>('nav[aria-label="Settings sections"]');
    expect(nav).toBeTruthy();
    const chips = nav!.querySelector<HTMLElement>('[data-testid="settings-nav-chips"]');
    expect(chips?.className).toContain("md:hidden");
    const toc = nav!.querySelector<HTMLElement>('[data-testid="settings-nav-toc"]');
    expect(toc?.className).toContain("hidden");
    expect(toc?.className).toContain("md:flex");
    expect(nav!.className).not.toContain("md:border-r");
    expect(nav!.className).not.toContain("bg-[var(--nx-bg-pane)]");
    const root = mounted.container.firstElementChild as HTMLElement;
    expect(root.className).toContain("nx-pane");
    expect(root.className).not.toContain("overflow-y-auto");
    const scroller = mounted.container.querySelector<HTMLElement>("div.overflow-y-auto");
    expect(scroller).toBeTruthy();
    expect(scroller!.querySelector("#settings-vault")).not.toBeNull();
    expect(scroller!.querySelector("#settings-shortcuts")).not.toBeNull();
  });

  it("uses one shortcuts column on narrow screens and two when the card is 640px wide or more", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const grid = [...mounted.container.querySelectorAll("div")].find(
      (d) => d.className.includes("grid-cols") && d.querySelector(".nx-kbd"),
    );
    expect(grid).toBeTruthy();
    expect(grid!.className).toContain("grid-cols-1");
    expect(grid!.className).toContain("@min-[640px]:grid-cols-2");
    expect(grid!.querySelectorAll(".nx-kbd").length).toBe(KEYBINDING_ACTIONS.length);
  });

  it("offers the interface font sizes in one wrapping segment with a custom entry", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const container = mounted.container;
    const segmentByLabel = (label: string) =>
      [...container.querySelectorAll(".nx-segment")].find(
        (s) => s.getAttribute("aria-label") === label,
      );
    expect(segmentByLabel("Interface text scale")).toBeUndefined();
    const size = segmentByLabel("Interface font size");
    expect(size).toBeTruthy();
    expect(size!.className).toContain("flex-wrap");
    expect([...size!.querySelectorAll(".nx-segment-item")].map((it) => it.textContent)).toEqual([
      ...UI_FONT_PRESETS.map(String),
      "Custom",
    ]);
    for (const label of ["Interface theme", "Terminal and editor theme"]) {
      expect(segmentByLabel(label)?.className ?? "").not.toContain("flex-wrap");
    }
  });

  it("collapses appearance advanced settings and connectivity testing by default and expands them on demand", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const appearance = document.getElementById("settings-appearance")!;
    const appearanceToggle = [...appearance.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Advanced settings",
    )!;
    expect(appearanceToggle.getAttribute("aria-expanded")).toBe("false");
    expect(appearance.querySelector('[aria-label="Terminal contrast"]')).toBeNull();
    click(appearanceToggle);
    expect(appearance.querySelector('[aria-label="Terminal contrast"]')).not.toBeNull();

    const terminal = document.getElementById("settings-terminal")!;
    const terminalToggle = [...terminal.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Advanced settings",
    )!;
    expect(terminalToggle.getAttribute("aria-expanded")).toBe("false");
    expect(terminal.querySelector('[aria-label="Terminal GPU acceleration"]')).toBeNull();
    expect(terminal.querySelector('button[aria-label="Scrollback history lines"]')).toBeNull();
    click(terminalToggle);
    expect(terminal.querySelector('[aria-label="Terminal GPU acceleration"]')).not.toBeNull();
    expect(terminal.querySelector('button[aria-label="Scrollback history lines"]')).not.toBeNull();

    const aiModel = document.getElementById("settings-ai-model")!;
    const connToggle = [...aiModel.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Connectivity test",
    )!;
    expect(connToggle.getAttribute("aria-expanded")).toBe("false");
    expect(aiModel.textContent).not.toContain("Test connectivity");
    click(connToggle);
    expect(connToggle.getAttribute("aria-expanded")).toBe("true");
    expect(aiModel.textContent).toContain("Test connectivity");
  });

  it("wraps the AI model card header and connectivity test button", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const title = [...mounted.container.querySelectorAll(".nx-card-title")].find(
      (s) => s.textContent === "AI model",
    );
    expect(title?.parentElement?.className).toContain("flex-wrap");
    clickButton(document.getElementById("settings-ai-model")!, "Connectivity test");
    const button = [...mounted.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Test connectivity"),
    );
    expect(button?.className).toContain("whitespace-normal");
    expect(button?.className).toContain("h-auto");
    expect(button?.className).toContain("shrink");
  });

  it("distinguishes Web key storage location from sync conditions in the AI model card copy", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Keys are stored encrypted on this instance");
    expect(text).toContain("only when profile sync is on and the credential vault is unlocked");
    expect(text).toContain("synced (encrypted)");
    expect(text).not.toContain("not uploaded");
    expect(text).not.toContain("plain text");
  });

  it("uses success styling for successful connectivity and danger styling for failures", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    clickButton(mounted.container, "Connectivity test");
    clickButton(mounted.container, "Test connectivity");
    await flush();
    const okAlert = [...mounted.container.querySelectorAll(".nx-alert")].find((el) =>
      el.textContent?.includes("Test result"),
    );
    expect(okAlert?.className).toContain("nx-alert-success");
    expect(okAlert?.className).not.toContain("nx-alert-danger");

    mocks.testProvider.mockResolvedValueOnce({
      modelsOk: false,
      chatOk: false,
      modelsError: "boom",
      chatError: "bang",
    });
    clickButton(mounted.container, "Test connectivity");
    await flush();
    const failAlert = [...mounted.container.querySelectorAll(".nx-alert")].find((el) =>
      el.textContent?.includes("Test result"),
    );
    expect(failAlert?.className).toContain("nx-alert-danger");
    expect(failAlert?.textContent).toContain("boom");
  });

  it("submits new rules on Enter but not during IME composition", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    clickButton(mounted.container, "Add rule");
    const input = mounted.container.querySelector<HTMLInputElement>(
      'input[placeholder*="Enter to save"]',
    );
    expect(input).toBeTruthy();
    setInputValue(input!, "rm -rf /");
    keyDown(input!, "Enter", { isComposing: true });
    await flush();
    expect(mocks.setPermission).not.toHaveBeenCalled();
    keyDown(input!, "Enter");
    await flush();
    expect(mocks.setPermission).toHaveBeenCalledTimes(1);
    expect(mocks.setPermission.mock.calls[0][0].dangerRules).toContain("rm -rf /");
  });

  it("saves edited rules on Enter but not during IME composition", async () => {
    localStorage.setItem("nexterm.settingsGroup.v1", "ai");
    mounted = withClient(createElement(SettingsView));
    await flush();
    const input = mounted.container.querySelector<HTMLInputElement>(
      'input[title="kubectl delete"]',
    );
    expect(input).toBeTruthy();
    setInputValue(input!, "kubectl delete --all");
    act(() => input!.focus());
    keyDown(input!, "Enter", { isComposing: true });
    await flush();
    expect(mocks.setPermission).not.toHaveBeenCalled();
    keyDown(input!, "Enter");
    await flush();
    expect(mocks.setPermission).toHaveBeenCalledTimes(1);
    expect(mocks.setPermission.mock.calls[0][0].dangerRules).toContain("kubectl delete --all");
  });

  it("makes the credential protection toggle row a label so clicking its text expands the enable form", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const label = [...mounted.container.querySelectorAll("label")].find((l) =>
      l.textContent?.includes("Protect credentials with a password"),
    );
    expect(label).toBeTruthy();
    expect(label!.querySelector('input[type="checkbox"]')).toBeTruthy();
    click(label!);
    await flush();
    expect(mounted.container.querySelector('input[type="password"]')).toBeTruthy();
  });

  it("disables the terminal OSC 52 toggle by default and allows remote clipboard writes only after explicit opt-in", async () => {
    act(() => useUi.setState({ terminalOsc52: false }));
    localStorage.clear();
    mounted = withClient(createElement(SettingsView));
    await flush();
    const label = [...mounted.container.querySelectorAll("label")].find((l) =>
      l.textContent?.includes("Allow the remote host to write to the clipboard"),
    );
    expect(label).toBeTruthy();
    const box = label!.querySelector<HTMLInputElement>('input[type="checkbox"]');
    expect(box).toBeTruthy();
    expect(box!.checked).toBe(false);
    mocks.ask.mockResolvedValueOnce(true);
    click(box!);
    await flush();
    expect(useUi.getState().terminalOsc52).toBe(true);
    expect(localStorage.getItem("nexterm.terminal.v1")).toBe('{"osc52":true}');
    act(() => useUi.setState({ terminalOsc52: false }));
  });

  it("shows the Ctrl+V paste switch only on Windows and keeps it on this device", async () => {
    const find = () => mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Ctrl+V pastes"]');
    mounted = withClient(createElement(SettingsView));
    await flush();
    expect(find()).toBeNull();
    mounted.unmount();

    setWindowsPlatform(true);
    try {
      mounted = withClient(createElement(SettingsView));
      await flush();
      const box = find();
      expect(box).toBeTruthy();
      expect(box!.checked).toBe(true);
      click(box!);
      await flush();
      expect(find()!.checked).toBe(false);
      expect(localStorage.getItem("nexterm.terminal.ctrlVPaste.v1")).toBe("0");
      expect(localStorage.getItem("nexterm.terminal.v1") ?? "").not.toContain("ctrlV");
    } finally {
      setWindowsPlatform(false);
      localStorage.clear();
    }
  });

  it("hides the durable history limit without a signed-in account instead of disabling it", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const terminal = document.getElementById("settings-terminal")!;
    clickButton(terminal, "Advanced settings");
    expect(terminal.querySelector('[aria-label="Terminal GPU acceleration"]')).not.toBeNull();
    expect(terminal.querySelector('[aria-label="Persistent terminal history limit"]')).toBeNull();
    expect(terminal.textContent).not.toContain("Persistent terminal history limit");
  });

  it("groups clipboard and paste settings, including copy on select, in the terminal card", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    const terminal = document.getElementById("settings-terminal")!;
    const clipboard = [...terminal.querySelectorAll("h3")].find((h) => h.textContent === "Clipboard and paste")?.parentElement;
    expect(clipboard).toBeTruthy();
    expect(clipboard!.querySelector('[data-setting="osc52"]')).not.toBeNull();
    expect(clipboard!.querySelector('[data-setting="terminal-confirm-multiline-paste"]')).not.toBeNull();
    expect(clipboard!.querySelector('input[aria-label="Copy on select"]')).not.toBeNull();
    expect(terminal.querySelector(".nx-card-title")?.parentElement?.textContent).not.toContain("OSC 52");
    expect(document.getElementById("settings-shortcuts")!.querySelector('input[aria-label="Copy on select"]')).toBeNull();

    const copy = clipboard!.querySelector<HTMLInputElement>('input[aria-label="Copy on select"]')!;
    expect(copy.checked).toBe(false);
    click(copy);
    expect(getInputPrefs().selectionAutoCopy).toBe(true);
    expect(JSON.parse(localStorage.getItem("nexterm.inputPrefs.v1") ?? "{}").selectionAutoCopy).toBe(true);
    expect(clipboard!.querySelector<HTMLInputElement>('input[aria-label="Copy on select"]')!.checked).toBe(true);
    act(() => setSelectionAutoCopy(false));
  });
});

describe("AuditView responsive behavior and exit-code semantics", () => {
  it("wraps the toolbar so refresh remains reachable without horizontal scrolling", async () => {
    mocks.auditQuery.mockResolvedValue([]);
    mounted = mount(createElement(AuditView));
    await flush();
    const toolbar = mounted.container.querySelector(".nx-toolbar");
    expect(toolbar?.className).toContain("flex-wrap");
  });

  it("shows check and cross symbols plus text hints in addition to exit-code colors", async () => {
    mocks.auditQuery.mockResolvedValue([
      { id: 1, ts: 1728000000000, sessionId: null, assetId: null, source: "user", kind: "exec", payload: { cmd: "ls" }, exitCode: 0, durationMs: 12 },
      { id: 2, ts: 1728000001000, sessionId: null, assetId: null, source: "ai", kind: "exec", payload: { cmd: "rm" }, exitCode: 2, durationMs: 30 },
      { id: 3, ts: 1728000002000, sessionId: null, assetId: null, source: "user", kind: "open", payload: {}, exitCode: null, durationMs: null },
    ]);
    mounted = mount(createElement(AuditView));
    await flush();
    const cells = [...mounted.container.querySelectorAll("tbody tr")].map(
      (row) => row.querySelectorAll("td")[4],
    );
    expect(cells.length).toBe(3);
    expect(cells[0]?.textContent).toContain("✓ 0");
    expect(cells[0]?.querySelector("[title='Success']")).toBeTruthy();
    expect(cells[1]?.textContent).toContain("✗ 2");
    expect(cells[1]?.querySelector("[title='Failed']")).toBeTruthy();
    expect(cells[2]?.textContent).toContain("—");
  });
});
