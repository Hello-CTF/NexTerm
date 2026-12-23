/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { click, clickButton, deferred, mountWithClient, setInputValue, type MountedView } from "../reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  const names = [
    "devices", "requests", "pairPoll", "enableCheck", "enableRetired", "enablePrepare", "enableConfirmKey", "enableStart", "enableCancel", "disableCheck",
    "disablePrepare", "disableStart", "disableCancel", "switchStatus", "switchResume", "switchGiveUp", "acceptRestored", "confirmDisabled", "confirmOrdinary",
    "forget", "forgetEverywhere", "rejoin",
  ] as const;
  return {
    api: Object.fromEntries(names.map((name) => [name, vi.fn()])) as Record<(typeof names)[number], ReturnType<typeof vi.fn>>,
    status: vi.fn(), linkGet: vi.fn(), mfa: vi.fn(), savePath: vi.fn(), saveText: vi.fn(), announce: vi.fn(), listeners: new Set<() => void>(),
  };
});

vi.mock("../../../ipc/e2eeApi", () => ({ e2eeApi: mocks.api }));
vi.mock("../../../ipc/commands", async (original) => {
  const actual = await original<typeof import("../../../ipc/commands")>();
  return { ...actual, syncApi: { ...actual.syncApi, status: mocks.status, linkGet: mocks.linkGet, wake: vi.fn().mockResolvedValue(undefined) } };
});
vi.mock("../../../ipc/remoteApi", async (original) => {
  const actual = await original<typeof import("../../../ipc/remoteApi")>();
  return { ...actual, remoteLinkApi: { ...actual.remoteLinkApi, mfa: mocks.mfa } };
});
vi.mock("../../../ipc/events", async (original) => ({
  ...(await original<typeof import("../../../ipc/events")>()),
  listenEvent: async (_: string, handler: () => void) => {
    mocks.listeners.add(handler);
    return () => mocks.listeners.delete(handler);
  },
}));
vi.mock("../../../ui/dialogs", () => ({ pickSavePath: mocks.savePath, announceMobileSave: mocks.announce, registerDialogEpochSource: vi.fn(), ask: vi.fn() }));
vi.mock("../../../ipc/logTailApi", () => ({ logTailApi: { save: mocks.saveText } }));

import { BrowserEncryptionNote, EncryptionCard } from "../../../features/e2ee/EncryptionCard";

const KEY = "AAAA-BBBB-CCCC-DDDD-EEEE-FFFF-GGGG-HHHH-JJJJ-KKKK-MMMM-NNNN-PPPP-1070";
const RECOVERY = "RRRR-SSSS-TTTT-1111";
const ACCOUNT = { url: "https://sync.example.com", username: "alice" };
const LOST = { id: "o1", blobHash: "h1", bytes: 120 };
const RETIRED = { id: "o2", kind: "runbook_template", blobHash: "h2", bytes: 300 };
const CHECK = { kinds: { host: 3 }, unreadable: [], vaultUnprotected: false, running: false, own: false };
const problem = (reason: string, more = {}) => ({ reason, message: "", ...more });

let view: MountedView | undefined;
const text = () => document.body.textContent ?? "";
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const button = (name: string, scope: ParentNode = dialog() ?? document.body) =>
  [...scope.querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent?.trim() === name);
const blocked = (name: string) => {
  const found = button(name);
  if (!found) throw new Error(`Button not found: ${name}`);
  return found.disabled || found.getAttribute("aria-disabled") === "true";
};

