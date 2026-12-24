/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import { flush, mount, waitForRendered, deferred, type MountedView } from "./reactTestUtils";
const store = vi.hoisted(() => ({ connectAsset: vi.fn(), assetGet: vi.fn() }));
vi.mock("../../app/store", async (importOriginal) => ({ ...(await importOriginal<typeof import("../../app/store")>()), connectAsset: store.connectAsset }));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, assetApi: { ...actual.assetApi, get: store.assetGet } };
});

import { useAuth } from "../../features/auth/store";
import { useUi, type Workspace } from "../../app/store";
import {
  ForwardStartupRecovery,
  type ForwardStartupRecoveryApi,
} from "../../features/forward/ForwardStartupRecovery";
import type { ForwardRecoverySettings } from "../../features/forward/forwardSettingsApi";

const DEFAULT_SETTINGS: ForwardRecoverySettings = {
  enabled: false,
  maxConcurrentConnections: 4,
  skipProduction: true,
};

function fakeApi(overrides: Partial<ForwardStartupRecoveryApi> = {}): ForwardStartupRecoveryApi {
  return {
    getRecoverySettings: vi.fn().mockResolvedValue(DEFAULT_SETTINGS),
    recoverNow: vi.fn().mockResolvedValue([]),
    ...overrides,
  };
}

let mounted: MountedView | undefined;
let toast: Mock<(kind: "info" | "warning" | "error" | "success", text: string) => void>;

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  toast = vi.fn();
  useAuth.setState({ gate: "ready" });
  useUi.setState({ accountEpoch: 0, pushToast: toast, toasts: [], workspaces: [] });
});

afterEach(async () => {
  mounted?.unmount();
  mounted = undefined;
  await flush();
});

function mountRecovery(api: ForwardStartupRecoveryApi): void {
  mounted = mount(createElement(ForwardStartupRecovery, { api }));
}

