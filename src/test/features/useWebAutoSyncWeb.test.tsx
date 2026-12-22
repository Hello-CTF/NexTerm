/** @vitest-environment jsdom */
// Browser auto-sync: the periodic round pauses while the page is hidden, and the sync://status echo of the round's
// own apply/push does not start another full round.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement } from "react";
import { flush, mount, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    listenEvent: vi.fn(),
    statusHandlers: [] as ((payload?: { applied?: boolean }) => void)[],
    runWebSync: vi.fn(),
    kindOptInGet: vi.fn(),
  };
});

vi.mock("../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/events")>()),
  listenEvent: mocks.listenEvent,
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, syncApi: { ...actual.syncApi, kindOptInGet: mocks.kindOptInGet } };
});
vi.mock("../../features/settings/SyncCard", () => ({ runWebSync: mocks.runWebSync }));
vi.mock("../../app/preferences", () => ({
  createHttpPreferenceStore: vi.fn(() => ({})),
  registerAccountPreferenceStore: vi.fn(),
}));

import { useWebAutoSync } from "../../features/settings/useWebAutoSync";
import { useAuth } from "../../features/auth/store";

function Probe() {
  useWebAutoSync();
  return null;
}

function result(applied: number, pushed: number) {
  return { applied, pushed, lastSuccessAt: Date.now(), local: [], remote: [], undecryptableIds: [], undecryptableEntries: [], warnings: [] };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

function setHidden(hidden: boolean) {
  Object.defineProperty(document, "hidden", { configurable: true, get: () => hidden });
}

describe("useWebAutoSync", () => {
  let view: MountedView | undefined;

  beforeEach(() => {
    vi.clearAllMocks();
    vi.useFakeTimers();
    setHidden(false);
    mocks.statusHandlers.length = 0;
    mocks.kindOptInGet.mockResolvedValue({});
    mocks.listenEvent.mockImplementation((event: string, handler: (payload?: { applied?: boolean }) => void) => {
      if (event === "sync://status") mocks.statusHandlers.push(handler);
      return Promise.resolve(() => {});
    });
    useAuth.setState({ user: { id: "u1" } as never, dek: new Uint8Array([1]) });
  });

  afterEach(() => {
    view?.unmount();
    view = undefined;
    vi.useRealTimers();
    setHidden(false);
  });

  const start = async () => {
    const qc = new QueryClient();
    view = mount(createElement(QueryClientProvider, { client: qc }, createElement(Probe)));
    await flush();
  };

  it("drops the status echo of a round that pushed, during and right after it", async () => {
    const round = deferred<ReturnType<typeof result>>();
    mocks.runWebSync.mockReturnValueOnce(round.promise).mockResolvedValue(result(0, 0));
    await start();
    expect(mocks.runWebSync).toHaveBeenCalledTimes(1);

    mocks.statusHandlers.at(-1)?.({});
    round.resolve(result(0, 2));
    await flush();
    mocks.statusHandlers.at(-1)?.({});
    await flush();

    expect(mocks.runWebSync).toHaveBeenCalledTimes(1);
  });

  it("reruns for a status event that arrived during a round that changed nothing", async () => {
    const round = deferred<ReturnType<typeof result>>();
    mocks.runWebSync.mockReturnValueOnce(round.promise).mockResolvedValue(result(0, 0));
    await start();

    mocks.statusHandlers.at(-1)?.({});
    round.resolve(result(0, 0));
    await flush();
    await flush();

    expect(mocks.runWebSync).toHaveBeenCalledTimes(2);
  });

  it("starts a round for a status event outside a round", async () => {
    mocks.runWebSync.mockResolvedValue(result(0, 0));
    await start();
    expect(mocks.runWebSync).toHaveBeenCalledTimes(1);

    mocks.statusHandlers.at(-1)?.({});
    await flush();

    expect(mocks.runWebSync).toHaveBeenCalledTimes(2);
  });

  it("does not run the periodic round while the page is hidden", async () => {
    mocks.runWebSync.mockResolvedValue(result(0, 0));
    await start();
    expect(mocks.runWebSync).toHaveBeenCalledTimes(1);

    setHidden(true);
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(180_000);
    expect(mocks.runWebSync).toHaveBeenCalledTimes(1);

    setHidden(false);
    document.dispatchEvent(new Event("visibilitychange"));
    await flush();
    expect(mocks.runWebSync).toHaveBeenCalledTimes(2);
  });

  it("sends edits made just before the page is hidden", async () => {
    mocks.runWebSync.mockResolvedValue(result(0, 0));
    view = mount(createElement(QueryClientProvider, { client: new QueryClient() }, createElement(Probe)));
    await flush();
    const before = mocks.runWebSync.mock.calls.length;
    const state = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    setHidden(true);
    document.dispatchEvent(new Event("visibilitychange"));
    await flush();
    state.mockRestore();
    expect(mocks.runWebSync.mock.calls.length).toBe(before + 1);
  });
});
