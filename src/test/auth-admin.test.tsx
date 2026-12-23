/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, deferred, flush, flushUntil as flushUntilBase, mount, setInputValue, type MountedView } from "./features/reactTestUtils";

async function flushUntil(predicate: () => boolean, maxTicks = 60): Promise<void> {
  await flush();
  await flushUntilBase(predicate, maxTicks);
  await flush();
}

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    users: vi.fn(),
    createUser: vi.fn(),
    disableUser: vi.fn(),
    resetUser: vi.fn(),
    deleteUser: vi.fn(),
    settingsGet: vi.fn(),
    settingsPut: vi.fn(),
    status: vi.fn(),
    ask: vi.fn(),
    toast: vi.fn(),
  };
});

vi.mock("../ipc/authApi", async (importOriginal) => {
  const original = await importOriginal<typeof import("../ipc/authApi")>();
  return {
    ...original,
    authApi: {
      status: mocks.status,
      logout: vi.fn().mockResolvedValue({ ok: true }),
      logoutAll: vi.fn().mockResolvedValue({ revoked: 1 }),
      devices: vi.fn().mockResolvedValue({ devices: [] }),
      deviceRevoke: vi.fn().mockResolvedValue({ ok: true }),
    },
    adminApi: {
      users: mocks.users,
      createUser: mocks.createUser,
      disableUser: mocks.disableUser,
      resetUser: mocks.resetUser,
      deleteUser: mocks.deleteUser,
      settingsGet: mocks.settingsGet,
      settingsPut: mocks.settingsPut,
    },
  };
});
vi.mock("../ui/dialogs", () => ({ ask: mocks.ask }));

import { AccountCard } from "../features/settings/AccountCard";
import { useAuth } from "../features/auth/store";
import { useUi } from "../app/store";

const SELF = {
  id: "u-admin",
  username: "root",
  display_name: "",
  role: "superadmin" as const,
  state: "active" as const,
  must_change_password: false,
  mfa_enabled: false,
  created_at: 1,
  updated_at: 1,
  last_login_at: 1,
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
  last_login_at: 2,
};

let mounted: MountedView | undefined;

function mountCard(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(AccountCard)));
}

function userRow(container: HTMLElement, username: string): Element | undefined {
  return [...container.querySelectorAll("div.border-b")].find((d) => d.querySelector(`span[title="${username}"]`));
}

// Opens the row's action menu and returns its item labels; rows without a menu return [].
function openUserMenu(container: HTMLElement, username: string): string[] {
  const trigger = userRow(container, username)?.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]');
  if (!trigger) return [];
  act(() => trigger.click());
  return [...document.querySelectorAll('[role="menuitem"] .nx-menu-label')].map((label) => label.textContent?.trim() ?? "");
}

function chooseUserAction(container: HTMLElement, username: string, label: string): void {
  openUserMenu(container, username);
  const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) => el.querySelector(".nx-menu-label")?.textContent?.trim() === label);
  if (!item) throw new Error(`menu item ${label} not found for ${username}`);
  act(() => item.click());
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast });
  useAuth.setState({
    status: { initialized: true, registration_open: false, auth: "on" },
    user: SELF,
    dek: null,
    gate: "ready",
    pendingRecoveryKey: null,
    error: null,
  });
  mocks.users.mockResolvedValue({ users: [SELF, ALICE] });
  mocks.settingsGet.mockResolvedValue({ registration_open: false, mfa_required: false });
  mocks.settingsPut.mockResolvedValue({ registration_open: true, mfa_required: false });
  mocks.createUser.mockResolvedValue({ user: ALICE });
  mocks.disableUser.mockResolvedValue({ ok: true });
  mocks.resetUser.mockResolvedValue({ ok: true });
  mocks.deleteUser.mockResolvedValue({ ok: true, warnings: [] });
  mocks.status.mockResolvedValue({ initialized: true, registration_open: true, auth: "on" });
  mocks.ask.mockResolvedValue(true);
});

