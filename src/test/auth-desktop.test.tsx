/** @vitest-environment jsdom */
// Desktop account card: identity comes from the server session of the "Account Sync" link (syncApi.status),
// role is probed via remoteAccountApi.adminUsers; all account operations go through the remoteAccountApi proxy,
// features not covered by the proxy (logout / TOTP / registration toggle) are hidden as-is with a note to manage in the browser.
import { act, createElement, Fragment } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, deferred, flush, flushUntil as flushUntilBase, mount, setInputValue, type MountedView } from "./features/reactTestUtils";

async function flushUntil(predicate: () => boolean, maxTicks = 60): Promise<void> {
  await flush();
  await flushUntilBase(predicate, maxTicks);
  await flush();
}

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    status: vi.fn(),
    linkGet: vi.fn(),
    me: vi.fn(),
    devices: vi.fn(),
    deviceRevoke: vi.fn(),
    adminUsers: vi.fn(),
    adminCreateUser: vi.fn(),
    adminSetUserState: vi.fn(),
    adminDeleteUser: vi.fn(),
    changePassword: vi.fn(),
    ask: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    syncApi: { ...actual.syncApi, status: mocks.status, linkGet: mocks.linkGet },
  };
});

vi.mock("../ipc/remoteApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/remoteApi")>();
  return {
    ...actual,
    remoteAccountApi: {
      me: mocks.me,
      devices: mocks.devices,
      deviceRevoke: mocks.deviceRevoke,
      adminUsers: mocks.adminUsers,
      adminCreateUser: mocks.adminCreateUser,
      adminSetUserState: mocks.adminSetUserState,
      adminDeleteUser: mocks.adminDeleteUser,
      changePassword: mocks.changePassword,
    },
  };
});

vi.mock("../ui/dialogs", () => ({ ask: mocks.ask }));

import { AuthCard } from "../features/settings/AuthCard";
import { DesktopAccountSummary } from "../features/settings/DesktopAccountSummary";
import { AccountCard } from "../features/settings/AccountCard";
import { useUi } from "../app/store";
import { useFleetAccount } from "../features/fleet/useFleetAccount";

const ADMIN = {
  id: "u-admin",
  username: "root",
  display_name: "",
  role: "superadmin" as const,
  state: "active" as const,
  must_change_password: false,
  mfa_enabled: true,
  created_at: 1,
  updated_at: 1,
  last_login_at: 1700000000000,
};
const ALICE = {
  id: "u-alice",
  username: "alice",
  display_name: "Alice",
  role: "user" as const,
  state: "active" as const,
  must_change_password: false,
  mfa_enabled: false,
  created_at: 2,
  updated_at: 2,
  last_login_at: 1700000000000,
};
const MACBOOK = { id: "d-1", name: "MacBook", kind: "desktop", created_at: 1, last_seen_at: 1700000000000, revoked_at: 0 };

function syncStatus(loggedIn: boolean, username = "", userId = "") {
  return {
    configured: loggedIn,
    loggedIn,
    ...(username ? { username, userId } : {}),
    head: "head-1",
    seq: 7,
    verifiedAt: 1700000000000,
    lastError: "",
  };
}

// Regular user: the adminUsers probe is rejected by the server (403), identity falls back to the minimal view.
function seedUser() {
  mocks.status.mockResolvedValue(syncStatus(true, "alice", "u-alice"));
  mocks.me.mockResolvedValue({ user: ALICE });
  mocks.linkGet.mockResolvedValue({ url: "https://server-a.example", username: "alice", insecure: false, hasPassword: true, verifiedAt: 1, lastError: "" });
  mocks.adminUsers.mockRejectedValue({ code: "forbidden", message: "Super administrator access required" });
}

function seedAdmin() {
  mocks.status.mockResolvedValue(syncStatus(true, "root", "u-admin"));
  mocks.me.mockResolvedValue({ user: ADMIN });
  mocks.linkGet.mockResolvedValue({ url: "https://server-a.example", username: "root", insecure: false, hasPassword: true, verifiedAt: 1, lastError: "" });
  mocks.adminUsers.mockResolvedValue({ users: [ADMIN, ALICE] });
}

let mounted: MountedView | undefined;

