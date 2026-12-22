/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ connect: vi.fn(), get: vi.fn(), mobile: true }));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: { ...actual.assetApi, get: mocks.get },
    sessionApi: { ...actual.sessionApi, connect: mocks.connect },
    vaultApi: { status: vi.fn(async () => ({ initialized: true, unlocked: true, passwordless: false })) },
  };
});
vi.mock("../../app/phoneApp", () => ({ isPhoneApp: () => mocks.mobile }));

import { connectAsset, useUi } from "../../app/store";

const HOST = { id: "a-1", name: "office", kind: "ssh" };
const toast = vi.fn();
const notes = () => toast.mock.calls.filter((call) => String(call[1]).includes("without agent forwarding"));

beforeEach(() => {
  mocks.mobile = true;
  mocks.connect.mockResolvedValue({ id: "s-1", assetId: "a-1", name: "office", kind: "ssh", status: "connected", tabs: [], createdAt: 1 });
  mocks.get.mockResolvedValue({ ...HOST, options: { forwardAgent: true } });
  useUi.setState({ workspaces: [], activeWorkspaceId: null, sessions: [], pushToast: toast });
});
afterEach(() => {
  vi.clearAllMocks();
  useUi.setState({ workspaces: [], activeWorkspaceId: null, sessions: [] });
});

describe("a host with agent forwarding", () => {
  it("connects on a phone and says that forwarding is left out", async () => {
    expect((await connectAsset(HOST)).ok).toBe(true);
    await vi.waitFor(() => expect(notes()).toHaveLength(1));
  });

  it("says nothing for a host without it", async () => {
    mocks.get.mockResolvedValue({ ...HOST, options: {} });
    expect((await connectAsset(HOST)).ok).toBe(true);
    await vi.waitFor(() => expect(mocks.get).toHaveBeenCalled());
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(notes()).toHaveLength(0);
  });
});