afterEach(async () => {
  await flush();
  mounted?.unmount();
  mounted = undefined;
  await flush();
  useAuth.setState({ user: null, dek: null, gate: "ready", pendingRecoveryKey: null, error: null, status: null });
});

describe("AccountCard superadmin user management", () => {
  it("does not render for non-superadmins", async () => {
    useAuth.setState({ user: { ...SELF, role: "user" } });
    mounted = mountCard();
    await flush();
    expect(mounted.container.textContent ?? "").not.toContain("User management");
  });

  it("lists users and their states without allowing self-disable or self-reset", async () => {
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("root");
    expect(text).toContain("alice");
    expect(text).toContain("(you)");
    expect(openUserMenu(mounted.container, "root")).toEqual([]);
  });

  it("shows disable only for active users while keeping reset for other non-self states", async () => {
    const disabled = { ...ALICE, id: "u-disabled", username: "disabled", state: "disabled" as const };
    const resetRequired = { ...ALICE, id: "u-reset", username: "reset", state: "reset_required" as const };
    mocks.users.mockResolvedValue({ users: [SELF, ALICE, disabled, resetRequired] });
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("reset"));

    const actionLabels = (username: string) => {
      const labels = openUserMenu(mounted!.container, username);
      act(() => {
        document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      });
      return labels;
    };
    expect(actionLabels("root")).toEqual([]);
    expect(actionLabels("alice")).toEqual(["Disable", "Reset", "Delete"]);
    expect(actionLabels("disabled")).toEqual(["Reset", "Delete"]);
    expect(actionLabels("reset")).toEqual(["Reset", "Delete"]);
  });

  it("submits the username and initial password when creating a user", async () => {
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    clickButton(mounted.container, "Add user");
    await flushUntil(() => mounted!.container.querySelector('input[placeholder="Username"]') !== null);

    setInputValue(mounted.container.querySelector<HTMLInputElement>('input[placeholder="Username"]')!, "bob");
    setInputValue(mounted.container.querySelector<HTMLInputElement>('input[placeholder="Initial password (at least 8 characters)"]')!, "bob-pw-123");
    await flush();
    clickButton(mounted.container, "Create");
    await flushUntil(() => mocks.createUser.mock.calls.length > 0);
    expect(mocks.createUser).toHaveBeenCalledWith("bob", "bob-pw-123", "");
    await flushUntil(() => mocks.users.mock.calls.length >= 2);
  });

  it("confirms before disabling a user, then calls the API and refreshes", async () => {
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    chooseUserAction(mounted.container, "alice", "Disable");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("alice");
    await flushUntil(() => mocks.disableUser.mock.calls.length > 0);
    expect(mocks.disableUser).toHaveBeenCalledWith("u-alice");
  });

  it("does not disable the user when confirmation is canceled", async () => {
    mocks.ask.mockResolvedValue(false);
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    chooseUserAction(mounted.container, "alice", "Disable");
    await flush();
    expect(mocks.disableUser).not.toHaveBeenCalled();
  });

  it("explains data keys, sessions, MFA bindings, and cloud ciphertext recovery in the reset confirmation", async () => {
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    chooseUserAction(mounted.container, "alice", "Reset");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    const question = String(mocks.ask.mock.calls[0]?.[0]);
    expect(question).toContain("Their data key");
    expect(question).toContain("all sessions");
    expect(question).toContain("two-factor binding are cleared");
    expect(question).toContain("server ciphertext must be re-synced from a device that still holds the data");
    await flushUntil(() => mocks.resetUser.mock.calls.length > 0);
    expect(mocks.resetUser).toHaveBeenCalledWith("u-alice");
  });
});

