/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return {
    start: vi.fn(),
    get: vi.fn(),
    cancel: vi.fn(),
    execCancel: vi.fn(),
    deploy: vi.fn(),
    sessionList: vi.fn(),
  };
});

vi.mock("../../ipc/runbookApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/runbookApi")>();
  return { ...actual, runbookApi: { ...actual.runbookApi, start: mocks.start, get: mocks.get, cancel: mocks.cancel } };
});
vi.mock("../../ipc/execBatchApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/execBatchApi")>();
  return { ...actual, execBatchApi: { ...actual.execBatchApi, cancel: mocks.execCancel } };
});
vi.mock("../../features/execbatch/maintenanceApi", () => ({
  maintenanceApi: { deployPublicKey: mocks.deploy, bulkEdit: vi.fn(), testLogin: vi.fn() },
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, sessionApi: { ...actual.sessionApi, list: mocks.sessionList } };
});

import { QueryClient } from "@tanstack/react-query";
import type { AccountUser } from "../../ipc/authApi";
import type { RunbookRunState } from "../../ipc/runbookApi";
import { useAuth } from "../../features/auth/store";
import { subscribeAccountSwitchCleanup } from "../../app/accountSwitch";
import {
  cancelMultiHostRun,
  getMultiHostRun,
  resetMultiHostRunStoreForTests,
  startMultiHostRun,
} from "../../features/explorer/multiHostRunStore";
import { snippetRuns } from "../../features/explorer/snippetRuns";
import {
  discardBulkMaintenanceRun,
  getBulkMaintenanceRun,
  resetBulkMaintenanceRunForTests,
  runBulkDeploy,
} from "../../features/execbatch/bulkMaintenanceRunStore";
import {
  executeOperation,
  getOperationSlot,
  resetOperationStoreForTests,
} from "../../features/services/execOperationStore";

const USER_A: AccountUser = {
  id: "u-a", username: "alice", display_name: "Alice", role: "user", state: "active",
  must_change_password: false, mfa_enabled: false, created_at: 1, updated_at: 1, last_login_at: 1,
};
const USER_B: AccountUser = { ...USER_A, id: "u-b", username: "bob", display_name: "Bob" };

function running(runId: string): RunbookRunState {
  return {
    runId, runbookId: "snip", runbookName: "Snip", status: "running", confirmationPolicy: "every_step",
    stopOnFailure: true, sessionIds: ["s1"], currentStep: 1, stepCount: 1,
    steps: [{ number: 1, step: { id: "st", name: "st", command: "true" }, status: "running", results: [], batchIds: [] }],
  } as unknown as RunbookRunState;
}

async function startRun(): Promise<void> {
  await startMultiHostRun({
    snippetId: "snip", snippetName: "Snip", stepCount: 1, sessionIds: ["s1"],
    policy: "every_step", stopOnFailure: true, collectValues: async () => ({}),
  });
}

function authReady(user: AccountUser | null): void {
  useAuth.setState({
    status: { initialized: true, registration_open: false, auth: "on" },
    user, dek: null, gate: user ? "ready" : "login", error: null, cleanupError: null,
  });
}

let unwire: (() => void) | undefined;

beforeEach(() => {
  vi.useFakeTimers();
  vi.clearAllMocks();
  mocks.start.mockImplementation((input: { runId: string }) => Promise.resolve(running(input.runId)));
  mocks.get.mockImplementation(() => Promise.resolve(running("x")));
  mocks.cancel.mockResolvedValue(undefined);
  mocks.execCancel.mockResolvedValue({ canceled: true });
  mocks.sessionList.mockResolvedValue([]);
});

afterEach(() => {
  unwire?.();
  unwire = undefined;
  resetMultiHostRunStoreForTests();
  resetBulkMaintenanceRunForTests();
  resetOperationStoreForTests();
  vi.useRealTimers();
});

