/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import type { ExecBatchResult } from "../../ipc/execBatchApi";
import type { ServiceOperationBatch, ServiceUnit } from "../../ipc/servicesApi";
import type { SessionInfo } from "../../ipc/commands";
import type { TargetSetPickerTarget } from "../../features/execbatch/TargetSetPicker";
import {
  click,
  clickButton,
  flush,
  flushMacrotask,
  flushUntil,
  mount,
  setInputValue,
  type MountedView,
} from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  action: vi.fn(),
  find: vi.fn(),
  kill: vi.fn(),
  cancel: vi.fn(),
  createId: vi.fn(),
  logStart: vi.fn(),
  logCancel: vi.fn(),
  logRunId: vi.fn(),
  dispose: vi.fn(),
  onLogEvent: null as null | ((event: Record<string, unknown>) => void),
}));

vi.mock("../../ipc/servicesApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/servicesApi")>();
  return { ...actual, servicesApi: { list: mocks.list, action: mocks.action, find: mocks.find, kill: mocks.kill } };
});
vi.mock("../../ipc/execBatchApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/execBatchApi")>();
  return { ...actual, createExecBatchId: mocks.createId, execBatchApi: { ...actual.execBatchApi, cancel: mocks.cancel } };
});
vi.mock("../../ipc/logTailApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/logTailApi")>();
  return { ...actual, createLogTailRunId: mocks.logRunId, logTailApi: { ...actual.logTailApi, start: mocks.logStart, cancel: mocks.logCancel } };
});
vi.mock("../../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/events")>();
  return {
    ...actual,
    createJsonChannel: vi.fn((onEvent: (event: Record<string, unknown>) => void) => {
      mocks.onLogEvent = onEvent;
      return { id: "journal-channel", onmessage: vi.fn(), toJSON: () => "journal-channel" };
    }),
    disposeChannel: mocks.dispose,
  };
});

import { ServicesPanel } from "../../features/services/ServicesPanel";
import { resetOperationStoreForTests } from "../../features/services/execOperationStore";

const sessions: SessionInfo[] = [
  { id: "s1", assetId: "a1", name: "web-one", kind: "ssh", status: "connected", tabs: [], createdAt: 0 },
  { id: "s2", assetId: "a2", name: "web-two", kind: "ssh", status: "connected", tabs: [], createdAt: 0 },
];
const targets: TargetSetPickerTarget[] = sessions.map((session) => ({
  id: session.id, label: session.name, sessionName: session.name, endpoint: null, tags: ["web"], workspaceNames: [], envCount: 0,
}));

function result(sessionId: string, patch: Partial<ExecBatchResult> = {}): ExecBatchResult {
  return {
    sessionId, sessionName: sessionId === "s1" ? "web-one" : "web-two", status: "success", stdout: "", stderr: "",
    exitCode: 0, durationMs: 1, truncated: false, ...patch,
  };
}

function batch(hosts: ServiceOperationBatch["hosts"]): ServiceOperationBatch {
  return { batchId: "batch-1", command: "systemctl", hosts };
}

const nginx: ServiceUnit = { name: "nginx.service", load: "loaded", active: "active", sub: "running", description: "HTTP server" };
const postgres: ServiceUnit = { name: "postgres.service", load: "loaded", active: "failed", sub: "failed", description: "Database" };

let mounted: MountedView | undefined;
let nextId = 0;

function panel(): MountedView {
  if (!mounted) throw new Error("panel not mounted");
  return mounted;
}

function target(id: string): HTMLInputElement {
  const input = panel().container.querySelector<HTMLInputElement>(`input[value="${id}"]`);
  if (!input) throw new Error(`target ${id} not found`);
  return input;
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  nextId = 0;
  mocks.createId.mockImplementation(() => `batch-${++nextId}`);
  mocks.cancel.mockResolvedValue({ canceled: true });
  mocks.logRunId.mockReturnValue("journal-run");
  mocks.logStart.mockResolvedValue({ runId: "journal-run" });
  mocks.logCancel.mockResolvedValue({ runId: "journal-run", canceled: true });
  mocks.onLogEvent = null;
});