async function advance(ms = 0): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}
/** Presses after the step has been on screen for a moment: the windows ignore a press that was meant for the step before. */
async function press(name: string, scope?: ParentNode): Promise<void> {
  await advance(1000);
  clickButton(scope ?? dialog() ?? document.body, name);
  await advance();
}
async function tick(label: string): Promise<void> {
  const found = [...dialog()!.querySelectorAll("label")].find((item) => item.textContent?.includes(label));
  if (!found) throw new Error(`Choice not found: ${label}`);
  click(found.querySelector("input")!);
  await advance();
}
async function mountCard(encryption: string | undefined, more = {}): Promise<void> {
  mocks.status.mockResolvedValue({ configured: true, loggedIn: true, username: "alice", userId: "u1", seq: 1, verifiedAt: 1, lastError: "", encryption, ...more });
  view = mountWithClient(createElement(EncryptionCard));
  await advance();
}
async function changed(): Promise<void> {
  act(() => mocks.listeners.forEach((handler) => handler()));
  await advance(1000);
}
function typePassword(value: string): void {
  setInputValue(dialog()!.querySelector<HTMLInputElement>('input[autocomplete="current-password"]')!, value);
}
async function typeBack(key = KEY): Promise<void> {
  const groups = key.split("-");
  for (const input of dialog()!.querySelectorAll<HTMLInputElement>("form input")) {
    const n = Number(/Group (\d+)/.exec(dialog()!.querySelector(`label[for="${input.id}"]`)!.textContent ?? "")![1]);
    setInputValue(input, groups[n - 1]);
  }
  act(() => dialog()!.querySelector("form")!.requestSubmit());
  await advance();
}
async function toConfirm(): Promise<void> {
  await press("Turn on end-to-end encryption…");
  await press("Check this account");
  await press("Continue");
  await press("Create the account key");
  await press("I have saved the key");
  await typeBack();
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "performance", "Date"] });
  for (const mock of Object.values(mocks.api)) mock.mockReset().mockResolvedValue({});
  mocks.linkGet.mockReset().mockResolvedValue(ACCOUNT);
  mocks.saveText.mockReset().mockResolvedValue(undefined);
  mocks.savePath.mockReset().mockResolvedValue("/tmp/templates.json");
  mocks.api.devices.mockResolvedValue({ members: [], unlinkedSessions: 0 });
  mocks.api.requests.mockResolvedValue({ requests: [] });
  mocks.api.pairPoll.mockResolvedValue({ pairing: null });
  mocks.api.switchStatus.mockResolvedValue({ phase: "", started: false, disable: false });
  mocks.api.enableCheck.mockResolvedValue(CHECK);
  mocks.api.enablePrepare.mockResolvedValue({ id: "k1", accountKey: KEY, askGroups: [2, 7, 14], keyKept: false });
  mocks.api.enableConfirmKey.mockResolvedValue({});
  mocks.api.enableStart.mockResolvedValue({ done: true, unreadable: [] });
  mocks.api.disableCheck.mockResolvedValue({ kinds: { host: 3 }, unreadable: [], running: false, own: false });
  mocks.api.disablePrepare.mockResolvedValue({ id: "r1", recoveryKey: RECOVERY });
  mocks.api.disableStart.mockResolvedValue({ done: true, unreadable: [] });
  mocks.api.disableCancel.mockResolvedValue({ cancelled: true, entryValid: false });
});

afterEach(async () => {
  view?.unmount();
  view = undefined;
  await advance();
});