describe("AccountCard user deletion", () => {
  it("offers delete for other users only", async () => {
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    expect(openUserMenu(mounted.container, "root")).toEqual([]);
    expect(openUserMenu(mounted.container, "alice")).toContain("Delete");
    expect(mounted.container.textContent).toContain("Deleting permanently removes the user and all their server data");
  });

  it("offers delete for a disabled user and removes its row once deleted", async () => {
    const disabled = { ...ALICE, id: "u-bob", username: "bob", state: "disabled" as const };
    mocks.users.mockResolvedValue({ users: [SELF, disabled] });
    const pending = deferred<{ ok: boolean; warnings: string[] }>();
    mocks.deleteUser.mockImplementation(() => pending.promise);
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("bob"));
    expect(userRow(mounted.container, "bob")?.textContent).toContain("Disabled");

    mocks.users.mockResolvedValue({ users: [SELF] });
    chooseUserAction(mounted.container, "bob", "Delete");
    await flushUntil(() => mocks.deleteUser.mock.calls.length > 0);
    expect(mocks.deleteUser).toHaveBeenCalledWith("u-bob");
    // While the server purges, the row reads as being deleted, not as a disabled account.
    expect(userRow(mounted.container, "bob")?.textContent).toContain("Deleting…");
    expect(userRow(mounted.container, "bob")?.textContent).not.toContain("Disabled");

    await act(async () => { pending.resolve({ ok: true, warnings: [] }); });
    await flushUntil(() => userRow(mounted!.container, "bob") === undefined);
    expect(mounted.container.textContent).not.toContain("bob");
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("bob"));
  });

  it("shows an unfinished server deletion as being deleted with only delete offered", async () => {
    const stuck = { ...ALICE, state: "disabled" as const, deleting: true };
    mocks.users.mockResolvedValue({ users: [SELF, stuck] });
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    expect(userRow(mounted.container, "alice")?.textContent).toContain("Deleting…");
    expect(userRow(mounted.container, "alice")?.textContent).not.toContain("Disabled");
    expect(openUserMenu(mounted.container, "alice")).toEqual(["Delete"]);
  });

  it("warns that deletion is irreversible, names the user, then deletes and refreshes", async () => {
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    chooseUserAction(mounted.container, "alice", "Delete");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    const [question, options] = mocks.ask.mock.calls[0] as [string, { kind?: string; confirmLabel?: string }];
    expect(question).toContain("alice");
    expect(question).toContain("cannot be recovered");
    expect(question).toContain("all its server data");
    expect(options.kind).toBe("warning");
    expect(options.confirmLabel).toBe("Delete permanently");
    await flushUntil(() => mocks.deleteUser.mock.calls.length > 0);
    expect(mocks.deleteUser).toHaveBeenCalledWith("u-alice");
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("alice"));
    await flushUntil(() => mocks.users.mock.calls.length > 1);
  });

  it("does not delete when confirmation is canceled", async () => {
    mocks.ask.mockResolvedValue(false);
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    chooseUserAction(mounted.container, "alice", "Delete");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    await flush();
    expect(mocks.deleteUser).not.toHaveBeenCalled();
    expect(userRow(mounted.container, "alice")?.textContent).toContain("Normal");
  });

  it("surfaces cleanup steps the server could not finish", async () => {
    mocks.deleteUser.mockResolvedValue({ ok: true, warnings: ["Some staged or persisted files on the server could not be deleted; check the data directory"] });
    mounted = mountCard();
    await flushUntil(() => mounted!.container.textContent?.includes("alice"));
    chooseUserAction(mounted.container, "alice", "Delete");
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("Some staged or persisted files on the server could not be deleted"));
  });
});