afterEach(() => {
  resetOperationStoreForTests();
  mounted?.unmount();
  mounted = undefined;
});

async function mountAndLoad(): Promise<void> {
  mocks.list.mockResolvedValue(batch([
    { result: result("s1"), platform: "systemd", systemd: "supported", units: [nginx, postgres] },
    { result: result("s2", { status: "exit_error", exitCode: 1, stderr: "sudo: a password is required" }), platform: "systemd", systemd: "unknown", failureKind: "sudo", units: [] },
  ]));
  mounted = mount(createElement(ServicesPanel, { targets, sessions }));
  click(target("s1"));
  click(target("s2"));
  clickButton(panel().container, "Load services");
  await flushUntil(() => panel().container.textContent?.includes("nginx.service") ?? false);
}

// The confirm click starts the async retry; keep an act scope open across a
// macrotask so its state updates land inside act.
async function clickAndFlush(element: Element): Promise<void> {
  await act(async () => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    await flushMacrotask();
  });
}

describe("ServicesPanel", () => {
  it("loads and filters units while keeping sudo failures visible", async () => {
    await mountAndLoad();
    expect(mocks.list).toHaveBeenCalledWith(expect.objectContaining({ sessionIds: ["s1", "s2"], sudo: true }));
    expect(panel().container.textContent).toContain("sudo is unavailable or requires a password");
    const filter = panel().container.querySelector<HTMLInputElement>('input[aria-label="Filter services"]');
    if (!filter) throw new Error("service filter not found");
    setInputValue(filter, "HTTP");
    expect(panel().container.querySelector('tr[data-unit="nginx.service"]')).not.toBeNull();
    expect(panel().container.querySelector('tr[data-unit="postgres.service"]')).toBeNull();
  });

  it("keeps a running load alive across an unmount and shows its result in the remounted panel", async () => {
    let finish: (value: ServiceOperationBatch) => void = () => undefined;
    mocks.list.mockReturnValue(new Promise<ServiceOperationBatch>((resolve) => { finish = resolve; }));
    mounted = mount(createElement(ServicesPanel, { targets, sessions }));
    click(target("s1"));
    clickButton(panel().container, "Load services");
    await flushUntil(() => mocks.list.mock.calls.length === 1);

    mounted.unmount();
    mounted = undefined;
    expect(mocks.cancel).not.toHaveBeenCalled();

    mounted = mount(createElement(ServicesPanel, { targets, sessions }));
    expect(panel().container.textContent).toContain("Cancel");
    await act(async () => {
      finish(batch([{ result: result("s1"), platform: "systemd", systemd: "supported", units: [nginx] }]));
      await flushMacrotask();
    });
    await flushUntil(() => panel().container.textContent?.includes("nginx.service") ?? false);
    expect(mocks.list).toHaveBeenCalledTimes(1);
    expect(mocks.cancel).not.toHaveBeenCalled();
  });

  it("cancels the batch only on an explicit cancel, also from a remounted panel", async () => {
    mocks.list.mockReturnValue(new Promise(() => undefined));
    mounted = mount(createElement(ServicesPanel, { targets, sessions }));
    click(target("s1"));
    clickButton(panel().container, "Load services");
    await flushUntil(() => mocks.list.mock.calls.length === 1);
    mounted.unmount();
    mounted = undefined;
    expect(mocks.cancel).not.toHaveBeenCalled();

    mounted = mount(createElement(ServicesPanel, { targets, sessions }));
    await act(async () => {
      clickButton(panel().container, "Cancel");
      await flushMacrotask();
    });
    expect(mocks.cancel).toHaveBeenCalledTimes(1);
    expect(mocks.cancel).toHaveBeenCalledWith("batch-1");
  });

  it("runs a row action with the parsed unit and only its owning host", async () => {
    await mountAndLoad();
    mocks.action.mockResolvedValue(batch([{ result: result("s1"), platform: "systemd", systemd: "supported", units: [] }]));
    const row = panel().container.querySelector('tr[data-unit="nginx.service"]');
    if (!row) throw new Error("nginx row not found");
    clickButton(row, "Restart");
    await flushUntil(() => mocks.action.mock.calls.length === 1);
    expect(mocks.action).toHaveBeenCalledWith(expect.objectContaining({
      sessionIds: ["s1"], unit: "nginx.service", action: "restart", sudo: true,
    }));
    await flushUntil(() => panel().container.textContent?.includes("Per-target service action results") ?? false);
  });

  it("requires production confirmation for a cross-target restart and retries the same batch", async () => {
    const targetSetHash = "a".repeat(64);
    const commandHash = "b".repeat(64);
    mocks.action.mockRejectedValueOnce({
      code: "needs_confirm",
      detail: {
        kind: "exec_batch_production_confirmation", batchId: "batch-1", targetSetHash, commandHash,
        requiredEnvironmentNames: ["production"],
        productionTargets: [{ sessionId: "s1", sessionName: "web-one", environment: "production" }],
      },
    }).mockResolvedValueOnce(batch([]));
    mounted = mount(createElement(ServicesPanel, { targets, sessions }));
    click(target("s1"));
    click(target("s2"));
    clickButton(panel().container, "Apply to selected targets");
    await flushUntil(() => document.body.querySelector('[role="dialog"][aria-label="Confirm production environment Run"]') !== null);
    expect(mocks.action).toHaveBeenCalledTimes(1);
    expect(mocks.action.mock.calls[0][0]).toMatchObject({ batchId: "batch-1", sessionIds: ["s1", "s2"], action: "restart" });
    const dialog = document.body.querySelector<HTMLElement>('[role="dialog"][aria-label="Confirm production environment Run"]');
    if (!dialog) throw new Error("production dialog not found");
    expect(dialog.textContent).toContain("systemctl restart -- nginx.service");
    const environmentInput = dialog.querySelector<HTMLInputElement>('input[aria-label="Enter the environment name web-one"]');
    if (!environmentInput) throw new Error("typed environment input not found");
    setInputValue(environmentInput, "production");
    clickButton(dialog, "Confirm Run (1)");
    await flushUntil(() => mocks.action.mock.calls.length === 2);
    expect(mocks.action.mock.calls[1][0]).toMatchObject({
      batchId: "batch-1", productionConfirmation: { confirmed: true, targetSetHash, commandHash, environmentNames: ["production"] },
    });
    await flushUntil(() =>
      panel().container.textContent?.includes("Per-target service action results") === true &&
      panel().container.querySelector<HTMLInputElement>('input[aria-label="Bulk service units"]')?.disabled === false,
    );
  });

  it("retries the M15 typed production challenge with the typed environment names", async () => {
    const targetSetHash = "a".repeat(64);
    const commandHash = "b".repeat(64);
    mocks.action.mockRejectedValueOnce({
      code: "needs_confirm",
      detail: {
        kind: "exec_batch_production_confirmation", batchId: "batch-1", targetSetHash, commandHash,
        requiredEnvironmentNames: ["production"],
        productionTargets: [{ sessionId: "s1", sessionName: "web-one", environment: "production" }],
      },
    }).mockResolvedValueOnce(batch([]));
    mounted = mount(createElement(ServicesPanel, { targets, sessions }));
    click(target("s1"));
    click(target("s2"));
    clickButton(panel().container, "Apply to selected targets");
    await flushUntil(() => document.body.querySelector('[role="dialog"][aria-label="Confirm production environment Run"]') !== null);

    const dialog = document.body.querySelector<HTMLElement>('[role="dialog"][aria-label="Confirm production environment Run"]')!;
    const environmentInput = dialog.querySelector<HTMLInputElement>('input[aria-label="Enter the environment name web-one"]');
    if (!environmentInput) throw new Error("typed environment input not found");
    const confirm = [...dialog.querySelectorAll<HTMLButtonElement>("button")].find(
      (candidate) => candidate.textContent?.trim() === "Confirm Run (1)",
    );
    if (!confirm) throw new Error("confirm button not found");
    expect(confirm.disabled).toBe(true);
    setInputValue(environmentInput, "production");
    expect(confirm.disabled).toBe(false);
    await clickAndFlush(confirm);
    await flushUntil(() => mocks.action.mock.calls.length === 2);
    expect(mocks.action.mock.calls[1][0]).toMatchObject({
      batchId: "batch-1",
      productionConfirmation: { confirmed: true, targetSetHash, commandHash, environmentNames: ["production"] },
    });
  });

  it("marks hosts without systemd unsupported and opens journal through the R-1 stream API", async () => {
    mocks.list.mockResolvedValue(batch([
      { result: result("s1"), platform: "systemd", systemd: "supported", units: [nginx] },
      { result: result("s2", { status: "exit_error", exitCode: 127, stderr: "systemctl: command not found" }), platform: "systemd", systemd: "unsupported", failureKind: "systemd", units: [] },
    ]));
    mounted = mount(createElement(ServicesPanel, { targets, sessions }));
    click(target("s1"));
    click(target("s2"));
    clickButton(panel().container, "Load services");
    await flushUntil(() => panel().container.textContent?.includes("Not supported: the host has no systemd") ?? false);
    const row = panel().container.querySelector('tr[data-unit="nginx.service"]');
    if (!row) throw new Error("nginx row not found");
    clickButton(row, "journal");
    await flushUntil(() => mocks.logStart.mock.calls.length === 1);
    expect(mocks.logStart.mock.calls[0][0]).toEqual({
      runId: "journal-run", maxConcurrent: 1,
      sources: [{ sourceId: "journal", sessionId: "s1", kind: "journal", value: "nginx.service" }],
    });
    act(() => {
      mocks.onLogEvent?.({ runId: "journal-run", sequence: 1, type: "line", sourceId: "journal", text: "nginx started", timeMs: 1 });
    });
    await flushUntil(() => panel().container.querySelector('[role="log"]')?.textContent?.includes("nginx started") ?? false);
    mounted.unmount();
    mounted = undefined;
    await flush();
    expect(mocks.logCancel).toHaveBeenCalledWith("journal-run");
  });

  it("lists Windows services with state labels and Windows-only row actions, and restarts one by name", async () => {
    const spooler: ServiceUnit = { name: "Spooler", load: "", active: "Running", sub: "", description: "Print Spooler", startMode: "Delayed", pid: 2412 };
    mocks.list.mockResolvedValue(batch([
      { result: result("s1"), platform: "windows", systemd: "unknown", units: [spooler] },
    ]));
    mocks.action.mockResolvedValue(batch([
      { result: result("s1", { stdout: "Spooler: Running" }), platform: "windows", systemd: "unknown", units: [] },
    ]));
    mounted = mount(createElement(ServicesPanel, { targets, sessions }));
    click(target("s1"));
    clickButton(panel().container, "Load services");
    await flushUntil(() => panel().container.querySelector('tr[data-unit="Spooler"]') !== null);
    const text = panel().container.textContent ?? "";
    expect(text).toContain("1 Windows services");
    expect(text).toContain("Running");
    expect(text).toContain("Automatic (delayed)");
    expect(text).not.toContain("Not supported: the host has no systemd");
    const row = panel().container.querySelector('tr[data-unit="Spooler"]');
    if (!row) throw new Error("Spooler row not found");
    const labels = Array.from(row.querySelectorAll("button")).map((button) => button.textContent);
    expect(labels).toEqual(expect.arrayContaining(["Restart", "Set to manual start"]));
    expect(labels).not.toContain("journal");
    expect(labels).not.toContain("Reload");
    clickButton(row, "Restart");
    await flushUntil(() => mocks.action.mock.calls.length === 1);
    expect(mocks.action.mock.calls[0][0]).toMatchObject({ sessionIds: ["s1"], unit: "Spooler", action: "restart" });
    await flushUntil(() => panel().container.textContent?.includes("Per-target service action results") ?? false);
  });
});