describe("turning encryption on", () => {
  it("is off and marked as a preview, and checks only when asked", async () => {
    await mountCard(undefined);
    expect(document.querySelector('[data-encryption="off"]')!.textContent).toContain("Preview feature");
    await press("Turn on end-to-end encryption…");
    for (const part of ["your data is gone", "test account", "outside cryptography experts", "stays on the server in readable form", "MCP tokens", "Copies made before the switch"]) expect(text()).toContain(part);
    expect(mocks.api.enableCheck).not.toHaveBeenCalled();
  });

  it("saves and proves the key, asks for the password, and forgets both", async () => {
    await mountCard(undefined);
    await toConfirm();
    expect(mocks.api.enableConfirmKey).toHaveBeenCalledWith("k1", ["BBBB", "GGGG", "1070"]);
    expect(text()).not.toContain("AAAA");
    expect(blocked("Turn on encryption")).toBe(true);
    typePassword("secret");
    expect(blocked("Turn on encryption")).toBe(true);
    await tick("I have the account key in a safe place");
    await press("Turn on encryption");
    expect(mocks.api.enableStart).toHaveBeenCalledExactlyOnceWith({ password: "secret", giveUp: [] });
    expect(text()).toContain("End-to-end encryption is on.");
    expect(text()).toContain("Change important passwords and keys now.");
  });

  it("shows no second key while the confirmed one is stored", async () => {
    await mountCard(undefined);
    await toConfirm();
    mocks.api.switchStatus.mockResolvedValue({ phase: "prepared", started: false, disable: false });
    expect(text()).not.toContain("earlier attempt");
    await press("Back");
    await press("Continue");
    expect(button("Turn on encryption")).toBeDefined();
    await press("Later");
    await press("Continue…");
    await press("Check this account");
    await press("Continue");
    expect(text()).toContain("the account key you saved in the earlier attempt");
    expect(mocks.api.enablePrepare).toHaveBeenCalledOnce();
  });

  it("notices a stored key although the answer to its confirmation was lost", async () => {
    mocks.api.enableConfirmKey.mockRejectedValueOnce(new Error("lost")).mockResolvedValue({ problem: problem("key_not_prepared") });
    await mountCard(undefined);
    await toConfirm();
    mocks.api.switchStatus.mockResolvedValue({ phase: "prepared", started: false, disable: false });
    await typeBack();
    await press("Create the account key");
    expect(mocks.api.enablePrepare).toHaveBeenCalledOnce();
    expect(text()).toContain("the account key you saved in the earlier attempt");
  });

  it("does not go on when it cannot tell whether a key is stored", async () => {
    mocks.api.switchStatus.mockRejectedValue(new Error("no answer"));
    await mountCard(undefined);
    await press("Turn on end-to-end encryption…");
    await press("Check this account");
    expect(button("Continue")).toBeUndefined();
    expect(button("Check again")).toBeDefined();
  });

  it("does not stop a run with the second half of a double press", async () => {
    mocks.api.enableStart.mockReturnValue(deferred<unknown>().promise);
    await mountCard(undefined);
    await toConfirm();
    typePassword("secret");
    await tick("I have the account key in a safe place");
    await press("Turn on encryption");
    clickButton(dialog()!, "Stop");
    await advance();
    expect(mocks.api.enableCancel).not.toHaveBeenCalled();
  });

  it("keeps the way to drop an attempt that the server refuses", async () => {
    mocks.api.enableCheck.mockResolvedValue({ ...CHECK, kinds: {}, problem: problem("forbidden_by_operator", { message: "Not allowed here." }) });
    mocks.api.switchStatus.mockResolvedValue({ phase: "prepared", started: true, disable: false });
    await mountCard(undefined);
    await press("Continue…");
    await press("Check this account");
    await press("Cancel");
    expect(text()).toContain("Not allowed here.");
    expect(button("Continue…")).toBeUndefined();
    await press("Cancel the attempt");
    expect(mocks.api.enableCancel).toHaveBeenCalledOnce();
  });

  it("does not go on with a key typed back wrongly", async () => {
    mocks.api.enableConfirmKey.mockResolvedValue({ problem: problem("key_not_confirmed") });
    await mountCard(undefined);
    await toConfirm();
    expect(text()).toContain("This does not match the new key");
    expect(mocks.api.enableStart).not.toHaveBeenCalled();
  });

  it("needs a decision about every item that would be lost, and sends only those", async () => {
    mocks.api.enableCheck.mockResolvedValue({ ...CHECK, unreadable: [LOST, RETIRED] });
    mocks.api.enableRetired.mockResolvedValue({ objects: [{ id: "o2", kind: "runbook_template", content: "x" }] });
    await mountCard(undefined);
    await press("Turn on end-to-end encryption…");
    await press("Check this account");
    await press("Save the old templates…");
    expect(mocks.saveText.mock.calls[0][1]).toContain("runbook_template");
    await tick("o1");
    expect(blocked("Continue")).toBe(true);
    await tick("o2");
    expect(blocked("Continue")).toBe(false);
  });

  it("goes on without the password after an item turned up during the copy", async () => {
    mocks.api.enableStart.mockResolvedValueOnce({ done: false, unreadable: [LOST], problem: problem("unreadable_objects") });
    await mountCard(undefined);
    await toConfirm();
    typePassword("secret");
    await tick("I have the account key in a safe place");
    await press("Turn on encryption");
    expect(blocked("Continue")).toBe(true);
    await tick("o1");
    await press("Continue");
    expect(dialog()!.querySelector('input[autocomplete="current-password"]')).toBeNull();
    await press("Try again");
    expect(mocks.api.enableStart).toHaveBeenLastCalledWith({ giveUp: [LOST] });
  });

  it("asks for the password again after a wrong one", async () => {
    mocks.api.enableStart.mockResolvedValue({ done: false, unreadable: [], problem: problem("wrong_password") });
    await mountCard(undefined);
    await toConfirm();
    typePassword("wrong");
    await tick("I have the account key in a safe place");
    await press("Turn on encryption");
    expect(dialog()!.querySelector<HTMLInputElement>('input[autocomplete="current-password"]')!.value).toBe("");
    expect(blocked("Turn on encryption")).toBe(true);
  });

  it("shows the progress and can be stopped, but not at the switch itself", async () => {
    const run = deferred<unknown>();
    mocks.api.enableStart.mockReturnValue(run.promise);
    await mountCard(undefined);
    await toConfirm();
    typePassword("secret");
    await tick("I have the account key in a safe place");
    mocks.api.switchStatus.mockResolvedValue({ phase: "prepared", started: true, disable: false, progress: { disable: false, step: "copying", done: 4, total: 9 } });
    await press("Turn on encryption");
    await advance(1100);
    expect(text()).toContain("4 of 9");
    mocks.api.switchStatus.mockResolvedValue({ phase: "prepared", started: true, disable: false, progress: { disable: false, step: "switching", done: 9, total: 9 } });
    await advance(1100);
    expect(blocked("Stop")).toBe(true);
    mocks.api.switchStatus.mockResolvedValue({ phase: "prepared", started: true, disable: false, progress: { disable: false, step: "copying", done: 5, total: 9 } });
    await advance(1100);
    mocks.api.switchStatus.mockResolvedValue({ phase: "", started: false, disable: false });
    await press("Stop");
    run.resolve({ done: false, unreadable: [], problem: problem("cancelled") });
    await advance();
    expect(mocks.api.enableCancel).toHaveBeenCalledOnce();
    expect(text()).toContain("delete your copies of it");
  });

  it.each([
    ["the command says so", { problem: problem("stopped", { state: "switching" }) }],
    ["only the connection failed", { problem: problem("offline", { message: "No connection." }) }],
    ["the server moved meanwhile", { problem: problem("switch_moved", { message: "Changed." }) }],
  ])("does not claim an outcome it does not know: %s", async (_name, answer) => {
    mocks.api.enableStart.mockResolvedValue({ done: false, unreadable: [], ...answer });
    mocks.api.switchResume.mockResolvedValueOnce({ done: false, unreadable: [], problem: problem("offline", { message: "No connection." }) }).mockResolvedValue({ done: true, unreadable: [] });
    await mountCard(undefined);
    await toConfirm();
    typePassword("secret");
    await tick("I have the account key in a safe place");
    mocks.api.switchStatus.mockResolvedValue({ phase: "switching", started: true, disable: false });
    await press("Turn on encryption");
    expect(text()).toContain("It is not known whether encryption is on.");
    expect(text()).toContain("Keep the account key.");
    expect(button("Turn on encryption")).toBeUndefined();
    await press("Ask the server again");
    expect(text()).toContain("It is not known whether encryption is on.");
    await press("Ask the server again");
    expect(text()).toContain("End-to-end encryption is on.");
  });

  it("handles the answer of asking again like the one of the start", async () => {
    mocks.api.enableStart.mockResolvedValue({ done: false, unreadable: [], problem: problem("offline", { message: "No connection." }) });
    await mountCard(undefined);
    await toConfirm();
    typePassword("secret");
    await tick("I have the account key in a safe place");
    mocks.api.switchStatus.mockResolvedValue({ phase: "switching", started: true, disable: false });
    await press("Turn on encryption");
    mocks.api.switchStatus.mockResolvedValue({ phase: "prepared", started: true, disable: false });
    mocks.api.switchResume.mockResolvedValue({ done: false, unreadable: [{ id: "late", blobHash: "h", bytes: 9 }], problem: problem("unreadable_objects") });
    await press("Ask the server again");
    expect(text()).toContain("Items that would be lost");
    expect(blocked("Continue")).toBe(true);
    await tick("Give up:");
    await press("Continue");
    // The attempt is open on the server, so no password is asked for.
    expect(button("Try again")).toBeDefined();
  });

  it("asks for a new key when the prepared one is gone", async () => {
    mocks.api.enableStart.mockResolvedValue({ done: false, unreadable: [], problem: problem("key_not_prepared") });
    await mountCard(undefined);
    await toConfirm();
    typePassword("secret");
    await tick("I have the account key in a safe place");
    await press("Turn on encryption");
    await press("Back");
    await press("Check again");
    await press("Continue");
    expect(button("Create the account key")).toBeDefined();
  });

  it("goes back to the password when the request never left", async () => {
    mocks.api.enableStart.mockRejectedValue(new Error("no answer"));
    await mountCard(undefined);
    await toConfirm();
    typePassword("secret");
    await tick("I have the account key in a safe place");
    mocks.api.switchStatus.mockResolvedValue({ phase: "prepared", started: true, disable: false });
    await press("Turn on encryption");
    expect(button("Turn on encryption")).toBeDefined();
  });

  it("uses the key of an attempt that was given up again", async () => {
    mocks.api.switchStatus.mockResolvedValue({ phase: "cancelled", started: false, disable: false });
    mocks.api.enablePrepare.mockResolvedValue({ keyKept: true });
    await mountCard(undefined);
    await press("Turn on end-to-end encryption…");
    await press("Check this account");
    await press("Continue");
    await press("Create the account key");
    expect(text()).toContain("its account key is used again");
  });

  it("continues or drops an attempt left behind on this device", async () => {
    mocks.api.switchStatus.mockResolvedValue({ phase: "prepared", started: true, disable: false });
    await mountCard(undefined);
    await press("Continue…");
    await press("Check this account");
    await press("Continue");
    expect(mocks.api.enablePrepare).not.toHaveBeenCalled();
    expect(text()).toContain("the account key you saved in the earlier attempt");
    await press("I no longer have it: create a new one");
    expect(mocks.api.enableCancel).toHaveBeenCalledOnce();
    expect(button("Create the account key")).toBeDefined();
  });

  it.each(["forbidden_by_operator", "platform_account", "server_outdated"])("replaces the button by the reason: %s", async (reason) => {
    mocks.api.enableCheck.mockResolvedValue({ ...CHECK, kinds: {}, problem: problem(reason) });
    await mountCard(undefined);
    await press("Turn on end-to-end encryption…");
    await press("Check this account");
    expect(button("Continue")).toBeUndefined();
    await press("Cancel");
    expect(button("Turn on end-to-end encryption…")).toBeUndefined();
    await press("Check again");
    expect(button("Turn on end-to-end encryption…")).toBeDefined();
  });

  it("warns about keys anyone with the files can read, and about another device's attempt", async () => {
    mocks.api.enableCheck.mockResolvedValueOnce({ ...CHECK, running: true, own: false }).mockResolvedValue({ ...CHECK, vaultUnprotected: true });
    await mountCard(undefined);
    await press("Turn on end-to-end encryption…");
    await press("Check this account");
    expect(button("Continue")).toBeUndefined();
    await press("End the attempt of the other device");
    expect(mocks.api.enableCancel).toHaveBeenCalledOnce();
    expect(blocked("Continue")).toBe(true);
    await tick("I know this and want to continue.");
    expect(blocked("Continue")).toBe(false);
  });

  it("tells the browser where encryption is turned on", () => {
    view = mountWithClient(createElement(BrowserEncryptionNote));
    expect(text()).toContain("If this server and your account allow it");
    expect(view.container.querySelector("button")).toBeNull();
  });
});

