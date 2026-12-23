/** @vitest-environment jsdom */

import { createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clickButton, flush, flushUntil, mountWithClient, setInputValue, type MountedView } from "../reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  const names = ["devices", "requests", "pairPoll", "enableCheck", "disableCheck", "switchStatus", "switchResume"] as const;
  return {
    api: Object.fromEntries(names.map((name) => [name, vi.fn()])) as Record<(typeof names)[number], ReturnType<typeof vi.fn>>,
    status: vi.fn(), linkGet: vi.fn(), linkSet: vi.fn(), mfa: vi.fn(), toast: vi.fn(),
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
vi.mock("../../../ipc/events", async (original) => ({ ...(await original<typeof import("../../../ipc/events")>()), listenEvent: async () => () => undefined }));
vi.mock("../../../features/settings/AuthCard", () => ({ AuthCard: () => null }));
vi.mock("../../../features/settings/AccountCard", () => ({ AccountCard: () => null }));
vi.mock("../../../features/settings/DesktopAccountSummary", () => ({ DesktopAccountSummary: () => null }));

import { SyncCard } from "../../../features/settings/SyncCard";
import { useUi } from "../../../app/store";

const LINK = { url: "https://sync.example.com", username: "alice", insecure: false, hasPassword: true, verifiedAt: 1, lastError: "" };
const RENEW = { reason: "sign_in_again", message: "" };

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

  // The backend saves a changed password and drops the old session before the server checks it.
  it("shows the full form when a changed password was refused", async () => {
    mocks.linkSet.mockImplementation(async () => {
      mocks.status.mockResolvedValue({ configured: true, loggedIn: false, seq: 0, verifiedAt: 0, lastError: "Wrong password" });
      return { ...LINK, connect: "", lastError: "Wrong password" };
    });
    await open();
    await takeOffer("Turn on end-to-end encryption…");
    setInputValue(password()!, "pw-123456");
    await press("Sign in", card());
    expect(mocks.linkSet.mock.calls).toEqual([[{ password: "pw-123456" }]]);
    await flushUntil(() => card().querySelector("#sync-url") !== null);
    expect(card().querySelector<HTMLInputElement>("#sync-user")!.value).toBe("alice");
    expect(card().textContent!.split("Wrong password")).toHaveLength(2);
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("offers it also while the outcome of an earlier request is open", async () => {
    mocks.api.switchStatus.mockResolvedValue({ phase: "", started: true, disable: true, unconfirmed: true, elsewhere: false });
    await open("active");
    await press("Ask the server again", document.body);
    await flushUntil(() => has(dialog(), "Sign in again…"));
    expect(dialog()!.textContent).toContain("It is not known whether encryption is off");
  });
});