describe("AccountCard registration toggle", () => {
  it("clears the prior admin's list, registration draft, and password when the account switches", async () => {
    mounted = mountCard();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));
    clickButton(mounted.container, "Add user");
    setInputValue(mounted.container.querySelector<HTMLInputElement>('input[placeholder="Initial password (at least 8 characters)"]')!, "private-draft-123");
    act(() => mounted!.container.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());

    const oldUsers = deferred<{ users: (typeof SELF | typeof ALICE)[] }>();
    mocks.users.mockImplementationOnce(() => oldUsers.promise);
    mocks.users.mockResolvedValue({ users: [{ ...SELF, id: "u-admin-b", username: "root-b" }] });
    mocks.settingsGet.mockResolvedValueOnce({ registration_open: true, mfa_required: true });
    mocks.settingsGet.mockResolvedValue({ registration_open: false, mfa_required: false });
    clickButton(mounted.container, "Refresh");
    await flushUntil(() => mocks.users.mock.calls.length === 2);

    act(() => useAuth.setState({ user: { ...SELF, id: "u-admin-b", username: "root-b" } }));
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("root-b"));
    expect(mounted.container.textContent).not.toContain("alice");
    expect(mounted.container.querySelector('input[placeholder="Initial password (at least 8 characters)"]')).toBeNull();
    expect(mounted.container.querySelector<HTMLInputElement>('input[type="checkbox"]')?.checked).toBe(false);

    await act(async () => { oldUsers.resolve({ users: [SELF, ALICE] }); });
    expect(mounted.container.textContent).not.toContain("alice");
    expect(mounted.container.querySelector<HTMLInputElement>('input[type="checkbox"]')?.checked).toBe(false);
  });

  it("loads the current toggle state and saves the new state", async () => {
    mounted = mountCard();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));
    const checkbox = mounted.container.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    expect(checkbox.checked).toBe(false);

    act(() => checkbox.click());
    expect(checkbox.checked).toBe(true);
    await flushUntil(() => {
      const btn = [...mounted!.container.querySelectorAll("button")].find(
        (b) => b.textContent?.trim() === "Save",
      ) as HTMLButtonElement | undefined;
      return !!btn && !btn.disabled;
    });
    clickButton(mounted.container, "Save");
    await flushUntil(() => mocks.settingsPut.mock.calls.length > 0);
    expect(mocks.settingsPut).toHaveBeenCalledWith(
      expect.objectContaining({ registrationOpen: true }),
    );
  });

  it("refreshes the /auth/status registration-toggle cache after saving", async () => {
    mounted = mountCard();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));
    const checkbox = mounted.container.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    act(() => checkbox.click());
    expect(checkbox.checked).toBe(true);
    await flushUntil(() => {
      const btn = [...mounted!.container.querySelectorAll("button")].find(
        (b) => b.textContent?.trim() === "Save",
      ) as HTMLButtonElement | undefined;
      return !!btn && !btn.disabled;
    });
    clickButton(mounted.container, "Save");
    await flushUntil(() => mocks.status.mock.calls.length > 0);
    expect(useAuth.getState().status?.registration_open).toBe(true);
  });
});

