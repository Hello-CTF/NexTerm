/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { createElement } from "react";
import { act } from "react";
import { click, flush, mount, type MountedView } from "./reactTestUtils";
import { DEFAULT_TERMINAL_KEY_IDS } from "../../features/terminal/terminalKeys";
import { TerminalKeysBar } from "../../features/terminal/TerminalKeysBar";

const STORAGE_KEY = "nexterm.terminalKeys.v1";

let mounted: MountedView | null = null;
let sent: string[];
let focused: number;

function renderBar() {
  sent = [];
  focused = 0;
  mounted = mount(
    createElement(TerminalKeysBar, {
      onSend: (data) => sent.push(data),
      onFocus: () => {
        focused += 1;
      },
    }),
  );
  return mounted;
}

function barButtons(): HTMLButtonElement[] {
  return [...mounted!.container.querySelectorAll<HTMLButtonElement>(".nx-terminal-keys > button")];
}

function keyButton(label: string): HTMLButtonElement {
  const button = barButtons().find((candidate) => candidate.textContent?.trim() === label);
  if (!button) throw new Error(`key button not found: ${label}`);
  return button;
}

function barLabels(): string[] {
  return barButtons().map((button) => button.textContent?.trim() ?? "");
}

function buttonByAria(label: string): HTMLButtonElement {
  const button = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
    (candidate) => candidate.getAttribute("aria-label") === label,
  );
  if (!button) throw new Error(`button not found by aria-label: ${label}`);
  return button;
}

function dialog(): HTMLElement | null {
  return document.querySelector<HTMLElement>('[role="dialog"][aria-modal="true"]');
}

function openConfig() {
  click(buttonByAria("Configure terminal keys"));
}

function toggleCheckbox(container: ParentNode, ariaLabel: string) {
  const box = [...container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')].find(
    (candidate) => candidate.getAttribute("aria-label") === ariaLabel,
  );
  if (!box) throw new Error(`checkbox not found: ${ariaLabel}`);
  act(() => {
    box.click();
  });
}

beforeEach(() => {
  localStorage.clear();
});

afterEach(() => {
  mounted?.unmount();
  mounted = null;
  localStorage.clear();
});

