/** @vitest-environment jsdom */

import { act, createElement, type ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { click, mount, type MountedView } from "./features/reactTestUtils";
import { handleAndroidBack } from "../app/androidBack";
import { Modal } from "../ui/Modal";

let mounted: MountedView | undefined;
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  document.body.replaceChildren();
});

function open(props: Partial<Parameters<typeof Modal>[0]>, children?: ReactNode) {
  const onClose = vi.fn();
  mounted = mount(createElement("div", null,
    createElement("button", { id: "behind" }, "behind"),
    createElement(Modal, { onClose, "aria-label": "Test", ...props } as Parameters<typeof Modal>[0],
      children ?? [createElement("button", { key: 1, id: "first" }, "first"), createElement("button", { key: 2, id: "last" }, "last")]),
  ));
  return onClose;
}

const byId = (id: string) => document.getElementById(id) as HTMLElement;

function press(target: EventTarget, key: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
  act(() => { target.dispatchEvent(event); });
  return event;
}

describe("Modal", () => {
  it("moves the focus in, keeps Tab inside and makes the page behind it inert", () => {
    open({});
    expect(document.activeElement).toBe(byId("first"));
    expect(byId("behind").hasAttribute("inert")).toBe(true);
    press(byId("first"), "Tab", { shiftKey: true });
    expect(document.activeElement).toBe(byId("last"));
    press(byId("last"), "Tab");
    expect(document.activeElement).toBe(byId("first"));
  });

  it("closes on Escape once, not for a held key or while an input method composes", () => {
    const onClose = open({});
    press(byId("first"), "Escape", { repeat: true });
    press(byId("first"), "Escape", { isComposing: true });
    expect(onClose).not.toHaveBeenCalled();
    press(byId("first"), "Escape");
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("closes on Escape when the focus fell to the page", () => {
    const onClose = open({});
    (document.activeElement as HTMLElement).blur();
    press(document.body, "Escape");
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("stays open when a control inside used Escape itself", () => {
    const onClose = open({}, createElement("input", { id: "field", onKeyDown: (event: { preventDefault: () => void }) => event.preventDefault() }));
    press(byId("field"), "Escape");
    expect(onClose).not.toHaveBeenCalled();
  });

  it("closes on Android back", () => {
    const onClose = open({});
    let handled = false;
    act(() => { handled = handleAndroidBack(); });
    expect(handled).toBe(true);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("closes on a click beside it only when allowed", () => {
    const onClose = open({});
    click(byId("first"));
    expect(onClose).not.toHaveBeenCalled();
    click(document.querySelector(".nx-overlay")!);
    expect(onClose).toHaveBeenCalledTimes(1);
    mounted?.unmount();
    const guarded = open({ closeOnBackdrop: false });
    click(document.querySelector(".nx-overlay")!);
    expect(guarded).not.toHaveBeenCalled();
  });

  it("ignores Escape, back and outside clicks while it cannot be closed", () => {
    open({ onClose: null });
    expect(press(byId("first"), "Escape").defaultPrevented).toBe(true);
    act(() => { expect(handleAndroidBack()).toBe(true); });
    click(document.querySelector(".nx-overlay")!);
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();
  });
});
