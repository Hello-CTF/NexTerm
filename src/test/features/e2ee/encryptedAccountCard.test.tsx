/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { click, clickButton, deferred, mountWithClient, setInputValue, type MountedView } from "../reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  const names = [
    "devices", "requests", "refuseRequest", "pairShow", "pairScan", "pairCode", "pairPoll", "pairEnterCode", "pairConfirm", "pairCancel",
    "keyNew", "keyReplace", "keyCheck", "keyJoinCheck", "keyJoinConfirm", "keyJoinCancel", "removeDevice", "resetPassword", "switchStatus", "workspaceStatus",
  ] as const;
  return {
    api: Object.fromEntries(names.map((name) => [name, vi.fn()])) as Record<(typeof names)[number], ReturnType<typeof vi.fn>>,
    status: vi.fn(), wake: vi.fn(), mfa: vi.fn(), listeners: new Set<() => void>(), rounds: new Set<() => void>(), toast: vi.fn(),
    unsupported: vi.fn(), scan: vi.fn(), openSettings: vi.fn(), copy: vi.fn(), read: vi.fn(), announce: vi.fn(), savePath: vi.fn(), saveText: vi.fn(),
  };
});

vi.mock("../../../ipc/e2eeApi", () => ({ e2eeApi: mocks.api }));
vi.mock("../../../ipc/commands", async (original) => {
  const actual = await original<typeof import("../../../ipc/commands")>();
  return { ...actual, syncApi: { ...actual.syncApi, status: mocks.status, wake: mocks.wake } };
});
vi.mock("../../../ipc/remoteApi", async (original) => {
  const actual = await original<typeof import("../../../ipc/remoteApi")>();
  return { ...actual, remoteLinkApi: { ...actual.remoteLinkApi, mfa: mocks.mfa } };
});
vi.mock("../../../ipc/events", async (original) => ({
  ...(await original<typeof import("../../../ipc/events")>()),
  listenEvent: async (topic: string, handler: () => void) => {
    const handlers = topic === "sync://round-complete" ? mocks.rounds : mocks.listeners;
    handlers.add(handler);
    return () => handlers.delete(handler);
  },
}));
vi.mock("../../../features/qr/qrScan", () => ({ qrScanUnsupportedReason: mocks.unsupported, scanQrCode: mocks.scan, openCameraSettings: mocks.openSettings }));
vi.mock("../../../ui/clipboard", () => ({ copyText: mocks.copy, readText: mocks.read }));
vi.mock("../../../ui/dialogs", () => ({ pickSavePath: mocks.savePath, announceMobileSave: mocks.announce, registerDialogEpochSource: vi.fn(), ask: vi.fn() }));
vi.mock("../../../ipc/logTailApi", () => ({ logTailApi: { save: mocks.saveText } }));

import { EncryptionCard } from "../../../features/e2ee/EncryptionCard";
import { ForgotPassword } from "../../../features/e2ee/ForgotPassword";
import { encryptionStateText, problemText, sameNames, suggestedDeviceName } from "../../../features/e2ee/e2eeText";
import { SETTINGS_SECTIONS, searchSettings } from "../../../features/settings/settingsIndex";
import { useUi } from "../../../app/store";

const KEY = "AAAA-BBBB-CCCC-DDDD-EEEE-FFFF-GGGG-HHHH-JJJJ-KKKK-MMMM-NNNN-PPPP-1070";
const FINGERPRINT = "7K2M-9QXT-4BWD";
const LAPTOP = { id: "m1", label: "Laptop", fingerprint: "AAAA-AAAA-AAAA", thisDevice: true, sessions: 1, lastSeenAt: 1700000000000 };
const PHONE = { id: "m2", label: "Phone", fingerprint: "BBBB-BBBB-BBBB", thisDevice: false, sessions: 0 };
const TABLET = { id: "m3", label: "Tablet", fingerprint: "CCCC-CCCC-CCCC", thisDevice: false, sessions: 0 };
const problem = (reason: string, more = {}) => ({ reason, message: "", ...more });
const flow = (more = {}) => ({ id: "f1", approver: true, state: "waiting", expiresInMs: 300_000, ...more });

let view: MountedView | undefined;
const text = () => document.body.textContent ?? "";
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');

async function advance(ms = 0): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}
async function press(name: string, scope: ParentNode = dialog() ?? document.body): Promise<void> {
  clickButton(scope, name);
  await advance();
}
/** What the buttons at the bottom say, in their order. */
const footer = () => [...dialog()!.querySelectorAll(".nx-modal-footer button")].map((button) => button.textContent);
/** The user has compared the check characters, and the step has been on screen for a moment. */
async function compared(): Promise<void> {
  click(dialog()!.querySelector('input[type="checkbox"]')!);
  await advance(1000);
}
/** A choice button carries a hint after its title. */
async function choose(title: string): Promise<void> {
  const button = [...document.querySelectorAll<HTMLButtonElement>("button.nx-e2ee-choice")].find((item) => item.textContent?.startsWith(title));
  if (!button) throw new Error(`Choice not found: ${title}`);
  click(button);
  await advance();
}
async function mountCard(encryption: string | undefined, more = {}): Promise<void> {
  mocks.status.mockResolvedValue({ configured: true, loggedIn: true, username: "alice", userId: "u1", seq: 1, verifiedAt: 1, lastError: "", encryption, ...more });
  view = mountWithClient(createElement(EncryptionCard));
  await advance();
}
function setHidden(hidden: boolean): void {
  Object.defineProperty(document, "hidden", { configurable: true, value: hidden });
  document.dispatchEvent(new Event("visibilitychange"));
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "performance", "Date"] });
  mocks.listeners.clear();
  mocks.rounds.clear();
  for (const mock of Object.values(mocks.api)) mock.mockResolvedValue({});
  mocks.api.switchStatus.mockResolvedValue({ phase: "", started: false, disable: false });
  mocks.api.devices.mockResolvedValue({ members: [LAPTOP, PHONE], unlinkedSessions: 0 });
  mocks.api.requests.mockResolvedValue({ requests: [] });
  mocks.api.pairPoll.mockResolvedValue({ pairing: null });
  mocks.api.pairCancel.mockResolvedValue({ pairing: null });
  mocks.api.keyNew.mockResolvedValue({ id: "k1", accountKey: KEY });
  mocks.unsupported.mockReturnValue(null);
  mocks.copy.mockResolvedValue(undefined);
  mocks.wake.mockResolvedValue(undefined);
  useUi.setState({ pushToast: mocks.toast });
});

