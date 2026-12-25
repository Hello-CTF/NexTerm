/** @vitest-environment jsdom */
// Desktop account-sync card state self-refresh: background auto-sync (startup probe / unlock wake / periodic poll) establishes a session or
// records a probe failure, then broadcasts via the existing sync://status event; a mounted card refetches linkGet/status on the event,
// the "pending sync" badge automatically becomes "logged in", and LastError surfaces automatically on failure.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, deferred, flushUntil, mount, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    linkGet: vi.fn(),
    status: vi.fn(),
    kindOptInGet: vi.fn(),
    compare: vi.fn(),
    linkSet: vi.fn(),
    ask: vi.fn(),
    getExposure: vi.fn(),
    cronBoundJobs: vi.fn(),
    syncStatusHandlers: [] as Array<(payload: unknown) => void>,
    roundHandlers: [] as Array<(payload: unknown) => void>,
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    localHelperApi: { ...actual.localHelperApi, getExposure: mocks.getExposure },
    syncApi: {
      ...actual.syncApi,
      linkGet: mocks.linkGet,
      status: mocks.status,
      kindOptInGet: mocks.kindOptInGet,
      cronBoundJobs: mocks.cronBoundJobs,
    },
  };
});
vi.mock("../../ipc/remoteApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/remoteApi")>();
  return { ...actual, remoteLinkApi: { ...actual.remoteLinkApi, linkSet: mocks.linkSet }, syncCompareApi: { ...actual.syncCompareApi, compare: mocks.compare } };
});
vi.mock("../../ipc/events", () => ({
  listenEvent: vi.fn((event: string, handler: (payload: unknown) => void) => {
    const handlers = event === "sync://status" ? mocks.syncStatusHandlers : event === "sync://round-complete" ? mocks.roundHandlers : [];
    handlers.push(handler);
    return Promise.resolve(() => {
      const index = handlers.indexOf(handler);
      if (index >= 0) handlers.splice(index, 1);
    });
  }),
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));
vi.mock("../../features/settings/AuthCard", () => ({ AuthCard: () => null }));
vi.mock("../../features/settings/AccountCard", () => ({ AccountCard: () => null }));

import { SyncCard } from "../../features/settings/SyncCard";

const LINK = { url: "https://nexterm.example.com", username: "alice", insecure: false, hasPassword: true, verifiedAt: 1700000000000, lastError: "" };

let loggedIn = false;
let lastError = "";
let mounted: MountedView | undefined;

function statusPayload() {
  return {
    configured: true,
    loggedIn,
    username: loggedIn ? "alice" : "",
    userId: loggedIn ? "u-1" : "",
    head: "",
    seq: 0,
    verifiedAt: 1700000000000,
    lastError,
  };
}

function mountCard(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(SyncCard)));
}

function fireSyncStatus(): void {
  act(() => {
    for (const handler of [...mocks.syncStatusHandlers]) handler({});
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.syncStatusHandlers.length = 0;
  mocks.roundHandlers.length = 0;
  mocks.getExposure.mockResolvedValue({ enabled: false, state: "off" });
  loggedIn = false;
  lastError = "";
  document.body.replaceChildren();
  mocks.linkGet.mockResolvedValue({ ...LINK });
  mocks.ask.mockResolvedValue(true);
  mocks.status.mockImplementation(() => Promise.resolve(statusPayload()));
  mocks.cronBoundJobs.mockResolvedValue({ count: 0 });
  mocks.kindOptInGet.mockResolvedValue({ knownHost: false, aiProfile: false, aiPermission: false, aiGrant: false, preferences: false, stateRules: false, skills: false, memory: false, cron: false, voice: false });
  mocks.compare.mockResolvedValue({ rows: [], remote: 0, warnings: [], userId: "u-1", compareToken: "compare-1" });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("Desktop account sync card - automatic status refresh", () => {
  it("changes from pending sync to logged in after a background session is established and sync://status is broadcast", async () => {
    mounted = mountCard();
    await flushUntil(() => document.body.textContent?.includes("Not signed in") ?? false);
    expect(mocks.syncStatusHandlers.length).toBeGreaterThan(0);

    loggedIn = true;
    const statusCalls = mocks.status.mock.calls.length;
    fireSyncStatus();
    await flushUntil(() =>
      document.body.textContent?.includes("Signed in alice") === true &&
      document.body.textContent?.includes("0 / 9 on") === true &&
      document.body.textContent?.includes("0 items on the server") === true,
    );
    expect(mocks.status.mock.calls.length).toBeGreaterThan(statusCalls);
  });

  it("surfaces LastError after a background probe failure and sync://status broadcast", async () => {
    mounted = mountCard();
    await flushUntil(() => document.body.textContent?.includes("Not signed in") ?? false);

    lastError = "cannot reach remote sync service: connection refused";
    fireSyncStatus();
    await flushUntil(() => document.body.textContent?.includes("Last failure: cannot reach remote sync service") ?? false);
    expect(document.body.textContent).not.toContain("Signed in alice");
  });

  it("stops saying that the device is signed in when the saved password was refused without an event", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "setTimeout", "clearTimeout", "Date"] });
    try {
      loggedIn = true;
      mounted = mountCard();
      await flushUntil(() => document.body.textContent?.includes("Signed in alice") ?? false);
      mocks.status.mockImplementation(() => Promise.resolve({ ...statusPayload(), loggedIn: false, userId: "", signInAgain: true }));
      await act(() => vi.advanceTimersByTimeAsync(31_000));
      await flushUntil(() => document.querySelector('[data-testid="sign-in-again"]') !== null);
      expect(document.body.textContent).not.toContain("Signed in alice");
    } finally {
      vi.useRealTimers();
    }
  });
});


