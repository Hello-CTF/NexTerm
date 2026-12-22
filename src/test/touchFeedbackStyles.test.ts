/** @vitest-environment jsdom */

import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  declared,
  installCompiledCSS,
  requireStyleRule,
  ruleLayers,
  rulesFor,
  styleRules,
} from "./lib/cssom";

const COARSE = "(pointer: coarse)";
const NARROW = "(max-width: 820px)";
const REDUCED_MOTION = "(prefers-reduced-motion: reduce)";

let installed: HTMLStyleElement;
let rules: CSSStyleRule[];

beforeAll(async () => {
  installed = await installCompiledCSS("src/styles.css");
  rules = styleRules(installed);
});

afterAll(() => installed?.remove());

const base = (selector: string, property: string) => declared(rules, selector, property);
const coarse = (selector: string, property: string) =>
  declared(rules, selector, property, COARSE);

describe("coarse pointer hit areas", () => {
  it("rail buttons are at least 44x44", () => {
    expect(coarse(".nx-rail-btn", "width")).toBe("44px");
    expect(coarse(".nx-rail-btn", "height")).toBe("44px");
  });

  it("the touch rail fits short screens without sideways scrolling or tooltips", () => {
    // Buttons give up height down to 40px, then entries move into a menu (railFit.ts); it never scrolls sideways.
    expect(coarse(".nx-rail > .nx-rail-btn", "flex-shrink")).toBe("1");
    expect(coarse(".nx-rail > .nx-rail-btn", "min-height")).toBe("40px");
    expect(coarse(".nx-rail", "overflow-x")).toBe("hidden");
    // A tap leaves :hover stuck, so a tooltip gets content only for a hovering pointer whose last press was no touch,
    // or once a mouse was used.
    for (const selector of [".nx-rail-btn[data-tip]:hover::after", ".nx-rail-btn[data-tip]:focus-visible::after"]) {
      expect(rulesFor(rules, selector, null), selector).toEqual([]);
      expect(rulesFor(rules, `html:not([data-nx-pointer="touch"]) ${selector}`, null), selector).toEqual([]);
      expect(
        rulesFor(rules, `html:not([data-nx-pointer="touch"]) ${selector}`, "(any-hover: hover)").length,
        selector,
      ).toBeGreaterThan(0);
      expect(rulesFor(rules, `html[data-nx-pointer="mouse"] ${selector}`, null).length, selector).toBeGreaterThan(0);
    }
  });

  it("terminal key bar buttons are at least 44x44 and the bar grows to fit", () => {
    expect(coarse(".nx-terminal-key", "min-width")).toBe("44px");
    expect(coarse(".nx-terminal-key", "height")).toBe("44px");
    expect(coarse(".nx-terminal-keys", "min-height")).toBe("52px");
  });

  it("row action buttons are real non-overlapping 44x44 hit areas on their own row", () => {
    expect(coarse(".nx-row", "flex-wrap")).toBe("wrap");
    expect(coarse(".nx-row-actions", "gap")).toBe("8px");
    expect(coarse(".nx-row-actions", "flex-basis")).toBe("100%");
    expect(coarse(".nx-row-actions", "flex-wrap")).toBe("wrap");
    // The row actions and the compact "more" button share one declaration.
    expect(rulesFor(rules, ".nx-row-actions .nx-icon-btn-sm", COARSE).length).toBeGreaterThan(0);
    const more = rulesFor(rules, ".nx-icon-btn-sm.nx-row-more", COARSE).find(
      (rule) => rule.style.getPropertyValue("width").trim() === "40px",
    );
    // Compact one-line rows: a 36px visible button whose ::after extends the hit area to 44px.
    expect(more).toBeDefined();
    expect(more!.style.getPropertyValue("height").trim()).toBe("36px");
    expect(more!.style.getPropertyValue("margin")).toBe("");
    const hitArea = rulesFor(rules, ".nx-icon-btn-sm.nx-row-more::after", COARSE);
    expect(hitArea.length).toBeGreaterThan(0);
  });

  it("all icon buttons and small controls are at least 44x44", () => {
    for (const selector of [".nx-icon-btn", ".nx-icon-btn-sm", ".nx-tab-close", ".nx-tab-new"]) {
      expect(coarse(selector, "width"), selector).toBe("44px");
      expect(coarse(selector, "height"), selector).toBe("44px");
    }
    for (const selector of [".nx-btn", ".nx-btn-sm", ".nx-btn-xs", ".nx-link"]) {
      expect(coarse(selector, "min-height"), selector).toBe("44px");
    }
  });

  it("panel header text and icon buttons share one touch height", () => {
    // The asset sidebar header mixes a text button (New) with icon buttons; both must override the generic 44px rule.
    for (const selector of [".nx-panel-head .nx-btn-sm", ".nx-panel-head .nx-btn-xs", ".nx-panel-head .nx-icon-btn-sm"]) {
      expect(coarse(selector, "height"), selector).toBe("40px");
      expect(coarse(selector, "min-height"), selector).toBe("40px");
    }
    expect(coarse(".nx-panel-head .nx-icon-btn-sm", "width")).toBe("40px");
    expect(base(".nx-panel-head .nx-btn-sm", "height")).toBeUndefined();
  });

  it("terminal keys cannot be selected by a long press and a locked modifier differs from a latched one", () => {
    expect(base(".nx-terminal-key", "user-select")).toBe("none");
    const locked = base(".nx-terminal-key.is-locked", "background");
    expect(locked).toBeTruthy();
    expect(locked).not.toBe(base(".nx-terminal-key.is-active", "background"));
    expect(base(".nx-terminal-key.is-locked", "box-shadow")).toContain("inset");
  });

  it("panel headers grow to fit their touch buttons instead of a fixed desktop height", () => {
    expect(coarse(".nx-panel-head", "height")).toBe("auto");
    expect(coarse(".nx-panel-head", "min-height")).toBe("44px");
    expect(base(".nx-panel-head", "height")).toBeUndefined();
  });

  it("tab close buttons are visible on every tab on touch and still hover-revealed on desktop", () => {
    expect(coarse(".nx-tab-close", "visibility")).toBe("visible");
    expect(base(".nx-tab-close", "visibility")).toBe("hidden");
    expect(base(".nx-tab:hover .nx-tab-close", "visibility")).toBe("visible");
  });

  it("composer chip and image remove buttons get a wider touch hit area", () => {
    for (const selector of [".nx-chip-x::after", ".nx-attach-x::after"]) {
      expect(coarse(selector, "position"), selector).toBe("absolute");
      expect(coarse(selector, "content"), selector).toBeTruthy();
    }
    expect(coarse(".nx-chip-x", "position")).toBe("relative");
    expect(coarse(".nx-attach-x", "width")).toBe("22px");
    expect(base(".nx-attach-x", "width")).toBe("15px");
    expect(base(".nx-chip-x::after", "content")).toBeUndefined();
  });

  it("transfer errors wrap on touch and the file editor bar text buttons match its 40px icons", () => {
    expect(coarse(".nx-xfer-panel .nx-xfer-error", "white-space")).toBe("normal");
    expect(coarse(".nx-files-editor-bar .nx-btn-xs", "min-height")).toBe("40px");
    expect(coarse(".nx-files-editor-bar .nx-icon-btn-sm", "height")).toBe("40px");
  });

  it("desktop keeps the compact 34px rail", () => {
    expect(base(".nx-rail-btn", "width")).toBe("34px");
    expect(base(".nx-rail-btn", "height")).toBe("34px");
  });
});