afterEach(async () => {
  view?.unmount();
  view = undefined;
  await advance();
  Reflect.deleteProperty(document, "hidden");
});

async function saveNewKey(): Promise<void> {
  await press("Create a new account key");
  await press("I have saved the key");
  const groups = KEY.split("-");
  for (const input of dialog()!.querySelectorAll<HTMLInputElement>("form input")) {
    const n = Number(/Group (\d+)/.exec(dialog()!.querySelector(`label[for="${input.id}"]`)!.textContent ?? "")![1]);
    setInputValue(input, groups[n - 1].toLowerCase().replace("0", "o"));
  }
  act(() => dialog()!.querySelector("form")!.requestSubmit());
  await advance();
}

/** A background round ends, after which this device knows the account in this state. */
async function round(encryption: string | undefined, more = {}): Promise<void> {
  mocks.status.mockResolvedValue({ configured: true, loggedIn: true, username: "alice", userId: "u1", seq: 2, verifiedAt: 1, lastError: "", encryption, ...more });
  act(() => mocks.rounds.forEach((handler) => handler()));
  await advance();
}

describe("a change that only a background round learns of", () => {
  it.each(["removed", "disabled", "needs_approval", "downgraded", "restored", "rollback"])("shows %s without a reload of the page", async (state) => {
    await mountCard("active");
    expect(text()).toContain("Turn off end-to-end encryption…");
    await round(state);
    expect(document.querySelector("[data-encryption]")!.getAttribute("data-encryption")).toBe(state);
    expect(text()).toContain(encryptionStateText(state).badge);
    expect(text()).not.toContain("Turn off end-to-end encryption…");
  });

  it("reads the devices again when the sign-in ended, and asks the server for nothing when nothing changed", async () => {
    await mountCard("active");
    const calls = () => mocks.api.devices.mock.calls.length + mocks.api.switchStatus.mock.calls.length;
    const before = calls();
    await round("active");
    await round("active");
    expect(calls()).toBe(before);
    await round("active", { loggedIn: false });
    expect(calls()).toBeGreaterThan(before);
  });

  it("shows a device that was added elsewhere", async () => {
    mocks.api.devices.mockResolvedValue({ members: [LAPTOP], unlinkedSessions: 0 });
    await mountCard("active");
    await round("active", { encryptionMembers: "one" });
    expect(text()).not.toContain("Phone");
    mocks.api.devices.mockResolvedValue({ members: [LAPTOP, PHONE], unlinkedSessions: 0 });
    await round("active", { encryptionMembers: "one" });
    expect(text()).not.toContain("Phone");
    await round("active", { encryptionMembers: "two" });
    expect(text()).toContain("Phone");
  });

  it("ends an open window that can no longer work, and says why", async () => {
    await mountCard("active");
    await press("Replace the account key…");
    await saveNewKey();
    expect(footer()).toContain("Replace the account key");
    await round("removed");
    expect(text()).toContain("The account changed while this window was open");
    expect(dialog()!.textContent).toContain("This device was removed from the encrypted account");
    expect(footer()).toEqual(["Close"]);
    await press("Close");
    expect(dialog()).toBeNull();
    expect(mocks.api.keyReplace).not.toHaveBeenCalled();
  });

  it("tells a sign-out from an account without encryption", async () => {
    await mountCard("active");
    await press("Turn off end-to-end encryption…");
    await round("", { loggedIn: false });
    expect(dialog()!.textContent).toContain("no longer signed in to the account");
    expect(dialog()!.textContent).not.toContain("not end-to-end encrypted");
    expect(footer()).toEqual(["Close"]);
    await round("");
    expect(dialog()!.textContent).toContain("The account is not end-to-end encrypted now.");
  });

  it.each([
    ["Replace the account key…", { loggedIn: false }, "no longer signed in to the account"],
    ["Approve a new device…", { loggedIn: false }, "no longer signed in to the account"],
    ["Replace the account key…", {}, "The account is not end-to-end encrypted now."],
  ])("keeps the window of \"%s\" to say why it ended (%o)", async (button, more, reason) => {
    await mountCard("active");
    await press(button);
    await round("", more);
    expect(dialog()!.textContent).toContain(reason);
    expect(footer()).toEqual(["Close"]);
    await press("Close");
    expect(dialog()).toBeNull();
    // The card stayed only behind the window.
    expect(document.querySelector("[data-encryption=active]")).toBeNull();
  });

  it("cancels the approval of a window that is closed after the change", async () => {
    mocks.api.pairShow.mockResolvedValue({ pairing: flow(), qrText: "qr" });
    await mountCard("active");
    await press("Approve a new device…");
    await choose("Show a QR code");
    await round("disabled");
    expect(footer()).toEqual(["Close"]);
    expect(dialog()!.querySelector(".nx-e2ee-qr")).toBeNull();
    await press("Close");
    expect(mocks.api.pairCancel).toHaveBeenCalledWith("f1");
    expect(dialog()).toBeNull();
  });

  it("lets a running change bring its own result, and keeps an open outcome on screen", async () => {
    const answer = deferred<unknown>();
    mocks.api.keyReplace.mockReturnValue(answer.promise);
    await mountCard("active");
    await press("Replace the account key…");
    await saveNewKey();
    await press("Replace the account key");
    await round("removed");
    expect(text()).not.toContain("The account changed while this window was open");
    answer.resolve({ problem: problem("unconfirmed") });
    await advance();
    expect(text()).toContain("Keep both account keys, the old one and the new one.");
    expect(text()).not.toContain("The account changed while this window was open");
  });
});