describe("Desktop login controls", () => {
  it("does not flash login controls while saved login state is loading", async () => {
    const pending = deferred<ReturnType<typeof statusPayload>>();
    mocks.status.mockReturnValue(pending.promise);
    mounted = mountCard();
    expect(mounted.container.textContent).toContain("Checking sign-in status");
    expect(mounted.container.querySelector("#sync-url")).toBeNull();
    expect([...mounted.container.querySelectorAll("button")].some((button) => button.textContent?.trim() === "Sign in")).toBe(false);
    await act(async () => pending.resolve(statusPayload()));
    await flushUntil(() => mounted!.container.querySelector("#sync-url") !== null);
  });

  it("shows only logout for an automatically signed-in account even if a sync round failed", async () => {
    loggedIn = true;
    lastError = "temporary network failure";
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in alice") === true);
    expect(mounted.container.querySelector("#sync-pass")).toBeNull();
    expect([...mounted.container.querySelectorAll("button")].some((button) => button.textContent?.trim() === "Sign in")).toBe(false);
    expect(mounted.container.textContent).toContain("Last sync failed");
    expect(mounted.container.textContent).toContain("Sign out");
  });

  it("keeps the account connected when logout confirmation is canceled", async () => {
    loggedIn = true;
    mocks.ask.mockResolvedValue(false);
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in alice") === true);
    clickButton(mounted.container, "Sign out");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    expect(mocks.ask).toHaveBeenCalledWith(expect.stringContaining("Data on this device and on the server is kept"), expect.objectContaining({ kind: "warning" }));
    expect(mocks.ask.mock.calls[0][0]).not.toContain("Exposing this machine's terminals stops");
    expect(mocks.ask.mock.calls[0][0]).not.toContain("Scheduled tasks");
    expect(mocks.linkSet).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("Signed in alice");
  });

  it("warns on logout that exposing local terminals stops, only while exposure is on", async () => {
    loggedIn = true;
    mocks.ask.mockResolvedValue(false);
    mocks.getExposure.mockResolvedValue({ enabled: true, state: "online" });
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in alice") === true);
    clickButton(mounted.container, "Sign out");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    expect(mocks.ask.mock.calls[0][0]).toContain("Exposing this machine's terminals stops");
  });

  it("warns on logout that other devices can still take over the scheduled tasks that run here", async () => {
    loggedIn = true;
    mocks.ask.mockResolvedValue(false);
    mocks.cronBoundJobs.mockResolvedValue({ count: 2 });
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in alice") === true);
    clickButton(mounted.container, "Sign out");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    expect(mocks.ask.mock.calls[0][0]).toContain("can still take them over and would then run them as well");
  });

  it("clears saved credentials only after confirmation and restores the signed-out login form", async () => {
    loggedIn = true;
    mocks.linkSet.mockImplementation(async () => {
      loggedIn = false;
      const cleared = { ...LINK, username: "", hasPassword: false };
      mocks.linkGet.mockResolvedValue(cleared);
      return { ...cleared, connect: "" };
    });
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in alice") === true);
    const stale = deferred<ReturnType<typeof statusPayload>>();
    mocks.status.mockReturnValueOnce(stale.promise);
    fireSyncStatus();
    clickButton(mounted.container, "Sign out");
    await flushUntil(() => mounted!.container.querySelector("#sync-pass") !== null);
    expect(mocks.linkSet).toHaveBeenCalledExactlyOnceWith({ username: "", password: "" });
    expect(mounted.container.querySelector<HTMLInputElement>("#sync-url")?.value).toBe(LINK.url);
    expect(mounted.container.querySelector<HTMLInputElement>("#sync-user")?.value).toBe("");
    await act(async () => stale.resolve({ ...statusPayload(), loggedIn: true, username: "alice" }));
    expect(mounted.container.textContent).not.toContain("Signed in alice");
  });

  it("does not disconnect a different account that replaced the one being confirmed", async () => {
    loggedIn = true;
    const confirmation = deferred<boolean>();
    mocks.ask.mockReturnValue(confirmation.promise);
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in alice") === true);
    clickButton(mounted.container, "Sign out");
    mocks.linkGet.mockResolvedValue({ ...LINK, username: "bob" });
    mocks.status.mockResolvedValue({ ...statusPayload(), username: "bob", userId: "u-2" });
    fireSyncStatus();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in bob") === true);
    await act(async () => confirmation.resolve(true));
    expect(mocks.linkSet).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("Signed in bob");
    await flushUntil(() => mounted!.container.textContent!.includes("so nothing was done"));
  });

  it("shows another account that no event reported, and says why nobody was signed out", async () => {
    loggedIn = true;
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in alice") === true);
    mocks.linkGet.mockResolvedValue({ ...LINK, username: "bob" });
    mocks.status.mockResolvedValue({ ...statusPayload(), username: "bob", userId: "u-2" });
    clickButton(mounted.container, "Sign out");
    await flushUntil(() => mounted!.container.textContent!.includes("so nothing was done"));
    expect(mounted.container.textContent).toContain("Signed in bob");
    expect(mocks.linkSet).not.toHaveBeenCalled();
  });

  it.each(["before the click", "while the question is open"])("signs out a device whose session ended %s", async (when) => {
    loggedIn = true;
    const confirmation = deferred<boolean>();
    mocks.ask.mockReturnValue(confirmation.promise);
    mocks.linkSet.mockImplementation(async () => {
      const cleared = { ...LINK, username: "", hasPassword: false };
      mocks.linkGet.mockResolvedValue(cleared);
      return { ...cleared, connect: "" };
    });
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in alice") === true);
    if (when === "before the click") loggedIn = false;
    clickButton(mounted.container, "Sign out");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    if (when !== "before the click") {
      loggedIn = false;
      act(() => mocks.roundHandlers.forEach((handler) => handler({})));
      await flushUntil(() => mounted!.container.textContent!.includes("Not signed in"));
    }
    await act(async () => confirmation.resolve(true));
    await flushUntil(() => mocks.linkSet.mock.calls.length > 0);
    expect(mocks.linkSet).toHaveBeenCalledExactlyOnceWith({ username: "", password: "" });
    expect(mounted.container.textContent).not.toContain("so nothing was done");
  });

  it("takes over a lost session at the end of a round", async () => {
    loggedIn = true;
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("Signed in alice") === true);
    loggedIn = false;
    act(() => mocks.roundHandlers.forEach((handler) => handler({})));
    await flushUntil(() => mounted!.container.textContent!.includes("Not signed in"));
  });

  it("can be signed out while the server refuses the saved password", async () => {
    mocks.status.mockImplementation(() => Promise.resolve({ ...statusPayload(), signInAgain: true }));
    mocks.linkSet.mockResolvedValue({ ...LINK, username: "", hasPassword: false, connect: "" });
    mounted = mountCard();
    await flushUntil(() => mounted!.container.querySelector('[data-testid="sign-in-again"]') !== null);
    clickButton(mounted.container, "Sign out");
    await flushUntil(() => mocks.linkSet.mock.calls.length > 0);
    expect(mocks.linkSet).toHaveBeenCalledExactlyOnceWith({ username: "", password: "" });
  });
});
