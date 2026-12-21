/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";

vi.mock("../ipc/commands", () => ({
  assetApi: {},
  dbApi: {},
  sessionApi: {},
  terminalApi: {},
  vaultApi: {},
}));

import { AppearanceCard } from "../features/settings/AppearanceCard";
import { useUi } from "../app/store";
import {
  getAppearancePrefs,
  getShowWorkspaceTabBar,
  reloadWorkspaceTabBarForTest,
  resetAppearancePrefs,
  setTerminalContrast,
  setTerminalFontFamily,
  setTerminalFontSize,
  setTerminalTheme,
  setUiFontSize,
} from "../app/preferences";
import { click, clickButton, mount, setInputValue, type MountedView } from "./features/reactTestUtils";

const KEY = "nexterm.appearance.v1";

function group(container: ParentNode, label: string): HTMLElement {
  const el = [...container.querySelectorAll('[role="group"]')].find(
    (g) => g.getAttribute("aria-label") === label,
  );
  if (!el) throw new Error(`group not found: ${label}`);
  return el as HTMLElement;
}

function groupButton(container: ParentNode, label: string, text: string): HTMLButtonElement {
  const button = [...group(container, label).querySelectorAll("button")].find(
    (b) => b.textContent?.trim() === text,
  );
  if (!button) throw new Error(`button not found: ${label} / ${text}`);
  return button as HTMLButtonElement;
}

function advancedToggle(container: ParentNode): HTMLButtonElement {
  const button = [...container.querySelectorAll("button")].find(
    (b) => b.textContent?.trim() === "Advanced settings",
  );
  if (!button) throw new Error("Advanced settings toggle not found");
  return button as HTMLButtonElement;
}

function textFactor(): number {
  return Number(document.documentElement.style.getPropertyValue("--nx-ui-text-factor"));
}

function ensureAdvancedOpen(container: ParentNode): void {
  const toggle = advancedToggle(container);
  if (toggle.getAttribute("aria-expanded") === "false") click(toggle);
}