describe("states", () => {
  it("shows nothing and asks for nothing without an account", async () => {
    await mountCard(undefined, { loggedIn: false });
    expect(view!.container.textContent).toBe("");
    expect(mocks.api.devices).not.toHaveBeenCalled();
    expect(mocks.api.requests).not.toHaveBeenCalled();
    expect(searchSettings("account key", SETTINGS_SECTIONS).some((hit) => hit.kind === "item" && hit.itemId === "account-encryption")).toBe(false);
  });

  it.each([
    "needs_approval", "removed", "rollback", "restored", "downgraded", "switching", "other_account", "unconfirmed_ordinary", "disabled", "unreadable_keys", "from_the_future",
  ])("explains %s, says the data is kept, and offers a way on", async (state) => {
    await mountCard(state);
    const info = encryptionStateText(state);
    expect(info.next).not.toBe("");
    expect(text()).toContain(info.text);
    expect(text()).toContain(info.next);
    expect(text()).toContain("The data on this device is kept.");
    // The decisions that give up protection stand beside the ordinary way on, never as the main action.
    expect(view!.container.querySelectorAll("button:not(:disabled)").length).toBeGreaterThan(0);
    expect(view!.container.querySelectorAll(".nx-btn-primary").length).toBeLessThanOrEqual(1);
    expect(mocks.api.devices).not.toHaveBeenCalled();
  });

  it("asks who turned encryption on before the keys of this device can be replaced", async () => {
    await mountCard("switched_elsewhere");
    expect(text()).toContain("Sync stopped");
    expect(view!.container.querySelector(".nx-btn-primary")).toBeNull();
    await press("Get this device approved…");
    expect(text()).toContain("Did you turn on encryption?");
    await press("No, keep the keys");
    expect(dialog()).toBeNull();
    await press("Get this device approved…");
    await press("Yes, on another device");
    expect(text()).toContain("Use a short code");
    expect(mocks.api.pairCode).not.toHaveBeenCalled();
  });

  it("keeps a window with a new key open while the vault locks and while the id of the account is unknown", async () => {
    const report = async (more: object) => {
      mocks.status.mockResolvedValue({ configured: true, loggedIn: true, username: "alice", userId: "u1", seq: 1, verifiedAt: 1, lastError: "", encryption: "active", ...more });
      act(() => mocks.listeners.forEach((listener) => listener()));
      await advance();
    };
    await mountCard("active", { userId: undefined, loggedIn: false });
    await press("Replace the account key…", view!.container);
    await saveNewKey();
    await report({});
    mocks.api.keyReplace.mockResolvedValue({ problem: problem("unconfirmed") });
    await press("Replace the account key");
    expect(text()).toContain("Keep both account keys");
    await report({ encryption: undefined, paused: true, vaultLocked: true });
    expect(text()).toContain("Keep both account keys");
    await report({});
    expect(text()).toContain("Keep both account keys");
    // Another account starts from nothing.
    await report({ userId: "u2", username: "bob" });
    expect(dialog()).toBeNull();
    await report({ encryption: undefined, paused: true, userId: "u3" });
    expect(view!.container.textContent).toBe("");
  });

  it("lists the devices with what is known about them and is found by the search", async () => {
    mocks.api.devices.mockResolvedValue({ members: [LAPTOP, { ...PHONE, platform: "android", addedAt: 1700000000000 }, { ...TABLET, label: "phone" }], unlinkedSessions: 2 });
    await mountCard("active");
    expect(text()).toContain("BBBB-BBBB-BBBB");
    expect(text()).toContain("Android");
    expect(text()).toContain("2 signed-in apps");
    expect(text()).not.toContain("Not signed in");
    expect(text().match(/Another device has the same name/g)).toHaveLength(2);
    expect(document.querySelector('[data-member="m1"] button')).toBeNull();
    expect(searchSettings("account key", SETTINGS_SECTIONS).some((hit) => hit.kind === "item" && hit.itemId === "account-encryption")).toBe(true);
  });

  it("has a text for every reason", () => {
    for (const reason of ["expired", "used", "refused", "cancelled", "wrong_code", "too_many_attempts", "not_verified", "sign_in_failed", "invalid_qr", "wrong_role", "invalid_key", "wrong_key", "key_not_prepared", "members_changed", "busy", "no_request", "too_many_requests", "too_many_devices", "already_member", "already_added", "not_member", "unknown_device", "invalid_name", "this_device", "not_encrypted", "update_required", "offline", "syncing", "unconfirmed", "vault_locked", "conflict", "stopped", "later"]) {
      expect(problemText(problem(reason, { message: "From the backend" })).length).toBeGreaterThan(10);
      expect(problemText(problem(reason)).length).toBeGreaterThan(10);
    }
    expect(problemText(problem("stopped", { state: "restored" }))).toContain("backup");
    // Only a change of the key has two keys to keep.
    expect(problemText(problem("unconfirmed", { message: "Keep both account keys until then." }))).not.toContain("both");
    expect(problemText(problem("already_added", { message: "From the backend" }))).toBe("From the backend");
    expect(sameNames(["My Mac", "ｍｙ mac", "Phone"]).size).toBe(2);
  });

  it("suggests the model of a phone, not its host name", () => {
    const agent = vi.spyOn(navigator, "userAgent", "get");
    agent.mockReturnValue("Mozilla/5.0 (Linux; Android 16; Pixel 10 Build/BP1A; wv) AppleWebKit/537.36");
    expect(suggestedDeviceName()).toBe("Pixel 10");
    agent.mockReturnValue("Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36");
    expect(suggestedDeviceName()).toBe("Android device");
    agent.mockReturnValue("Mozilla/5.0 (iPhone; CPU iPhone OS 19_0 like Mac OS X)");
    expect(suggestedDeviceName()).toBe("iPhone");
  });
});

