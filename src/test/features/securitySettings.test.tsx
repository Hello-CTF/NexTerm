/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, deferred, flush, mount, setInputValue, waitUntil, type MountedView } from "./reactTestUtils";
import type { KnownHostDto } from "../../ipc/types";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    knownHostList: vi.fn(),
    knownHostRemove: vi.fn(),
    knownHostAccept: vi.fn(),
    sessionConnect: vi.fn(),
    assetList: vi.fn(),
    groupList: vi.fn(),
    snippetList: vi.fn(),
    syncIds: vi.fn(),
    syncPull: vi.fn(),
    syncPush: vi.fn(),
    authStatus: vi.fn(),
    authMe: vi.fn(),
    authDekGet: vi.fn(),
    authDevices: vi.fn(),
    authSessions: vi.fn(),
    authSessionRevoke: vi.fn(),
    authLogout: vi.fn(),
    adminUsers: vi.fn(),
    adminSettingsGet: vi.fn(),
    transcriptHosts: vi.fn(),
    transcriptList: vi.fn(),
    transcriptRead: vi.fn(),
    collectAssets: vi.fn(),
    collectTombstones: vi.fn(),
    collectCredentials: vi.fn(),
    collectKindObjects: vi.fn(),
    kindOptInGet: vi.fn(),
    applyObjects: vi.fn(),
    ask: vi.fn(),
    toast: vi.fn(),
    syncStatusHandlers: [] as Array<(payload: unknown) => void>,
  };
});

vi.mock("../../ipc/commands", () => ({
  assetApi: {
    knownHostList: mocks.knownHostList,
    knownHostRemove: mocks.knownHostRemove,
    knownHostAccept: mocks.knownHostAccept,
    list: mocks.assetList,
    groupList: mocks.groupList,
    snippetList: mocks.snippetList,
  },
  transcriptApi: {
    hosts: mocks.transcriptHosts,
    list: mocks.transcriptList,
    read: mocks.transcriptRead,
  },
  syncApi: {
    applyObjects: mocks.applyObjects,
    collectAssets: mocks.collectAssets,
    collectTombstones: mocks.collectTombstones,
    collectCredentials: mocks.collectCredentials,
    collectKindObjects: mocks.collectKindObjects,
    kindOptInGet: mocks.kindOptInGet,
  },
  dbApi: {},
  sessionApi: { connect: mocks.sessionConnect },
  terminalApi: {},
  vaultApi: {},
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask }));
vi.mock("../../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/events")>();
  return {
    ...actual,
    listenEvent: (event: string, handler: (payload: unknown) => void) => {
      if (event === "sync://status") {
        mocks.syncStatusHandlers.push(handler);
        return Promise.resolve(() => {
          const index = mocks.syncStatusHandlers.indexOf(handler);
          if (index >= 0) mocks.syncStatusHandlers.splice(index, 1);
        });
      }
      return Promise.resolve(() => {});
    },
  };
});

vi.mock("../../ipc/authApi", async (importOriginal) => {
  const original = await importOriginal<typeof import("../../ipc/authApi")>();
  return {
    ...original,
    authApi: {
      status: mocks.authStatus,
      me: mocks.authMe,
      dekGet: mocks.authDekGet,
      devices: mocks.authDevices,
      sessions: mocks.authSessions,
      sessionRevoke: mocks.authSessionRevoke,
      logout: mocks.authLogout,
      logoutAll: vi.fn().mockResolvedValue({ revoked: 1 }),
      deviceRevoke: vi.fn().mockResolvedValue({ ok: true }),
      totpStatus: vi.fn().mockResolvedValue({ enabled: false, pending: false, mfa_required: false, recovery_codes_left: 0 }),
      totpSetup: vi.fn(),
      totpConfirm: vi.fn(),
      totpDisable: vi.fn(),
      totpLogin: vi.fn(),
    },
    adminApi: {
      users: mocks.adminUsers,
      settingsGet: mocks.adminSettingsGet,
      settingsPut: vi.fn().mockResolvedValue({ registration_open: true }),
      createUser: vi.fn(),
      disableUser: vi.fn(),
      resetUser: vi.fn(),
    },
    syncV2Api: {
      ids: mocks.syncIds,
      pull: mocks.syncPull,
      push: mocks.syncPush,
    },
  };
});

// The unlock path avoids real argon2id (production params take seconds per run); only unwrap is replaced, the rest of the encryption stays real.
vi.mock("../../features/auth/crypto", async (importOriginal) => {
  const original = await importOriginal<typeof import("../../features/auth/crypto")>();
  return {
    ...original,
    unwrapDEKWithPassword: vi.fn().mockResolvedValue(new Uint8Array(32).fill(7)),
  };
});

import { KnownHostsCard } from "../../features/settings/KnownHostsCard";
import { AuthCard } from "../../features/settings/AuthCard";
import { SyncCard } from "../../features/settings/SyncCard";
import { useAuth } from "../../features/auth/store";
import { connectAsset, useUi } from "../../app/store";

const KH1: KnownHostDto = {
  id: "kh1",
  host: "10.0.0.8",
  port: 22,
  keyType: "ssh-ed25519",
  fingerprint: "SHA256:aaa111",
  addedAt: 1,
};
const KH2: KnownHostDto = {
  id: "kh2",
  host: "db.internal",
  port: 2222,
  keyType: "ssh-rsa",
  fingerprint: "SHA256:bbb222",
  addedAt: 2,
};

function mountSyncCard(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(SyncCard)));
}

function mountAuthCard(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(AuthCard)));
}

async function runAutoSync() {
  const { runWebSync, WEB_SYNC_RESULT_EVENT, WEB_SYNC_ERROR_EVENT } = await import("../../features/settings/SyncCard");
  await act(async () => {
    try {
      const result = await runWebSync(new Uint8Array(32).fill(7), { knownHost: false, aiProfile: false, aiPermission: false, aiGrant: false, preferences: false, stateRules: false, skills: false, memory: false, cron: false, voice: false });
      if (result) window.dispatchEvent(new CustomEvent(WEB_SYNC_RESULT_EVENT, { detail: result }));
    } catch (error) {
      window.dispatchEvent(new CustomEvent(WEB_SYNC_ERROR_EVENT, { detail: error }));
      throw error;
    }
  });
}

const DEMO_USER = {
  id: "u-1",
  username: "alice",
  display_name: "Alice",
  role: "user" as const,
  state: "active" as const,
  must_change_password: false,
  mfa_enabled: false,
  created_at: 1,
  updated_at: 1,
  last_login_at: 1,
};

