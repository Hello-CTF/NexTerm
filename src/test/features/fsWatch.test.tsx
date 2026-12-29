/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, mount, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  watch: vi.fn(),
  unwatch: vi.fn(),
  listenEvent: vi.fn(),
}));

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    fsApi: {
      ...actual.fsApi,
      watch: mocks.watch,
      unwatch: mocks.unwatch,
    },
  };
});

vi.mock("../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/events")>()),
  listenEvent: mocks.listenEvent,
}));

import { useFsWatch } from "../../features/files/fsWatch";

let mounted: MountedView | undefined;

function setHidden(hidden: boolean): void {
  Object.defineProperty(document, "hidden", { configurable: true, value: hidden });
  document.dispatchEvent(new Event("visibilitychange"));
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.clearAllMocks();
  mocks.watch.mockResolvedValue({ mode: "native", channel: "sftp" });
  mocks.unwatch.mockResolvedValue(undefined);
  mocks.listenEvent.mockResolvedValue(() => {});
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  Reflect.deleteProperty(document, "hidden");
  vi.useRealTimers();
});

describe("useFsWatch", () => {
  it("bails out of React re-renders when renewed status is unchanged", async () => {
    let renders = 0;
    function Probe() {
      renders += 1;
      const status = useFsWatch("s1", ["/srv"], true);
      return createElement("div", null, status?.mode ?? "none");
    }

    mounted = mount(createElement(Probe));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(mocks.watch).toHaveBeenCalledTimes(1);
    const rendersAfterInitial = renders;

    // Two 20s renewals returning identical status must not trigger any re-render.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(40_000);
    });
    expect(mocks.watch).toHaveBeenCalledTimes(3);
    expect(renders).toBe(rendersAfterInitial);

    // A genuinely changed status still updates and re-renders.
    mocks.watch.mockResolvedValue({ mode: "poll", channel: "sftp", reason: "limit" });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000);
    });
    expect(renders).toBe(rendersAfterInitial + 1);
    expect(mounted.container.textContent).toBe("poll");
  });

  it("pauses the 20s renewal timer while document.hidden and renews immediately on visibility resume", async () => {
    function Probe() {
      useFsWatch("s1", ["/srv"], true);
      return null;
    }

    mounted = mount(createElement(Probe));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(mocks.watch).toHaveBeenCalledTimes(1);

    // Hide the document: no renewals should fire while hidden.
    act(() => setHidden(true));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(mocks.watch).toHaveBeenCalledTimes(1);

    // Become visible again: immediate renewal, then regular 20s cadence resumes.
    act(() => setHidden(false));
    await flush();
    expect(mocks.watch).toHaveBeenCalledTimes(2);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000);
    });
    expect(mocks.watch).toHaveBeenCalledTimes(3);
  });
});
