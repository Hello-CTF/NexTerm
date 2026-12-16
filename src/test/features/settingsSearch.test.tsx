/** @vitest-environment jsdom */
// M195 acceptance: settings section navigation (small-tab jump, keyboard reachable) and a unified login entry
// (Web logged-out: the whole settings page has a single login button; account/sync/sharing no longer each place one).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { click, flush, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    getPermission: vi.fn(),
    setPermission: vi.fn(),
    vaultStatus: vi.fn(),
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
      testProvider: vi.fn(),
    },
    vaultApi: {
      status: mocks.vaultStatus,
      initDpapi: vi.fn(),
      initMaster: vi.fn(),
      changePassword: vi.fn(),
      setAutoLock: vi.fn(),
    },
  };
});
vi.mock("../../ui/dialogs", () => ({ ask: vi.fn(), promptText: vi.fn() }));
vi.mock("../../features/settings/MemoryCard", () => ({ MemoryCard: () => null }));
vi.mock("../../features/settings/KnownHostsCard", () => ({ KnownHostsCard: () => null }));
vi.mock("../../features/ai/ModelPanel", () => ({ ModelManager: () => null }));

import { setWindowsPlatform } from "../../app/platform";
import { SECTION_SEARCH, SETTINGS_ITEMS, searchSettings, type SettingsPanelId } from "../../features/settings/settingsIndex";
import { showSettingsSection } from "../../features/settings/settingsNavigation";
import { setTerminalGpuAcceleration, setTerminalPortDiscovery } from "../../app/preferences";
import { SettingsView } from "../../features/settings/SettingsView";
import { useAuth } from "../../features/auth/store";
import { useUi } from "../../app/store";

let mounted: MountedView | undefined;

function withClient(node: React.ReactElement): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

function searchInput(): HTMLInputElement {
  const el = mounted?.container.querySelector<HTMLInputElement>('input[aria-label="Search settings"]');
  if (!el) throw new Error("settings search box not found");
  return el;
}

function resultLabels(): string[] {
  return [...mounted!.container.querySelectorAll('[role="option"]')].map((o) => o.querySelector("div")!.textContent!);
}

function search(text: string): void {
  setInputValue(searchInput(), text);
}

function key(k: string): void {
  act(() => {
    searchInput().dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }));
  });
}

function optionStartingWith(label: string): HTMLElement | undefined {
  return [...mounted!.container.querySelectorAll<HTMLElement>('[role="option"]')].find((o) => o.textContent?.startsWith(label));
}

const ADVANCED_PANELS: readonly SettingsPanelId[] = ["appearance-advanced", "terminal-advanced", "ai-run-advanced", "voice-advanced", "production-advanced"];

function advancedToggle(panel: SettingsPanelId): HTMLButtonElement {
  const toggle = mounted?.container.querySelector<HTMLButtonElement>(`button[data-advanced-toggle="${panel}"]`);
  if (!toggle) throw new Error(`advanced settings toggle not found: ${panel}`);
  return toggle;
}

// Opens each known advanced panel through its own toggle; other disclosures stay as they are.
function openAdvancedPanels(): void {
  for (const panel of ADVANCED_PANELS) {
    if (advancedToggle(panel).getAttribute("aria-expanded") === "false") click(advancedToggle(panel));
  }
}

function groupShown(id: string): boolean {
  return mounted!.container.querySelector<HTMLElement>(`[data-settings-group="${id}"]`)?.hidden === false;
}
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  Element.prototype.scrollIntoView = vi.fn();
  vi.spyOn(window, "requestAnimationFrame").mockImplementation((cb) => window.setTimeout(() => cb(0), 0));
  useUi.setState({ pushToast: mocks.toast });
  useAuth.setState({
    status: { initialized: true, registration_open: false, auth: "on" },
    user: null,
    dek: null,
    gate: "ready",
    pendingRecoveryKey: null,
    error: null,
  });
  mocks.getPermission.mockResolvedValue({ mode: "read_write", dangerRules: [] });
  mocks.vaultStatus.mockResolvedValue({ initialized: true, mode: "dpapi", unlocked: true, autoLockMinutes: 0 });
});