function seedAuthed(dek: boolean) {
  useAuth.setState({
    status: { initialized: true, registration_open: false, auth: "on" },
    user: DEMO_USER,
    dek: dek ? new Uint8Array(32).fill(7) : null,
    gate: "ready",
    pendingRecoveryKey: null,
    error: null,
  });
}

function seedLoggedOut() {
  useAuth.setState({
    status: { initialized: true, registration_open: false, auth: "on" },
    user: null,
    dek: null,
    gate: "ready",
    pendingRecoveryKey: null,
    error: null,
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.syncStatusHandlers.length = 0;
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast });
  mocks.assetList.mockResolvedValue([]);
  mocks.groupList.mockResolvedValue([]);
  mocks.snippetList.mockResolvedValue([]);
  mocks.transcriptHosts.mockResolvedValue([]);
  mocks.transcriptList.mockResolvedValue([]);
  mocks.transcriptRead.mockResolvedValue({ chunks: [], nextSeq: 0, done: true, totalBytes: 0 });
  mocks.collectAssets.mockResolvedValue({ assets: [], hasMore: false });
  mocks.collectTombstones.mockResolvedValue({ tombstones: [], hasMore: false });
  mocks.collectCredentials.mockResolvedValue({ credentials: [], hasMore: false });
  mocks.collectKindObjects.mockResolvedValue({ objects: [], warnings: [] });
  mocks.kindOptInGet.mockResolvedValue({ knownHost: false, aiProfile: false, aiPermission: false, aiGrant: false, preferences: false, stateRules: false, skills: false, memory: false, cron: false, voice: false });
  mocks.applyObjects.mockResolvedValue({ applied: 0, identical: 0, skipped: 0, objects: [] });
  mocks.syncIds.mockResolvedValue({ protocol: 2, entries: [], head: "head-0", max_seq: 0 });
  mocks.syncPull.mockResolvedValue({ protocol: 2, objects: [], head: "head-0", max_seq: 0, next_seq: 0, cursor_done: true });
  mocks.authStatus.mockResolvedValue({ initialized: true, registration_open: false, auth: "on" });
  mocks.authMe.mockResolvedValue({ user: DEMO_USER, csrf_token: "csrf-1" });
  mocks.authDekGet.mockResolvedValue({
    dek_envelope: "",
    kdf_salt: "",
    kdf_params: '{"t":3,"m":65536,"p":4}',
    recovery_envelope: "",
    recovery_hash: "",
  });
  mocks.authDevices.mockResolvedValue({ devices: [] });
  mocks.authSessions.mockResolvedValue({ sessions: [] });
  mocks.authSessionRevoke.mockResolvedValue({ ok: true });
  mocks.authLogout.mockResolvedValue({ ok: true });
  mocks.adminUsers.mockResolvedValue({ users: [DEMO_USER] });
  mocks.adminSettingsGet.mockResolvedValue({ registration_open: false, mfa_required: false });
});

afterEach(() => {
  useAuth.setState({ user: null, dek: null, gate: "ready", pendingRecoveryKey: null, error: null, status: null });
});

describe("KnownHostsCard", () => {
  let mounted: MountedView | undefined;

  beforeEach(() => {
    vi.clearAllMocks();
    document.body.replaceChildren();
    useUi.setState({ pushToast: mocks.toast });
  });
  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
  });

  it("shows loading first, then the trusted hosts with fingerprints", async () => {
    const slow = deferred<KnownHostDto[]>();
    mocks.knownHostList.mockReturnValue(slow.promise);
    mounted = mount(createElement(KnownHostsCard));
    expect(mounted.container.textContent).toContain("Reading…");

    slow.resolve([KH1, KH2]);
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("10.0.0.8:22");
    expect(text).toContain("SHA256:aaa111");
    expect(text).toContain("db.internal:2222");
    expect(text).toContain("2 hosts");
  });

  it("sync status refreshes the trusted host list", async () => {
    mocks.knownHostList
      .mockResolvedValueOnce([KH1])
      .mockResolvedValueOnce([KH1, KH2]);
    mounted = mount(createElement(KnownHostsCard));
    await flush();
    expect(mounted.container.textContent).toContain("10.0.0.8:22");
    expect(mounted.container.textContent).not.toContain("db.internal:2222");

    await act(async () => {
      for (const handler of mocks.syncStatusHandlers) handler({ applied: true });
    });
    await flush();
    expect(mounted.container.textContent).toContain("db.internal:2222");
    expect(mocks.knownHostList).toHaveBeenCalledTimes(2);
  });

  it("ignores sync status events that applied no remote changes", async () => {
    mocks.knownHostList.mockResolvedValue([KH1]);
    mounted = mount(createElement(KnownHostsCard));
    await flush();
    await act(async () => {
      for (const handler of mocks.syncStatusHandlers) handler({});
    });
    await flush();
    expect(mocks.knownHostList).toHaveBeenCalledTimes(1);
  });

  it("shows an empty hint when nothing is trusted yet", async () => {
    mocks.knownHostList.mockResolvedValue([]);
    mounted = mount(createElement(KnownHostsCard));
    await flush();
    expect(mounted.container.textContent).toContain("No hosts are trusted yet.");
  });

  it("surfaces a list failure with a working retry", async () => {
    mocks.knownHostList
      .mockRejectedValueOnce(new Error("disk failure"))
      .mockResolvedValueOnce([KH1]);
    mounted = mount(createElement(KnownHostsCard));
    await flush();
    expect(mounted.container.textContent).toContain("disk failure");

    clickButton(mounted.container, "Retry");
    await flush();
    expect(mounted.container.textContent).toContain("10.0.0.8:22");
    expect(mocks.knownHostList).toHaveBeenCalledTimes(2);
  });

  it("drops a stale in-flight list result that lands after a newer one", async () => {
    const stale = deferred<KnownHostDto[]>();
    mocks.knownHostList.mockReturnValueOnce(stale.promise).mockResolvedValueOnce([KH2]);
    mounted = mount(createElement(KnownHostsCard));

    clickButton(mounted.container, "Refresh");
    await flush();
    expect(mounted.container.textContent).toContain("db.internal:2222");

    stale.resolve([KH1]);
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("db.internal:2222");
    expect(text).not.toContain("10.0.0.8:22");
  });

  it("supersedes an in-flight list when a sync event arrives and drops the stale response", async () => {
    const stale = deferred<KnownHostDto[]>();
    mocks.knownHostList.mockReturnValueOnce(stale.promise).mockResolvedValueOnce([KH2]);
    mounted = mount(createElement(KnownHostsCard));

    await act(async () => {
      for (const handler of mocks.syncStatusHandlers) handler({ applied: true });
    });
    await flush();
    expect(mounted.container.textContent).toContain("db.internal:2222");

    stale.resolve([KH1]);
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("db.internal:2222");
    expect(text).not.toContain("10.0.0.8:22");
    expect(mocks.knownHostList).toHaveBeenCalledTimes(2);
  });

  it("removes the sync listener on unmount and drops a late list response", async () => {
    const slow = deferred<KnownHostDto[]>();
    mocks.knownHostList.mockReturnValue(slow.promise);
    mounted = mount(createElement(KnownHostsCard));
    await flush();
    expect(mocks.syncStatusHandlers.length).toBe(1);

    mounted.unmount();
    mounted = undefined;
    expect(mocks.syncStatusHandlers.length).toBe(0);

    slow.resolve([KH1]);
    await flush();
    expect(mocks.knownHostList).toHaveBeenCalledTimes(1);
  });

  it("asks before revoking and does nothing when the confirmation is declined", async () => {
    mocks.knownHostList.mockResolvedValue([KH1]);
    mocks.ask.mockResolvedValue(false);
    mounted = mount(createElement(KnownHostsCard));
    await flush();

    clickButton(mounted.container, "Revoke trust");
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    const question = String(mocks.ask.mock.calls[0]?.[0] ?? "");
    expect(question).toContain("10.0.0.8:22");
    expect(question).toContain("SHA256:aaa111");
    expect(mocks.knownHostRemove).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("10.0.0.8:22");
  });

  it("revokes only after confirmation, then reloads the list", async () => {
    mocks.knownHostList.mockResolvedValueOnce([KH1, KH2]).mockResolvedValueOnce([KH2]);
    mocks.ask.mockResolvedValue(true);
    mocks.knownHostRemove.mockResolvedValue(undefined);
    mounted = mount(createElement(KnownHostsCard));
    await flush();

    clickButton(mounted.container, "Revoke trust");
    await flush();
    expect(mocks.knownHostRemove).toHaveBeenCalledWith("kh1");
    expect(mounted.container.textContent).not.toContain("10.0.0.8:22");
    expect(mounted.container.textContent).toContain("db.internal:2222");
    expect(mocks.knownHostList).toHaveBeenCalledTimes(2);
    expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("Revoked"));
  });

  it("keeps the entry and reports when the revoke itself fails", async () => {
    mocks.knownHostList.mockResolvedValue([KH1]);
    mocks.ask.mockResolvedValue(true);
    mocks.knownHostRemove.mockRejectedValue(new Error("read-only database"));
    mounted = mount(createElement(KnownHostsCard));
    await flush();

    clickButton(mounted.container, "Revoke trust");
    await flush();
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("Revoke failed"));
    expect(mocks.knownHostList).toHaveBeenCalledTimes(1);
    expect(mounted.container.textContent).toContain("10.0.0.8:22");
  });
});