describe("approving a device", () => {
  it("starts only the request the user picks, and shows the second code until the user closes it", async () => {
    mocks.api.requests.mockResolvedValue({ requests: [{ id: "r1", name: "NexTerm mobile", label: "Pixel", platform: "android", origin: "192.0.2.4", createdAt: 1, expiresInMs: 1000 }] });
    await mountCard("active");
    await advance(20_000);
    expect(mocks.api.pairCode).not.toHaveBeenCalled();
    expect(text()).toContain("Calls itself \"Pixel\"");
    expect(text()).toContain("NexTerm mobile · Android");
    expect(text()).toContain("192.0.2.4");
    mocks.api.pairCode.mockResolvedValue({ pairing: flow({ state: "enter_code", attemptsLeft: 3 }) });
    click(document.querySelector('button[aria-label="Continue with Pixel"]')!);
    await advance();
    expect(mocks.api.pairCode).toHaveBeenCalledExactlyOnceWith({ requestId: "r1" });

    const input = dialog()!.querySelector("input")!;
    setInputValue(input, "1234 567");
    expect([...dialog()!.querySelectorAll("button")].find((b) => b.textContent === "Approve with this code")!.disabled).toBe(true);
    mocks.api.pairEnterCode.mockResolvedValueOnce({ pairing: flow({ state: "enter_code", attemptsLeft: 2 }), problem: problem("wrong_code", { message: "The code does not match." }) });
    setInputValue(input, "1234 5670");
    await press("Approve with this code");
    expect(mocks.api.pairEnterCode).toHaveBeenLastCalledWith("f1", "12345670");
    // A poll without news keeps the message.
    mocks.api.pairPoll.mockResolvedValue({ pairing: flow({ state: "enter_code", attemptsLeft: 2 }) });
    await advance(2000);
    expect(text()).toContain("The code does not match.");
    expect(text()).toContain("Attempts left: 2");
    // The same wrong code is not sent again.
    act(() => dialog()!.querySelector("form")!.requestSubmit());
    await advance();
    expect(mocks.api.pairEnterCode).toHaveBeenCalledOnce();
    setInputValue(input, "1234 5671");
    // A held Enter key sends nothing.
    const held = new KeyboardEvent("keydown", { key: "Enter", repeat: true, bubbles: true, cancelable: true });
    act(() => void input.dispatchEvent(held));
    expect(held.defaultPrevented).toBe(true);

    mocks.api.pairEnterCode.mockResolvedValue({ pairing: flow({ state: "done", label: "Pixel", fingerprint: FINGERPRINT, code: "4821" }) });
    await press("Approve with this code");
    await advance(60_000);
    expect(dialog()!.querySelector(".nx-e2ee-code")!.textContent).toBe("4821");
    expect(text()).toContain(FINGERPRINT);

    // Escape leaves the code within reach; Done forgets it.
    mocks.api.pairPoll.mockResolvedValue({ pairing: flow({ state: "done", label: "Pixel", fingerprint: FINGERPRINT, code: "4821" }) });
    act(() => void dialog()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
    await advance();
    expect(dialog()).toBeNull();
    expect(mocks.api.pairCancel).not.toHaveBeenCalled();
    await press("Continue…");
    expect(dialog()!.querySelector(".nx-e2ee-code")!.textContent).toBe("4821");
    await advance(1000);
    await press("I have typed the code");
    expect(mocks.api.pairCancel).toHaveBeenCalledOnce();
    expect(dialog()).toBeNull();
  });

  it("asks before it approves a scanned device and names the approval the user saw", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.scan.mockResolvedValue({ kind: "scanned", text: "invite-secret" });
    await choose("Scan a QR code");
    mocks.api.pairScan.mockResolvedValue({ pairing: flow({ state: "confirm_device", label: "Pixel", fingerprint: FINGERPRINT, nameTaken: true }) });
    await press("Scan QR code");
    expect(mocks.api.pairScan).toHaveBeenCalledWith("invite-secret", undefined);
    expect(text()).toContain("already has this name");
    expect(document.activeElement?.textContent).not.toBe("Approve");
    expect(mocks.api.pairConfirm).not.toHaveBeenCalled();
    mocks.api.pairConfirm.mockResolvedValue({ pairing: flow({ state: "done", label: "Pixel" }) });
    await press("Approve");
    expect(mocks.api.pairConfirm).not.toHaveBeenCalled();
    await compared();
    await press("Approve");
    expect(mocks.api.pairConfirm).toHaveBeenCalledExactlyOnceWith("f1");
    expect(document.body.innerHTML).not.toContain("invite-secret");
  });

  it("never puts Approve where Cancel was, and ignores a press meant for the step before", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.api.pairShow.mockResolvedValue({ pairing: flow(), qrText: "x" });
    await choose("Show a QR code");
    expect(footer().at(-1)).toBe("Cancel");
    mocks.api.pairPoll.mockResolvedValue({ pairing: flow({ state: "confirm_device", label: "Pixel", fingerprint: FINGERPRINT }) });
    await advance(2000);
    expect(footer()).toEqual(["Approve", "Refuse"]);
    expect(text()).toContain("Compare all 12");
    expect(text()).not.toContain("typed codes");
    click(dialog()!.querySelector('input[type="checkbox"]')!);
    await press("Approve");
    expect(mocks.api.pairConfirm).not.toHaveBeenCalled();
    mocks.api.pairConfirm.mockResolvedValue({ pairing: flow({ state: "done", label: "Pixel" }) });
    await advance(1000);
    await press("Approve");
    expect(mocks.api.pairConfirm).toHaveBeenCalledOnce();
  });

  it("does not take over the approval of another window", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.api.pairShow.mockResolvedValue({ pairing: flow({ state: "confirm_device", label: "Mine", fingerprint: FINGERPRINT }), qrText: "x" });
    await choose("Show a QR code");
    await compared();
    mocks.api.pairPoll.mockResolvedValue({ pairing: flow({ id: "f2", state: "confirm_device", label: "Other", fingerprint: FINGERPRINT }) });
    await advance(2000);
    expect(text()).toContain("Another approval is still open");
    expect(footer()).toEqual(["Cancel"]);
    await press("Cancel");
    expect(mocks.api.pairConfirm).not.toHaveBeenCalled();
    expect(mocks.api.pairCancel).not.toHaveBeenCalled();
  });

  it("ends only its own approval", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.api.pairShow.mockResolvedValue({ pairing: flow(), qrText: "x" });
    await choose("Show a QR code");
    mocks.api.pairCancel.mockResolvedValue({ pairing: flow({ id: "f2", state: "confirm_device", label: "Other" }), problem: problem("no_request") });
    await press("Cancel");
    expect(mocks.api.pairCancel).toHaveBeenCalledExactlyOnceWith("f1");
    expect(dialog()).toBeNull();
  });

  it("describes a waiting device without a name of its own by what is known", async () => {
    mocks.api.requests.mockResolvedValue({ requests: [{ id: "r9", name: "NexTerm desktop", origin: "192.0.2.9", createdAt: Date.now() - 180_000, expiresInMs: 100_000 }] });
    await mountCard("active");
    expect(text()).not.toContain("Calls itself");
    expect(text()).toContain("Address 192.0.2.9");
    expect(text()).toContain("waiting for 3 min");
  });

  it("stays open when cancelling met another running step", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.api.pairShow.mockResolvedValue({ pairing: flow(), qrText: "x" });
    await choose("Show a QR code");
    mocks.api.pairCancel.mockResolvedValueOnce({ pairing: null, problem: problem("syncing", { message: "NexTerm is still syncing." }) });
    await press("Cancel");
    expect(text()).toContain("NexTerm is still syncing.");
    expect(dialog()!.querySelector("svg.nx-qr")).not.toBeNull();
    await press("Cancel");
    expect(dialog()).toBeNull();
    expect(mocks.api.pairCancel).toHaveBeenCalledTimes(2);
  });

  it("offers the removal for every failure that names a device", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.api.pairShow.mockResolvedValueOnce({ pairing: null, problem: problem("not_verified", { memberId: "m2", message: "Not verified." }) });
    await choose("Show a QR code");
    expect(text()).toContain("may already be in the device list");
    expect(footer()).toEqual(["Remove this device…", "Cancel"]);
    mocks.api.pairShow.mockResolvedValueOnce({ pairing: flow({ state: "failed", problem: problem("expired", { memberId: "m2", message: "Expired." }) }) });
    await choose("Show a QR code");
    expect(text()).toContain("may already be in the device list");
    await press("Remove this device…");
    expect(text()).toContain("What happened to \"Phone\"?");
  });

  it("offers a new account key at once for a device the list does not show", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.api.pairShow.mockResolvedValue({ pairing: null, problem: problem("unconfirmed", { memberId: "m9", message: "It is not known." }) });
    await choose("Show a QR code");
    await press("Remove this device…");
    expect(text()).toContain("not in the device list");
    await press("Replace the account key…");
    expect(text()).toContain("Create a new account key");
    expect(mocks.api.removeDevice).not.toHaveBeenCalled();
  });

  it("leads on without a camera after it was refused", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.scan.mockResolvedValue({ kind: "permission-blocked" });
    await choose("Scan a QR code");
    await press("Scan QR code");
    expect(text()).toContain("not allowed to use the camera");
    await press("Continue without a camera");
    expect(text()).toContain("Show a QR code");
    expect(mocks.api.pairScan).not.toHaveBeenCalled();
  });

  it("writes out why a computer cannot scan", async () => {
    mocks.unsupported.mockReturnValue("Only on a phone.");
    await mountCard("active");
    await press("Approve a new device…");
    const scan = [...document.querySelectorAll<HTMLButtonElement>("button.nx-e2ee-choice")].find((b) => b.textContent?.startsWith("Scan a QR code"))!;
    expect(scan.disabled).toBe(true);
    expect(scan.textContent).toContain("Only on a phone.");
  });

  it("counts down, stops asking when the approval expired, and starts again", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.api.pairShow.mockResolvedValue({ pairing: flow({ expiresInMs: 65_000 }), qrText: "nexterm-invite" });
    await choose("Show a QR code");
    expect(dialog()!.querySelector("svg.nx-qr")).not.toBeNull();
    expect(text()).toContain("Expires in 1:05");
    mocks.api.pairPoll.mockResolvedValue({ pairing: flow({ state: "failed", expiresInMs: 0, problem: problem("expired", { message: "This approval request has expired." }) }) });
    await advance(2000);
    expect(text()).toContain("has expired");
    expect(dialog()!.querySelector("svg.nx-qr")).toBeNull();
    const polls = mocks.api.pairPoll.mock.calls.length;
    await advance(30_000);
    expect(mocks.api.pairPoll).toHaveBeenCalledTimes(polls);
    await press("Start again");
    expect(mocks.api.pairCancel).toHaveBeenCalledOnce();
    expect(text()).toContain("Show a QR code");
  });

  it("does not ask while the page is hidden, and gives up when the settings close", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.api.pairShow.mockResolvedValue({ pairing: flow(), qrText: "x" });
    mocks.api.pairPoll.mockResolvedValue({ pairing: flow() });
    await choose("Show a QR code");
    act(() => setHidden(true));
    const polls = mocks.api.pairPoll.mock.calls.length;
    const lists = mocks.api.requests.mock.calls.length;
    await advance(60_000);
    expect(mocks.api.pairPoll).toHaveBeenCalledTimes(polls);
    expect(mocks.api.requests).toHaveBeenCalledTimes(lists);
    view!.unmount();
    view = undefined;
    expect(mocks.api.pairCancel).toHaveBeenCalledOnce();
  });

  it("drops the answer of a poll that an action overtook", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    const late = deferred<unknown>();
    mocks.api.pairShow.mockResolvedValue({ pairing: flow(), qrText: "x" });
    await choose("Show a QR code");
    mocks.api.pairPoll.mockResolvedValueOnce({ pairing: flow({ state: "confirm_device", label: "Pixel" }) }).mockReturnValueOnce(late.promise);
    await advance(2000);
    mocks.api.pairConfirm.mockResolvedValue({ pairing: flow({ state: "done", label: "Pixel" }) });
    await compared();
    await press("Approve");
    late.resolve({ pairing: flow({ state: "confirm_device", label: "Pixel" }) });
    await advance();
    expect(text()).toContain("was added to your account");
  });

  it("offers to remove a device that was added although the user cancelled", async () => {
    await mountCard("active");
    await press("Approve a new device…");
    mocks.api.pairShow.mockResolvedValue({ pairing: flow({ state: "finishing", label: "Tablet" }) });
    await choose("Show a QR code");
    mocks.api.pairCancel.mockResolvedValueOnce({ pairing: flow({ state: "finishing" }), problem: problem("unconfirmed", { memberId: "m3", message: "It is not known whether the new device was added." }) });
    await press("Cancel");
    expect(text()).toContain("It is not known");
    expect(text()).toContain("Close anyway");
    mocks.api.pairCancel.mockResolvedValue({ pairing: null, problem: problem("already_added", { memberId: "m3", message: "The new device was already added to the account." }) });
    mocks.api.devices.mockResolvedValue({ members: [LAPTOP, PHONE, TABLET], unlinkedSessions: 0 });
    await press("Cancel");
    expect(text()).toContain("already added");
    expect(footer()).toEqual(["Remove this device…", "Keep it"]);
    await press("Remove this device…");
    expect(text()).toContain("What happened to \"Tablet\"?");
  });

  it("offers to finish an approval that was decided before the settings were closed", async () => {
    mocks.api.pairPoll.mockResolvedValue({ pairing: flow({ state: "done", label: "Pixel", code: "0042", expiresInMs: 90_000 }) });
    await mountCard("active");
    await press("Continue…", document.querySelector('[data-setting="account-encryption"]')!);
    expect(dialog()!.querySelector(".nx-e2ee-code")!.textContent).toBe("0042");
  });
});

