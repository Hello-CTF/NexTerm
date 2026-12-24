/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clickButton, flush, flushUntil, mountWithClient, setInputValue, type MountedView } from "../reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  const names = ["devices", "requests", "pairPoll", "enableCheck", "disableCheck", "switchStatus", "switchResume", "enableRetired"] as const;
  return {
    api: Object.fromEntries(names.map((name) => [name, vi.fn()])) as Record<(typeof names)[number], ReturnType<typeof vi.fn>>,
    status: vi.fn(), linkGet: vi.fn(), linkSet: vi.fn(), mfa: vi.fn(), toast: vi.fn(), rounds: new Set<() => void>(),
  };
});

vi.mock("../../../ipc/e2eeApi", () => ({ e2eeApi: mocks.api }));
vi.mock("../../../ipc/commands", async (original) => {
  const actual = await original<typeof import("../../../ipc/commands")>();
  return { ...actual, syncApi: { ...actual.syncApi, status: mocks.status, linkGet: mocks.linkGet } };
});
vi.mock("../../../ipc/remoteApi", async (original) => {
  const actual = await original<typeof import("../../../ipc/remoteApi")>();
  return { ...actual, remoteLinkApi: { ...actual.remoteLinkApi, linkSet: mocks.linkSet, mfa: mocks.mfa } };
});
vi.mock("../../../ipc/events", async (original) => ({ ...(await original<typeof import("../../../ipc/events")>()), listenEvent: async (topic: string, handler: () => void) => {
  if (topic === "sync://round-complete") mocks.rounds.add(handler);
  return () => { mocks.rounds.delete(handler); };
} }));
vi.mock("../../../features/settings/AuthCard", () => ({ AuthCard: () => null }));
vi.mock("../../../features/settings/AccountCard", () => ({ AccountCard: () => null }));
vi.mock("../../../features/settings/DesktopAccountSummary", () => ({ DesktopAccountSummary: () => null }));

import { OpenSignIn } from "../../../features/e2ee/openSignIn";
import { UnreadableChoices } from "../../../features/e2ee/switchParts";
import { WaitingRequests } from "../../../features/e2ee/WaitingRequests";
import { SyncCard } from "../../../features/settings/SyncCard";
import { useUi } from "../../../app/store";

const LINK = { url: "https://sync.example.com", username: "alice", insecure: false, hasPassword: true, verifiedAt: 1, lastError: "" };
const RENEW = { reason: "sign_in_again", message: "This device signed in before the server was updated. Sign in again in the sync settings, then repeat this step." };

let view: MountedView | undefined;
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const card = () => document.querySelector<HTMLElement>('[data-testid="server-account-card"]')!;
const password = () => card().querySelector<HTMLInputElement>("#sync-pass");
const has = (scope: ParentNode | null, name: string) => [...(scope?.querySelectorAll("button") ?? [])].some((item) => item.textContent?.trim() === name);

async function press(name: string, scope: ParentNode): Promise<void> {
  await flushUntil(() => has(scope, name));
  clickButton(scope, name);
  await flush();
}
async function open(encryption?: string): Promise<void> {
  mocks.status.mockResolvedValue({ configured: true, loggedIn: true, username: "alice", userId: "u1", seq: 1, verifiedAt: 1, lastError: "", encryption });
  view = mountWithClient(createElement(SyncCard));
  await flushUntil(() => document.querySelector("[data-encryption]") !== null);
}
/** Opens the window of a change, whose check needs another sign-in, and takes the offer. */
async function takeOffer(start: string): Promise<void> {
  await press(start, document.body);
  await press("Check this account", dialog()!);
  await press("Sign in again…", dialog()!);
  await flushUntil(() => password() !== null);
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.rounds.clear();
  mocks.linkGet.mockResolvedValue(LINK);
  mocks.api.devices.mockResolvedValue({ members: [], unlinkedSessions: 0 });
  mocks.api.requests.mockResolvedValue({ requests: [] });
  mocks.api.pairPoll.mockResolvedValue({ pairing: null });
  mocks.api.switchStatus.mockResolvedValue({ phase: "", started: false, disable: false, unconfirmed: false, elsewhere: false });
  mocks.api.enableCheck.mockResolvedValue({ kinds: {}, unreadable: [], problem: RENEW });
  mocks.api.disableCheck.mockResolvedValue({ kinds: {}, unreadable: [], problem: RENEW });
  mocks.api.switchResume.mockResolvedValue({ done: false, unreadable: [], problem: RENEW });
  useUi.setState({ pushToast: mocks.toast });
});

afterEach(async () => {
  await flush();
  view?.unmount();
  view = undefined;
});