describe("SyncCard (web account sync)", () => {
  let mounted: MountedView | undefined;

  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
  });

  it("hides the previous account's devices and sessions and ignores late list responses", async () => {
    seedAuthed(true);
    const oldDevice = { id: "device-a", name: "A 的设备", kind: "agent", created_at: 1, last_seen_at: 2, revoked_at: 0 };
    const newDevice = { id: "device-b", name: "B 的设备", kind: "agent", created_at: 1, last_seen_at: 2, revoked_at: 0 };
    const oldSession = { id: "session-a", name: "A 的会话", origin: "A", created_at: 1, last_seen_at: 2, expires_at: 3, current: false };
    const newSession = { id: "session-b", name: "B 的会话", origin: "B", created_at: 1, last_seen_at: 2, expires_at: 3, current: false };
    const lateDevices = deferred<{ devices: typeof oldDevice[] }>();
    const lateSessions = deferred<{ sessions: typeof oldSession[] }>();
    const nextDevices = deferred<{ devices: typeof newDevice[] }>();
    const nextSessions = deferred<{ sessions: typeof newSession[] }>();
    mocks.authDevices.mockResolvedValueOnce({ devices: [oldDevice] })
      .mockReturnValueOnce(lateDevices.promise)
      .mockReturnValueOnce(nextDevices.promise);
    mocks.authSessions.mockResolvedValueOnce({ sessions: [oldSession] })
      .mockReturnValueOnce(lateSessions.promise)
      .mockReturnValueOnce(nextSessions.promise);
    mounted = mountAuthCard();
    await waitUntil(() => mounted!.container.textContent?.includes("A 的设备") ?? false);
    const section = (title: string) => [...mounted!.container.querySelectorAll("section")]
      .find((item) => item.textContent?.includes(title))!;
    clickButton(section("Registered devices"), "Refresh");
    clickButton(section("Sign-in sessions"), "Refresh");

    act(() => useAuth.setState({ user: { ...DEMO_USER, id: "u-2", username: "bob", display_name: "Bob" } }));
    await flush();
    expect(mounted.container.textContent).not.toContain("A 的设备");
    expect(mounted.container.textContent).not.toContain("A 的会话");

    nextDevices.resolve({ devices: [newDevice] });
    nextSessions.resolve({ sessions: [newSession] });
    await waitUntil(() => mounted!.container.textContent?.includes("B 的设备") ?? false);
    expect(mounted.container.textContent).toContain("B 的会话");
    lateDevices.resolve({ devices: [oldDevice] });
    lateSessions.resolve({ sessions: [oldSession] });
    await flush();
    expect(mounted.container.textContent).toContain("B 的设备");
    expect(mounted.container.textContent).toContain("B 的会话");
    expect(mounted.container.textContent).not.toContain("A 的设备");
    expect(mounted.container.textContent).not.toContain("A 的会话");
  });

  it("lists login sessions separately from registered devices and revokes only the selected session", async () => {
    seedAuthed(true);
    mocks.authSessions
      .mockResolvedValueOnce({ sessions: [
        { id: "s-current", name: "此浏览器", origin: "203.0.113.1", created_at: 1000, last_seen_at: 2000, expires_at: 3000, current: true },
        { id: "s-other", name: "Unrecognized session", origin: "Unknown source", created_at: 1000, last_seen_at: 2000, expires_at: 3000, current: false },
      ] })
      .mockResolvedValue({ sessions: [{ id: "s-current", name: "此浏览器", origin: "203.0.113.1", created_at: 1000, last_seen_at: 2000, expires_at: 3000, current: true }] });
    mocks.authDevices.mockResolvedValue({ devices: [{ id: "d-1", name: "受管主机", kind: "agent", created_at: 1, last_seen_at: 2, revoked_at: 0 }] });
    mocks.ask.mockResolvedValue(true);
    mounted = mountSyncCard();
    await waitUntil(() => mounted!.container.textContent?.includes("Unrecognized session") ?? false);
    expect(mounted.container.textContent).toContain("Sign-in sessions");
    expect(mounted.container.textContent).toContain("Registered devices");
    const row = [...mounted.container.querySelectorAll("div")].find((element) =>
      element.textContent?.includes("Unrecognized session") && element.querySelectorAll("button").length === 1);
    expect(row).toBeTruthy();
    clickButton(row!, "Sign out of session");
    await waitUntil(() => mocks.authSessionRevoke.mock.calls.length === 1);
    expect(mocks.authSessionRevoke).toHaveBeenCalledWith("s-other");
    expect(mounted.container.textContent).toContain("受管主机");
  });

  it("says that no session was ended when the account switched while the question was open", async () => {
    seedAuthed(true);
    mocks.authSessions.mockResolvedValue({ sessions: [
      { id: "s-other", name: "Unrecognized session", origin: "Unknown source", created_at: 1000, last_seen_at: 2000, expires_at: 3000, current: false },
    ] });
    const confirmation = deferred<boolean>();
    mocks.ask.mockReturnValue(confirmation.promise);
    mounted = mountSyncCard();
    await waitUntil(() => mounted!.container.textContent?.includes("Unrecognized session") ?? false);
    clickButton(mounted.container, "Sign out of session");
    await waitUntil(() => mocks.ask.mock.calls.length === 1);
    act(() => useAuth.setState({ user: { ...DEMO_USER, id: "u-2", username: "bob", display_name: "Bob" } }));
    await act(async () => confirmation.resolve(true));
    expect(mocks.authSessionRevoke).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("so nothing was done"));
  });

  it("uses the unified logout path when the current session is revoked", async () => {
    seedAuthed(true);
    mocks.authSessions.mockResolvedValue({ sessions: [
      { id: "s-current", name: "此浏览器", origin: "203.0.113.1", created_at: 1000, last_seen_at: 2000, expires_at: 3000, current: true },
    ] });
    mocks.ask.mockResolvedValue(true);
    mounted = mountSyncCard();
    await waitUntil(() => mounted!.container.textContent?.includes("Current session") ?? false);
    clickButton(mounted.container, "Sign out of session");
    await waitUntil(() => useAuth.getState().user === null);
    expect(mocks.authLogout).toHaveBeenCalledTimes(1);
    expect(mocks.authSessionRevoke).not.toHaveBeenCalled();
  });

  it("renders only the account-card login entry when logged out, without a duplicate sync console", async () => {
    seedLoggedOut();
    mounted = mountSyncCard();
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Not signed in.");
    // The whole card has only one login button (the AuthCard account card); WebSyncConsole no longer renders a second login entry
    const loginButtons = [...mounted.container.querySelectorAll("button")].filter(
      (b) => b.textContent?.trim() === "Sign in",
    );
    expect(loginButtons.length).toBe(1);
    expect(text).not.toContain("Sign in to enable sync");
    expect(text).not.toContain("Unlock data key");
  });

  it("shows the unlock form when logged in without an unlocked data key and unlocks it with the password", async () => {
    seedAuthed(false);
    mounted = mountSyncCard();
    await flush();
    expect(mounted.container.textContent).toContain("Unlock data key");

    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[placeholder="Account password"]')!,
      "correct horse battery staple",
    );
    await flush();
    clickButton(mounted.container, "Unlock");
    await waitUntil(() => useAuth.getState().dek !== null);
    expect(mocks.authDekGet).toHaveBeenCalled();
  });

  it("shows local and cloud comparison states after unlocking", async () => {
    seedAuthed(true);
    mocks.groupList.mockResolvedValue([
      { id: "g1", parentId: null, name: "production", sort: 0, createdAt: 1, updatedAt: 100 },
    ]);
    mocks.collectAssets.mockResolvedValue({
      assets: [
        {
          id: "a1", groupId: "g1", kind: "ssh", name: "web-01", host: "10.0.0.8", port: 22,
          username: "root", authKind: "password", optionsJson: "{}",
          tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 200,
        },
        {
          id: "a2", kind: "ssh", name: "db-02", host: "10.0.0.9", port: 22,
          username: "root", authKind: "password", optionsJson: "{}",
          tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 300,
        },
      ],
      hasMore: false,
    });
    // Remote: a1 is newer (revision 250 > 200), plus one cloud-only a3
    const { sealSyncObject, utf8Bytes, bytesToBase64 } = await import("../../features/auth/crypto");
    const dek = new Uint8Array(32).fill(7);
    const blobA1 = await sealSyncObject(
      dek,
      utf8Bytes(JSON.stringify({ id: "a1", groupId: "g1", kind: "ssh", name: "web-01", optionsJson: "{}", tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 250 })),
      "a1",
      "asset",
    );
    const blobA3 = await sealSyncObject(
      dek,
      utf8Bytes(JSON.stringify({ id: "a3", kind: "ssh", name: "cache-01", optionsJson: "{}", tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 400 })),
      "a3",
      "asset",
    );
    mocks.syncIds.mockResolvedValue({
      protocol: 2,
      entries: [
        { id: "a1", seq: 1, blob_hash: "h1" },
        { id: "a3", seq: 2, blob_hash: "h3" },
      ],
      head: "head-2",
      max_seq: 2,
    });
    mocks.syncPull.mockImplementation(async (_seq: number, ids?: string[]) => {
      const wanted = new Set(ids ?? []);
      const objects = [
        { id: "a1", seq: 1, blob: bytesToBase64(blobA1) },
        { id: "a3", seq: 2, blob: bytesToBase64(blobA3) },
      ].filter((o) => wanted.size === 0 || wanted.has(o.id));
      return { protocol: 2, objects, head: "head-2", max_seq: 2, next_seq: 2, cursor_done: true };
    });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    await waitUntil(() => mounted!.container.textContent?.includes("web-01"));
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Server is newer"); // a1 has a newer cloud revision
    expect(text).toContain("Server only"); // a3 is cloud-only
    expect(text).toContain("This machine only"); // g1/db-02 are local-only
  });

  it("calls /sync/v2/push with the latest head", async () => {
    seedAuthed(true);
    mocks.collectAssets.mockResolvedValue({
      assets: [
        {
          id: "a1", kind: "ssh", name: "web-01", host: "10.0.0.8", port: 22,
          username: "root", authKind: "password", optionsJson: "{}",
          tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 200,
        },
      ],
      hasMore: false,
    });
    mocks.syncPush.mockResolvedValue({ protocol: 2, head: "head-9", max_seq: 9, applied: 1, skipped: 0 });
    // After a successful push the server head advances to head-9; later ids should reflect the same head
    mocks.syncIds.mockResolvedValue({ protocol: 2, entries: [], head: "head-9", max_seq: 9 });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    await waitUntil(() => mounted!.container.textContent?.includes("web-01"));

    await runAutoSync();
    await waitUntil(() => mocks.syncPush.mock.calls.length > 0);
    // Fetch the server's latest head before pushing (mocked here as head-9) as known_head, instead of an empty string
    expect(mocks.syncPush).toHaveBeenCalledWith(
      "head-9",
      expect.arrayContaining([
        expect.objectContaining({ id: "a1", blob: expect.any(String) }),
      ]),
    );
  });

  it("does not push objects that are newer in the cloud because the winner set skips remote winners", async () => {
    seedAuthed(true);
    mocks.collectAssets.mockResolvedValue({
      assets: [
        {
          id: "a1", kind: "ssh", name: "web-01", host: "10.0.0.8", port: 22,
          username: "root", authKind: "password", optionsJson: "{}",
          tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 200,
        },
      ],
      hasMore: false,
    });
    // Remote a1 revision 300 > local 200 -> cloud is newer, must not be pushed
    const { sealSyncObject, utf8Bytes, bytesToBase64 } = await import("../../features/auth/crypto");
    const dek = new Uint8Array(32).fill(7);
    const blob = await sealSyncObject(
      dek,
      utf8Bytes(JSON.stringify({ id: "a1", kind: "ssh", name: "web-01", optionsJson: "{}", tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 300 })),
      "a1",
      "asset",
    );
    mocks.syncIds.mockResolvedValue({ protocol: 2, entries: [{ id: "a1", seq: 1, blob_hash: "h1" }], head: "head-1", max_seq: 1 });
    mocks.syncPull.mockResolvedValue({ protocol: 2, objects: [{ id: "a1", seq: 1, blob: bytesToBase64(blob) }], head: "head-1", max_seq: 1, next_seq: 1, cursor_done: true });
    mocks.syncPush.mockResolvedValue({ protocol: 2, head: "head-2", max_seq: 2, applied: 0, skipped: 1 });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    await waitUntil(() => mounted!.container.textContent?.includes("Server is newer"));
    // The button count is 0 (the winner set is empty), and no push should be triggered
    expect(mounted.container.textContent).toContain(", 0 to push.");
  });

  it("breaks equal-revision ties by payload hash and pushes only when the local hash is larger", async () => {
    seedAuthed(true);
    const { sealSyncObject, utf8Bytes, bytesToBase64, objectPayloadHash } = await import("../../features/auth/crypto");
    const dek = new Uint8Array(32).fill(7);
    const localPayload = { id: "a1", kind: "ssh", name: "aaa", optionsJson: "{}", tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 200 };
    const remotePayload = { id: "a1", kind: "ssh", name: "zzz", optionsJson: "{}", tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 200 };
    const localHash = await objectPayloadHash(utf8Bytes(JSON.stringify(localPayload)));
    const remoteHash = await objectPayloadHash(utf8Bytes(JSON.stringify(remotePayload)));
    mocks.collectAssets.mockResolvedValue({
      assets: [
        {
          id: "a1", kind: "ssh", name: "aaa", optionsJson: "{}",
          tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 200,
        },
      ],
      hasMore: false,
    });
    const blob = await sealSyncObject(dek, utf8Bytes(JSON.stringify(remotePayload)), "a1", "asset");
    mocks.syncIds.mockResolvedValue({ protocol: 2, entries: [{ id: "a1", seq: 1, blob_hash: "h1" }], head: "head-1", max_seq: 1 });
    mocks.syncPull.mockResolvedValue({ protocol: 2, objects: [{ id: "a1", seq: 1, blob: bytesToBase64(blob) }], head: "head-1", max_seq: 1, next_seq: 1, cursor_done: true });
    mocks.syncPush.mockResolvedValue({ protocol: 2, head: "head-2", max_seq: 2, applied: 1, skipped: 0 });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    await waitUntil(() => mounted!.container.textContent?.includes("aaa"));
    const expected = localHash > remoteHash ? 1 : 0;
    expect(mounted.container.textContent).toContain(`, ${expected} to push.`);
  });

  it("recomputes comparison state and retries once with the new head after a real 409 from another device", async () => {
    seedAuthed(true);
    const { AuthApiError } = await import("../../ipc/authApi");
    mocks.collectAssets.mockResolvedValue({
      assets: [
        {
          id: "a1", kind: "ssh", name: "web-01", host: "10.0.0.8", port: 22,
          username: "root", authKind: "password", optionsJson: "{}",
          tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 200,
        },
      ],
      hasMore: false,
    });
    let idsCalls = 0;
    mocks.syncIds.mockImplementation(async () => {
      idsCalls += 1;
      const changed = idsCalls >= 4;
      return { protocol: 2, entries: [], head: changed ? "head-1" : "head-0", max_seq: changed ? 1 : 0 };
    });
    // The first push really returns a 409 error; the retry succeeds with the new head
    mocks.syncPush
      .mockRejectedValueOnce(new AuthApiError("forbidden", "sync head mismatch", 409))
      .mockResolvedValueOnce({ protocol: 2, head: "head-1", max_seq: 1, applied: 1, skipped: 0 });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    await waitUntil(() => mounted!.container.textContent?.includes("web-01"));
    await runAutoSync();
    await waitUntil(() => mocks.syncPush.mock.calls.length >= 2);
    expect(mocks.syncPush).toHaveBeenNthCalledWith(1, "head-0", expect.any(Array));
    expect(mocks.syncPush).toHaveBeenNthCalledWith(2, "head-1", expect.any(Array));
  });

  it("does not overwrite another device's newer data after the head changes and the same remote ID is updated", async () => {
    seedAuthed(true);
    const { sealSyncObject, utf8Bytes, bytesToBase64 } = await import("../../features/auth/crypto");
    const dek = new Uint8Array(32).fill(7);
    // Local a1 revision 200; cloud a1 revision 300 (updated elsewhere), head changes from head-0 to head-1
    const remotePayload = { id: "a1", kind: "ssh", name: "web-01", optionsJson: "{}", tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 300 };
    const blob = await sealSyncObject(dek, utf8Bytes(JSON.stringify(remotePayload)), "a1", "asset");
    mocks.collectAssets.mockResolvedValue({
      assets: [
        {
          id: "a1", kind: "ssh", name: "web-01", host: "10.0.0.8", port: 22,
          username: "root", authKind: "password", optionsJson: "{}",
          tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 200,
        },
      ],
      hasMore: false,
    });
    let idsCalls = 0;
    mocks.syncIds.mockImplementation(async () => {
      idsCalls += 1;
      return idsCalls === 1
        ? { protocol: 2, entries: [{ id: "a1", seq: 1, blob_hash: "h1" }], head: "head-0", max_seq: 1 }
        : { protocol: 2, entries: [{ id: "a1", seq: 2, blob_hash: "h2" }], head: "head-1", max_seq: 2 };
    });
    mocks.syncPull.mockResolvedValue({ protocol: 2, objects: [{ id: "a1", seq: 2, blob: bytesToBase64(blob) }], head: "head-1", max_seq: 2, next_seq: 2, cursor_done: true });
    mocks.syncPush.mockResolvedValue({ protocol: 2, head: "head-2", max_seq: 2, applied: 0, skipped: 1 });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    await waitUntil(() => mounted!.container.textContent?.includes("The server data changed while it was being read") ?? false);
    clickButton(mounted.container, "Refresh comparison");
    await waitUntil(() => mounted!.container.textContent?.includes("Server is newer"));
    // Cloud is newer, the winner set is empty, no push should happen
    expect(mounted.container.textContent).toContain(", 0 to push.");
    expect(mocks.syncPush).not.toHaveBeenCalled();
  });

  it("collects and pushes per-record opted-in transcripts, which are disabled by default", async () => {
    seedAuthed(true);
    mocks.transcriptHosts.mockResolvedValue([
      { assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false, transcripts: 1, lastStartedAt: 1 },
    ]);
    mocks.transcriptList.mockResolvedValue([
      {
        id: "t1", sessionId: "s1", assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false,
        startedAt: 1, endedAt: 2, bytes: 3, chunks: 1, truncated: false, active: false, syncOptIn: true, contentOmitted: false,
      },
    ]);
    mocks.transcriptRead.mockResolvedValue({
      chunks: [{ seq: 1, tabId: "tab-1", ts: 1, dataBase64: "AQID" }],
      nextSeq: 2,
      done: true,
      totalBytes: 3,
    });
    mocks.syncPush.mockResolvedValue({ protocol: 2, head: "head-9", max_seq: 9, applied: 1, skipped: 0 });
    mocks.syncIds.mockResolvedValue({ protocol: 2, entries: [], head: "head-9", max_seq: 9 });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    await waitUntil(() => mounted!.container.textContent?.includes("Session records of web-01"));
    await runAutoSync();
    await waitUntil(() => mocks.syncPush.mock.calls.length > 0);
    expect(mocks.syncPush).toHaveBeenCalledWith(
      "head-9",
      expect.arrayContaining([
        expect.objectContaining({ id: "t1", blob: expect.any(String) }),
      ]),
    );
  });

  it("reads every transcript page according to done and nextSeq before pushing", async () => {
    seedAuthed(true);
    mocks.transcriptHosts.mockResolvedValue([
      { assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false, transcripts: 1, lastStartedAt: 1 },
    ]);
    mocks.transcriptList.mockResolvedValue([
      {
        id: "t1", sessionId: "s1", assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false,
        startedAt: 1, endedAt: 2, bytes: 6, chunks: 3, truncated: false, active: false, syncOptIn: true, contentOmitted: false,
      },
    ]);
    // First page done=false, second page done=true; both pages must be read fully before pushing
    mocks.transcriptRead.mockImplementation(async (_id: string, afterSeq: number) => {
      if (afterSeq === 0) {
        return { chunks: [{ seq: 1, tabId: "tab-1", ts: 1, dataBase64: "AQID" }], nextSeq: 2, done: false, totalBytes: 6 };
      }
      return {
        chunks: [
          { seq: 2, tabId: "tab-1", ts: 2, dataBase64: "BAUG" },
          { seq: 3, tabId: "tab-1", ts: 3, dataBase64: "BwgJ" },
        ],
        nextSeq: 4,
        done: true,
        totalBytes: 6,
      };
    });
    mocks.syncPush.mockResolvedValue({ protocol: 2, head: "head-9", max_seq: 9, applied: 1, skipped: 0 });
    mocks.syncIds.mockResolvedValue({ protocol: 2, entries: [], head: "head-9", max_seq: 9 });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    await waitUntil(() => mounted!.container.textContent?.includes("Session records of web-01"));
    expect(mocks.transcriptRead).toHaveBeenCalledTimes(2);
    await runAutoSync();
    await waitUntil(() => mocks.syncPush.mock.calls.length > 0);
    // The pushed blob should decode to all 3 chunks
    const pushed = mocks.syncPush.mock.calls[0]?.[1] as { id: string; blob: string }[];
    const t1 = pushed.find((o) => o.id === "t1");
    expect(t1).toBeDefined();
    const { openSyncObject, base64ToBytes } = await import("../../features/auth/crypto");
    const plaintext = await openSyncObject(new Uint8Array(32).fill(7), base64ToBytes(t1!.blob), "t1", "transcript");
    const parsed = JSON.parse(new TextDecoder().decode(plaintext)) as { content?: unknown[]; contentOmitted?: boolean };
    expect(parsed.contentOmitted).not.toBe(true);
    expect(parsed.content).toHaveLength(3);
  });

  it("rejects a non-advancing transcript cursor and never pushes partial content", async () => {
    seedAuthed(true);
    mocks.transcriptHosts.mockResolvedValue([
      { assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false, transcripts: 1, lastStartedAt: 1 },
    ]);
    mocks.transcriptList.mockResolvedValue([
      {
        id: "t1", sessionId: "s1", assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false,
        startedAt: 1, endedAt: 2, bytes: 3, chunks: 2, truncated: false, active: false, syncOptIn: true, contentOmitted: false,
      },
    ]);
    mocks.transcriptRead.mockResolvedValue({
      chunks: [{ seq: 0, tabId: "tab-1", ts: 1, dataBase64: "AQID" }],
      nextSeq: 0,
      done: false,
      totalBytes: 3,
    });

    mounted = mountSyncCard();
    await waitUntil(() => mounted!.container.textContent?.includes("could not continue"));
    expect(mocks.syncPush).not.toHaveBeenCalled();

    await expect(runAutoSync()).rejects.toThrow("could not continue");
    expect(mocks.transcriptRead).toHaveBeenCalledWith("t1", 0);
    expect(mocks.syncPush).not.toHaveBeenCalled();
  });

  it("does not push a transcript again when its payload hash is unchanged, making the second sync empty", async () => {
    seedAuthed(true);
    const { sealSyncObject, bytesToBase64, base64ToBytes } = await import("../../features/auth/crypto");
    const { GO_SYNC_FIXTURES } = await import("../auth-sync-fixtures");
    const dek = new Uint8Array(32).fill(7);
    mocks.transcriptHosts.mockResolvedValue([
      { assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false, transcripts: 1, lastStartedAt: 1 },
    ]);
    const summary = {
      id: "t1", sessionId: "s1", assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false,
      startedAt: 1, endedAt: 2, bytes: 3, chunks: 1, truncated: false, active: false, syncOptIn: true, contentOmitted: false,
    };
    mocks.transcriptList.mockResolvedValue([summary]);
    mocks.transcriptRead.mockResolvedValue({ chunks: [{ seq: 1, tabId: "tab-1", ts: 1, dataBase64: "AQID" }], nextSeq: 2, done: true, totalBytes: 3 });
    // The remote already has the same record, the payload is real Go json.Marshal bytes (fixture); the local construction is byte-identical to it
    const blob = await sealSyncObject(dek, base64ToBytes(GO_SYNC_FIXTURES.transcriptBasic!), "t1", "transcript");
    mocks.syncIds.mockResolvedValue({ protocol: 2, entries: [{ id: "t1", seq: 1, blob_hash: "h1" }], head: "head-1", max_seq: 1 });
    mocks.syncPull.mockResolvedValue({ protocol: 2, objects: [{ id: "t1", seq: 1, blob: bytesToBase64(blob) }], head: "head-1", max_seq: 1, next_seq: 1, cursor_done: true });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    await waitUntil(() => mounted!.container.textContent?.includes("Session records 1 — All identical"));
    // Already consistent, both the winner set and applySet are empty: no push, no repeated apply
    expect(mounted.container.textContent).toContain(", 0 to push.");
    expect(mounted.container.textContent).toContain("0 to apply,");
  });

  it("surfaces transcript read failures instead of swallowing them as an empty array", async () => {
    seedAuthed(true);
    mocks.transcriptHosts.mockResolvedValue([
      { assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false, transcripts: 1, lastStartedAt: 1 },
    ]);
    mocks.transcriptList.mockResolvedValue([
      {
        id: "t1", sessionId: "s1", assetId: "a1", assetName: "web-01", assetKind: "ssh", assetDeleted: false,
        startedAt: 1, endedAt: 2, bytes: 3, chunks: 1, truncated: false, active: false, syncOptIn: true, contentOmitted: false,
      },
    ]);
    mocks.transcriptRead.mockRejectedValue(new Error("disk unreadable"));

    mounted = mountSyncCard();
    await waitUntil(() => mounted!.container.textContent?.includes("disk unreadable"));
    expect(mounted.container.textContent).not.toContain("Session records of web-01");
  });

  it("applies remote-winning objects through applyObjects during pull and recomputes the comparison", async () => {
    seedAuthed(true);
    const { sealSyncObject, utf8Bytes, bytesToBase64 } = await import("../../features/auth/crypto");
    const dek = new Uint8Array(32).fill(7);
    // Local a1 revision 200; cloud a1 revision 300 (cloud newer), plus one cloud-only a2
    mocks.collectAssets.mockResolvedValue({
      assets: [
        {
          id: "a1", kind: "ssh", name: "web-01", host: "10.0.0.8", port: 22,
          username: "root", authKind: "password", optionsJson: "{}",
          tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 200,
        },
      ],
      hasMore: false,
    });
    const blobA1 = await sealSyncObject(
      dek,
      utf8Bytes(JSON.stringify({ id: "a1", kind: "ssh", name: "web-01", optionsJson: "{}", tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 300 })),
      "a1",
      "asset",
    );
    const blobA2 = await sealSyncObject(
      dek,
      utf8Bytes(JSON.stringify({ id: "a2", kind: "ssh", name: "db-02", optionsJson: "{}", tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 400 })),
      "a2",
      "asset",
    );
    mocks.syncIds.mockResolvedValue({
      protocol: 2,
      entries: [
        { id: "a1", seq: 1, blob_hash: "h1" },
        { id: "a2", seq: 2, blob_hash: "h2" },
      ],
      head: "head-2",
      max_seq: 2,
    });
    mocks.syncPull.mockImplementation(async (_seq: number, ids?: string[]) => {
      const wanted = new Set(ids ?? []);
      const objects = [
        { id: "a1", seq: 1, blob: bytesToBase64(blobA1) },
        { id: "a2", seq: 2, blob: bytesToBase64(blobA2) },
      ].filter((o) => wanted.size === 0 || wanted.has(o.id));
      return { protocol: 2, objects, head: "head-2", max_seq: 2, next_seq: 2, cursor_done: true };
    });
    mocks.applyObjects.mockResolvedValue({
      applied: 2,
      identical: 0,
      skipped: 0,
      objects: [
        { id: "a1", kind: "asset", result: "applied" },
        { id: "a2", kind: "asset", result: "applied" },
      ],
    });

    mounted = mountSyncCard();
    await waitUntil(() => (mounted!.container.textContent ?? "").includes("2 to apply,"));
    await runAutoSync();
    await waitUntil(() => mocks.applyObjects.mock.calls.length > 0);
    expect(mocks.applyObjects).toHaveBeenCalledWith(
      expect.arrayContaining([
        expect.objectContaining({ id: "a1", kind: "asset" }),
        expect.objectContaining({ id: "a2", kind: "asset" }),
      ]),
    );
    await waitUntil(() => mocks.applyObjects.mock.calls.length > 0);
  });

  it("shows skipped and warning states instead of silent success when applying with a locked vault", async () => {
    seedAuthed(true);
    const { sealSyncObject, utf8Bytes, bytesToBase64 } = await import("../../features/auth/crypto");
    const dek = new Uint8Array(32).fill(7);
    const blob = await sealSyncObject(
      dek,
      utf8Bytes(JSON.stringify({ id: "c1", name: "production password", kind: "password", secret: "s3cret", updatedAt: 1 })),
      "c1",
      "credential",
    );
    mocks.syncIds.mockResolvedValue({ protocol: 2, entries: [{ id: "c1", seq: 1, blob_hash: "h1" }], head: "head-1", max_seq: 1 });
    mocks.syncPull.mockResolvedValue({ protocol: 2, objects: [{ id: "c1", seq: 1, blob: bytesToBase64(blob) }], head: "head-1", max_seq: 1, next_seq: 1, cursor_done: true });
    mocks.applyObjects.mockResolvedValue({
      applied: 0,
      identical: 0,
      skipped: 1,
      objects: [{ id: "c1", kind: "credential", result: "skipped", warning: "vault is locked; unlock it first" }],
    });

    mounted = mountSyncCard();
    clickButton(mounted.container, "Comparison details");
    // Wait for the remote objects to finish loading and the credential row to appear before the apply button becomes available
    await waitUntil(() => (mounted!.container.textContent ?? "").includes("production password"));
    await waitUntil(() => (mounted!.container.textContent ?? "").includes("1 to apply,"));
    await runAutoSync();
    await waitUntil(() => mounted!.container.textContent?.includes("vault is locked"));
    expect(mounted.container.textContent).toContain("c1: vault is locked; unlock it first");
  });
});