afterEach(() => {
  setWindowsPlatform(false);
  mounted?.unmount();
  mounted = undefined;
  useAuth.setState({ user: null, dek: null, gate: "ready", pendingRecoveryKey: null, error: null, status: null });
});


describe("Settings search", () => {
  beforeEach(async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
  });

  it("filters sections and individual settings by label", () => {
    search("Terminal");
    const labels = resultLabels();
    expect(labels).toContain("Terminal");
    expect(labels).toContain("Terminal font");
    expect(labels).not.toContain("AI block rules");
    // Each result names the section it lives in.
    const font = [...mounted!.container.querySelectorAll('[role="option"]')].find((o) => o.textContent?.includes("Terminal font"));
    expect(font?.textContent).toContain("Appearance");
  });

  it("matches labels and keyword synonyms", () => {
    search("shortcut");
    expect(resultLabels()).toContain("Shortcuts");
    search("Shortcuts");
    expect(resultLabels()).toContain("Shortcuts");
    search("font");
    expect(resultLabels()).toEqual(expect.arrayContaining(["Terminal font", "Interface font size"]));
    search("Font");
    expect(resultLabels()).toContain("Terminal font");
    search("credential");
    expect(resultLabels()).toEqual(expect.arrayContaining(["Credential protection", "Protect credentials with a password"]));
    search("sync");
    expect(resultLabels()).toContain("Account and sync");
    search("dark theme");
    expect(resultLabels()).toContain("Interface theme");
  });

  it("selecting a setting in another group opens it and highlights the setting", async () => {
    search("idle");
    const option = [...mounted!.container.querySelectorAll<HTMLElement>('[role="option"]')].find((o) =>
      o.textContent?.includes("Auto-lock when idle"),
    );
    expect(option).toBeDefined();
    click(option!);
    await flush();
    expect(groupShown("security")).toBe(true);
    expect(groupShown("appearance")).toBe(false);
    expect(searchInput().value).toBe("");
    // The fixture vault is not password-protected, so the setting itself is not rendered
    // and the section is the only possible target.
    expect(mounted!.container.querySelector('[data-setting="vault-auto-lock"]')).toBeNull();
    const target = document.getElementById("settings-vault")!;
    expect(mounted!.container.querySelectorAll(".nx-setting-flash")).toHaveLength(1);
    expect(target.classList.contains("nx-setting-flash")).toBe(true);
    expect(document.activeElement).toBe(target);
  });

  it("selecting a section result scrolls to that section and highlights it", async () => {
    search("Known hosts");
    click(mounted!.container.querySelector<HTMLElement>('[role="option"]')!);
    await flush();
    expect(groupShown("security")).toBe(true);
    const target = document.getElementById("settings-known-hosts")!;
    expect(target.scrollIntoView).toHaveBeenCalled();
    expect(target.classList.contains("nx-setting-flash")).toBe(true);
  });

  it("opens the collapsed advanced panel that holds a setting before highlighting it", async () => {
    expect(mounted!.container.querySelector('[data-setting="terminal-contrast"]')).toBeNull();
    search("Contrast");
    click(optionStartingWith("Terminal contrast")!);
    await flush();
    const target = mounted!.container.querySelector<HTMLElement>('[data-setting="terminal-contrast"]');
    expect(target).not.toBeNull();
    expect(mounted!.container.querySelectorAll(".nx-setting-flash")).toHaveLength(1);
    expect(target!.classList.contains("nx-setting-flash")).toBe(true);
    expect(document.activeElement).toBe(target);

    expect(mounted!.container.querySelector('[data-setting="terminal-scrollback"]')).toBeNull();
    search("Scrollback history lines");
    click(optionStartingWith("Scrollback history lines")!);
    await flush();
    expect(groupShown("terminal")).toBe(true);
    const scrollback = mounted!.container.querySelector<HTMLElement>('[data-setting="terminal-scrollback"]');
    expect(scrollback).not.toBeNull();
    expect(scrollback!.classList.contains("nx-setting-flash")).toBe(true);
  });

  it("finds moved settings in their new places", async () => {
    const sectionOf = optionStartingWith;
    search("Copy on select");
    expect(sectionOf("Copy on select")?.textContent).toContain("Terminal");
    search("Quick commands");
    expect(sectionOf("Quick commands")?.textContent).toContain("Quick commands");
    search("System notifications");
    const notifications = sectionOf("System notifications");
    expect(notifications?.textContent).toContain("Notifications");
    click(notifications!);
    await flush();
    expect(groupShown("notifications")).toBe(true);
    const target = mounted!.container.querySelector<HTMLElement>('[data-setting="system-notifications"]');
    expect(target?.classList.contains("nx-setting-flash")).toBe(true);
    search("Scale");
    expect(resultLabels()).toContain("Interface font size");
    search("Port discovery");
    expect(sectionOf("Port discovery")?.textContent).toContain("Terminal");
  });

  it("finds the terminal link activation setting and highlights its anchor", async () => {
    search("hyperlink");
    expect(resultLabels()).toContain("How links open");
    search("Links");
    const option = [...mounted!.container.querySelectorAll<HTMLElement>('[role="option"]')].find((o) =>
      o.textContent?.includes("How links open"),
    );
    click(option!);
    await flush();
    const target = mounted!.container.querySelector<HTMLElement>('[data-setting="terminal-link-activation"]');
    expect(target).not.toBeNull();
    expect(target!.classList.contains("nx-setting-flash")).toBe(true);
  });

  it("announces the result count", () => {
    search("Terminal");
    const status = mounted!.container.querySelector(".nx-sr-only[role=\"status\"]");
    expect(status?.textContent).toBe(`${resultLabels().length} results`);
    expect(searchInput().getAttribute("aria-expanded")).toBe("true");
    search("zzzz-no-such-setting");
    expect(status?.textContent).toBe("0 results");
    expect(searchInput().getAttribute("aria-expanded")).toBe("false");
  });

  it("ignores navigation keys while an IME composition is being committed", () => {
    search("Font");
    const options = () => [...mounted!.container.querySelectorAll('[role="option"]')];
    act(() => {
      searchInput().dispatchEvent(
        new KeyboardEvent("keydown", { key: "ArrowDown", keyCode: 229, bubbles: true, cancelable: true }),
      );
    });
    expect(options()[0].getAttribute("aria-selected")).toBe("true");
    expect(options()[1].getAttribute("aria-selected")).toBe("false");
  });

  it("shows an empty state when nothing matches", () => {
    search("zzzz-no-such-setting");
    expect(mounted!.container.querySelector('[role="option"]')).toBeNull();
    expect(mounted!.container.textContent).toContain("No settings found for \"zzzz-no-such-setting\"");
  });

  it("restores the full navigation when the query is cleared", () => {
    const toc = () => mounted!.container.querySelector<HTMLElement>('[data-testid="settings-nav-toc"]')!;
    expect(toc().className).not.toContain("!hidden");
    search("Terminal");
    expect(toc().className).toContain("!hidden");
    search("");
    expect(toc().className).not.toContain("!hidden");
    expect(mounted!.container.querySelector('[role="listbox"]')).toBeNull();
  });

  it("clears the query with Escape", () => {
    search("Terminal");
    key("Escape");
    expect(searchInput().value).toBe("");
  });

  it("moves through results with the arrow keys and opens the active one with Enter", async () => {
    search("rule");
    expect(resultLabels()).toEqual(["Status rules", "AI block rules", "Import or export status rules", "Rule status per host"]);
    search("shortcut");
    const before = mounted!.container.querySelectorAll('[role="option"]');
    expect(before[0].getAttribute("aria-selected")).toBe("true");
    search("Font");
    const options = () => [...mounted!.container.querySelectorAll('[role="option"]')];
    expect(options().length).toBeGreaterThan(1);
    key("ArrowDown");
    expect(options()[1].getAttribute("aria-selected")).toBe("true");
    expect(searchInput().getAttribute("aria-activedescendant")).toBe(options()[1].id);
    key("ArrowUp");
    expect(options()[0].getAttribute("aria-selected")).toBe("true");
    key("ArrowUp");
    expect(options().at(-1)!.getAttribute("aria-selected")).toBe("true");
    const label = options().at(-1)!.querySelector("div")!.textContent;
    key("Enter");
    await flush();
    expect(searchInput().value).toBe("");
    expect(label).toBeTruthy();
    expect(mounted!.container.querySelector(".nx-setting-flash")).not.toBeNull();
  });

  it("focuses the search box when / is pressed outside inputs", () => {
    searchInput().blur();
    act(() => {
      mounted!.container.querySelector(".nx-settings-view")!.dispatchEvent(
        new KeyboardEvent("keydown", { key: "/", bubbles: true, cancelable: true }),
      );
    });
    return flush().then(() => expect(document.activeElement).toBe(searchInput()));
  });
});