describe("TerminalKeysBar default keys", () => {
  it("renders every default key in the default order with Ctrl/Alt and keyboard buttons", () => {
    renderBar();
    const labels = barLabels();
    expect(labels.slice(0, 2)).toEqual(["Ctrl", "Alt"]);
    expect(labels.slice(2)).toEqual([
      "^C",
      "Tab",
      "Esc",
      "↑",
      "↓",
      "←",
      "→",
      "^D",
      "^Z",
      "^L",
      "^R",
      "Home",
      "End",
      "PgUp",
      "PgDn",
      "Commands",
      "",
    ]);
    expect(buttonByAria("Focus the terminal and open the system keyboard")).toBeTruthy();
    expect(buttonByAria("Configure terminal keys")).toBeTruthy();
  });

  it("sends the exact byte sequence for plain and dedicated-Ctrl keys", () => {
    renderBar();
    click(keyButton("^C"));
    click(keyButton("^D"));
    click(keyButton("^Z"));
    click(keyButton("PgUp"));
    click(keyButton("^L"));
    click(keyButton("^R"));
    click(keyButton("Esc"));
    expect(sent).toEqual(["\x03", "\x04", "\x1a", "\x1b[5~", "\x0c", "\x12", "\x1b"]);
  });

  it("composes one-shot Ctrl/Alt modifiers and resets them after a key", () => {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(["c", "d", "up"]));
    renderBar();
    const ctrl = buttonByAria("Ctrl modifier");
    const alt = buttonByAria("Alt modifier");
    expect(ctrl.getAttribute("aria-pressed")).toBe("false");
    expect(alt.getAttribute("aria-pressed")).toBe("false");

    click(ctrl);
    expect(ctrl.getAttribute("aria-pressed")).toBe("true");
    expect(sent).toEqual([]);

    click(keyButton("C"));
    expect(sent).toEqual(["\x03"]);
    expect(ctrl.getAttribute("aria-pressed")).toBe("false");

    click(keyButton("C"));
    expect(sent).toEqual(["\x03", "c"]);

    click(alt);
    click(keyButton("C"));
    expect(sent).toEqual(["\x03", "c", "\x1bc"]);
    expect(alt.getAttribute("aria-pressed")).toBe("false");

    click(ctrl);
    click(alt);
    click(keyButton("C"));
    expect(sent).toEqual(["\x03", "c", "\x1bc", "\x1b\x03"]);
    expect(ctrl.getAttribute("aria-pressed")).toBe("false");
    expect(alt.getAttribute("aria-pressed")).toBe("false");
  });

  it("composes Alt with navigation keys as an ESC prefix", () => {
    renderBar();
    click(buttonByAria("Alt modifier"));
    click(keyButton("↑"));
    expect(sent).toEqual(["\x1b\x1b[A"]);
  });

  it("keyboard button clears modifiers and focuses the terminal without sending input", () => {
    renderBar();
    click(buttonByAria("Ctrl modifier"));
    click(buttonByAria("Alt modifier"));
    click(buttonByAria("Focus the terminal and open the system keyboard"));
    expect(focused).toBe(1);
    expect(sent).toEqual([]);
    expect(buttonByAria("Ctrl modifier").getAttribute("aria-pressed")).toBe("false");
    expect(buttonByAria("Alt modifier").getAttribute("aria-pressed")).toBe("false");
  });

  it("dismiss button blurs the focused terminal input and later bar keys do not refocus it", () => {
    renderBar();
    const textarea = document.createElement("textarea");
    document.body.appendChild(textarea);
    try {
      textarea.focus();
      expect(document.activeElement).toBe(textarea);

      const dismiss = buttonByAria("Hide the system keyboard");
      const pointerDown = new Event("pointerdown", { bubbles: true, cancelable: true });
      act(() => {
        dismiss.dispatchEvent(pointerDown);
      });
      // The press itself must not move focus; only the click handler dismisses the keyboard.
      expect(pointerDown.defaultPrevented).toBe(true);
      click(dismiss);
      expect(document.activeElement).not.toBe(textarea);
      expect(focused).toBe(0);
      expect(sent).toEqual([]);

      click(keyButton("Esc"));
      expect(sent).toEqual(["\x1b"]);
      expect(document.activeElement).not.toBe(textarea);
      expect(focused).toBe(0);
    } finally {
      textarea.remove();
    }
  });

  it("dismiss button leaves focus alone when no editable element has it", () => {
    renderBar();
    const other = document.createElement("button");
    document.body.appendChild(other);
    try {
      other.focus();
      click(buttonByAria("Hide the system keyboard"));
      expect(document.activeElement).toBe(other);
    } finally {
      other.remove();
    }
  });
});