describe("coarse pointer form controls", () => {
  it("inputs, selects and textareas meet the 44px convention under the utilities layer", () => {
    for (const selector of [".nx-input", ".nx-select", ".nx-textarea:not(.nx-textarea-grow)"]) {
      const rule = rulesFor(rules, selector, COARSE).find(
        (candidate) => candidate.style.getPropertyValue("min-height").trim() === "44px",
      );
      expect(rule, selector).toBeDefined();
      expect(ruleLayers(rule!)).toContain("components");
    }
    expect(coarse(".nx-check", "width")).toBe("44px");
    expect(coarse(".nx-check", "height")).toBe("44px");
  });

  it("tabs, the workspace switcher, segment items and the AI send button meet 44px", () => {
    expect(coarse(".nx-tab", "min-height")).toBe("44px");
    expect(coarse(".nx-ws-switch", "min-height")).toBe("44px");
    expect(coarse(".nx-segment-item", "min-height")).toBe("44px");
    expect(coarse(".nx-send-btn", "width")).toBe("44px");
    expect(coarse(".nx-send-btn", "height")).toBe("44px");
  });

  it("path, tree and check controls meet 44px and the pathbar grows to fit", () => {
    expect(coarse(".nx-tree-caret", "width")).toBe("40px");
    expect(coarse(".nx-tree-caret", "height")).toBe("36px");
    expect(coarse(".nx-pathbar", "height")).toBe("auto");
    expect(coarse(".nx-pathbar", "min-height")).toBe("44px");
    expect(coarse(".nx-path-crumb", "min-height")).toBe("44px");
  });

  it("desktop keeps the compact control dimensions", () => {
    expect(base(".nx-input", "height")).toBe("30px");
    expect(base(".nx-select", "height")).toBe("30px");
    // Textareas share the 30px declaration and then opt back into auto height for growth.
    expect(
      rulesFor(rules, ".nx-textarea").some(
        (rule) => rule.style.getPropertyValue("height").trim() === "30px",
      ),
    ).toBe(true);
    // Buttons keep their compact sizes as minimums, so a larger text size or a wrapped label grows them.
    expect(base(".nx-btn", "min-height")).toBe("30px");
    expect(base(".nx-btn-sm", "min-height")).toBe("26px");
    expect(base(".nx-btn-xs", "min-height")).toBe("22px");
    for (const size of [".nx-btn", ".nx-btn-sm", ".nx-btn-xs"]) expect(base(size, "height")).toBeUndefined();
    expect(base(".nx-tab", "height")).toBe("28px");
    expect(base(".nx-ws-switch", "height")).toBe("26px");
    expect(base(".nx-segment-item", "height")).toBe("24px");
    expect(base(".nx-send-btn", "width")).toBe("28px");
    expect(base(".nx-send-btn", "height")).toBe("28px");
    expect(base(".nx-check", "width")).toBe("14px");
    expect(base(".nx-tree-caret", "width")).toBe("14px");
  });
});