describe("connectAsset host-key confirmation", () => {
  const asset = { id: "asset-1", name: "test-host", kind: "ssh" };
  const pendingDetail = {
    host: "10.0.0.8",
    port: 22,
    keyType: "ssh-ed25519",
    fingerprint: "SHA256:newfp",
    key: "ZmFrZS1zZWN1cml0eS1rZXk=",
    changed: false,
  };
  const sessionInfo = {
    id: "s1",
    assetId: "asset-1",
    name: "test-host",
    kind: "ssh",
    status: "connected",
    tabs: [],
    createdAt: 0,
  };

  beforeEach(() => {
    vi.clearAllMocks();
    useUi.setState({ pushToast: mocks.toast, sessions: [], workspaces: [], activeWorkspaceId: null });
  });

  it("asks for fingerprint confirmation on first connection, records trust after explicit acceptance, and reconnects", async () => {
    mocks.sessionConnect
      .mockRejectedValueOnce({
        code: "host_key_pending",
        message: "unknown SSH host key for 10.0.0.8:22",
        detail: pendingDetail,
      })
      .mockResolvedValueOnce(sessionInfo);
    mocks.ask.mockResolvedValue(true);
    mocks.knownHostAccept.mockResolvedValue(undefined);

    await connectAsset(asset);

    expect(mocks.ask).toHaveBeenCalledTimes(1);
    const [question, options] = mocks.ask.mock.calls[0] as [string, Record<string, unknown>];
    expect(question).toContain("First connection to 10.0.0.8:22");
    expect(question).toContain("ssh-ed25519");
    expect(question).toContain("SHA256:newfp");
    expect(options).toMatchObject({ title: "Confirm host fingerprint", kind: "warning" });
    expect(mocks.knownHostAccept).toHaveBeenCalledWith(
      "10.0.0.8",
      22,
      "ssh-ed25519",
      "SHA256:newfp",
      "ZmFrZS1zZWN1cml0eS1rZXk=",
    );
    expect(mocks.sessionConnect).toHaveBeenCalledTimes(2);
    expect(mocks.sessionConnect).toHaveBeenLastCalledWith("asset-1", false);
    expect(useUi.getState().sessions.some((s) => s.id === "s1")).toBe(true);
  });

  it("explains when the retry remains pending after confirmation", async () => {
    mocks.sessionConnect.mockRejectedValue({
      code: "host_key_pending",
      message: "unknown SSH host key for 10.0.0.8:22",
      detail: pendingDetail,
    });
    mocks.ask.mockResolvedValue(true);
    mocks.knownHostAccept.mockResolvedValue(undefined);

    await connectAsset(asset);

    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.sessionConnect).toHaveBeenCalledTimes(2);
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("The host key is still pending verification after confirmation"));
    expect(mocks.toast).not.toHaveBeenCalledWith("info", "Connection canceled");
  });

  it("shows a changed-key warning with the old and new fingerprints", async () => {
    const changedDetail = {
      ...pendingDetail,
      changed: true,
      known: [{ keyType: "ssh-ed25519", fingerprint: "SHA256:oldfp" }],
    };
    mocks.sessionConnect
      .mockRejectedValueOnce({
        code: "host_key_pending",
        message: "SSH host key for 10.0.0.8:22 changed",
        detail: changedDetail,
      })
      .mockResolvedValueOnce(sessionInfo);
    mocks.ask.mockResolvedValue(true);
    mocks.knownHostAccept.mockResolvedValue(undefined);

    await connectAsset(asset);

    const [question, options] = mocks.ask.mock.calls[0] as [string, Record<string, unknown>];
    expect(question).toContain("The key of host 10.0.0.8:22 has changed");
    expect(question).toContain("SHA256:oldfp");
    expect(question).toContain("SHA256:newfp");
    expect(options).toMatchObject({ title: "Host key change warning", kind: "warning" });
    expect(mocks.knownHostAccept).toHaveBeenCalledWith(
      "10.0.0.8",
      22,
      "ssh-ed25519",
      "SHA256:newfp",
      "ZmFrZS1zZWN1cml0eS1rZXk=",
    );
    expect(mocks.sessionConnect).toHaveBeenLastCalledWith("asset-1", false);
  });

  it("does not record trust or reconnect when confirmation is declined", async () => {
    mocks.sessionConnect.mockRejectedValueOnce({
      code: "host_key_pending",
      message: "unknown SSH host key for 10.0.0.8:22",
      detail: pendingDetail,
    });
    mocks.ask.mockResolvedValue(false);

    await connectAsset(asset);

    expect(mocks.knownHostAccept).not.toHaveBeenCalled();
    expect(mocks.sessionConnect).toHaveBeenCalledTimes(1);
    expect(mocks.toast).toHaveBeenCalledWith("info", "Connection canceled");
  });

  it("reports an error when reconnect fails after trust is recorded", async () => {
    mocks.sessionConnect
      .mockRejectedValueOnce({
        code: "host_key_pending",
        message: "unknown SSH host key for 10.0.0.8:22",
        detail: pendingDetail,
      })
      .mockRejectedValueOnce({ code: "ssh", message: "SSH handshake: broken" });
    mocks.ask.mockResolvedValue(true);
    mocks.knownHostAccept.mockResolvedValue(undefined);

    await connectAsset(asset);

    expect(mocks.knownHostAccept).toHaveBeenCalledWith(
      "10.0.0.8",
      22,
      "ssh-ed25519",
      "SHA256:newfp",
      "ZmFrZS1zZWN1cml0eS1rZXk=",
    );
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.any(String));
  });

  it("does not write the ledger or reconnect when fingerprint detail is incomplete", async () => {
    mocks.sessionConnect.mockRejectedValueOnce({
      code: "host_key_pending",
      message: "unknown SSH host key for 10.0.0.8:22",
      detail: { host: "10.0.0.8", port: 22 },
    });
    mocks.ask.mockResolvedValue(true);

    await connectAsset(asset);

    expect(mocks.knownHostAccept).not.toHaveBeenCalled();
    expect(mocks.sessionConnect).toHaveBeenCalledTimes(1);
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.any(String));
  });
});