// "summary" adds the account details the desktop connection card shows above the security cards.
function mountCards(both: "auth" | "account" | "all" | "summary"): { client: QueryClient } {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const node =
    both === "auth"
      ? createElement(AuthCard)
      : both === "account"
        ? createElement(AccountCard)
        : both === "summary"
          ? createElement(Fragment, null, createElement(DesktopAccountSummary), createElement(AuthCard), createElement(AccountCard))
          : createElement(Fragment, null, createElement(AuthCard), createElement(AccountCard));
  mounted = mount(createElement(QueryClientProvider, { client }, node));
  return { client };
}

function rowOf(container: ParentNode, username: string): HTMLElement {
  const row = [...container.querySelectorAll<HTMLElement>("div.border-b")].find((d) =>
    d.querySelector(`span[title="${username}"]`),
  );
  if (!row) throw new Error(`row not found: ${username}`);
  return row;
}

// Opens the row's action menu and returns its item labels; rows without a menu return [].
function menuLabels(container: ParentNode, username: string): string[] {
  const trigger = rowOf(container, username).querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]');
  if (!trigger) return [];
  act(() => trigger.click());
  return [...document.querySelectorAll('[role="menuitem"] .nx-menu-label')].map((label) => label.textContent?.trim() ?? "");
}

function chooseAction(container: ParentNode, username: string, label: string): void {
  menuLabels(container, username);
  const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) => el.querySelector(".nx-menu-label")?.textContent?.trim() === label);
  if (!item) throw new Error(`menu item ${label} not found for ${username}`);
  act(() => item.click());
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast });
  mocks.devices.mockResolvedValue({ devices: [MACBOOK] });
  mocks.deviceRevoke.mockResolvedValue({ ok: true });
  mocks.adminCreateUser.mockResolvedValue({ user: ALICE });
  mocks.adminSetUserState.mockResolvedValue({ ok: true });
  mocks.adminDeleteUser.mockResolvedValue({ ok: true, warnings: [] });
  mocks.ask.mockResolvedValue(true);
});

afterEach(async () => {
  await flush();
  mounted?.unmount();
  mounted = undefined;
  await flush();
});

describe("desktop account card signed-out state", () => {
  it("renders neither card while the link is signed out", async () => {
    mocks.status.mockResolvedValue(syncStatus(false));
    mountCards("all");
    await flush();
    await flush();
    expect(mounted!.container.textContent ?? "").toBe("");
    expect(mocks.adminUsers).not.toHaveBeenCalled();
  });

  it("refreshes identity after invalidating [\"sync-link\"] and hides the card on logout", async () => {
    seedUser();
    const { client } = mountCards("auth");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Change password"));

    mocks.status.mockResolvedValue(syncStatus(false));
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["sync-link"] });
    });
    await flushUntil(() => (mounted!.container.textContent ?? "") === "");
  });
});

