/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => {
  const listeners = new Map<string, (payload: unknown) => void>();
  return {
    open: vi.fn(async (_url: string) => undefined),
    consume: vi.fn(async (): Promise<string[]> => []),
    listeners,
    listen: async (event: string, handler: (payload: unknown) => void) => {
      listeners.set(event, handler);
      return () => void listeners.delete(event);
    },
  };
});

vi.mock("../../app/deepLink", () => ({ openDeepLink: mocks.open }));
vi.mock("../../ipc/wails", () => ({ consumeDeepLinks: mocks.consume, listenWailsEvent: mocks.listen }));
vi.mock("../../ipc/events", () => ({ EVENTS: { deepLink: "app://deep-link" }, listenEvent: mocks.listen }));

import { ANDROID_DEEP_LINK_EVENT, installDeepLinks } from "../../app/deepLinkInbox";
import { lockApp, resetAppLockForTest, unlockApp } from "../../app/appLockState";

const opened = () => mocks.open.mock.calls.map(([url]) => url);
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

let uninstall: (() => void) | undefined;

beforeEach(() => {
  mocks.open.mockClear();
  mocks.consume.mockReset().mockResolvedValue([]);
});

afterEach(() => {
  uninstall?.();
  uninstall = undefined;
  resetAppLockForTest();
  delete (window as unknown as { wails?: unknown }).wails;
});

describe("links from the desktop and iOS apps", () => {
  it("opens the ones that started the app and later ones", async () => {
    mocks.consume.mockResolvedValue(["nexterm://connect/first"]);
    uninstall = installDeepLinks();
    await settle();
    mocks.listeners.get("app://deep-link")!("nexterm://host/second");
    expect(opened()).toEqual(["nexterm://connect/first", "nexterm://host/second"]);
  });

  it("waits behind the lock screen, in order and with a limit", async () => {
    lockApp();
    mocks.consume.mockResolvedValue(["nexterm://connect/first"]);
    uninstall = installDeepLinks();
    await settle();
    for (let i = 0; i < 20; i += 1) mocks.listeners.get("app://deep-link")!(`nexterm://host/${i}`);
    expect(opened()).toEqual([]);
    unlockApp();
    expect(opened()).toHaveLength(8);
    expect(opened().slice(0, 2)).toEqual(["nexterm://connect/first", "nexterm://host/0"]);
    lockApp();
    unlockApp();
    expect(opened()).toHaveLength(8);
  });

  it("stops listening when uninstalled", async () => {
    installDeepLinks()();
    await settle();
    expect(mocks.listeners.size).toBe(0);
  });
});

describe("links from the Android app", () => {
  it("takes them at the start and whenever the app reports one", async () => {
    const takeDeepLinks = vi.fn(async (): Promise<unknown> => ["nexterm://connect/cold"]);
    (window as unknown as { wails?: unknown }).wails = { takeDeepLinks };
    uninstall = installDeepLinks();
    await settle();
    expect(opened()).toEqual(["nexterm://connect/cold"]);
    expect(mocks.consume).not.toHaveBeenCalled();

    takeDeepLinks.mockResolvedValue(["nexterm://host/warm", 7]);
    mocks.listeners.get(ANDROID_DEEP_LINK_EVENT)!({});
    await settle();
    expect(opened()).toEqual(["nexterm://connect/cold", "nexterm://host/warm"]);

    // The host answers null when it failed.
    takeDeepLinks.mockResolvedValue(null);
    mocks.listeners.get(ANDROID_DEEP_LINK_EVENT)!({});
    await settle();
    expect(opened()).toHaveLength(2);
  });
});
