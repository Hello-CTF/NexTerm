/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, mount, type MountedView } from "../reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    status: vi.fn(),
    listenEvent: vi.fn(),
    statusHandlers: new Set<() => void>(),
    roundHandlers: new Set<() => void>(),
  };
});

vi.mock("../../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../ipc/commands")>();
  return {
    ...actual,
    syncApi: { ...actual.syncApi, status: mocks.status },
  };
});

vi.mock("../../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../ipc/events")>()),
  listenEvent: mocks.listenEvent,
}));

import { resetSyncEncryptionForTest, useSyncEncryption } from "../../../features/e2ee/useSyncEncryption";

let mounted: MountedView | undefined;

function setHidden(hidden: boolean): void {
  Object.defineProperty(document, "hidden", { configurable: true, value: hidden });
  document.dispatchEvent(new Event("visibilitychange"));
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.statusHandlers.clear();
  mocks.roundHandlers.clear();
  resetSyncEncryptionForTest();
  mocks.status.mockResolvedValue({
    configured: true,
    loggedIn: true,
    username: "alice",
    userId: "u1",
    seq: 1,
    verifiedAt: 1,
    lastError: "",
    encryption: "active",
  });
  mocks.listenEvent.mockImplementation((topic: string, handler: () => void) => {
    const set = topic === "sync://round-complete" ? mocks.roundHandlers : mocks.statusHandlers;
    set.add(handler);
    return Promise.resolve(() => set.delete(handler));
  });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  resetSyncEncryptionForTest();
  Reflect.deleteProperty(document, "hidden");
});

describe("useSyncEncryption shared store", () => {
  it("shares one event subscription and one initial status read across multiple consumers", async () => {
    function Consumer({ id }: { id: string }) {
      const { status } = useSyncEncryption();
      return createElement("div", { "data-id": id }, status?.encryption ?? "none");
    }

    mounted = mount(createElement("div", null, createElement(Consumer, { id: "a" }), createElement(Consumer, { id: "b" })));
    await flush();

    expect(mocks.listenEvent).toHaveBeenCalledTimes(2); // 1 sync://status + 1 sync://round-complete
    expect(mocks.status).toHaveBeenCalledTimes(1);
    expect(mounted.container.textContent).toBe("activeactive");

    mounted.unmount();
    mounted = undefined;
    expect(mocks.statusHandlers.size).toBe(0);
    expect(mocks.roundHandlers.size).toBe(0);
  });

  it("defers sync://round-complete refreshes while document.hidden and refreshes once visible again", async () => {
    function Consumer() {
      const { status } = useSyncEncryption();
      return createElement("div", null, status?.encryption ?? "none");
    }

    mounted = mount(createElement(Consumer));
    await flush();
    expect(mocks.status).toHaveBeenCalledTimes(1);

    act(() => setHidden(true));
    mocks.status.mockResolvedValue({
      configured: true,
      loggedIn: true,
      username: "alice",
      userId: "u1",
      seq: 2,
      verifiedAt: 1,
      lastError: "",
      encryption: "disabled",
    });
    act(() => mocks.roundHandlers.forEach((h) => h()));
    act(() => mocks.roundHandlers.forEach((h) => h()));
    await flush();
    expect(mocks.status).toHaveBeenCalledTimes(1);

    act(() => setHidden(false));
    await flush();
    expect(mocks.status).toHaveBeenCalledTimes(2);
    expect(mounted.container.textContent).toBe("disabled");
  });
});