describe("Advanced settings panels", () => {
  beforeEach(async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
  });

  afterEach(() => {
    act(() => {
      setTerminalGpuAcceleration("auto");
      setTerminalPortDiscovery("off");
    });
  });

  it("starts every advanced panel collapsed with an accessible disclosure", () => {
    for (const panel of ADVANCED_PANELS) {
      const toggle = advancedToggle(panel);
      expect(toggle.textContent, panel).toBe("Advanced settings");
      expect(toggle.getAttribute("aria-expanded"), panel).toBe("false");
      expect(toggle.getAttribute("aria-controls"), panel).toBeTruthy();
      expect(mounted!.container.querySelector(`[data-advanced-panel="${panel}"]`), panel).toBeNull();
    }
    const toggle = advancedToggle("voice-advanced");
    click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(document.getElementById(toggle.getAttribute("aria-controls")!)?.getAttribute("data-advanced-panel")).toBe("voice-advanced");
  });

  it("declares the panel of every setting rendered inside an advanced panel", () => {
    openAdvancedPanels();
    for (const panel of ADVANCED_PANELS) {
      const body = mounted!.container.querySelector(`[data-advanced-panel="${panel}"]`)!;
      const inside = [...body.querySelectorAll("[data-setting]")].map((el) => el.getAttribute("data-setting")!);
      expect(inside.length, panel).toBeGreaterThan(0);
      for (const id of inside) expect(SETTINGS_ITEMS.find((item) => item.id === id)?.panel, id).toBe(panel);
    }
    for (const item of SETTINGS_ITEMS.filter((entry) => entry.panel && (entry.available?.() ?? true))) {
      const anchor = mounted!.container.querySelector(`[data-setting="${item.id}"]`);
      expect(anchor?.closest("[data-advanced-panel]")?.getAttribute("data-advanced-panel"), item.id).toBe(item.panel);
    }
  });

  it("opens the voice advanced panel from a search result", async () => {
    expect(mounted!.container.querySelector('[data-setting="voice-sounds"]')).toBeNull();
    search("Cue sounds");
    click(optionStartingWith("Cue sounds")!);
    await flush();
    expect(groupShown("ai")).toBe(true);
    expect(advancedToggle("voice-advanced").getAttribute("aria-expanded")).toBe("true");
    const target = mounted!.container.querySelector<HTMLElement>('[data-setting="voice-sounds"]');
    expect(target?.classList.contains("nx-setting-flash")).toBe(true);
  });

  it("opens the production advanced panel from a settings link that names the setting, again after a manual collapse", async () => {
    act(() => showSettingsSection("settings-production", "ai-durable-wait"));
    await flush();
    expect(groupShown("security")).toBe(true);
    const toggle = advancedToggle("production-advanced");
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const target = mounted!.container.querySelector<HTMLElement>('[data-setting="ai-durable-wait"]');
    expect(target?.classList.contains("nx-setting-flash")).toBe(true);

    click(toggle);
    expect(mounted!.container.querySelector('[data-setting="ai-durable-wait"]')).toBeNull();
    act(() => showSettingsSection("settings-production", "ai-durable-wait"));
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(mounted!.container.querySelector('[data-setting="ai-durable-wait"]')).not.toBeNull();
    // A link to the section alone leaves the other panels collapsed.
    expect(advancedToggle("voice-advanced").getAttribute("aria-expanded")).toBe("false");
  });

  it("marks the collapsed terminal panel with the number of changed options", async () => {
    const terminal = () => advancedToggle("terminal-advanced").parentElement!;
    expect(terminal().querySelector("[data-advanced-changed]")).toBeNull();
    act(() => {
      setTerminalGpuAcceleration("off");
      setTerminalPortDiscovery("on");
    });
    await flush();
    const indicator = terminal().querySelector<HTMLElement>("[data-advanced-changed]")!;
    expect(indicator.textContent).toContain("Changed settings: 2");
    expect(advancedToggle("terminal-advanced").getAttribute("aria-describedby")).toBe(indicator.id);
    click(advancedToggle("terminal-advanced"));
    expect(terminal().querySelector("[data-advanced-changed]")).toBeNull();
    // The everyday terminal options stay outside the panel.
    const body = mounted!.container.querySelector('[data-advanced-panel="terminal-advanced"]')!;
    for (const id of ["default-terminal-mode", "close-action", "osc52", "terminal-confirm-multiline-paste", "copy-on-select", "terminal-trzsz"]) {
      const anchor = mounted!.container.querySelector(`[data-setting="${id}"]`);
      expect(anchor, id).not.toBeNull();
      expect(body.contains(anchor), id).toBe(false);
    }
  });
});