describe("AccountCard private forward target switch", () => {
  const forwardCheckbox = () =>
    mounted!.container.querySelector<HTMLInputElement>('[data-setting="forward-private-targets"] input[type="checkbox"]')!;

  it("shows the stored switch, off by default, and saves a change with the other settings", async () => {
    mocks.settingsPut.mockResolvedValue({ registration_open: false, mfa_required: false, forward_private_targets: true });
    mounted = mountCard();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));
    expect(forwardCheckbox().checked).toBe(false);
    expect(mounted.container.textContent).toContain("Remote forwards can only connect from this server to public addresses.");

    act(() => forwardCheckbox().click());
    expect(mounted.container.textContent).toContain("cloud metadata and the server's own addresses stay refused");
    await flushUntil(() => {
      const btn = [...mounted!.container.querySelectorAll("button")].find(
        (b) => b.textContent?.trim() === "Save",
      ) as HTMLButtonElement | undefined;
      return !!btn && !btn.disabled;
    });
    clickButton(mounted.container, "Save");
    await flushUntil(() => mocks.settingsPut.mock.calls.length > 0);
    expect(mocks.settingsPut).toHaveBeenCalledWith({
      registrationOpen: false, mfaRequired: false, forwardPrivateTargets: true, forwardDeniedTargets: [],
      egressServerHost: false, egressPrivateTargets: true, egressUnresolvedViaProxy: false, egressPinProxyTargets: false,
    });
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(forwardCheckbox().checked).toBe(true);
  });

  it("loads the refused addresses and saves an edited list", async () => {
    mocks.settingsGet.mockResolvedValue({ registration_open: false, mfa_required: false, forward_denied_targets: ["52.1.2.3/32"] });
    mocks.settingsPut.mockResolvedValue({ registration_open: false, mfa_required: false, forward_denied_targets: ["52.1.2.3/32", "34.9.9.0/24"] });
    mounted = mountCard();
    const denied = () =>
      mounted!.container.querySelector<HTMLTextAreaElement>('[data-setting="forward-denied-targets"] textarea')!;
    await flushUntil(() => denied()?.value === "52.1.2.3/32");
    const save = () =>
      [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Save") as HTMLButtonElement;
    expect(save().disabled).toBe(true);

    act(() => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      setter.call(denied(), "52.1.2.3/32\n 34.9.9.0/24 \n");
      denied().dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flushUntil(() => !save().disabled);
    clickButton(mounted.container, "Save");
    await flushUntil(() => mocks.settingsPut.mock.calls.length > 0);
    expect(mocks.settingsPut).toHaveBeenCalledWith(
      expect.objectContaining({ forwardDeniedTargets: ["52.1.2.3/32", "34.9.9.0/24"] }),
    );
    await flushUntil(() => denied().value === "52.1.2.3/32\n34.9.9.0/24");
  });

  it("loads an enabled switch", async () => {
    mocks.settingsGet.mockResolvedValue({ registration_open: false, mfa_required: false, forward_private_targets: true });
    mounted = mountCard();
    await flushUntil(() => forwardCheckbox()?.checked === true);
  });
});