describe("ForwardStartupRecovery", () => {
  it("does not recover when the persisted per-device opt-in is default-off", async () => {
    const api = fakeApi();
    mountRecovery(api);

    await waitForRendered(() => expect(api.getRecoverySettings).toHaveBeenCalledOnce());
    await flush();

    expect(api.recoverNow).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();
  });

  it("offers to connect a skipped host that has to be opened by hand, and keeps a notice with a button for the rest", async () => {
    const skip = (id: string) => ({ assetId: id, reason: "Nobody has connected", unconfirmed: `host ${id}` });
    const api = fakeApi({
      getRecoverySettings: vi.fn().mockResolvedValue({ ...DEFAULT_SETTINGS, enabled: true }),
      recoverNow: vi.fn().mockResolvedValue([...["a", "b", "c", "d", "e"].map(skip), { assetId: "p", reason: "Production" }]),
    });
    store.assetGet.mockImplementation(async (id: string) => ({ id, name: id, kind: "ssh" }));
    mountRecovery(api);
    await waitForRendered(() => expect(toast).toHaveBeenCalledTimes(5));
    const calls = toast.mock.calls as unknown as [string, string, { label: string; onSelect: () => void } | undefined, { persistent?: boolean } | undefined][];
    expect(calls[0][1]).toContain("host a");
    expect(calls[0][3]?.persistent).toBe(true);
    expect(calls[3][1]).toContain("host d");
    expect(calls[3][1]).toContain("host e");
    expect(calls[3][1]).not.toContain("host a");
    expect(calls[3][3]?.persistent).toBe(true);
    expect(calls[4][1]).toContain("Production");
    expect(calls[4][1]).not.toContain("host d");
    calls[0][2]!.onSelect();
    await waitForRendered(() => expect(store.connectAsset).toHaveBeenCalledWith(expect.objectContaining({ id: "a" })));
    calls[3][2]!.onSelect();
    expect(calls.slice(5).map((call) => call[1])).toEqual([expect.stringContaining("host d"), expect.stringContaining("host e")]);
    calls[6][2]!.onSelect();
    await waitForRendered(() => expect(store.connectAsset).toHaveBeenCalledWith(expect.objectContaining({ id: "e" })));
  });

  it("fails closed without a startup toast when the persisted preference cannot be read", async () => {
    const api = fakeApi({ getRecoverySettings: vi.fn().mockRejectedValue(new Error("settings unavailable")) });
    mountRecovery(api);

    await waitForRendered(() => expect(api.getRecoverySettings).toHaveBeenCalledOnce());
    await flush();

    expect(api.recoverNow).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();
  });

  it("runs the existing recovery IPC once for an enabled startup without reconnecting restored tabs", async () => {
    const api = fakeApi({
      getRecoverySettings: vi.fn().mockResolvedValue({ ...DEFAULT_SETTINGS, enabled: true }),
    });
    const restored: Workspace = {
      id: "ws-restored",
      kind: "session",
      title: "restored host",
      sessionId: "session-restored",
      closable: true,
      panes: [{
        id: "pane-restored",
        activeTabId: "tab-restored",
        tabs: [{
          id: "tab-restored",
          kind: "terminal",
          title: "restored terminal",
          sessionId: "session-restored",
          restorePending: true,
          closable: true,
        }],
      }],
      activePaneId: "pane-restored",
    };
    useUi.setState({ workspaces: [restored] });
    const workspaces = useUi.getState().workspaces;
    mountRecovery(api);

    await waitForRendered(() => expect(api.recoverNow).toHaveBeenCalledOnce());
    await flush();

    expect(api.getRecoverySettings).toHaveBeenCalledOnce();
    expect(api.recoverNow).toHaveBeenCalledOnce();
    expect(useUi.getState().workspaces).toBe(workspaces);
    expect(useUi.getState().workspaces[0].panes[0].tabs[0].restorePending).toBe(true);
    expect(toast).not.toHaveBeenCalled();
  });

  it("pushes one info toast naming the assets startup recovery skipped", async () => {
    const api = fakeApi({
      getRecoverySettings: vi.fn().mockResolvedValue({ ...DEFAULT_SETTINGS, enabled: true }),
      recoverNow: vi.fn().mockResolvedValue([
        { assetId: "asset-prod", reason: "Production assets do not take part in startup recovery" },
      ]),
    });
    mountRecovery(api);

    await waitForRendered(() => expect(toast).toHaveBeenCalledOnce());
    expect(toast).toHaveBeenCalledWith("info", expect.stringContaining("asset-prod — Production assets do not take part in startup recovery"));
  });

  it("drops a previous account generation's late settings before starting the new generation", async () => {
    const first = deferred<ForwardRecoverySettings>();
    const second = deferred<ForwardRecoverySettings>();
    const getRecoverySettings = vi.fn()
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);
    const api = fakeApi({ getRecoverySettings });
    mountRecovery(api);
    await waitForRendered(() => expect(getRecoverySettings).toHaveBeenCalledOnce());

    act(() => {
      useUi.getState().advanceAccountEpoch();
    });
    await waitForRendered(() => expect(getRecoverySettings).toHaveBeenCalledTimes(2));

    first.resolve({ ...DEFAULT_SETTINGS, enabled: true });
    await flush();
    expect(api.recoverNow).not.toHaveBeenCalled();

    second.resolve({ ...DEFAULT_SETTINGS, enabled: true });
    await waitForRendered(() => expect(api.recoverNow).toHaveBeenCalledOnce());
    expect(toast).not.toHaveBeenCalled();
  });

  it("cancels a pending startup read on unmount instead of recovering or reporting later", async () => {
    const settings = deferred<ForwardRecoverySettings>();
    const api = fakeApi({ getRecoverySettings: vi.fn().mockReturnValue(settings.promise) });
    mountRecovery(api);
    await waitForRendered(() => expect(api.getRecoverySettings).toHaveBeenCalledOnce());

    mounted?.unmount();
    mounted = undefined;
    settings.resolve({ ...DEFAULT_SETTINGS, enabled: true });
    await flush();

    expect(api.recoverNow).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();
  });

  it("suppresses a late failure after cancellation but keeps current failures visible", async () => {
    const recovery = deferred<[]>();
    const api = fakeApi({
      getRecoverySettings: vi.fn().mockResolvedValue({ ...DEFAULT_SETTINGS, enabled: true }),
      recoverNow: vi.fn().mockReturnValue(recovery.promise),
    });
    mountRecovery(api);
    await waitForRendered(() => expect(api.recoverNow).toHaveBeenCalledOnce());

    mounted?.unmount();
    mounted = undefined;
    recovery.reject(new Error("old account dial failed"));
    await flush();
    expect(toast).not.toHaveBeenCalled();

    const current = fakeApi({
      getRecoverySettings: vi.fn().mockResolvedValue({ ...DEFAULT_SETTINGS, enabled: true }),
      recoverNow: vi.fn().mockRejectedValue(new Error("dial failed")),
    });
    mountRecovery(current);
    await waitForRendered(() =>
      expect(toast).toHaveBeenCalledWith("error", expect.stringContaining("Failed to restore on startup: dial failed")),
    );
  });

  it("waits for Web authentication readiness before reading recovery settings", async () => {
    useAuth.setState({ gate: "loading" });
    const api = fakeApi();
    mountRecovery(api);
    await flush();
    expect(api.getRecoverySettings).not.toHaveBeenCalled();

    act(() => {
      useAuth.setState({ gate: "ready" });
    });
    await waitForRendered(() => expect(api.getRecoverySettings).toHaveBeenCalledOnce());
  });
});
