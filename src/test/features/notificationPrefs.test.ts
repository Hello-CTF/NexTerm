/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  DEFAULT_NOTIFICATION_PREFS,
  getNotificationPrefs,
  resetNotificationPrefsForTest,
  setNotificationPrefs,
  subscribeNotificationPrefs,
} from "../../features/inbox/notificationPrefs";

const key = "nexterm.notifications.v1";

beforeEach(() => {
  localStorage.clear();
  resetNotificationPrefsForTest();
});
afterEach(() => vi.restoreAllMocks());

describe("device notification preferences", () => {
  it("uses defaults for missing, malformed and inaccessible storage", () => {
    expect(getNotificationPrefs()).toEqual(DEFAULT_NOTIFICATION_PREFS);
    for (const value of ["{invalid", "null"]) {
      localStorage.setItem(key, value);
      resetNotificationPrefsForTest();
      expect(getNotificationPrefs()).toEqual(DEFAULT_NOTIFICATION_PREFS);
    }
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("storage disabled"); });
    resetNotificationPrefsForTest();
    expect(getNotificationPrefs()).toEqual(DEFAULT_NOTIFICATION_PREFS);
  });

  it("restores booleans and defaults each invalid or missing field independently", () => {
    localStorage.setItem(key, JSON.stringify({ system: false }));
    localStorage.setItem("nexterm.notifications.needsMe.v1", JSON.stringify("false"));
    localStorage.setItem("nexterm.notifications.finished.v1", JSON.stringify(0));
    expect(getNotificationPrefs()).toEqual({ system: false, needsMe: true, finished: true, ai: true, deviceAlerts: true });
    localStorage.setItem(key, JSON.stringify({ system: true }));
    localStorage.setItem("nexterm.notifications.needsMe.v1", JSON.stringify(false));
    localStorage.setItem("nexterm.notifications.finished.v1", JSON.stringify(false));
    localStorage.setItem("nexterm.notifications.ai.v1", JSON.stringify(false));
    resetNotificationPrefsForTest();
    expect(getNotificationPrefs()).toEqual({ system: true, needsMe: false, finished: false, ai: false, deviceAlerts: true });
  });

  it("persists a merged choice and notifies only current subscribers", () => {
    const changed = vi.fn();
    const stop = subscribeNotificationPrefs(changed);
    try {
      void setNotificationPrefs({ system: false, ai: false });
      expect(changed).toHaveBeenCalled();
      // The device switch stays in the device storage; a category waits on the device for an account to import it.
      expect(JSON.parse(localStorage.getItem(key)!)).toEqual({ system: false });
      expect(JSON.parse(localStorage.getItem("nexterm.notifications.ai.v1")!)).toBe(false);
      resetNotificationPrefsForTest();
      expect(getNotificationPrefs().system).toBe(false);
    } finally {
      stop();
    }
    const calls = changed.mock.calls.length;
    void setNotificationPrefs({ finished: false });
    expect(changed).toHaveBeenCalledTimes(calls);
    expect(getNotificationPrefs()).toMatchObject({ system: false, ai: false, finished: false });
  });

  it("applies the current device choice even when persistence is unavailable", () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("quota exhausted"); });
    const changed = vi.fn();
    const stop = subscribeNotificationPrefs(changed);
    try {
      expect(() => setNotificationPrefs({ system: false })).not.toThrow();
      expect(getNotificationPrefs().system).toBe(false);
      expect(changed).toHaveBeenCalledOnce();
    } finally {
      stop();
    }
  });
});