describe("AccountCard outbound connection switches", () => {
  const checkbox = (setting: string) =>
    mounted!.container.querySelector<HTMLInputElement>(`[data-setting="${setting}"] input[type="checkbox"]`)!;
  const save = () =>
    [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Save") as HTMLButtonElement;

  it("groups the switches under one heading with the server host off and private networks on by default", async () => {
    mounted = mountCard();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));
    const group = mounted.container.querySelector('[data-setting="outbound-connections"]')!;
    expect(group.querySelector("h3")?.textContent).toBe("Outbound connections");
    for (const setting of ["egress-server-host", "egress-private-targets", "egress-unresolved-via-proxy", "egress-pin-proxy-targets", "forward-private-targets", "forward-denied-targets"]) {
      expect(group.querySelector(`[data-setting="${setting}"]`)).not.toBeNull();
    }
    expect(checkbox("egress-server-host").checked).toBe(false);
    expect(checkbox("egress-private-targets").checked).toBe(true);
    expect(checkbox("egress-unresolved-via-proxy").checked).toBe(false);
    expect(checkbox("egress-pin-proxy-targets").checked).toBe(false);
    expect(group.textContent).toContain("Turn this on if accounts need to SSH into the server itself.");
    expect(group.textContent).toContain("requests to a name this server cannot resolve are refused");
    expect(group.querySelector('[data-setting="egress-pin-proxy-targets"]')?.textContent).toContain("Requests through the server's proxy go by name");
    expect(group.textContent).toContain("Accounts can connect to private addresses on the server's network");
    expect(group.textContent).toContain("Addresses the server may never connect to");
    expect(save().disabled).toBe(true);
  });

  it("saves changed switches and shows what they now allow", async () => {
    mocks.settingsPut.mockResolvedValue({
      registration_open: false, mfa_required: false, egress_server_host: true, egress_private_targets: false, egress_unresolved_via_proxy: true, egress_pin_proxy_targets: true,
    });
    mounted = mountCard();
    await flushUntil(() => (mounted!.container.textContent ?? "").includes("alice"));
    act(() => checkbox("egress-server-host").click());
    act(() => checkbox("egress-private-targets").click());
    act(() => checkbox("egress-unresolved-via-proxy").click());
    act(() => checkbox("egress-pin-proxy-targets").click());
    expect(mounted.container.textContent).toContain("Turn this on only when every account may use those services.");
    expect(mounted.container.textContent).toContain("Turn this on only when that proxy enforces its own limits.");
    expect(checkbox("egress-pin-proxy-targets").closest("label")?.textContent).toContain("A proxy that allows traffic by domain name refuses them");
    expect(mounted.container.textContent).toContain("Accounts can only connect from this server to public addresses.");
    await flushUntil(() => !save().disabled);
    clickButton(mounted.container, "Save");
    await flushUntil(() => mocks.settingsPut.mock.calls.length > 0);
    expect(mocks.settingsPut).toHaveBeenCalledWith(expect.objectContaining({ egressServerHost: true, egressPrivateTargets: false, egressUnresolvedViaProxy: true, egressPinProxyTargets: true }));
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(checkbox("egress-server-host").checked).toBe(true);
    expect(checkbox("egress-private-targets").checked).toBe(false);
    expect(checkbox("egress-unresolved-via-proxy").checked).toBe(true);
    expect(checkbox("egress-pin-proxy-targets").checked).toBe(true);
    expect(save().disabled).toBe(true);
  });

  it("loads stored switches and restores them when saving fails", async () => {
    mocks.settingsGet.mockResolvedValue({ registration_open: false, mfa_required: false, egress_server_host: true, egress_private_targets: false });
    mocks.settingsPut.mockRejectedValue(new Error("write failed"));
    mounted = mountCard();
    await flushUntil(() => checkbox("egress-server-host")?.checked === true);
    expect(checkbox("egress-private-targets").checked).toBe(false);
    act(() => checkbox("egress-server-host").click());
    await flushUntil(() => !save().disabled);
    clickButton(mounted.container, "Save");
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("write failed"));
    expect(checkbox("egress-server-host").checked).toBe(true);
    expect(checkbox("egress-private-targets").checked).toBe(false);
  });

  it("offers the encryption switch only to a server that has it, and tells what a reset keeps", async () => {
    mocks.users.mockResolvedValue({ users: [{ ...SELF, e2ee_mode: "ordinary" }, { ...ALICE, e2ee_mode: "active" }] });
    mocks.settingsGet.mockResolvedValue({ registration_open: false, mfa_required: false, e2ee_allowed: true });
    mocks.settingsPut.mockImplementation(async (next: { e2eeAllowed?: boolean }) => ({ registration_open: false, mfa_required: false, e2ee_allowed: next.e2eeAllowed }));
    mocks.ask.mockResolvedValue(false);
    mounted = mountCard();
    const { container } = mounted;
    await flushUntil(() => container.querySelector('[data-setting="e2ee-allowed"]') !== null && !!userRow(container, "alice"));
    expect(userRow(container, "alice")!.textContent).toContain("End-to-end encrypted");
    expect(userRow(container, "root")!.textContent).not.toContain("End-to-end encrypted");
    act(() => container.querySelector<HTMLInputElement>('[data-setting="e2ee-allowed"] input')!.click());
    expect(container.textContent).toContain("Accounts that already use it keep it");
    clickButton(container, "Save");
    await flushUntil(() => mocks.settingsPut.mock.calls.length > 0);
    expect(mocks.settingsPut.mock.calls[0][0]).toMatchObject({ e2eeAllowed: false });
    chooseUserAction(container, "alice", "Reset");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    expect(mocks.ask.mock.calls[0][0]).toContain("Its encrypted data and approved devices are kept");
    mocks.ask.mockResolvedValue(true);
    mocks.resetUser.mockResolvedValue({ ok: true, encrypted_data_kept: true });
    chooseUserAction(container, "alice", "Reset");
    await flushUntil(() => mocks.resetUser.mock.calls.length > 0);
    await flushUntil(() => mocks.toast.mock.calls.some((call) => String(call[1]).includes("The encrypted data was kept.")));
  });
});