describe("turning encryption off", () => {
  async function toRecoveryKey(): Promise<void> {
    await press("Turn off end-to-end encryption…");
    await press("Check this account");
    await press("Continue");
  }

  it("shows the recovery key before it asks for the password", async () => {
    await mountCard("active");
    await press("Turn off end-to-end encryption…");
    expect(text()).toContain("nobody can check that it does");
    expect(text()).toContain("Replacing the account key after you cancel makes it useless");
    await press("Check this account");
    await press("Continue");
    expect(text()).toContain("RRRR");
    expect(text()).toContain("Delete recovery keys from earlier attempts.");
    await press("I have saved the key");
    expect(text()).not.toContain("RRRR");
    await typeBack("AAAA-BBBB-CCCC-DDDD");
    expect(text()).toContain("This does not match the new key");
    await typeBack(RECOVERY);
    typePassword("secret");
    expect(blocked("Turn off encryption")).toBe(true);
    await tick("I have saved the recovery key");
    await press("Turn off encryption");
    expect(mocks.api.disableStart).toHaveBeenCalledExactlyOnceWith({ id: "r1", password: "secret", giveUp: [] });
    expect(text()).toContain("End-to-end encryption is off.");
  });

  it("needs a new recovery key after the prepared one expired", async () => {
    mocks.api.disableStart.mockResolvedValue({ done: false, unreadable: [], problem: problem("switch_expired") });
    await mountCard("active");
    await toRecoveryKey();
    await press("I have saved the key");
    await typeBack(RECOVERY);
    typePassword("secret");
    await tick("I have saved the recovery key");
    await press("Turn off encryption");
    mocks.api.disablePrepare.mockResolvedValue({ id: "r2", recoveryKey: "VVVV-WWWW-XXXX-YYYY" });
    await press("Continue");
    expect(text()).toContain("VVVV");
    await press("I have saved the key");
    await typeBack("VVVV-WWWW-XXXX-YYYY");
    typePassword("secret");
    expect(blocked("Turn off encryption")).toBe(true);
  });

  it("ends an attempt left behind and says when its signed entry is not taken back", async () => {
    mocks.api.switchStatus.mockResolvedValue({ phase: "", started: true, disable: true });
    mocks.api.disableCancel.mockResolvedValueOnce({ cancelled: true, entryValid: true });
    await mountCard("active");
    expect(button("Turn off end-to-end encryption…")).toBeUndefined();
    await press("Keep encryption on");
    expect(text()).toContain("could not take back the signed permission");
    await press("Try again");
    expect(mocks.api.disableCancel).toHaveBeenCalledTimes(2);
    expect(text()).not.toContain("could not take back the signed permission");
    expect(text()).toContain("stays end-to-end encrypted");
    expect(button("Replace the account key…")).toBeDefined();
  });
});

