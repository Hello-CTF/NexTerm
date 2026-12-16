/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { mount, flush, click, clickButton, type MountedView } from "./reactTestUtils";
import { PreviewGuestsBadge } from "../../features/terminal/PreviewGuestsBadge";
import type { PreviewViewerInfo } from "../../ipc/events";

let mounted: MountedView | undefined;

function render(viewers: PreviewViewerInfo[], blockedUntil?: number) {
  const onTakeBack = vi.fn();
  const onKick = vi.fn();
  mounted = mount(createElement(PreviewGuestsBadge, { viewers, blockedUntil, onTakeBack, onKick }));
  return { view: mounted, onTakeBack, onKick };
}

afterEach(() => {
  if (mounted?.container.isConnected) mounted.unmount();
  mounted = undefined;
  vi.useRealTimers();
});

describe("PreviewGuestsBadge", () => {
  it("names the controlling guest and takes control back in one click", async () => {
    const { view, onTakeBack } = render([
      { id: "a", ordinal: 1 },
      { id: "b", name: "Bob", ordinal: 2, controlling: true },
    ]);
    await flush();
    expect(view.container.querySelector("[data-preview-guests-toggle]")?.textContent).toContain("2 watching");
    expect(view.container.querySelector("[data-preview-guests-caret]")?.textContent).toBe("\u25BE");
    expect(view.container.querySelector("[data-preview-guests-controller]")?.textContent).toBe("Bob is in control");
    clickButton(view.container, "Take back control");
    expect(onTakeBack).toHaveBeenCalledTimes(1);
  });

  it("offers no take-back while nobody controls", async () => {
    const { view } = render([{ id: "a", ordinal: 1 }]);
    await flush();
    expect(view.container.querySelector("[data-preview-guests-take-back]")).toBeNull();
    expect(view.container.querySelector("[data-preview-guests-controller]")).toBeNull();
  });

  it("lists the viewers when expanded and kicks the chosen one", async () => {
    const { view, onKick } = render([
      { id: "a", ordinal: 1, controlling: true },
      { id: "b", name: "Bob", ordinal: 2 },
    ]);
    await flush();
    expect(view.container.querySelector("[data-preview-guests-list]")).toBeNull();
    click(view.container.querySelector("[data-preview-guests-toggle]")!);
    await flush();
    expect(view.container.querySelector("[data-preview-guests-caret]")?.textContent).toBe("\u25B4");
    const rows = [...view.container.querySelectorAll("[data-preview-guest]")].map((row) => row.textContent);
    expect(rows).toEqual(["Guest 1In controlRemove", "BobRemove"]);
    expect(view.container.querySelector("[data-preview-guests-note]")?.textContent).toContain("names are not verified");
    expect(view.container.querySelector("[data-preview-guests-list] [data-preview-guests-note]")).toBeNull();
    expect(view.container.querySelector("[data-preview-guests-rejoin]")?.textContent).toBe("A removed viewer can rejoin unless the link is revoked.");
    expect(view.container.querySelector('[data-preview-guest-kick="b"]')?.getAttribute("aria-label")).toBe("Remove Bob");
    click(view.container.querySelector('[data-preview-guest-kick="b"]')!);
    expect(onKick).toHaveBeenCalledWith("b");
  });

  it("shows the take-back cooldown until it runs out", async () => {
    vi.useFakeTimers();
    const { view } = render([{ id: "a", ordinal: 1 }], Date.now() + 5_000);
    expect(view.container.querySelector("[data-preview-guests-blocked]")).not.toBeNull();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(view.container.querySelector("[data-preview-guests-blocked]")).toBeNull();
  });
});