describe("desktop account card regular user", () => {
  it("shows the account details and regular-user badge once, and leaves login and TOTP to the connection card", async () => {
    seedUser();
    mountCards("summary");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("MacBook"));

    const text = mounted!.container.textContent ?? "";
    expect(text).toContain("Alice");
    expect(text).toContain("Regular user");
    const buttonLabels = [...mounted!.container.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(buttonLabels).not.toContain("Sign out");
    expect(buttonLabels).not.toContain("Sign out of all sessions");
    expect(buttonLabels).not.toContain("Add device");
    // TOTP is managed in the server's web interface; the connection card links there, the security cards do not.
    expect(buttonLabels).not.toContain("Turn on two-factor authentication");
    expect(text).not.toContain("Two-factor binding, rebinding and disabling are not yet available on desktop");
    // Non-super-admin: the user management card is not rendered
    expect(text).not.toContain("User management");
    expect(text).not.toContain("Open registration");
  });

  it("changes the password through remoteAccountApi.changePassword and immediately shows the one-time recovery key", async () => {
    seedUser();
    mocks.changePassword.mockResolvedValue({ ok: true, recoveryKey: "AAAA-BBBB-CCCC-DDDD" });
    mountCards("auth");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Change password"));

    clickButton(mounted!.container, "Change password");
    await flush();
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Current password"]')!, "old-pass-123");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="New password"]')!, "new-pass-456");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Confirm new password"]')!, "new-pass-456");
    await flush();
    clickButton(mounted!.container, "Confirm change");

    await flushUntil(() => mocks.changePassword.mock.calls.length === 1);
    expect(mocks.changePassword).toHaveBeenCalledWith("old-pass-123", "new-pass-456");
    expect(mocks.toast).toHaveBeenCalledWith("success", "Password changed; sessions on other devices have been signed out");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("AAAA-BBBB-CCCC-DDDD"));
    expect(mounted!.container.textContent ?? "").toContain("New recovery key (shown only once)");
    clickButton(mounted!.container, "I have saved it");
  });

  it("keeps a late one-time recovery key with the account that changed its password", async () => {
    seedUser();
    const changed = deferred<{ ok: boolean; recoveryKey: string }>();
    mocks.changePassword.mockReturnValueOnce(changed.promise);
    const { client } = mountCards("auth");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Change password"));

    clickButton(mounted!.container, "Change password");
    await flush();
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Current password"]')!, "old-pass-123");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="New password"]')!, "new-pass-456");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Confirm new password"]')!, "new-pass-456");
    await flush();
    clickButton(mounted!.container, "Confirm change");
    await flushUntil(() => mocks.changePassword.mock.calls.length === 1);

    const bob = { ...ALICE, id: "u-bob", username: "bob" };
    mocks.status.mockResolvedValue(syncStatus(true, bob.username, bob.id));
    mocks.me.mockResolvedValue({ user: bob });
    mocks.linkGet.mockResolvedValue({ url: "https://server-b.example", username: bob.username, insecure: false, hasPassword: true, verifiedAt: 2, lastError: "" });
    const identityReads = mocks.me.mock.calls.length;
    await act(async () => { await client.invalidateQueries({ queryKey: ["sync-link"] }); });
    await flushUntil(() => mocks.me.mock.calls.length > identityReads);
    for (let i = 0; i < 5; i += 1) await flush();

    await act(async () => { changed.resolve({ ok: true, recoveryKey: "LATE-KEY-FOR-ALICE" }); });
    expect(mounted!.container.textContent).not.toContain("LATE-KEY-FOR-ALICE");

    seedUser();
    await act(async () => { await client.invalidateQueries({ queryKey: ["sync-link"] }); });
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("LATE-KEY-FOR-ALICE"));
    clickButton(mounted!.container, "I have saved it");
  });

  it("shows password-change failures as-is", async () => {
    seedUser();
    mocks.changePassword.mockRejectedValue({ code: "invalid_credentials", message: "Incorrect current password" });
    mountCards("auth");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Change password"));

    clickButton(mounted!.container, "Change password");
    await flush();
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Current password"]')!, "wrong-pass-1");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="New password"]')!, "new-pass-456");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Confirm new password"]')!, "new-pass-456");
    await flush();
    clickButton(mounted!.container, "Confirm change");

    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Incorrect current password"));
  });

  it("confirms before revoking a device, then revokes through the proxy and refreshes the list", async () => {
    seedUser();
    mountCards("auth");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("MacBook"));

    clickButton(mounted!.container, "Revoke");
    await flushUntil(() => mocks.deviceRevoke.mock.calls.length === 1);
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("MacBook");
    expect(mocks.deviceRevoke).toHaveBeenCalledWith("d-1");
    await flushUntil(() => mocks.devices.mock.calls.length >= 2);
  });

  it("does not revoke the device when confirmation is canceled", async () => {
    seedUser();
    mocks.ask.mockResolvedValue(false);
    mountCards("auth");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("MacBook"));

    clickButton(mounted!.container, "Revoke");
    await flush();
    expect(mocks.deviceRevoke).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("says that nothing was revoked when the sign-in ended while the question was open", async () => {
    seedUser();
    const confirmation = deferred<boolean>();
    mocks.ask.mockImplementationOnce(() => confirmation.promise);
    const { client } = mountCards("auth");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("MacBook"));
    clickButton(mounted!.container, "Revoke");
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    mocks.status.mockResolvedValue(syncStatus(false));
    await act(async () => { await client.invalidateQueries({ queryKey: ["sync-link"] }); });
    await flushUntil(() => !(mounted!.container.textContent ?? "").includes("MacBook"));
    await act(async () => { confirmation.resolve(true); });
    expect(mocks.deviceRevoke).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("so nothing was done"));
  });
});

