/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";

vi.mock("../../ipc/commands", () => ({
  assetApi: {},
  dbApi: {},
  sessionApi: {},
  terminalApi: {},
  vaultApi: {},
}));

import { AppearanceCard } from "../../features/settings/AppearanceCard";
import { useUi } from "../../app/store";
import { clickButton, mount, type MountedView } from "./reactTestUtils";

function resetButton(container: ParentNode): HTMLButtonElement {
  const toggle = [...container.querySelectorAll("button")].find(
    (b) => b.textContent?.trim() === "Advanced settings",
  ) as HTMLButtonElement | undefined;
  if (toggle?.getAttribute("aria-expanded") === "false") clickButton(container, "Advanced settings");
  const button = [...container.querySelectorAll("button")].find(
    (b) => b.textContent?.trim() === "Restore defaults",
  ) as HTMLButtonElement | undefined;
  if (!button) throw new Error("Reset to defaults button not found");
  return button;
}

describe("AppearanceCard reset to defaults", () => {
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

  it("resets the theme to follow the system and persists it without affecting other local data such as layout", () => {
    localStorage.setItem("nexterm.layout.v1", JSON.stringify({ leftWidth: 300, rightWidth: 400 }));
    mounted = mount(createElement(AppearanceCard));

    const button = resetButton(mounted.container);
    expect(button.disabled).toBe(false);
    expect(button.getAttribute("aria-label")).toBe("Restore default theme and appearance");

    clickButton(mounted.container, "Restore defaults");

    expect(useUi.getState().themeMode).toBe("system");
    expect(localStorage.getItem("nexterm.theme.v1")).toBe("system");
    expect(localStorage.getItem("nexterm.layout.v1")).toBe(
      JSON.stringify({ leftWidth: 300, rightWidth: 400 }),
    );
    expect(resetButton(mounted.container).disabled).toBe(true);
    const system = [...mounted.container.querySelectorAll('[aria-label="Interface theme"] button')].find(
      (b) => b.textContent?.trim() === "Follow system",
    );
    expect(system?.getAttribute("aria-pressed")).toBe("true");
  });

  it("disables the button when the theme is already at its default", () => {
    useUi.getState().setThemeMode("system");
    mounted = mount(createElement(AppearanceCard));
    expect(resetButton(mounted.container).disabled).toBe(true);
  });

  it("retains defaults after reloading the module following a reset", async () => {
    mounted = mount(createElement(AppearanceCard));
    clickButton(mounted.container, "Advanced settings");
    clickButton(mounted.container, "Restore defaults");
    expect(localStorage.getItem("nexterm.theme.v1")).toBe("system");

    vi.resetModules();
    const theme = await import("../../app/theme");
    const store = await import("../../app/store");

    expect(theme.getThemeMode()).toBe("system");
    expect(store.useUi.getState().themeMode).toBe("system");
  });
});
