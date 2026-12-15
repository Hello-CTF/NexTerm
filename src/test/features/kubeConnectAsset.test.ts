/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  sessionConnect: vi.fn(),
  assetGet: vi.fn(),
}));

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: { ...actual.assetApi, get: mocks.assetGet },
    sessionApi: { ...actual.sessionApi, connect: mocks.sessionConnect },
    vaultApi: { status: vi.fn(async () => ({ initialized: true, unlocked: true, passwordless: false })) },
  };
});

import { connectAsset, useUi } from "../../app/store";
import type { SessionInfo } from "../../ipc/commands";

const cluster = { id: "k-1", name: "prod-cluster", kind: "k8s" };

function stored(options: Record<string, unknown>) {
  return { id: "k-1", name: "prod-cluster", kind: "k8s", credId: "cred-1", groupId: null, options };
}

function kubeTabs() {
  return useUi.getState().workspaces.flatMap((workspace) => workspace.panes.flatMap((pane) => pane.tabs)).filter((tab) => tab.kind === "kube");
}

beforeEach(() => {
  useUi.setState({ workspaces: [], activeWorkspaceId: null, sessions: [] });
});
afterEach(() => {
  useUi.setState({ workspaces: [], activeWorkspaceId: null, sessions: [] });
  vi.clearAllMocks();
});

describe("opening a Kubernetes cluster asset", () => {
  it("opens one cluster tab without starting a terminal session", async () => {
    mocks.assetGet.mockResolvedValue(stored({}));
    expect(await connectAsset(cluster)).toEqual({ ok: true });
    expect(await connectAsset(cluster)).toEqual({ ok: true });
    expect(mocks.sessionConnect).not.toHaveBeenCalled();
    const tabs = kubeTabs();
    expect(tabs).toHaveLength(1);
    expect(tabs[0]).toMatchObject({ kind: "kube", assetId: "k-1", title: "prod-cluster" });
  });

  it("uses the connected jump host as it is", async () => {
    mocks.assetGet.mockResolvedValue(stored({ viaAssetId: "ssh-1" }));
    useUi.setState({ sessions: [{ id: "s-1", assetId: "ssh-1", status: "connected" } as unknown as SessionInfo] });
    expect(await connectAsset(cluster)).toEqual({ ok: true });
    expect(mocks.assetGet).toHaveBeenCalledTimes(1);
    expect(mocks.sessionConnect).not.toHaveBeenCalled();
    expect(kubeTabs()).toHaveLength(1);
  });

  it("connects a jump host that is not connected first and stops when that fails", async () => {
    mocks.assetGet.mockImplementation(async (id: string) =>
      id === "ssh-1"
        ? { id: "ssh-1", name: "bastion", kind: "ssh", host: "b.internal", port: 22, credId: null, groupId: null, options: {} }
        : stored({ viaAssetId: "ssh-1" }),
    );
    mocks.sessionConnect.mockRejectedValue(new Error("connection refused"));
    const outcome = await connectAsset(cluster, { silent: true });
    expect(outcome.ok).toBe(false);
    expect(mocks.assetGet).toHaveBeenCalledWith("ssh-1");
    expect(mocks.sessionConnect).toHaveBeenCalled();
    expect(kubeTabs()).toHaveLength(0);
  });
});