describe("Settings search index", () => {
  it("covers every section and points items at known sections", () => {
    for (const [id, meta] of Object.entries(SECTION_SEARCH)) {
      expect(meta.keywords.length, id).toBeGreaterThan(0);
    }
    for (const item of SETTINGS_ITEMS) {
      expect(SECTION_SEARCH[item.section], item.id).toBeDefined();
    }
    expect(new Set(SETTINGS_ITEMS.map((i) => i.id)).size).toBe(SETTINGS_ITEMS.length);
  });
});

describe("Settings search focus and anchors", () => {
  it("only focuses the search box once the pane is active", async () => {
    mounted = withClient(createElement(SettingsView, { active: false }));
    await flush();
    expect(document.activeElement).not.toBe(searchInput());
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    act(() =>
      mounted!.root.render(
        createElement(QueryClientProvider, { client }, createElement(SettingsView, { active: true })),
      ),
    );
    await flush();
    expect(document.activeElement).toBe(searchInput());
  });

  it("does not persist the expanded nav when focusing search with /", async () => {
    mounted = withClient(createElement(SettingsView));
    await flush();
    localStorage.clear();
    act(() => {
      mounted!.container.querySelector(".nx-settings-view")!.dispatchEvent(
        new KeyboardEvent("keydown", { key: "/", bubbles: true, cancelable: true }),
      );
    });
    await flush();
    expect(localStorage.getItem("nexterm.settingsNav.v1")).toBeNull();
  });

  it("renders an anchor for every indexed setting when the vault is password-protected and advanced panels are open", async () => {
    mocks.vaultStatus.mockResolvedValue({
      initialized: true,
      mode: "master",
      passwordless: false,
      unlocked: true,
      autoLockMinutes: 5,
    });
    setWindowsPlatform(true);
    mounted = withClient(createElement(SettingsView));
    await flush();
    openAdvancedPanels();
    await flush();
    // MemoryCard is mocked in this file, so its setting has no anchor here.
    const missing = SETTINGS_ITEMS.filter(
      (item) => item.id !== "memory-mode" && (item.available?.() ?? true) && !mounted!.container.querySelector(`[data-setting="${item.id}"]`),
    ).map((item) => item.id);
    expect(missing).toEqual([]);
    expect(SETTINGS_ITEMS.find((item) => item.id === "ctrl-v-paste")?.available?.()).toBe(true);
  });

  it("searches the Ctrl+V paste setting by vim and ^V terms only on Windows", () => {
    const sections = [{ id: "settings-terminal", label: "Terminal" }];
    const ids = (q: string) => searchSettings(q, sections).flatMap((r) => (r.kind === "item" ? [r.itemId] : []));
    expect(ids("vim")).not.toContain("ctrl-v-paste");
    setWindowsPlatform(true);
    for (const q of ["vim", "^V", "quoted-insert", "Block selection"]) expect(ids(q)).toContain("ctrl-v-paste");
  });
});
