/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { disabledReasonProps, installDisabledReasonTap } from "../app/disabledReason";
import { useUi } from "../app/store";

const toast = vi.fn();
let uninstall: () => void;

function tap(target: Element, end = { x: 10, y: 10 }): void {
  document.elementFromPoint = () => target;
  for (const [type, x, y] of [["touchstart", 10, 10], ["touchend", end.x, end.y]] as const) {
    const event = new Event(type, { bubbles: true });
    const point = [{ clientX: x, clientY: y }];
    Object.assign(event, { touches: type === "touchstart" ? point : [], changedTouches: point });
    window.dispatchEvent(event);
  }
}

function button(props: Record<string, unknown>, text = "Delete"): HTMLButtonElement {
  const element = document.createElement("button");
  element.textContent = text;
  for (const [name, value] of Object.entries(props)) {
    if (name === "disabled") element.disabled = Boolean(value);
    else if (value !== undefined) element.setAttribute(name, String(value));
  }
  document.body.append(element);
  return element;
}

beforeEach(() => {
  toast.mockReset();
  useUi.setState({ pushToast: toast });
  uninstall = installDisabledReasonTap();
});

afterEach(() => {
  uninstall();
  document.body.replaceChildren();
});

describe("reasons of disabled controls on touch", () => {
  it("shows the given reason when the control is tapped, also through its icon", () => {
    const element = button({ ...disabledReasonProps(false, "Not permitted by the cluster") });
    const icon = document.createElement("span");
    element.append(icon);
    tap(icon);
    expect(toast).toHaveBeenCalledExactlyOnceWith("info", "Not permitted by the cluster");
  });

  it("falls back to a title that explains, not to one that repeats the name", () => {
    tap(button({ disabled: true, title: "The container has stopped" }, "Files"));
    expect(toast).toHaveBeenCalledExactlyOnceWith("info", "The container has stopped");
    tap(button({ disabled: true, title: "Redo (Ctrl+Y)", "aria-label": "Redo" }, ""));
    expect(toast).toHaveBeenCalledTimes(1);
  });

  it("stays silent for enabled controls and for a scroll that starts on a disabled one", () => {
    tap(button({ ...disabledReasonProps(true, "unused"), title: "Deletes the pod" }));
    tap(button({ ...disabledReasonProps(false, "Not permitted") }), { x: 10, y: 80 });
    expect(toast).not.toHaveBeenCalled();
  });
});
