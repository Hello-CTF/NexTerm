/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({
  notificationStatus: vi.fn(async () => ({ available: true, permission: "prompt", reason: "asks later" })),
  requestNotifications: vi.fn(async () => ({ available: true, permission: "granted" })),
  notify: vi.fn(async () => undefined),
}));
const shell = vi.hoisted(() => ({ mobile: true }));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, systemApi: { ...actual.systemApi, ...api } };
});
vi.mock("../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/events")>()),
  listenEvent: vi.fn(async () => () => undefined),
}));
vi.mock("../../app/phoneApp", () => ({ isPhoneApp: () => shell.mobile }));

import { createDesktopNotifier } from "../../features/inbox/systemNotifications";

const NOTE = { id: "attention:t1", title: "host" };

describe("the first notification", () => {
  beforeEach(() => vi.clearAllMocks());
  afterEach(() => { shell.mobile = true; });

  it("is the only one posted on a phone, where posting asks for the permission", async () => {
    await createDesktopNotifier().show(NOTE);
    expect(api.requestNotifications).not.toHaveBeenCalled();
    expect(api.notify).toHaveBeenCalledWith(NOTE);
  });

  it("asks for the permission first on a computer", async () => {
    shell.mobile = false;
    await createDesktopNotifier().show(NOTE);
    expect(api.requestNotifications).toHaveBeenCalledTimes(1);
    expect(api.notify).toHaveBeenCalledWith(NOTE);
  });
});
