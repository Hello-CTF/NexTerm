/** @vitest-environment jsdom */
// Desktop auto-sync: a sync://status event that applied remote changes invalidates every synced view
// (assets/groups/snippets/credentials/vault-status) so lists show post-sync data without a remount; plain status
// and round events leave the ["sync-link"] account queries alone unless the shared sync store sees the account change.
import { beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, createElement } from "react";
import { flush, mount, type MountedView } from "./reactTestUtils";
import { useDesktopAutoSync } from "../../features/settings/useWebAutoSync";
import { resetDesktopSyncAccessForTest } from "../../features/auth/syncStatusAccess";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    wake: vi.fn(),
    listenEvent: vi.fn(),
    statusHandlers: [] as ((payload?: { applied?: boolean }) => void)[],
    roundHandlers: [] as (() => void)[],
    registerStore: vi.fn(),
    status: vi.fn(),
    linkGet: vi.fn(),
  };
});

vi.mock("../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/events")>()),
  listenEvent: mocks.listenEvent,
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    syncApi: { ...actual.syncApi, wake: mocks.wake, status: mocks.status, linkGet: mocks.linkGet },
  };
});
vi.mock("../../app/preferences", async (original) => ({
  ...(await original<typeof import("../../app/preferences")>()),
  createHttpPreferenceStore: vi.fn(() => ({})),
  registerAccountPreferenceStore: mocks.registerStore,
  terminalDefaultUsesAccount: () => false,
}));

function Probe() {
  useDesktopAutoSync();
  return null;
}

describe("useDesktopAutoSync cache refresh after sync", () => {
  let view: MountedView | undefined;

  beforeEach(() => {
    vi.clearAllMocks();
    document.body.replaceChildren();
    resetDesktopSyncAccessForTest();
    mocks.statusHandlers.length = 0;
    mocks.roundHandlers.length = 0;
    mocks.wake.mockResolvedValue(undefined);
    mocks.status.mockResolvedValue({ configured: true, loggedIn: true, userId: "u1", username: "alice", seq: 0, verifiedAt: 0, lastError: "" });
    mocks.linkGet.mockResolvedValue({ url: "https://a.example", username: "alice", insecure: false, hasPassword: true, verifiedAt: 0, lastError: "" });
    mocks.listenEvent.mockImplementation((event: string, handler: (payload?: { applied?: boolean }) => void) => {
      if (event === "sync://status") mocks.statusHandlers.push(handler);
      if (event === "sync://round-complete") mocks.roundHandlers.push(handler as () => void);
      return Promise.resolve(() => {});
    });
  });

  it("invalidates assets/asset-search/groups/snippets/credentials/vault-status when sync://status reports applied remote changes", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    for (const key of ["assets", "asset-search", "groups", "snippets", "credentials", "vault-status"]) {
      qc.setQueryData([key], []);
    }
    view = mount(createElement(QueryClientProvider, { client: qc }, createElement(Probe)));
    await flush();

    const handler = mocks.statusHandlers.at(-1);
    if (!handler) throw new Error("sync://status was not subscribed");
    handler({ applied: true });
    await flush();

    expect(mocks.wake).not.toHaveBeenCalled();
    expect(mocks.registerStore).toHaveBeenCalledTimes(1);
    for (const key of ["assets", "asset-search", "groups", "snippets", "credentials", "vault-status"]) {
      expect(qc.getQueryState([key])?.isInvalidated).toBe(true);
    }
    view.unmount();
    view = undefined;
  });

  it("leaves data views and the account queries alone on plain sync://status and round events", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    for (const key of ["assets", "groups"]) qc.setQueryData([key], []);
    qc.setQueryData(["sync-link", "identity"], null);
    view = mount(createElement(QueryClientProvider, { client: qc }, createElement(Probe)));
    await flush();
    await flush();

    const handler = mocks.statusHandlers.at(-1);
    const round = mocks.roundHandlers.at(-1);
    if (!handler || !round) throw new Error("sync events were not subscribed");
    const readsBefore = mocks.status.mock.calls.length;
    handler({});
    handler(undefined);
    round();
    await flush();
    await flush();

    expect(mocks.wake).not.toHaveBeenCalled();
    expect(mocks.registerStore).not.toHaveBeenCalled();
    expect(qc.getQueryState(["assets"])?.isInvalidated).toBe(false);
    expect(qc.getQueryState(["groups"])?.isInvalidated).toBe(false);
    expect(qc.getQueryState(["sync-link", "identity"])?.isInvalidated).toBe(false);
    // The round rereads the shared status store instead.
    expect(mocks.status.mock.calls.length).toBeGreaterThan(readsBefore);
    view.unmount();
    view = undefined;
  });

  it("invalidates the account queries when a round finds the session gone", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(["sync-link", "identity"], null);
    view = mount(createElement(QueryClientProvider, { client: qc }, createElement(Probe)));
    await flush();
    await flush();
    expect(qc.getQueryState(["sync-link", "identity"])?.isInvalidated).toBe(false);

    mocks.status.mockResolvedValue({ configured: true, loggedIn: false, seq: 0, verifiedAt: 0, lastError: "" });
    const round = mocks.roundHandlers.at(-1);
    if (!round) throw new Error("sync://round-complete was not subscribed");
    round();
    await flush();
    await flush();

    expect(qc.getQueryState(["sync-link", "identity"])?.isInvalidated).toBe(true);
    view.unmount();
    view = undefined;
  });

  it("does not let the backup poll report a logged-out read, which can fall inside a re-login", async () => {
    vi.useFakeTimers();
    try {
      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      qc.setQueryData(["sync-link", "identity"], null);
      view = mount(createElement(QueryClientProvider, { client: qc }, createElement(Probe)));
      await flush();
      await flush();

      mocks.status.mockResolvedValue({ configured: true, loggedIn: false, seq: 0, verifiedAt: 0, lastError: "" });
      const reads = mocks.status.mock.calls.length;
      await act(async () => {
        await vi.advanceTimersByTimeAsync(30_000);
      });
      expect(mocks.status.mock.calls.length).toBeGreaterThan(reads);
      expect(qc.getQueryState(["sync-link", "identity"])?.isInvalidated).toBe(false);

      // The next event-caused read still sees the change.
      mocks.roundHandlers.at(-1)?.();
      await flush();
      await flush();
      expect(qc.getQueryState(["sync-link", "identity"])?.isInvalidated).toBe(true);
    } finally {
      view?.unmount();
      view = undefined;
      vi.useRealTimers();
    }
  });

  it("does not treat a failed status read as an account change", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(["sync-link", "identity"], null);
    view = mount(createElement(QueryClientProvider, { client: qc }, createElement(Probe)));
    await flush();
    await flush();

    mocks.status.mockRejectedValue(new Error("engine busy"));
    mocks.roundHandlers.at(-1)?.();
    await flush();
    await flush();

    expect(qc.getQueryState(["sync-link", "identity"])?.isInvalidated).toBe(false);
    view.unmount();
    view = undefined;
  });
});