describe("a saved password that the server refused", () => {
  const REFUSED = "The server does not accept the saved password of this account. Sign in again in the sync settings.";
  const refused = async (more = {}) => {
    mocks.status.mockResolvedValue({ configured: true, loggedIn: false, signInAgain: true, username: "alice", seq: 1, verifiedAt: 1, lastError: REFUSED, ...more });
    view = mountWithClient(createElement(SyncCard));
    await flushUntil(() => card()?.querySelector('[data-testid="sign-in-again"]') != null);
  };

  it.each([undefined, "active"])("says that sync stopped, and opens the form with the address and the name (%s)", async (encryption) => {
    await refused({ encryption });
    expect(card().textContent).toContain("does not sync until you sign in");
    expect(card().textContent).toContain("any changes it has not sent yet are kept");
    expect(card().querySelector(".nx-alert-danger")).toBeNull();
    expect(password()).toBeNull();
    await press("Sign in again…", card());
    expect(card().querySelector<HTMLInputElement>("#sync-url")!.value).toBe(LINK.url);
    expect(card().querySelector<HTMLInputElement>("#sync-user")!.value).toBe("alice");
    // The saved password is the one the server refused.
    expect([...card().querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent === "Sign in")!.disabled).toBe(true);

    mocks.linkSet.mockResolvedValueOnce({ ...LINK, connect: "", lastError: "Remote sign-in failed: Incorrect username or password" });
    setInputValue(password()!, "wrong");
    await press("Sign in", card());
    await flushUntil(() => card().textContent!.includes("Incorrect username or password"));
    expect(password()).not.toBeNull();
    expect(mocks.toast).not.toHaveBeenCalled();

    mocks.linkSet.mockResolvedValueOnce({ ...LINK, connect: "connected" });
    setInputValue(password()!, "right");
    mocks.status.mockResolvedValue({ configured: true, loggedIn: true, username: "alice", userId: "u1", seq: 1, verifiedAt: 1, lastError: "", encryption });
    await press("Sign in", card());
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Signed in again. This device syncs again.");
    expect(mocks.linkSet.mock.lastCall![0]).toMatchObject({ url: LINK.url, username: "alice", password: "right" });
    await flushUntil(() => has(card(), "Sign out"));
    expect(card().querySelector('[data-testid="sign-in-again"]')).toBeNull();
  });
});