describe("decisions about a stopped account", () => {
  it.each([
    ["disabled", "I turned it off: sync without encryption…", "Sync without encryption", "confirmDisabled"],
    ["unconfirmed_ordinary", "Use this account without encryption…", "Sync without encryption", "confirmOrdinary"],
    ["other_account", "Remove the encryption keys here…", "Remove the keys", "forget"],
    ["rollback", "Remove the encryption keys here…", "Remove the keys", "forget"],
  ] as const)("names the account on screen and needs a tick: %s", async (state, open, action, command) => {
    await mountCard(state);
    await press(open);
    expect(text()).toContain("alice at https://sync.example.com");
    expect(blocked(action)).toBe(true);
    click(dialog()!.querySelector('input[type="checkbox"]')!);
    await press(action);
    expect(mocks.api[command]).toHaveBeenCalledExactlyOnceWith(ACCOUNT);
  });

  it("keeps the question open when the account changed meanwhile", async () => {
    mocks.api.confirmDisabled.mockResolvedValue({ problem: problem("account_changed") });
    await mountCard("disabled");
    await press("I turned it off: sync without encryption…");
    click(dialog()!.querySelector('input[type="checkbox"]')!);
    await press("Sync without encryption");
    expect(text()).not.toContain("syncs with the ordinary account now");
    expect(button("Sync without encryption")).toBeDefined();
  });

  it("cannot accept a restored server it has not seen", async () => {
    await mountCard("restored");
    expect(blocked("A backup was restored: continue…")).toBe(true);
  });

  it("accepts the server that was shown and asks what to do with unknown items", async () => {
    mocks.api.acceptRestored
      .mockResolvedValueOnce({ unknown: { token: "ut", count: 1, kinds: { host: 1 }, switchedOff: 0, objects: [{ id: "x1", kind: "host", name: "gateway" }] } })
      .mockResolvedValueOnce({ report: {} });
    await mountCard("restored", { encryptionServer: { token: "st" } });
    await press("A backup was restored: continue…");
    await tick("I know why the server shows an older copy.");
    await press("Continue with this server");
    expect(mocks.api.acceptRestored).toHaveBeenLastCalledWith({ token: "st" });
    expect(text()).toContain("gateway");
    expect(blocked("Continue with this server")).toBe(true);
    await tick("Delete them");
    expect(button("Continue with this server")!.className).toContain("nx-btn-danger");
    await press("Continue with this server");
    expect(mocks.api.acceptRestored).toHaveBeenLastCalledWith({ token: "st", unknown: "remove", unknownToken: "ut" });
    expect(text()).toContain("syncs with the server again");
  });

  it("does not accept a state that is no longer the one on screen", async () => {
    await mountCard("restored", { encryptionServer: { token: "st" } });
    await press("A backup was restored: continue…");
    await tick("I know why the server shows an older copy.");
    expect(blocked("Continue with this server")).toBe(false);
    mocks.status.mockResolvedValue({ configured: true, loggedIn: true, username: "alice", userId: "u1", seq: 2, verifiedAt: 1, lastError: "", encryption: "restored", encryptionServer: { token: "later" } });
    await changed();
    expect(text()).toContain("something else than when this window was opened");
    expect(blocked("Continue with this server")).toBe(true);
  });

  it("ignores a press that comes right after the window opened", async () => {
    await mountCard("disabled");
    await press("I turned it off: sync without encryption…");
    click(dialog()!.querySelector('input[type="checkbox"]')!);
    clickButton(dialog()!, "Sync without encryption");
    await advance();
    expect(mocks.api.confirmDisabled).not.toHaveBeenCalled();
    await press("Sync without encryption");
    expect(mocks.api.confirmDisabled).toHaveBeenCalledOnce();
  });

  it("shows which addresses lose their keys before it removes them", async () => {
    const found = { addresses: [{ url: "https://other.example.com", username: "alice" }] };
    mocks.api.forgetEverywhere.mockResolvedValueOnce({ unconfirmed: found }).mockResolvedValueOnce({});
    await mountCard("needs_approval", { encryptionElsewhere: found.addresses });
    await press("Remove these keys…");
    expect(mocks.api.forgetEverywhere).toHaveBeenCalledExactlyOnceWith(ACCOUNT, undefined);
    expect(dialog()!.textContent).toContain("https://other.example.com");
    await tick("Remove the keys for all of these addresses.");
    await press("Remove the keys");
    expect(mocks.api.forgetEverywhere).toHaveBeenLastCalledWith(ACCOUNT, found);
  });

  it("uses kept keys at a new address only for the account on screen", async () => {
    mocks.api.rejoin.mockResolvedValueOnce({ problem: problem("other_keys", { message: "Other keys." }) });
    await mountCard("needs_approval", { encryptionElsewhere: [{ url: "https://other.example.com", username: "alice" }] });
    await press("Use these keys here…");
    expect(blocked("Use the keys")).toBe(true);
    await tick("Both addresses belong to the same server and account.");
    await press("Use the keys");
    expect(mocks.api.rejoin).toHaveBeenCalledExactlyOnceWith(ACCOUNT);
    expect(text()).toContain("Other keys.");
    expect(text()).not.toContain("The keys fit.");
  });

  it("does not offer to remove the keys when only the user knows who turned encryption on", async () => {
    await mountCard("switched_elsewhere");
    expect(button("Remove the encryption keys here…")).toBeUndefined();
  });

  it("asks the server again after a lost answer, and gives up only with a tick", async () => {
    mocks.api.switchResume.mockResolvedValue({ done: false, unreadable: [], problem: problem("stopped", { state: "switching" }) });
    await mountCard("switching");
    await press("Continue…");
    await press("Ask the server and continue");
    expect(text()).toContain("has not answered this clearly yet");
    await press("Give up…");
    expect(blocked("Give up")).toBe(true);
    await tick("sends readable data to the server again");
    await press("Give up");
    expect(mocks.api.switchGiveUp).toHaveBeenCalledOnce();
  });
});