describe("this device is new", () => {
  it("sends its name, shows the code, and takes the second one", async () => {
    await mountCard("needs_approval");
    await press("Get this device approved", view!.container);
    setInputValue(dialog()!.querySelector("input")!, " Work laptop ");
    mocks.api.pairCode.mockResolvedValue({ pairing: flow({ approver: false, state: "waiting", label: "Work laptop", fingerprint: FINGERPRINT }) });
    await choose("Use a short code");
    expect(mocks.api.pairCode).toHaveBeenCalledWith({ label: "Work laptop" });
    expect(text()).toContain("choose \"Work laptop\"");
    mocks.api.pairPoll.mockResolvedValue({ pairing: flow({ approver: false, state: "show_code", label: "Work laptop", code: "12345678", fingerprint: FINGERPRINT }) });
    await advance(2000);
    expect(dialog()!.querySelector(".nx-e2ee-code")!.textContent).toBe("12345678");
    mocks.api.pairPoll.mockResolvedValue({ pairing: flow({ approver: false, state: "enter_code", fingerprint: FINGERPRINT }) });
    await advance(2000);
    expect(text()).not.toContain("12345678");
    setInputValue(dialog()!.querySelector("input")!, "4821");
    mocks.api.pairEnterCode.mockResolvedValue({ pairing: flow({ approver: false, state: "done" }) });
    await press("Finish");
    expect(text()).toContain("This device is approved");
  });

  it("joins with the typed key only after the list was confirmed, again when it changed, and keeps no key", async () => {
    await mountCard("needs_approval");
    await press("Get this device approved", view!.container);
    await choose("Type the account key");
    setInputValue(dialog()!.querySelector("input")!, KEY);
    mocks.api.keyJoinCheck.mockResolvedValue({ id: "j1", members: [LAPTOP], joined: false });
    await press("Continue");
    expect(document.querySelector<HTMLInputElement>('input[type="password"]')).toBeNull();
    expect(document.body.innerHTML).not.toContain(KEY);
    const add = () => [...dialog()!.querySelectorAll("button")].find((b) => b.textContent === "Add this device")!;
    expect(add().disabled).toBe(true);
    click(dialog()!.querySelector('input[type="checkbox"]')!);
    mocks.api.keyJoinConfirm.mockResolvedValueOnce({ id: "j2", members: [LAPTOP, PHONE], joined: false, problem: problem("members_changed") });
    await press("Add this device");
    expect(text()).toContain("New in this list");
    expect(add().disabled).toBe(true);
    click(dialog()!.querySelector('input[type="checkbox"]')!);
    mocks.api.keyJoinConfirm.mockResolvedValueOnce({ id: "j2", members: [], joined: false, problem: problem("offline", { message: "The server does not answer." }) });
    await press("Add this device");
    expect(text()).toContain("Phone");
    mocks.api.keyJoinConfirm.mockResolvedValueOnce({ members: [], joined: true });
    await press("Add this device");
    expect(mocks.api.keyJoinConfirm.mock.calls.map(([id]) => id as string)).toEqual(["j1", "j2", "j2"]);
    expect(text()).toContain("This device is approved");
    await press("Done");
    expect(mocks.api.keyJoinCancel).not.toHaveBeenCalled();
  });

  it("asks to shut out the devices of earlier key joins, also one the server hides", async () => {
    const joinWith = { id: "j1", members: [PHONE], joined: false, unconfirmedIds: ["m2", "m9"] };
    await mountCard("needs_approval", { userId: "u-left" });
    await press("Get this device approved", view!.container);
    await choose("Type the account key");
    setInputValue(dialog()!.querySelector("input")!, KEY);
    mocks.api.keyJoinCheck.mockResolvedValue(joinWith);
    await press("Continue");
    expect(dialog()!.querySelector('[data-member="m2"]')!.textContent).toContain("From an earlier attempt");
    expect(text()).toContain("that the server does not list here");
    click(dialog()!.querySelector('input[type="checkbox"]')!);
    mocks.api.keyJoinConfirm.mockResolvedValue({ members: [LAPTOP, PHONE], joined: true, unconfirmedIds: ["m2", "m9"] });
    await press("Add this device");
    mocks.status.mockResolvedValue({ configured: true, loggedIn: true, username: "alice", userId: "u-left", seq: 1, verifiedAt: 1, lastError: "", encryption: "active" });
    await press("Done");
    expect(view!.container.querySelector('[data-member="m2"]')!.textContent).toContain("From an earlier attempt");
    expect(view!.container.querySelector('[data-member="m1"]')!.textContent).not.toContain("From an earlier attempt");
    await press("Replace the account key…", view!.container.querySelector('[role="alert"] ~ [role="alert"]')!);
    await saveNewKey();
    mocks.api.keyReplace.mockResolvedValue({});
    await press("Replace the account key");
    await press("Done");
    expect(text()).not.toContain("the server does not list");
    view!.unmount();
    await mountCard("active", { userId: "u-left" });
    expect(text()).toContain("It is marked in the list");
  });

  it("tells about a device left behind when a key join with a lost answer is cancelled", async () => {
    await mountCard("removed");
    await press("Get this device approved", view!.container);
    await choose("Type the account key");
    setInputValue(dialog()!.querySelector("input")!, KEY);
    mocks.api.keyJoinCheck.mockResolvedValue({ id: "j1", members: [LAPTOP], joined: false });
    await press("Continue");
    mocks.api.keyJoinCancel.mockResolvedValue({ problem: problem("unconfirmed", { memberId: "m9", message: "It is not known whether the new device was added." }) });
    await press("Cancel");
    expect(text()).toContain("It is not known");
    await press("Done");
    expect(dialog()).toBeNull();
  });
});