describe("a step that needs another sign-in", () => {
  it.each([
    [undefined, "Turn on end-to-end encryption…", "off"],
    ["active", "Turn off end-to-end encryption…", "on"],
  ])("says that nothing changed (%s)", async (encryption, start, outcome) => {
    await open(encryption);
    await press(start, document.body);
    await press("Check this account", dialog()!);
    await flushUntil(() => dialog()!.querySelector("[data-outcome]") !== null);
    expect(dialog()!.querySelector<HTMLElement>("[data-outcome]")!.dataset.outcome).toBe(outcome);
    expect(dialog()!.textContent).toContain("before the server was updated");
  });

  it("signs in with the saved password and the second factor, without a sign-out", async () => {
    mocks.linkSet.mockResolvedValue({ ...LINK, connect: "mfa_required" });
    mocks.mfa.mockResolvedValue({ ...LINK, connect: "connected" });
    await open();
    await takeOffer("Turn on end-to-end encryption…");
    expect(dialog()).toBeNull();
    // Another server or account would be another link, whose keys and changes are other ones.
    expect(card().querySelector("#sync-url, #sync-user")).toBeNull();

    await press("Sign in", card());
    expect(mocks.linkSet.mock.calls).toEqual([[{}]]);
    await flushUntil(() => card().querySelector("#sync-mfa-code") !== null);
    setInputValue(card().querySelector<HTMLInputElement>("#sync-mfa-code")!, "123456");
    await press("Verify and sign in", card());
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Signed in again. You can repeat the step now.");
    await flushUntil(() => has(card(), "Sign out"));
    expect(password()).toBeNull();
  });

  it("keeps the form open with the reason when the sign-in fails, and can be left", async () => {
    mocks.linkSet.mockResolvedValue({ ...LINK, connect: "", lastError: "Too many attempts; try again later" });
    await open("active");
    await takeOffer("Turn off end-to-end encryption…");
    await press("Sign in", card());
    await flushUntil(() => card().textContent!.includes("Too many attempts"));
    expect(mocks.toast).not.toHaveBeenCalled();
    await press("Cancel", card());
    expect(password()).toBeNull();
    expect(has(card(), "Sign out")).toBe(true);
  });

  // The backend checks a new password before it replaces the link, so the old session stays.
  it("stays signed in when a changed password was refused, and takes the right one afterwards", async () => {
    mocks.linkSet.mockResolvedValue({ ...LINK, connect: "", lastError: "Wrong password" });
    await open();
    await takeOffer("Turn on end-to-end encryption…");
    for (const value of ["pw-123456", "pw-654321"]) {
      setInputValue(password()!, value);
      await press("Sign in", card());
      await flushUntil(() => mocks.linkSet.mock.lastCall?.[0].password === value && !card().textContent!.includes("Signing in…"));
      expect(card().textContent!.split("Wrong password")).toHaveLength(2);
      expect(card().querySelector("#sync-url, #sync-user")).toBeNull();
      expect(password()!.value).toBe("");
    }
    expect(mocks.toast).not.toHaveBeenCalled();

    // Signed in counts also while the state of the account keeps it from syncing.
    mocks.linkSet.mockResolvedValue({ ...LINK, connect: "connected", lastError: "The switch is not finished" });
    setInputValue(password()!, "pw-right1");
    await press("Sign in", card());
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast.mock.calls).toEqual([["success", "Signed in again. You can repeat the step now."]]);
    expect(has(card(), "Sign out")).toBe(true);
  });

  it("does not call a refused first sign-in saved", async () => {
    mocks.status.mockResolvedValue({ configured: true, loggedIn: false, seq: 0, verifiedAt: 0, lastError: "" });
    mocks.linkGet.mockResolvedValue({ ...LINK, url: "", username: "", hasPassword: false, verifiedAt: 0 });
    mocks.linkSet.mockImplementation(async () => {
      mocks.linkGet.mockResolvedValue({ ...LINK, verifiedAt: 0 });
      mocks.status.mockResolvedValue({ configured: true, loggedIn: false, signInAgain: true, username: "alice", seq: 0, verifiedAt: 0, lastError: "Wrong password" });
      return { ...LINK, connect: "", lastError: "Wrong password" };
    });
    view = mountWithClient(createElement(SyncCard));
    await flushUntil(() => password() !== null);
    setInputValue(card().querySelector<HTMLInputElement>("#sync-url")!, LINK.url);
    setInputValue(card().querySelector<HTMLInputElement>("#sync-user")!, "alice");
    setInputValue(password()!, "pw-123456");
    await press("Sign in", card());
    await flushUntil(() => card().textContent!.includes("Wrong password") && !card().textContent!.includes("Signing in…"));
    expect(mocks.toast).not.toHaveBeenCalled();
    expect(password()).not.toBeNull();
    expect(card().querySelector<HTMLInputElement>("#sync-url")!.value).toBe(LINK.url);
    expect(card().querySelector<HTMLInputElement>("#sync-user")!.value).toBe("alice");
    expect(card().textContent).toContain("This device does not sync until you sign in.");
    expect(card().textContent).not.toContain("not sent yet");
    expect(has(card(), "Sign in again…")).toBe(false);

    mocks.linkSet.mockImplementation(async () => {
      mocks.status.mockResolvedValue({ configured: true, loggedIn: true, username: "alice", userId: "u1", seq: 1, verifiedAt: 1, lastError: "" });
      return { ...LINK, connect: "connected" };
    });
    setInputValue(password()!, "pw-right1");
    await press("Sign in", card());
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast.mock.calls).toEqual([["success", "Sign-in details saved. Automatic sync is on."]]);
    await flushUntil(() => has(card(), "Sign out"));
    expect(password()).toBeNull();
  });

  it("shows the account when a first sign-in that could not reach the server succeeds by itself", async () => {
    const waiting = { configured: true, loggedIn: false, username: "alice", seq: 0, verifiedAt: 0, lastError: "Cannot reach the server" };
    mocks.status.mockResolvedValue(waiting);
    mocks.linkSet.mockResolvedValue({ ...LINK, connect: "", lastError: "Cannot reach the server" });
    view = mountWithClient(createElement(SyncCard));
    await flushUntil(() => password() !== null);
    setInputValue(password()!, "pw-123456");
    await press("Sign in", card());
    await flushUntil(() => card().textContent!.includes("Cannot reach the server") && !card().textContent!.includes("Signing in…"));
    expect(password()).not.toBeNull();
    mocks.status.mockResolvedValue({ ...waiting, loggedIn: true, userId: "u1", verifiedAt: 1, lastError: "" });
    act(() => mocks.rounds.forEach((handler) => handler()));
    await flushUntil(() => has(card(), "Sign out"));
    expect(password()).toBeNull();
  });

  it("does not say that no device waits when the list could not be read", async () => {
    mocks.api.requests.mockResolvedValue({ requests: [], problem: RENEW });
    view = mountWithClient(createElement(WaitingRequests, { onPick: vi.fn() }));
    await flushUntil(() => document.body.textContent!.includes("before the server was updated"));
    expect(document.body.textContent).not.toContain("No device is waiting");
  });

  it("offers the sign-in when saving the old templates needs it", async () => {
    mocks.api.enableRetired.mockResolvedValue({ objects: [], problem: RENEW });
    const openSignIn = vi.fn();
    const item = { id: "r", kind: "runbook_template", blobHash: "h" } as never;
    view = mountWithClient(createElement(OpenSignIn.Provider, { value: openSignIn }, createElement(UnreadableChoices, { items: [item], given: new Set<string>(), onChange: vi.fn() })));
    await press("Save the old templates…", document.body);
    await press("Sign in again…", document.body);
    expect(openSignIn).toHaveBeenCalledOnce();
  });

  it("offers it also while the outcome of an earlier request is open", async () => {
    mocks.api.switchStatus.mockResolvedValue({ phase: "", started: true, disable: true, unconfirmed: true, elsewhere: false });
    await open("active");
    await press("Ask the server again", document.body);
    await flushUntil(() => has(dialog(), "Sign in again…"));
    expect(dialog()!.textContent).toContain("It is not known whether encryption is off");
  });
});
