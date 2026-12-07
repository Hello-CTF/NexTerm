/** @vitest-environment jsdom */
// The shared desktop sync store: a sync://status that arrives while a read is in flight is answered by one more read,
// so the store never settles on a status read that predates the event.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { flush, mount, type MountedView } from "./reactTestUtils";
import { emitShellSyncStatus } from "../../app/syncEvents";
import {
  resetDesktopSyncAccessForTest,
  useDesktopSyncHealth,
  useDesktopSyncLoggedIn,
} from "../../features/auth/syncStatusAccess";
import type { AccountLink, SyncStatus } from "../../ipc/types";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return { status: vi.fn(), linkGet: vi.fn() };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, syncApi: { ...actual.syncApi, status: mocks.status, linkGet: mocks.linkGet } };
});

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

const status = (loggedIn: boolean, lastError = ""): SyncStatus => ({
  configured: true, loggedIn, userId: loggedIn ? "u1" : undefined, username: loggedIn ? "alice" : undefined,
  seq: 0, verifiedAt: 0, lastError,
});
const link: AccountLink = {
  url: "https://a.example", username: "alice", insecure: false, hasPassword: true, verifiedAt: 0, lastError: "",
};

function LoggedInProbe() {
  return createElement("span", { "data-testid": "logged-in" }, String(useDesktopSyncLoggedIn()));
}

function HealthProbe() {
  const health = useDesktopSyncHealth();
  return createElement("span", { "data-testid": "health" }, health.status?.lastError ?? "none");
}

describe("desktop sync status store", () => {
  let view: MountedView | undefined;

  beforeEach(() => {
    vi.clearAllMocks();
    resetDesktopSyncAccessForTest();
    mocks.linkGet.mockResolvedValue(link);
  });

  afterEach(() => {
    view?.unmount();
    view = undefined;
    resetDesktopSyncAccessForTest();
  });

  it("rereads once when a status event arrives during an in-flight status read", async () => {
    const first = deferred<SyncStatus>();
    mocks.status.mockReturnValueOnce(first.promise).mockResolvedValue(status(true));
    view = mount(createElement(LoggedInProbe));
    await flush();
    expect(mocks.status).toHaveBeenCalledTimes(1);

    emitShellSyncStatus();
    emitShellSyncStatus();
    first.resolve(status(false));
    await flush();
    await flush();

    expect(mocks.status).toHaveBeenCalledTimes(2);
    expect(view.container.querySelector('[data-testid="logged-in"]')?.textContent).toBe("true");
  });

  it("rereads status and link when a status event arrives during an in-flight full read", async () => {
    const first = deferred<SyncStatus>();
    mocks.status.mockReturnValueOnce(first.promise).mockResolvedValue(status(true, "fresh"));
    view = mount(createElement(HealthProbe));
    await flush();
    expect(mocks.status).toHaveBeenCalledTimes(1);

    emitShellSyncStatus();
    first.resolve(status(true, "stale"));
    await flush();
    await flush();

    expect(mocks.status).toHaveBeenCalledTimes(2);
    expect(mocks.linkGet).toHaveBeenCalledTimes(2);
    expect(view.container.querySelector('[data-testid="health"]')?.textContent).toBe("fresh");
  });

  it("does not reread when no event arrived during the read", async () => {
    mocks.status.mockResolvedValue(status(true));
    view = mount(createElement(LoggedInProbe));
    await flush();
    await flush();

    expect(mocks.status).toHaveBeenCalledTimes(1);
    expect(view.container.querySelector('[data-testid="logged-in"]')?.textContent).toBe("true");
  });
});