describe("AppearanceCard appearance preferences", () => {
  let mounted: MountedView | undefined;

  beforeEach(() => {
    localStorage.clear();
    document.documentElement.removeAttribute("data-nx-theme");
    useUi.getState().setThemeMode("dark");
  });

  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
  });

  it("renders the defaults as active across all groups", () => {
    mounted = mount(createElement(AppearanceCard));
    const c = mounted.container;
    ensureAdvancedOpen(c);
    expect(groupButton(c, "Interface font size", "13").getAttribute("aria-pressed")).toBe("true");
    expect(c.querySelector('[aria-label="Interface text scale"]')).toBeNull();
    expect(groupButton(c, "Terminal and editor theme", "Dark").getAttribute("aria-pressed")).toBe("true");
    expect(groupButton(c, "Terminal contrast", "Standard").getAttribute("aria-pressed")).toBe("true");
    expect(groupButton(c, "Interface theme", "Dark").getAttribute("aria-pressed")).toBe("true");
    const font = c.querySelector<HTMLButtonElement>('button[aria-label="Terminal font"]')!;
    expect(font.textContent).toContain("Cascadia (default)");
    click(font);
    expect([...c.querySelectorAll('[role="option"]')].map((option) => option.textContent)).toEqual([
      "Cascadia (default)",
      "System monospace",
      "JetBrains Mono",
      "Fira Code",
      "Source Code Pro",
      "Menlo",
      "Consolas",
    ]);
    expect(c.textContent).toContain("falls back to the system monospace font if not installed");
    expect(c.querySelector('[aria-label="Decrease terminal font size"]')).not.toBeNull();
    expect(c.textContent).toContain("13px");
  });

  it("selects a terminal font and contrast preset and persists both", () => {
    mounted = mount(createElement(AppearanceCard));
    const c = mounted.container;
    ensureAdvancedOpen(c);
    const font = c.querySelector<HTMLButtonElement>('button[aria-label="Terminal font"]')!;
    click(font);
    const jetbrains = [...c.querySelectorAll<HTMLElement>('[role="option"]')].find((option) => option.textContent === "JetBrains Mono")!;
    click(jetbrains);
    click(groupButton(c, "Terminal contrast", "Very high"));

    expect(getAppearancePrefs().terminalFontFamily).toBe("jetbrains-mono");
    expect(getAppearancePrefs().terminalContrast).toBe("maximum");
    expect(JSON.parse(localStorage.getItem(KEY) ?? "{}")).toMatchObject({
      terminalFontFamily: "jetbrains-mono",
      terminalContrast: "maximum",
    });
    expect(font.textContent).toContain("JetBrains Mono");
    expect(groupButton(c, "Terminal contrast", "Very high").getAttribute("aria-pressed")).toBe("true");
  });

  it("turns the workspace tab bar off on this device only", () => {
    reloadWorkspaceTabBarForTest();
    mounted = mount(createElement(AppearanceCard));
    const toggle = mounted.container.querySelector<HTMLInputElement>('input[aria-label="Show workspace tab bar"]')!;
    expect(toggle.checked).toBe(true);
    expect(mounted.container.querySelector('[data-setting="workspace-tab-bar"] [data-sync-scope="local"]')).not.toBeNull();

    click(toggle);
    expect(toggle.checked).toBe(false);
    expect(getShowWorkspaceTabBar()).toBe(false);
    expect(JSON.parse(localStorage.getItem("nexterm.workspaceTabBar.v1") ?? "{}")).toEqual({ show: false });
    expect(localStorage.getItem(KEY)).toBeNull();

    click(toggle);
    expect(getShowWorkspaceTabBar()).toBe(true);
  });

  it("applies the interface font size preset and persists it", () => {
    mounted = mount(createElement(AppearanceCard));
    ensureAdvancedOpen(mounted.container);
    click(groupButton(mounted.container, "Interface font size", "14.5"));

    expect(getAppearancePrefs().uiFontPreset).toBe(14.5);
    expect(JSON.parse(localStorage.getItem(KEY) ?? "{}").uiFontPreset).toBe(14.5);
    expect(textFactor()).toBeCloseTo(14.5 / 13, 10);
    expect(groupButton(mounted.container, "Interface font size", "14.5").getAttribute("aria-pressed")).toBe("true");
  });

  it("custom interface font size: reveals a numeric input when selected, persists on submit, and marks the preset as custom", () => {
    act(() => resetAppearancePrefs());
    mounted = mount(createElement(AppearanceCard));
    const c = mounted.container;
    ensureAdvancedOpen(c);
    expect(c.querySelector('input[aria-label="Custom interface font size"]')).toBeNull();

    click(groupButton(c, "Interface font size", "Custom"));
    const input = c.querySelector<HTMLInputElement>('input[aria-label="Custom interface font size"]');
    expect(input).not.toBeNull();
    expect(input!.value).toBe("13");

    act(() => input!.focus());
    setInputValue(input!, "15.5");
    act(() => input!.blur());
    expect(getAppearancePrefs().uiFontPreset).toBe(15.5);
    expect(JSON.parse(localStorage.getItem(KEY) ?? "{}").uiFontPreset).toBe(15.5);
    expect(textFactor()).toBeCloseTo(15.5 / 13, 10);
    expect(groupButton(c, "Interface font size", "Custom").getAttribute("aria-pressed")).toBe("true");
    expect(groupButton(c, "Interface font size", "13").getAttribute("aria-pressed")).toBe("false");

    click(groupButton(c, "Interface font size", "14.5"));
    expect(getAppearancePrefs().uiFontPreset).toBe(14.5);
    expect(c.querySelector('input[aria-label="Custom interface font size"]')).toBeNull();
  });

  it("shows a stored size that matches no preset as custom without rewriting it", async () => {
    vi.resetModules();
    localStorage.setItem(KEY, JSON.stringify({ uiFontPreset: 21.5 }));
    const prefs = await import("../app/preferences");
    const { AppearanceCard: FreshCard } = await import("../features/settings/AppearanceCard");
    expect(textFactor()).toBeCloseTo(21.5 / 13, 10);

    mounted = mount(createElement(FreshCard));
    const c = mounted.container;
    expect(groupButton(c, "Interface font size", "Custom").getAttribute("aria-pressed")).toBe("true");
    const input = c.querySelector<HTMLInputElement>('input[aria-label="Custom interface font size"]')!;
    expect(input.value).toBe("21.5");

    act(() => input.focus());
    act(() => input.blur());
    expect(prefs.getAppearancePrefs()).toMatchObject({ uiFontPreset: 21.5 });
    expect(JSON.parse(localStorage.getItem(KEY) ?? "{}")).toEqual({ uiFontPreset: 21.5 });

    act(() => input.focus());
    setInputValue(input, "20");
    act(() => input.blur());
    expect(prefs.getAppearancePrefs()).toMatchObject({ uiFontPreset: 20 });
    expect(textFactor()).toBeCloseTo(20 / 13, 10);
  });

  it("ignores a uiFontScale stored by a release before 2.0.0", async () => {
    vi.resetModules();
    localStorage.setItem(KEY, JSON.stringify({ uiFontPreset: 12, uiFontScale: 1.5 }));
    const prefs = await import("../app/preferences");
    const { AppearanceCard: FreshCard } = await import("../features/settings/AppearanceCard");
    mounted = mount(createElement(FreshCard));
    expect(groupButton(mounted.container, "Interface font size", "12").getAttribute("aria-pressed")).toBe("true");
    expect(prefs.getAppearancePrefs()).not.toHaveProperty("uiFontScale");
    expect(textFactor()).toBeCloseTo(12 / 13, 10);
  });

  it("switches the terminal theme without touching the interface theme", () => {
    mounted = mount(createElement(AppearanceCard));
    ensureAdvancedOpen(mounted.container);
    click(groupButton(mounted.container, "Terminal and editor theme", "Light"));

    expect(getAppearancePrefs().terminalTheme).toBe("light");
    expect(document.documentElement.dataset.nxTermTheme).toBe("light");
    expect(useUi.getState().themeMode).toBe("dark");
    expect(document.documentElement.dataset.nxTheme).toBe("dark");
  });

  it("steps the terminal font size within 8-32 and disables at the bounds", () => {
    mounted = mount(createElement(AppearanceCard));
    const c = mounted.container;
    ensureAdvancedOpen(c);
    const minus = () => c.querySelector<HTMLButtonElement>('[aria-label="Decrease terminal font size"]');
    const plus = () => c.querySelector<HTMLButtonElement>('[aria-label="Increase terminal font size"]');
    expect(minus()?.disabled).toBe(false);
    expect(plus()?.disabled).toBe(false);

    click(plus() as HTMLButtonElement);
    expect(getAppearancePrefs().terminalFontSize).toBe(14);

    act(() => setTerminalFontSize(32));
    expect(plus()?.disabled).toBe(true);
    click(minus() as HTMLButtonElement);
    expect(getAppearancePrefs().terminalFontSize).toBe(31);

    act(() => setTerminalFontSize(8));
    expect(minus()?.disabled).toBe(true);
  });

  it("reset restores theme and appearance defaults and spares unrelated keys", () => {
    localStorage.setItem("nexterm.layout.v1", JSON.stringify({ leftWidth: 300, rightWidth: 400 }));
    setUiFontSize(24);
    setTerminalFontSize(17);
    setTerminalFontFamily("menlo");
    setTerminalTheme("light");
    setTerminalContrast("maximum");
    useUi.getState().setThemeMode("light");
    mounted = mount(createElement(AppearanceCard));
    ensureAdvancedOpen(mounted.container);

    const button = [...mounted.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Restore defaults",
    ) as HTMLButtonElement;
    expect(button.disabled).toBe(false);
    click(button);

    expect(useUi.getState().themeMode).toBe("system");
    expect(localStorage.getItem("nexterm.theme.v1")).toBe("system");
    expect(getAppearancePrefs()).toEqual({
      uiFontPreset: 13,
      terminalFontSize: 13,
      terminalFontFamily: "cascadia",
      terminalTheme: "dark",
      terminalContrast: "standard",
      terminalSchemeDark: "nexterm-dark",
      terminalSchemeLight: "nexterm-light",
      terminalCustomSchemes: [],
      accent: "indigo",
    });
    expect(localStorage.getItem(KEY)).toBeNull();
    expect(localStorage.getItem("nexterm.layout.v1")).toBe(
      JSON.stringify({ leftWidth: 300, rightWidth: 400 }),
    );
    expect(textFactor()).toBe(1);
    expect(document.documentElement.dataset.nxTermTheme).toBe("dark");
  });

  it("enables reset when only the terminal font or contrast differs", () => {
    act(() => setTerminalFontFamily("consolas"));
    mounted = mount(createElement(AppearanceCard));
    ensureAdvancedOpen(mounted.container);
    const button = () => [...mounted!.container.querySelectorAll("button")].find(
      (candidate) => candidate.textContent?.trim() === "Restore defaults",
    ) as HTMLButtonElement;
    expect(button().disabled).toBe(false);

    click(button());
    expect(getAppearancePrefs().terminalFontFamily).toBe("cascadia");
    expect(button().disabled).toBe(true);

    act(() => setTerminalContrast("high"));
    expect(button().disabled).toBe(false);
    click(button());
    expect(getAppearancePrefs().terminalContrast).toBe("standard");
  });

  it("keeps the terminal theme isolated from interface theme flips unless following", () => {
    mounted = mount(createElement(AppearanceCard));
    const c = mounted.container;
    ensureAdvancedOpen(c);

    act(() => useUi.getState().setThemeMode("light"));
    expect(document.documentElement.dataset.nxTermTheme).toBe("dark");

    click(groupButton(c, "Terminal and editor theme", "Follow interface"));
    expect(document.documentElement.dataset.nxTermTheme).toBe("light");
    expect(c.textContent).toContain("Currently light");

    act(() => useUi.getState().setThemeMode("dark"));
    expect(document.documentElement.dataset.nxTermTheme).toBe("dark");
    expect(c.textContent).toContain("Currently dark");
  });

  it("clickButton helper still finds the reset control by its visible label", () => {
    mounted = mount(createElement(AppearanceCard));
    act(() => setUiFontSize(16.5));
    ensureAdvancedOpen(mounted.container);
    clickButton(mounted.container, "Restore defaults");
    expect(getAppearancePrefs().uiFontPreset).toBe(13);
  });

  it("shows the everyday controls directly and keeps only contrast and reset in the collapsed advanced panel", () => {
    act(() => resetAppearancePrefs());
    mounted = mount(createElement(AppearanceCard));
    const c = mounted.container;
    const toggle = advancedToggle(c);
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(c.querySelector('[aria-label="Interface font size"]')).not.toBeNull();
    expect(c.querySelector('[aria-label="Terminal and editor theme"]')).not.toBeNull();
    expect(c.querySelector('button[aria-label="Terminal font"]')).not.toBeNull();
    expect(c.querySelector('[aria-label="Terminal contrast"]')).toBeNull();

    click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(c.querySelector('[aria-label="Terminal contrast"]')).not.toBeNull();

    click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(c.querySelector('[aria-label="Terminal contrast"]')).toBeNull();

    act(() => setTerminalContrast("high"));
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
  });

  it("marks the collapsed advanced panel while the terminal contrast differs from standard", () => {
    act(() => resetAppearancePrefs());
    mounted = mount(createElement(AppearanceCard));
    const c = mounted.container;
    expect(c.querySelector("[data-advanced-changed]")).toBeNull();
    act(() => setTerminalContrast("maximum"));
    const indicator = c.querySelector<HTMLElement>("[data-advanced-changed]");
    expect(indicator?.textContent).toContain("Changed settings: 1");
    expect(advancedToggle(c).getAttribute("aria-describedby")).toBe(indicator!.id);
    act(() => setTerminalContrast("standard"));
    expect(c.querySelector("[data-advanced-changed]")).toBeNull();
  });
});
