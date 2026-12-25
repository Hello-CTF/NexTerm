/** @vitest-environment jsdom */

import { afterEach, describe, expect, it, vi } from "vitest";
import { engineTooOld, showEngineTooOld } from "../app/unsupportedEngine";

afterEach(() => {
  document.body.replaceChildren();
  document.body.removeAttribute("style");
});

describe("an engine without cascade layers", () => {
  it("is told apart from one that has them", () => {
    vi.stubGlobal("CSSLayerBlockRule", undefined);
    delete (window as { CSSLayerBlockRule?: unknown }).CSSLayerBlockRule;
    expect(engineTooOld()).toBe(true);
    vi.stubGlobal("CSSLayerBlockRule", class {});
    expect(engineTooOld()).toBe(false);
  });

  it("gets a message that says what to update instead of the interface", () => {
    const root = document.body.appendChild(document.createElement("div"));
    root.append("half a page");
    showEngineTooOld(root);
    const alert = root.querySelector('[role="alert"]');
    expect(root.children).toHaveLength(1);
    expect(alert?.textContent).toContain("iOS or iPadOS 15.4, macOS 12.3 or later");
    expect(root.textContent).not.toContain("half a page");
  });
});