describe("TerminalKeysBar configuration", () => {
  it("opens an accessible dialog without arbitrary escape-sequence inputs", () => {
    renderBar();
    const config = buttonByAria("Configure terminal keys");
    expect(config.getAttribute("aria-haspopup")).toBe("dialog");
    expect(config.getAttribute("aria-expanded")).toBe("false");
    openConfig();
    const modal = dialog();
    expect(modal).not.toBeNull();
    expect(modal!.getAttribute("aria-label")).toBe("Terminal key settings");
    expect(config.getAttribute("aria-expanded")).toBe("true");
    expect(modal!.querySelectorAll('input[type="text"], textarea')).toHaveLength(0);
    expect(modal!.textContent).toContain("^[[5~");
  });

  it("disables a key, persists the choice, and hides it from the bar", () => {
    renderBar();
    openConfig();
    toggleCheckbox(dialog()!, 'Show "Page up" in the key bar');
    expect(barLabels()).not.toContain("PgUp");
    expect(JSON.parse(localStorage.getItem(STORAGE_KEY) ?? "null")).toEqual(
      DEFAULT_TERMINAL_KEY_IDS.filter((id) => id !== "pageup"),
    );
  });

  it("re-enables a catalog-only key at the end of the bar", () => {
    renderBar();
    openConfig();
    toggleCheckbox(dialog()!, 'Show "Ctrl+U (delete to line start)" in the key bar');
    const labels = barLabels();
    expect(labels[labels.length - 3]).toBe("^U");
    expect(JSON.parse(localStorage.getItem(STORAGE_KEY) ?? "null")).toEqual([
      ...DEFAULT_TERMINAL_KEY_IDS,
      "ctrl-u",
    ]);
  });

  it("reorders enabled keys and persists the new order", () => {
    renderBar();
    openConfig();
    click(buttonByAria("Move Ctrl+C (interrupt) down"));
    expect(barLabels().slice(2, 5)).toEqual(["Tab", "^C", "Esc"]);
    const stored = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? "null") as string[];
    expect(stored.slice(0, 3)).toEqual(["tab", "ctrl-c", "escape"]);
    click(buttonByAria("Move Ctrl+C (interrupt) up"));
    expect(barLabels().slice(2, 5)).toEqual(["^C", "Tab", "Esc"]);
  });

  it("reset restores the defaults and clears the stored config", () => {
    renderBar();
    openConfig();
    toggleCheckbox(dialog()!, 'Show "Page up" in the key bar');
    toggleCheckbox(dialog()!, 'Show "Page down" in the key bar');
    expect(localStorage.getItem(STORAGE_KEY)).not.toBeNull();
    click([...dialog()!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Restore defaults")!);
    expect(localStorage.getItem(STORAGE_KEY)).toBeNull();
    expect(barLabels().slice(2)).toEqual([
      "^C",
      "Tab",
      "Esc",
      "↑",
      "↓",
      "←",
      "→",
      "^D",
      "^Z",
      "^L",
      "^R",
      "Home",
      "End",
      "PgUp",
      "PgDn",
      "Commands",
      "",
    ]);
  });

  it("keeps the configured keys across remounts (per-device persistence)", () => {
    renderBar();
    openConfig();
    toggleCheckbox(dialog()!, 'Show "Page up" in the key bar');
    click(buttonByAria("Move Escape down"));
    const before = barLabels();
    mounted!.unmount();

    renderBar();
    expect(barLabels()).toEqual(before);
    expect(barLabels()).not.toContain("PgUp");
  });

  it("falls back to defaults when the stored config is corrupt", () => {
    localStorage.setItem(STORAGE_KEY, "{not json");
    renderBar();
    expect(barLabels().slice(2, 4)).toEqual(["^C", "Tab"]);

    mounted!.unmount();
    localStorage.setItem(STORAGE_KEY, JSON.stringify(["bogus", "escape", "escape", 42]));
    renderBar();
    expect(barLabels().slice(2)).toEqual(["Esc", "Commands", ""]);
    expect(barLabels()).toHaveLength(2 + 3);
  });

  it("keeps focus on the toggled checkbox after it moves between sections", () => {
    renderBar();
    openConfig();
    toggleCheckbox(dialog()!, 'Show "Page up" in the key bar');
    const active = document.activeElement;
    expect(active?.getAttribute("aria-label")).toBe('Show "Page up" in the key bar');
    expect(dialog()!.contains(active)).toBe(true);

    toggleCheckbox(dialog()!, 'Show "Page up" in the key bar');
    expect(document.activeElement?.getAttribute("aria-label")).toBe('Show "Page up" in the key bar');
    expect(dialog()!.contains(document.activeElement)).toBe(true);
  });

  it("keeps focus on the reorder button, falling back to the checkbox at the boundary", () => {
    renderBar();
    openConfig();
    click(buttonByAria("Move Ctrl+C (interrupt) down"));
    expect(document.activeElement?.getAttribute("aria-label")).toBe("Move Ctrl+C (interrupt) down");
    expect(dialog()!.contains(document.activeElement)).toBe(true);

    click(buttonByAria("Move Page up down"));
    expect(document.activeElement?.getAttribute("aria-label")).toBe('Show "Page up" in the key bar');
    expect(dialog()!.contains(document.activeElement)).toBe(true);
  });

  it("closes the dialog with Escape and with the done button", async () => {
    renderBar();
    openConfig();
    expect(dialog()).not.toBeNull();
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(dialog()).toBeNull();
    expect(document.activeElement?.getAttribute("aria-label")).toBe("Configure terminal keys");

    openConfig();
    click([...dialog()!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Done")!);
    expect(dialog()).toBeNull();
    expect(buttonByAria("Configure terminal keys").getAttribute("aria-expanded")).toBe("false");
  });

  it("Escape still closes after a toggle moved focus across sections", async () => {
    renderBar();
    openConfig();
    toggleCheckbox(dialog()!, 'Show "Page up" in the key bar');
    expect(dialog()!.contains(document.activeElement)).toBe(true);
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(dialog()).toBeNull();
    expect(document.activeElement?.getAttribute("aria-label")).toBe("Configure terminal keys");
  });

  it("modifier state is cleared when the config dialog opens", () => {
    renderBar();
    click(buttonByAria("Ctrl modifier"));
    openConfig();
    expect(buttonByAria("Ctrl modifier").getAttribute("aria-pressed")).toBe("false");
    expect(sent).toEqual([]);
  });
});
