/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement, Fragment } from "react";
import { flush, mount, type MountedView } from "../features/reactTestUtils";

const mocks = vi.hoisted(() => ({
  cancel: vi.fn(),
  takeoverExit: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ipc/commands", () => ({
  aiApi: { takeoverCancel: mocks.cancel, takeoverExit: mocks.takeoverExit },
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: {},
}));

import { TakeoverBanner } from "../../app/TakeoverBanner";
import { DialogHost } from "../../ui/DialogHost";
import { useUi, type TakeoverState } from "../../app/store";
import { resetAllKeybindings, setKeybinding } from "../../app/keybindings";

const takeover: TakeoverState = {
  tabId: "terminal-1",
  jobId: "job-1",
  token: "ownership-token",
  task: "Check service status",
  allowWrite: true,
  startedAt: Date.now(),
};

function keyDown(key: string, init: KeyboardEventInit = {}): void {
  const event = new KeyboardEvent("keydown", {
    key,
    bubbles: true,
    cancelable: true,
    ...init,
  });
  act(() => {
    window.dispatchEvent(event);
  });
}

const RECLAIM_CHORD: KeyboardEventInit = { ctrlKey: true, shiftKey: true };

function reclaimKey(init: KeyboardEventInit = {}): void {
  keyDown("E", { ...RECLAIM_CHORD, ...init });
}

describe("takeover accessibility and overlay priority", () => {
  let mounted: MountedView | undefined;

  beforeEach(() => {
    vi.clearAllMocks();
    mocks.cancel.mockResolvedValue(undefined);
    mocks.takeoverExit.mockResolvedValue(undefined);
    document.body.replaceChildren();
    useUi.setState({
      takeover,
      appDialog: null,
      appChoice: null,
      textPrompt: null,
      toasts: [],
      pushToast: mocks.toast,
    });
  });

  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
    resetAllKeybindings();
    useUi.setState({ takeover: null, appDialog: null, toasts: [] });
    document.body.replaceChildren();
  });

  it("announces the reclaim key by default and omits it when unbound", async () => {
    mounted = mount(createElement(TakeoverBanner));
    const status = () => mounted?.container.querySelector('[role="status"]');
    expect(status()?.textContent).toContain("Press Ctrl+Shift+E to take back control.");
    expect(status()?.textContent).not.toContain("Unbound");

    act(() => setKeybinding("reclaimTakeover", null));
    expect(status()?.textContent).not.toContain("Unbound");
    expect(status()?.textContent).not.toContain("Press ");
    expect(status()?.textContent).toContain("Can take back control.");
    const reclaimButton = [...(mounted.container.querySelectorAll("button") ?? [])].find(
      (b) => b.getAttribute("aria-keyshortcuts") !== null,
    );
    expect(reclaimButton).toBeUndefined();
  });

  it("announces the static takeover state without making the timer live", async () => {
    mounted = mount(createElement(TakeoverBanner));
    const region = mounted.container.querySelector('[role="region"]');
    const status = mounted.container.querySelector('[role="status"]');

    expect(region?.getAttribute("aria-label")).toBe("AI terminal take-over status");
    expect(region?.getAttribute("aria-live")).toBeNull();
    expect(status?.textContent).toContain("The AI is operating this terminal, Writable.");
    expect(mounted.container.querySelector('[role="timer"]')?.getAttribute("aria-label")).toContain("elapsed");

    keyDown("Escape");
    reclaimKey({ isComposing: true });
    reclaimKey({ repeat: true });
    expect(mocks.takeoverExit).not.toHaveBeenCalled();
    reclaimKey();
    await flush();
    expect(mocks.cancel).not.toHaveBeenCalled();
    expect(mocks.takeoverExit).toHaveBeenCalledExactlyOnceWith(
      "terminal-1",
      "ownership-token",
      "The user took back control with Ctrl+Shift+E",
    );
    await flush();
    expect(useUi.getState().takeover).toBeNull();
  });

  it("lets a visible dialog take priority over the reclaim shortcut", async () => {
    const resolve = vi.fn();
    mounted = mount(
      createElement(
        Fragment,
        null,
        createElement(TakeoverBanner),
        createElement(DialogHost),
      ),
    );
    act(() => {
      useUi.setState({
        appDialog: { kind: "ask", message: "Close the confirmation first", level: "warning", resolve },
      });
    });

    reclaimKey();
    expect(mocks.takeoverExit).not.toHaveBeenCalled();
    expect(useUi.getState().takeover).toEqual(takeover);
    keyDown("Escape");
    expect(resolve).toHaveBeenCalledExactlyOnceWith(false);
    expect(mocks.takeoverExit).not.toHaveBeenCalled();

    reclaimKey();
    await flush();
    expect(mocks.takeoverExit).toHaveBeenCalledOnce();
    await flush();
    expect(useUi.getState().takeover).toBeNull();
  });
});