describe("run stores after an account switch", () => {
  it("discards runs, indicator and polling for the previous account", async () => {
    authReady(USER_A);
    unwire = subscribeAccountSwitchCleanup(useAuth, new QueryClient());
    await startRun();
    const runId = mocks.start.mock.calls[0][0].runId as string;
    mocks.get.mockImplementation(() => Promise.resolve(running(runId)));
    expect(snippetRuns()).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1500);
    expect(mocks.get).toHaveBeenCalled();

    let deployDone: () => void = () => undefined;
    mocks.deploy.mockReturnValue(new Promise<void>((resolve) => { deployDone = resolve; }));
    void runBulkDeploy({
      request: { batchId: "deploy-1", sessionIds: ["s1"], publicKey: "k", path: "p", timeoutMs: 1, maxConcurrent: 1 },
      offline: [], toResults: () => [{ assetId: "a", label: "a", ok: true, detail: "late" }], failureResults: () => [],
    });
    let opDone: () => void = () => undefined;
    void executeOperation("services", () => new Promise<void>((resolve) => { opDone = resolve; }), { batchId: "op-1" }, "s");
    expect(getOperationSlot("services").runningId).toBe("op-1");

    authReady(USER_B);

    expect(snippetRuns()).toHaveLength(0);
    expect(getMultiHostRun("snip").run).toBeNull();
    expect(mocks.cancel).toHaveBeenCalledWith(runId);
    expect(mocks.execCancel).toHaveBeenCalledWith("deploy-1");
    expect(mocks.execCancel).toHaveBeenCalledWith("op-1");
    expect(getBulkMaintenanceRun().busy).toBeNull();
    expect(getOperationSlot("services").runningId).toBeNull();

    const getCalls = mocks.get.mock.calls.length;
    await vi.advanceTimersByTimeAsync(5000);
    expect(mocks.get.mock.calls.length).toBe(getCalls);
    // Late results from the old account's work never reach the new one.
    deployDone();
    opDone();
    await vi.advanceTimersByTimeAsync(0);
    expect(getBulkMaintenanceRun().deployResults).toHaveLength(0);
    expect(getOperationSlot("services").result).toBeNull();
  });
});

describe("a multi-host run the backend lost", () => {
  it("ends the run and the indicator after repeated failed polls", async () => {
    await startRun();
    mocks.get.mockRejectedValue(new Error("run not found"));
    await vi.advanceTimersByTimeAsync(700 * 6);
    expect(snippetRuns()).toHaveLength(0);
    expect(getMultiHostRun("snip").run?.status).toBe("failed");
    const calls = mocks.get.mock.calls.length;
    await vi.advanceTimersByTimeAsync(3000);
    expect(mocks.get.mock.calls.length).toBe(calls);
  });

  it("keeps a live run cancelable after one transient poll failure and a failed cancel", async () => {
    await startRun();
    mocks.get.mockRejectedValueOnce(new Error("network blip"));
    await vi.advanceTimersByTimeAsync(700);
    mocks.cancel.mockRejectedValue(new Error("network blip"));
    await cancelMultiHostRun("snip");
    const snapshot = getMultiHostRun("snip");
    expect(snapshot.run?.status).toBe("running");
    expect(snapshot.error).toContain("Cancel failed");
    expect(snippetRuns()).toHaveLength(1);
  });

  it("finishes locally when cancel fails while the backend is unreachable", async () => {
    await startRun();
    mocks.get.mockRejectedValue(new Error("down"));
    await vi.advanceTimersByTimeAsync(700 * 5);
    mocks.cancel.mockRejectedValue(new Error("run not found"));
    await cancelMultiHostRun("snip");
    expect(snippetRuns()).toHaveLength(0);
    expect(getMultiHostRun("snip").run?.status).toBe("failed");
  });
});

describe("discardBulkMaintenanceRun", () => {
  it("cancels the deploy batch and returns to idle", async () => {
    mocks.deploy.mockReturnValue(new Promise(() => undefined));
    void runBulkDeploy({
      request: { batchId: "deploy-2", sessionIds: ["s1"], publicKey: "k", path: "p", timeoutMs: 1, maxConcurrent: 1 },
      offline: [], toResults: () => [], failureResults: () => [],
    });
    expect(getBulkMaintenanceRun().busy).toBe("deploy");
    discardBulkMaintenanceRun();
    expect(mocks.execCancel).toHaveBeenCalledWith("deploy-2");
    expect(getBulkMaintenanceRun().busy).toBeNull();
  });
});