describe("reduced motion coverage", () => {
  it("stops spin and dot-pulse animations", () => {
    expect(declared(rules, ".animate-spin", "animation", REDUCED_MOTION)).toBe("none");
    expect(declared(rules, ".nx-dot-pulse", "animation", REDUCED_MOTION)).toBe("none");
  });
});

describe("toast placement rules", () => {
  const dock = '.nx-app[data-nx-ai="dock"] .nx-toasts';
  const left = '.nx-app[data-nx-ai="left"] .nx-toasts';
  const narrowAi = ".nx-app[data-nx-ai] .nx-toasts";
  const topOffset = "calc(var(--nx-header-stack) + 8px + var(--nx-safe-top))";

  it("keys-aware bottom offset goes through the shared keys height variable", () => {
    expect(base('.nx-app[data-nx-keys="true"] .nx-toasts', "bottom")).toContain("var(--nx-keys-h");
    expect(base(":root", "--nx-keys-h")).toBe("46px");
    expect(coarse(":root", "--nx-keys-h")).toBe("53px");
  });

  it("toasts shift left of the docked AI sidebar within the remaining space", () => {
    expect(base(dock, "right")).toContain("calc(var(--nx-right-w");
    expect(base(dock, "width")).toContain("min(380px, calc(100vw - var(--nx-right-w");
  });

  it("falls back to the top-left edge when the docked sidebar leaves too little room", () => {
    expect(base(left, "left")).toBe("8px");
    expect(base(left, "right")).toBe("auto");
    expect(base(left, "bottom")).toBe("auto");
  });

  it("caps the stack above the AI input via the measured inset variable", () => {
    for (const value of [
      base(left, "max-height"),
      declared(rules, narrowAi, "max-height", NARROW),
    ]) {
      expect(value).toMatch(/^min\(/);
      expect(value).toContain("var(--nx-ai-toast-max");
    }
  });

  it("toast top offset follows the shared header stack variable", () => {
    expect(base(":root", "--nx-header-stack")).toBe("36px");
    expect(coarse(":root", "--nx-header-stack")).toBe("47px");
    expect(base(left, "top")).toBe(topOffset);
    expect(declared(rules, narrowAi, "top", NARROW)).toBe(topOffset);
  });

  it("on narrow screens toasts move to the top-left so the AI input stays reachable", () => {
    expect(declared(rules, narrowAi, "left", NARROW)).toBe("8px");
    expect(declared(rules, narrowAi, "right", NARROW)).toBe("auto");
    expect(declared(rules, narrowAi, "bottom", NARROW)).toBe("auto");
    expect(declared(rules, narrowAi, "top", NARROW)).toBe(topOffset);
  });

  // Toasts beyond the room scroll instead of being cut off at the top; ToastStack scrolls the newest into view.
  it("toast stack is constrained in height and scrolls what does not fit", () => {
    expect(base(".nx-toasts", "max-height")).toBeTruthy();
    expect(base(".nx-toasts", "overflow-y")).toBe("auto");
    expect(base(".nx-toasts", "justify-content")).toBeFalsy();
  });
});

describe("workspace status styles", () => {
  it("status icon tones are defined for every state", () => {
    expect(base(".nx-ws-status", "display")).toBe("inline-flex");
    for (const state of ["is-ok", "is-warn", "is-bad"]) {
      const rule = requireStyleRule(rules, `.nx-ws-status.${state}`, "color");
      expect(rule.style.getPropertyValue("color").trim()).not.toBe("");
    }
  });
});
