/** @vitest-environment jsdom */
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, mount, type MountedView } from "../features/reactTestUtils";
import { Combobox } from "../../ui/Combobox";
import { DownloadProgress } from "../../ui/DownloadProgress";
import { popupPlacement, Select } from "../../ui/Select";

let mounted: MountedView | undefined;
afterEach(() => { mounted?.unmount(); mounted = undefined; });

describe("select controls", () => {
  it("selects an option with the mouse and exposes listbox semantics", () => {
    const onChange = vi.fn();
    mounted = mount(createElement(Select, {
      ariaLabel: "模型精度", value: "int8", onChange,
      options: [{ value: "int8", label: "INT8" }, { value: "fp32", label: "FP32", description: "精度优先" }],
    }));
    const trigger = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="模型精度"]')!;
    expect(trigger.getAttribute("aria-haspopup")).toBe("listbox");
    click(trigger);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    const option = [...mounted.container.querySelectorAll<HTMLElement>('[role="option"]')].find((item) => item.textContent?.includes("FP32"));
    click(option!);
    expect(onChange).toHaveBeenCalledWith("fp32");
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
  });

  it("places the list from the trigger, above it when there is no room below", () => {
    mounted = mount(createElement(Select, {
      ariaLabel: "位置", value: "a", onChange: vi.fn(), title: "选择位置",
      options: [{ value: "a", label: "A" }, { value: "b", label: "B" }],
    }));
    const trigger = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="位置"]')!;
    expect(trigger.title).toBe("选择位置");
    const rect = (top: number) => () => ({ top, bottom: top + 30, left: 40, right: 240, width: 200, height: 30, x: 40, y: top, toJSON: () => ({}) }) as DOMRect;
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 600 });

    trigger.getBoundingClientRect = rect(100);
    click(trigger);
    const below = mounted.container.querySelector<HTMLElement>('[role="listbox"]')!;
    expect(below.style.position === "" || below.style.position === "fixed").toBe(true);
    expect(below.style.top).toBe("134px");
    expect(below.style.bottom).toBe("");
    click(trigger);

    trigger.getBoundingClientRect = rect(560);
    click(trigger);
    const above = mounted.container.querySelector<HTMLElement>('[role="listbox"]')!;
    expect(above.style.bottom).toBe("44px");
    expect(above.style.top).toBe("");
  });

  it("does not reopen when it sits inside a label and an option is clicked", () => {
    const onChange = vi.fn();
    mounted = mount(createElement("label", null,
      createElement("span", null, "Source"),
      createElement(Select, {
        ariaLabel: "Source", value: "a", onChange,
        options: [{ value: "a", label: "A" }, { value: "b", label: "B" }],
      })));
    const trigger = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="来源"]')!;
    click(trigger);
    const option = [...mounted.container.querySelectorAll<HTMLElement>('[role="option"]')].find((item) => item.textContent?.includes("B"))!;
    // A real click is cancelable; the shared click() helper is not, and a label only skips a canceled click.
    act(() => { option.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true })); });
    expect(onChange).toHaveBeenCalledWith("b");
    // A label would forward the click to its control and open the list again.
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(mounted.container.querySelector('[role="listbox"]')).toBeNull();
  });

  it("passes the validation state to the control", () => {
    mounted = mount(createElement("div", null,
      createElement(Select, {
        ariaLabel: "Rules", value: "a", onChange: vi.fn(), ariaInvalid: true, ariaDescribedBy: "rule-hint",
        options: [{ value: "a", label: "A" }],
      })));
    const trigger = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="规则"]')!;
    expect(trigger.getAttribute("aria-invalid")).toBe("true");
    expect(trigger.getAttribute("aria-describedby")).toBe("rule-hint");
  });

  it("closes when the page scrolls outside the list", () => {
    mounted = mount(createElement(Select, {
      ariaLabel: "Scrolling", value: "a", onChange: vi.fn(),
      options: [{ value: "a", label: "A" }, { value: "b", label: "B" }],
    }));
    const trigger = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="滚动"]')!;
    click(trigger);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    act(() => { mounted!.container.querySelector('[role="listbox"]')!.dispatchEvent(new Event("scroll", { bubbles: true })); });
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    act(() => { document.body.dispatchEvent(new Event("scroll", { bubbles: true })); });
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
  });

  it("places the list again on a resize while the trigger is on screen and closes it otherwise", () => {
    mounted = mount(createElement(Select, {
      ariaLabel: "Collapse", value: "a", onChange: vi.fn(),
      options: [{ value: "a", label: "A" }, { value: "b", label: "B" }],
    }));
    const trigger = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="折叠"]')!;
    const rect = (top: number) => () => ({ top, bottom: top + 30, left: 40, right: 240, width: 200, height: 30, x: 40, y: top, toJSON: () => ({}) }) as DOMRect;
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 600 });
    trigger.getBoundingClientRect = rect(100);
    click(trigger);
    const list = () => mounted!.container.querySelector<HTMLElement>('[role="listbox"]');
    expect(list()!.style.top).toBe("134px");

    // Unfolding moves the trigger; the list follows it instead of closing.
    trigger.getBoundingClientRect = rect(300);
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 900 });
    act(() => { window.dispatchEvent(new Event("resize")); });
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(list()!.style.top).toBe("334px");

    // Folding leaves the trigger below the new viewport: the list closes.
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 250 });
    act(() => { window.dispatchEvent(new Event("resize")); });
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(list()).toBeNull();
  });

  it("supports keyboard navigation without moving focus into the popup", () => {
    const onChange = vi.fn();
    mounted = mount(createElement(Select, {
      ariaLabel: "模型精度", value: "int8", onChange,
      options: [{ value: "int8", label: "INT8" }, { value: "fp32", label: "FP32" }],
    }));
    const trigger = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="模型精度"]')!;
    act(() => {
      trigger.focus();
      trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    });
    expect(document.activeElement).toBe(trigger);
    expect(trigger.getAttribute("aria-activedescendant")).toBeTruthy();
    act(() => { trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })); });
    act(() => { trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); });
    expect(onChange).toHaveBeenCalledWith("fp32");
  });

  it("keeps combobox input editable while offering styled presets", () => {
    const onChange = vi.fn();
    mounted = mount(createElement(Combobox, {
      ariaLabel: "Reasoning effort", value: "high", onChange,
      options: [{ value: "low" }, { value: "medium" }, { value: "high" }],
    }));
    const input = mounted.container.querySelector<HTMLInputElement>('input[role="combobox"]')!;
    act(() => { input.focus(); });
    expect(input.getAttribute("aria-expanded")).toBe("true");
    const option = [...mounted.container.querySelectorAll<HTMLElement>('[role="option"]')].find((item) => item.textContent === "medium");
    click(option!);
    expect(onChange).toHaveBeenCalledWith("medium");
  });

  it("keeps the list inside a short or narrow viewport", () => {
    // Little room on both sides: the list takes the larger side and its height never exceeds that room.
    const short = popupPlacement({ left: 40, top: 120, bottom: 150, width: 200 }, { width: 600, height: 300 });
    expect(short.top).toBe(154);
    expect(short.bottom).toBeUndefined();
    expect(short.maxHeight).toBe(300 - 150 - 4 - 8);
    const flipped = popupPlacement({ left: 40, top: 200, bottom: 230, width: 200 }, { width: 600, height: 300 });
    expect(flipped.bottom).toBe(300 - 200 + 4);
    expect(flipped.maxHeight).toBe(200 - 4 - 8);
    // A trigger near the right edge of a 280px cover screen: the list moves left and may not grow past the edge.
    const narrow = popupPlacement({ left: 150, top: 100, bottom: 130, width: 120 }, { width: 280, height: 653 });
    expect(narrow.left).toBe(280 - 180 - 8);
    expect(narrow.minWidth).toBe(180);
    expect(narrow.maxWidth).toBe(180);
    const tiny = popupPlacement({ left: 0, top: 100, bottom: 130, width: 300 }, { width: 150, height: 653 });
    expect(tiny.left).toBe(8);
    expect(tiny.minWidth).toBe(134);
  });

  it("places the combobox list from its input and closes it on an outside scroll", () => {
    mounted = mount(createElement(Combobox, {
      ariaLabel: "Ports", value: "22", onChange: vi.fn(),
      options: Array.from({ length: 40 }, (_, index) => ({ value: String(index) })),
    }));
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 600 });
    const root = mounted.container.querySelector<HTMLElement>(".nx-select-root")!;
    root.getBoundingClientRect = () => ({ top: 560, bottom: 590, left: 40, right: 240, width: 200, height: 30, x: 40, y: 560, toJSON: () => ({}) }) as DOMRect;
    const input = mounted.container.querySelector<HTMLInputElement>('input[role="combobox"]')!;
    act(() => { input.focus(); });
    const list = mounted.container.querySelector<HTMLElement>('[role="listbox"]')!;
    expect(list.style.bottom).toBe("44px");
    expect(list.style.maxHeight).toBe("280px");
    act(() => { document.body.dispatchEvent(new Event("scroll", { bubbles: true })); });
    expect(input.getAttribute("aria-expanded")).toBe("false");
  });

  it("reports determinate download progress and formatted sizes", () => {
    mounted = mount(createElement(DownloadProgress, { label: "正在下载 INT8", transferred: 512 * 1024, total: 1024 * 1024 }));
    const progress = mounted.container.querySelector('[role="progressbar"]')!;
    expect(progress.getAttribute("aria-valuenow")).toBe("50");
    expect(mounted.container.textContent).toContain("50% · 512 KiB / 1.0 MiB");
  });
});