describe("desktop account card superadmin", () => {
  it("hides the old same-named account while the new server link arrives before identity", async () => {
    seedAdmin();
    const { client } = mountCards("account");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));

    const nextIdentity = deferred<{ user: typeof ADMIN }>();
    const nextAdmin = { ...ADMIN, id: "u-admin-on-server-b" };
    mocks.me.mockImplementationOnce(() => nextIdentity.promise);
    mocks.linkGet.mockResolvedValue({ url: "https://server-b.example", username: "root", insecure: false, hasPassword: true, verifiedAt: 2, lastError: "" });
    mocks.adminUsers.mockResolvedValue({ users: [nextAdmin, { ...ALICE, id: "u-bob", username: "bob" }] });

    let invalidation: Promise<unknown> = Promise.resolve();
    act(() => { invalidation = client.invalidateQueries({ queryKey: ["sync-link"] }); });
    await flushUntil(() => mocks.me.mock.calls.length >= 2 && mocks.linkGet.mock.calls.length >= 2);
    await flush();
    expect(mounted!.container.textContent).not.toContain("User management");
    expect(mounted!.container.textContent).not.toContain("alice");

    await act(async () => {
      nextIdentity.resolve({ user: nextAdmin });
      await invalidation;
    });
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("bob"));
    expect(mounted!.container.textContent).not.toContain("alice");
  });

  it("separates identical admin identities across servers and ignores an old list response", async () => {
    seedAdmin();
    const { client } = mountCards("account");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));
    clickButton(mounted!.container, "Add user");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="Username"]')!, "draft-user");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="Initial password (at least 8 characters)"]')!, "private-draft-123");

    const oldList = deferred<{ users: (typeof ADMIN | typeof ALICE)[] }>();
    mocks.adminUsers.mockImplementationOnce(() => oldList.promise);
    mocks.adminUsers.mockResolvedValue({ users: [ADMIN, { ...ALICE, id: "u-bob", username: "bob" }] });
    clickButton(mounted!.container, "Refresh");
    await flushUntil(() => mocks.adminUsers.mock.calls.length === 2);

    mocks.linkGet.mockResolvedValue({ url: "https://server-b.example", username: "root", insecure: false, hasPassword: true, verifiedAt: 2, lastError: "" });
    await act(async () => { await client.invalidateQueries({ queryKey: ["sync-link"] }); });
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("bob"));
    expect(mounted!.container.textContent).not.toContain("alice");
    expect(mounted!.container.querySelector('input[placeholder="Initial password (at least 8 characters)"]')).toBeNull();

    await act(async () => { oldList.resolve({ users: [ADMIN, ALICE] }); });
    expect(mounted!.container.textContent).toContain("bob");
    expect(mounted!.container.textContent).not.toContain("alice");
  });

  it.each(["Disable", "Reset", "Delete"])("does not execute an old admin confirmation after the account switches, and says so (%s)", async (action) => {
    seedAdmin();
    const { client } = mountCards("account");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));
    const confirmation = deferred<boolean>();
    mocks.ask.mockImplementationOnce(() => confirmation.promise);
    chooseAction(mounted!.container, "alice", action);
    await flushUntil(() => mocks.ask.mock.calls.length === 1);

    const nextAdmin = { ...ADMIN, id: "u-admin-b", username: "second-admin" };
    mocks.status.mockResolvedValue(syncStatus(true, nextAdmin.username, nextAdmin.id));
    mocks.me.mockResolvedValue({ user: nextAdmin });
    mocks.linkGet.mockResolvedValue({ url: "https://server-a.example", username: nextAdmin.username, insecure: false, hasPassword: true, verifiedAt: 2, lastError: "" });
    mocks.adminUsers.mockResolvedValue({ users: [nextAdmin] });
    await act(async () => { await client.invalidateQueries({ queryKey: ["sync-link"] }); });
    await flushUntil(() => (mounted!.container.textContent ?? "").includes(nextAdmin.username));

    await act(async () => { confirmation.resolve(true); });
    expect(mocks.adminSetUserState).not.toHaveBeenCalled();
    expect(mocks.adminDeleteUser).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("so nothing was done"));
    expect(mounted!.container.textContent).not.toContain("alice");
  });

  it("shows the superadmin badge and latest login after the identity probe finds the user list", async () => {
    seedAdmin();
    mountCards("summary");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("Super administrator"));

    const text = mounted!.container.textContent ?? "";
    expect(text).toContain("Super administrator");
    expect(text).toContain("Last sign-in");
  });

  it("lists every user with a self marker and hides the registration toggle with an explanation", async () => {
    seedAdmin();
    mountCards("account");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));

    const text = mounted!.container.textContent ?? "";
    expect(text).toContain("root");
    expect(text).toContain("(you)");
    expect(text).toContain('Open registration and the two-factor policy are managed in the server web UI, under "Server account"');
    expect(mounted!.container.querySelector('input[type="checkbox"]')).toBeNull();
    expect(menuLabels(mounted!.container, "alice")).toEqual(["Disable", "Reset", "Delete"]);
    expect(rowOf(mounted!.container, "root").querySelectorAll("button")).toHaveLength(0);
  });

  it("creates a user through the proxy with a username and initial password", async () => {
    seedAdmin();
    mountCards("account");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));

    clickButton(mounted!.container, "Add user");
    await flushUntil(() => mounted!.container.querySelector('input[placeholder="Username"]') !== null);
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="Username"]')!, "bob");
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="Initial password (at least 8 characters)"]')!, "bob-pw-12345");
    await flush();
    clickButton(mounted!.container, "Create");

    await flushUntil(() => mocks.adminCreateUser.mock.calls.length === 1);
    expect(mocks.adminCreateUser).toHaveBeenCalledWith("bob", "bob-pw-12345", "");
    await flushUntil(() => mocks.adminUsers.mock.calls.length >= 2);
  });

  it("disables a user through adminSetUserState(disabled) and refreshes", async () => {
    seedAdmin();
    mountCards("account");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));

    chooseAction(mounted!.container, "alice", "Disable");
    await flushUntil(() => mocks.adminSetUserState.mock.calls.length === 1);
    expect(mocks.adminSetUserState).toHaveBeenCalledWith("u-alice", "disabled");
    await flushUntil(() => mocks.adminUsers.mock.calls.length >= 2);
  });

  it("resets a user through adminSetUserState(reset_required) and preserves the confirmation copy", async () => {
    seedAdmin();
    mountCards("account");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));

    chooseAction(mounted!.container, "alice", "Reset");
    await flushUntil(() => mocks.adminSetUserState.mock.calls.length === 1);
    const question = String(mocks.ask.mock.calls[0]?.[0]);
    expect(question).toContain("data key");
    expect(question).toContain("two-factor binding");
    expect(mocks.adminSetUserState).toHaveBeenCalledWith("u-alice", "reset_required");
  });

  it("deletes a user through the proxy and drops its row", async () => {
    seedAdmin();
    mountCards("account");
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));

    mocks.adminUsers.mockResolvedValue({ users: [ADMIN] });
    chooseAction(mounted!.container, "alice", "Delete");
    await flushUntil(() => mocks.adminDeleteUser.mock.calls.length === 1);
    expect(mocks.adminDeleteUser).toHaveBeenCalledWith("u-alice");
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("cannot be recovered");
    await flushUntil(() => !(mounted!.container.textContent ?? "").includes("alice"));
  });
});

describe("fleet account identity", () => {
  function FleetProbe() {
    const account = useFleetAccount();
    return createElement("span", null, account.loading ? "loading" : `${account.userId ?? "none"}:${account.isAdmin ? "admin" : "user"}`);
  }

  it("resolves the role through remote_account_me without listing every user", async () => {
    seedAdmin();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(createElement(QueryClientProvider, { client }, createElement(FleetProbe)));
    await flushUntil(() => (mounted!.container.textContent ?? "") === "u-admin:admin");
    expect(mocks.me).toHaveBeenCalled();
    expect(mocks.adminUsers).not.toHaveBeenCalled();
  });

  it("falls back to the admin probe when remote_account_me is unavailable", async () => {
    seedAdmin();
    mocks.me.mockRejectedValue({ code: "not_found", message: "not found" });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(createElement(QueryClientProvider, { client }, createElement(FleetProbe)));
    await flushUntil(() => (mounted!.container.textContent ?? "") === "u-admin:admin");
    expect(mocks.adminUsers).toHaveBeenCalledTimes(1);
  });
});