describe("account key and removal", () => {
  it("creates the key on request only, wants parts typed back, then removes a lost device with it", async () => {
    await mountCard("active");
    click(document.querySelector('button[aria-label=\'Remove "Phone"\']')!);
    await advance();
    await press("Continue");
    expect(mocks.api.keyNew).not.toHaveBeenCalled();
    await press("Create a new account key");
    expect(dialog()!.querySelectorAll(".nx-e2ee-key li")).toHaveLength(14);
    await press("Copy");
    expect(mocks.copy).toHaveBeenCalledExactlyOnceWith(KEY);
    await press("I have saved the key");
    const inputs = dialog()!.querySelectorAll<HTMLInputElement>("form input");
    for (const input of inputs) setInputValue(input, "ZZZZ");
    act(() => dialog()!.querySelector("form")!.requestSubmit());
    expect(text()).toContain("does not match the new key");
    expect(mocks.api.removeDevice).not.toHaveBeenCalled();
    await press("Show the key again");
    await press("I have saved the key");
    const groups = KEY.split("-");
    for (const input of dialog()!.querySelectorAll<HTMLInputElement>("form input")) {
      const n = Number(/Group (\d+)/.exec(dialog()!.querySelector(`label[for="${input.id}"]`)!.textContent ?? "")![1]);
      setInputValue(input, groups[n - 1]);
    }
    act(() => dialog()!.querySelector("form")!.requestSubmit());
    await advance();
    for (const group of ["DDDD", "MMMM", "PPPP"]) expect(document.body.innerHTML).not.toContain(group);

    mocks.api.removeDevice.mockResolvedValueOnce({ problem: problem("members_changed") });
    mocks.api.devices.mockResolvedValue({ members: [LAPTOP, PHONE, TABLET], unlinkedSessions: 0 });
    await press("Remove \"Phone\"");
    expect(text()).toContain("New in this list");
    expect([...dialog()!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Try again")!.disabled).toBe(true);
    click(dialog()!.querySelector('input[type="checkbox"]')!);
    mocks.api.removeDevice.mockResolvedValueOnce({ problem: problem("unconfirmed") });
    await press("Try again");
    expect(text()).toContain("Keep both account keys");
    mocks.api.removeDevice.mockResolvedValueOnce({});
    await press("Try again");
    expect(mocks.api.removeDevice.mock.calls.map(([args]) => args as unknown)).toEqual([
      { memberId: "m2", seenMemberIds: ["m1", "m2"], keyId: "k1" },
      { memberId: "m2", seenMemberIds: ["m1", "m2", "m3"], keyId: "k1" },
      { memberId: "m2", seenMemberIds: ["m1", "m2", "m3"], keyId: "k1" },
    ]);
    expect(mocks.api.keyNew).toHaveBeenCalledOnce();
    expect(text()).toContain("change your sign-in password");
    expect(text()).toContain("A lost device may have added others");
    expect(JSON.stringify(mocks.toast.mock.calls)).not.toContain("AAAA");
    expect(JSON.stringify({ ...sessionStorage, ...localStorage })).not.toContain("BBBB-CCCC");
  });

  it("retires a device without a new key", async () => {
    await mountCard("active");
    click(document.querySelector('button[aria-label=\'Remove "Phone"\']')!);
    await advance();
    click(dialog()!.querySelectorAll('input[type="radio"]')[1]);
    await press("Continue");
    await press("Remove \"Phone\"");
    expect(mocks.api.removeDevice).toHaveBeenCalledWith({ memberId: "m2", seenMemberIds: ["m1", "m2"], keepAccountKey: true });
    expect(mocks.api.keyNew).not.toHaveBeenCalled();
    expect(text()).not.toContain("change your sign-in password");
  });

  it("does not decide by a list it could not read again", async () => {
    await mountCard("active");
    click(document.querySelector('button[aria-label=\'Remove "Phone"\']')!);
    await advance();
    click(dialog()!.querySelectorAll('input[type="radio"]')[1]);
    await press("Continue");
    mocks.api.removeDevice.mockResolvedValueOnce({ problem: problem("members_changed") });
    mocks.api.devices.mockResolvedValueOnce({ members: [], unlinkedSessions: 0, problem: problem("offline") });
    await press("Remove \"Phone\"");
    expect([...dialog()!.querySelectorAll("button")].map((b) => b.textContent)).not.toContain("Try again");
    await press("Load the list again");
    click(dialog()!.querySelector('input[type="checkbox"]')!);
    await press("Try again");
    expect(mocks.api.removeDevice).toHaveBeenCalledTimes(2);
  });

  it("replaces the key, keeps both after a lost answer, and drops the text", async () => {
    await mountCard("active");
    await press("Replace the account key…", view!.container);
    await saveNewKey();
    expect(mocks.api.keyReplace).not.toHaveBeenCalled();
    expect(text()).not.toContain("GGGG");
    mocks.api.keyReplace.mockRejectedValueOnce(new Error("bridge closed"));
    await press("Replace the account key");
    expect(text()).toContain("Keep both account keys");
    mocks.api.keyReplace.mockResolvedValueOnce({});
    await press("Try again");
    expect(mocks.api.keyReplace.mock.calls).toEqual([["k1"], ["k1"]]);
    expect(text()).toContain("The new account key is valid");
  });

  it("saves the key to the file the user picked", async () => {
    await mountCard("active");
    await press("Replace the account key…", view!.container);
    await press("Create a new account key");
    mocks.savePath.mockResolvedValue("/home/me/key.txt");
    mocks.saveText.mockResolvedValue(undefined);
    expect(text()).toContain("A saved file is not protected");
    await press("Save to a file");
    expect(mocks.saveText).toHaveBeenCalledWith("/home/me/key.txt", expect.stringContaining(KEY));
    expect(mocks.announce).toHaveBeenCalledWith("/home/me/key.txt", expect.any(String), { share: false });
    expect(text()).toContain("Move the file to a safe place");
    await press("Cancel");
    expect(document.body.innerHTML).not.toContain("GGGG");
  });

  it("clears the clipboard after a minute, but only if the key is still in it", async () => {
    await mountCard("active");
    await press("Replace the account key…", view!.container);
    await press("Create a new account key");
    await press("Copy");
    mocks.read.mockResolvedValue("something else");
    await advance(60_000);
    expect(mocks.copy).toHaveBeenCalledExactlyOnceWith(KEY);
    await press("Copy");
    await press("Cancel");
    mocks.read.mockResolvedValue(KEY);
    act(() => setHidden(true));
    await advance(60_000);
    expect(mocks.copy).toHaveBeenCalledTimes(2);
    act(() => setHidden(false));
    await advance();
    expect(mocks.copy).toHaveBeenLastCalledWith("");
  });

  it("gives a second copy its own minute and tries again when the clipboard could not be read", async () => {
    await mountCard("active");
    await press("Replace the account key…", view!.container);
    await press("Create a new account key");
    await press("Copy");
    await advance(40_000);
    await press("Copy");
    mocks.read.mockResolvedValue(KEY);
    await advance(30_000);
    expect(mocks.read).not.toHaveBeenCalled();
    mocks.read.mockRejectedValueOnce(new Error("not in front"));
    await advance(30_000);
    expect(mocks.copy).toHaveBeenCalledTimes(2);
    act(() => void window.dispatchEvent(new Event("focus")));
    await advance();
    expect(mocks.copy).toHaveBeenLastCalledWith("");
    act(() => void window.dispatchEvent(new Event("focus")));
    await advance();
    expect(mocks.read).toHaveBeenCalledTimes(2);
  });

  it("protects the screen exactly while the key is shown", async () => {
    const protect = vi.fn(async () => true);
    (window as unknown as { wails?: object }).wails = { setScreenProtect: protect };
    try {
      await mountCard("active");
      await press("Replace the account key…", view!.container);
      expect(protect).not.toHaveBeenCalled();
      await press("Create a new account key");
      expect(protect.mock.calls).toEqual([[true]]);
      await press("Cancel");
      expect(protect.mock.calls).toEqual([[true], [false]]);
    } finally {
      delete (window as unknown as { wails?: object }).wails;
    }
  });

  it("resets the forgotten password of the signed-in account", async () => {
    await mountCard("active");
    await press("Forgot the sign-in password…", view!.container);
    const inputs = dialog()!.querySelectorAll("input");
    expect(inputs).toHaveLength(3);
    setInputValue(inputs[0], KEY);
    setInputValue(inputs[1], "new-password");
    setInputValue(inputs[2], "new-password");
    mocks.api.resetPassword.mockResolvedValue({ reset: true, link: { connect: "connected" } });
    await press("Set new password");
    expect(mocks.api.resetPassword).toHaveBeenCalledWith({ accountKey: KEY, newPassword: "new-password" });
    expect(text()).toContain("you are signed in");
  });

  it("checks a saved key and clears the field", async () => {
    await mountCard("active");
    await press("Check an account key…", view!.container);
    const input = dialog()!.querySelector("input")!;
    setInputValue(input, KEY);
    mocks.api.keyCheck.mockResolvedValue({ current: false });
    await press("Check");
    expect(mocks.api.keyCheck).toHaveBeenCalledWith(KEY);
    expect(input.value).toBe("");
    expect(text()).toContain("not valid any more");
  });
});

describe("forgotten password", () => {
  const CONNECTION = { insecure: true, proxy: { type: "socks5" as const, host: "127.0.0.1", port: 1080, username: "" } };
  async function fill(): Promise<void> {
    view = mountWithClient(createElement(ForgotPassword, { show: true, url: "https://srv.example", username: "alice", connection: CONNECTION, disabled: false }));
    await press("Forgot your password?", view!.container);
    expect(mocks.api.resetPassword).not.toHaveBeenCalled();
    expect(text()).toContain("If an administrator resets the account, you still need the old password");
    expect(dialog()!.querySelector("h3")!.textContent).toBe("If you have an account key");
    await press("Use the account key…");
    const inputs = dialog()!.querySelectorAll("input");
    setInputValue(inputs[2], KEY);
    setInputValue(inputs[3], "new-password");
    expect([...dialog()!.querySelectorAll("button")].find((b) => b.textContent === "Set new password")!.dataset.disabledReason).toBe("The two passwords do not match");
    setInputValue(inputs[4], "new-password");
  }

  it("sets the password and goes on to the second factor without keeping the key", async () => {
    await fill();
    mocks.api.resetPassword.mockResolvedValue({ reset: true, link: { connect: "mfa_required" } });
    await press("Set new password");
    expect(mocks.api.resetPassword).toHaveBeenCalledWith({ url: "https://srv.example", username: "alice", insecure: true, proxy: { ...CONNECTION.proxy, password: null }, accountKey: KEY, newPassword: "new-password" });
    expect(text()).toContain("Your password was changed.");
    setInputValue(dialog()!.querySelector("input")!, "123456");
    mocks.mfa.mockResolvedValue({ connect: "connected" });
    await press("Verify and sign in");
    expect(mocks.mfa).toHaveBeenCalledWith("123456");
    expect(text()).toContain("you are signed in");
  });

  it("says that the password was changed although signing in failed", async () => {
    await fill();
    mocks.api.resetPassword.mockResolvedValue({ reset: true, problem: problem("stopped", { state: "needs_approval", message: "The password was changed, but this device could not sign in." }) });
    await press("Set new password");
    expect(text()).toContain("The password was changed, but this device could not sign in.");
    expect(text()).toContain("The new password is valid now");
    expect(text()).not.toContain("cannot read its data yet");
  });

  it("checks the certificate of any server but the one the user exempted", async () => {
    await fill();
    expect(text()).toContain("certificate of this server is not checked");
    setInputValue(dialog()!.querySelectorAll("input")[0], "other.example");
    expect(text()).not.toContain("certificate of this server is not checked");
    mocks.api.resetPassword.mockResolvedValue({ reset: false, problem: problem("offline", { message: "x" }) });
    await press("Set new password");
    expect(mocks.api.resetPassword).toHaveBeenCalledWith(expect.objectContaining({ url: "https://other.example", insecure: false, proxy: { ...CONNECTION.proxy, password: null } }));
  });

  it("answers a refusal without telling what was wrong, and an unknown outcome as unknown", async () => {
    await fill();
    mocks.api.resetPassword.mockResolvedValueOnce({ reset: false, problem: problem("wrong_key", { message: "x" }) });
    await press("Set new password");
    expect(text()).toContain("Check the server, the username and the account key");
    mocks.api.resetPassword.mockRejectedValueOnce({ code: "bad_param", message: "The new password is too short" });
    await press("Set new password");
    expect(text()).not.toContain("It is not known whether");
    mocks.api.resetPassword.mockRejectedValueOnce(new Error("bridge closed"));
    await press("Set new password");
    expect(text()).toContain("It is not known whether the password was changed");
  });
});
