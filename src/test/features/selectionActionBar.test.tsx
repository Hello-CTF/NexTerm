/** @vitest-environment jsdom */
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";

import {
  SelectionActionBar,
  isCoarsePointerDevice,
} from "../../features/terminal/SelectionActionBar";
import { clickButton, mount, type MountedView } from "./reactTestUtils";

function noop() {}

describe("SelectionActionBar", () => {
  let mounted: MountedView | undefined;

  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
  });

  it("renders copy, paste, and select-all actions with their own callbacks", () => {
    const onCopy = vi.fn();
    const onPaste = vi.fn();
    const onSelectAll = vi.fn();
    mounted = mount(
      createElement(SelectionActionBar, { x: 200, y: 300, onCopy, onPaste, onSelectAll }),
    );

    expect(mounted.container.querySelector(".nx-selection-bar")).not.toBeNull();
    clickButton(mounted.container, "Copy");
    clickButton(mounted.container, "Paste");
    clickButton(mounted.container, "Select all");
    expect(onCopy).toHaveBeenCalledTimes(1);
    expect(onPaste).toHaveBeenCalledTimes(1);
    expect(onSelectAll).toHaveBeenCalledTimes(1);
  });

  it("clamps horizontally within the viewport and flips below the finger near the top", () => {
    mounted = mount(
      createElement(SelectionActionBar, { x: 4, y: 20, onCopy: noop, onPaste: noop, onSelectAll: noop }),
    );
    const bar = mounted.container.querySelector(".nx-selection-bar") as HTMLElement;
    const left = Number.parseFloat(bar.style.left);
    expect(left).toBeGreaterThanOrEqual(100);
    expect(left).toBeLessThanOrEqual(window.innerWidth - 100);
    expect(bar.style.transform).toBe("translateX(-50%)");
    expect(Number.parseFloat(bar.style.top)).toBeGreaterThan(20);
  });

  it("shows only the actions it is given, and opens More below its own button", () => {
    const onMore = vi.fn();
    mounted = mount(createElement(SelectionActionBar, { x: 200, y: 300, onPaste: noop, onMore }));
    const labels = [...mounted.container.querySelectorAll("button")].map((button) => button.getAttribute("aria-label") ?? button.textContent);
    expect(labels).toEqual(["Paste", "More"]);
    act(() => mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="More"]')!.click());
    expect(onMore).toHaveBeenCalledTimes(1);
  });

  it("keeps the focus where it is when pressed", () => {
    mounted = mount(createElement(SelectionActionBar, { x: 200, y: 300, onPaste: noop }));
    const press = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
    act(() => void mounted!.container.querySelector("button")!.dispatchEvent(press));
    expect(press.defaultPrevented).toBe(true);
  });

  it("disables the gate with the default non-coarse matchMedia stub", () => {
    expect(isCoarsePointerDevice()).toBe(false);
  });
});
