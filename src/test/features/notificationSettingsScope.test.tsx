/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { createElement } from "react";
import { click, flush, flushMacrotask, mount, type MountedView } from "./reactTestUtils";
import { registerAccountPreferenceStore, type AccountPreferenceView } from "../../app/preferences";
import { getNotificationPrefs, resetNotificationPrefsForTest } from "../../features/inbox/notificationPrefs";
import { setSystemNotifierForTest, type SystemNotifier } from "../../features/inbox/systemNotifications";
import { NotificationSettings } from "../../features/inbox/NotificationSettings";

const granted = { available: true, permission: "granted" as const };
const notifier: SystemNotifier = {
  status: async () => granted,
  knownStatus: () => granted,
  request: async () => granted,
  show: async () => undefined,
  remove: () => undefined,
  onClick: () => undefined,
};

let view: MountedView | null = null;

function systemSwitch(): HTMLInputElement {
  const element = view!.container.querySelector<HTMLInputElement>('[data-setting="system-notifications"] > label input[type="checkbox"]');
  if (!element) throw new Error("system switch not found");
  return element;
}

function typesToggle(): HTMLButtonElement {
  const element = view!.container.querySelector<HTMLButtonElement>("button[aria-controls]");
  if (!element) throw new Error("notification types toggle not found");
  return element;
}

function categorySwitch(label: string): HTMLInputElement {
  const id = typesToggle().getAttribute("aria-controls")!;
  const row = [...view!.container.querySelectorAll<HTMLLabelElement>(`[id="${id}"] label`)].find((candidate) => candidate.textContent?.includes(label));
  const element = row?.querySelector<HTMLInputElement>('input[type="checkbox"]');
  if (!element) throw new Error(`category ${label} not found`);
  return element;
}

beforeEach(() => {
  registerAccountPreferenceStore(null);
  localStorage.clear();
  resetNotificationPrefsForTest();
  setSystemNotifierForTest(notifier);
});

afterEach(() => {
  view?.unmount();
  view = null;
  registerAccountPreferenceStore(null);
  setSystemNotifierForTest(null);
  localStorage.clear();
});

describe("notification settings sync scope", () => {
  it("marks the device switch as local and the notification types as synced", async () => {
    view = mount(createElement(NotificationSettings));
    await flush();
    const systemRow = systemSwitch().closest("label")!;
    expect(systemRow.querySelector("[data-sync-scope]")?.getAttribute("data-sync-scope")).toBe("local");
    expect(typesToggle().parentElement!.querySelector("[data-sync-scope]")?.getAttribute("data-sync-scope")).toBe("sync");
  });

  it("saves a notification type to the account and reports a failed save", async () => {
    const data: Record<string, unknown> = {};
    let fail = false;
    const puts: Record<string, unknown>[] = [];
    registerAccountPreferenceStore({
      async getView(): Promise<AccountPreferenceView> {
        return { defaults: {}, overrides: { ...data } };
      },
      async putOverrides(set) {
        puts.push(set);
        if (fail) throw new Error("offline");
        Object.assign(data, set);
      },
      async deleteOverrides() {},
    });
    await flushMacrotask();
    view = mount(createElement(NotificationSettings));
    await flush();
    click(typesToggle());
    await flush();

    click(categorySwitch("Long command finished"));
    await flush();
    expect(puts).toEqual([{ "notifications.finished": false }]);
    expect(categorySwitch("Long command finished").checked).toBe(false);

    fail = true;
    click(categorySwitch("AI notifications"));
    await flush();
    expect(view.container.querySelector('[role="alert"]')?.textContent).toContain("offline");
    expect(categorySwitch("AI notifications").checked).toBe(true);

    // The device switch is saved on this device only.
    click(systemSwitch());
    await flush();
    expect(puts.flatMap((set) => Object.keys(set))).toEqual(["notifications.finished", "notifications.ai"]);
    expect(getNotificationPrefs().system).toBe(false);
  });
});
