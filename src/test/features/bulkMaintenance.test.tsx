/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import type { Asset, SessionInfo } from "../../ipc/commands";
import type { ExecBatch, ExecBatchResult } from "../../ipc/execBatchApi";
import {
  click,
  clickButton,
  flushUntil,
  mountWithClient,
  setInputValue,
  chooseSelectOption,
  type MountedView,
} from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  assetList: vi.fn(),
  groupList: vi.fn(),
  credentials: vi.fn(),
  bulkEdit: vi.fn(),
  deploy: vi.fn(),
  testLogin: vi.fn(),
  cancel: vi.fn(),
  createId: vi.fn(),
}));

vi.mock("../../ipc/commands", async () => {
  const { createFakeApi } = await import("../helpers/createFakeApi");
  return createFakeApi({
    call: vi.fn(),
    assetApi: { list: mocks.assetList, groupList: mocks.groupList },
    vaultApi: { listCredentials: mocks.credentials },
  });
});

vi.mock("../../ipc/execBatchApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/execBatchApi")>();
  return { ...actual, execBatchApi: { cancel: mocks.cancel }, createExecBatchId: mocks.createId };
});

vi.mock("../../features/execbatch/maintenanceApi", () => ({
  maintenanceApi: {
    bulkEdit: mocks.bulkEdit,
    deployPublicKey: mocks.deploy,
    testLogin: mocks.testLogin,
  },
}));

import { BulkMaintenanceDialog, BulkMaintenancePanel } from "../../features/execbatch/BulkMaintenancePanel";
import { resetBulkMaintenanceRunForTests } from "../../features/execbatch/bulkMaintenanceRunStore";

function asset(id: string, name: string, updatedAt: number): Asset {
  return {
    id,
    groupId: null,
    kind: "ssh",
    name,
    host: `${id}.example.com`,
    port: 22,
    username: "root",
    authKind: "key",
    keyPath: null,
    credId: null,
    options: {},
    tags: "",
    note: "",
    sort: 0,
    createdAt: 1,
    updatedAt,
    deletedAt: null,
    builtin: false,
  };
}

const assets = [asset("a", "host-a", 10), asset("b", "host-b", 20)];
const sessions: SessionInfo[] = [{
  id: "s-a",
  assetId: "a",
  name: "session-a",
  kind: "ssh",
  status: "connected",
  tabs: [],
  createdAt: 1,
}];

function execResult(patch: Partial<ExecBatchResult>): ExecBatchResult {
  return {
    sessionId: "s-a",
    sessionName: "session-a",
    status: "success",
    stdout: "",
    stderr: "",
    exitCode: 0,
    durationMs: 1,
    truncated: false,
    ...patch,
  };
}

function batch(results: ExecBatchResult[]): ExecBatch {
  return { batchId: "maintenance-batch", command: "deploy", startedAt: 1, finishedAt: 2, results };
}

let mounted: MountedView | undefined;

async function mountPanel() {
  mounted = mountWithClient(createElement(BulkMaintenancePanel, { sessions }));
  await flushUntil(() => mounted?.container.querySelector('input[type="checkbox"][value="a"]') !== null
    && mounted?.container.querySelector('input[type="checkbox"][value="b"]') !== null);
  return mounted;
}

function target(id: string): HTMLInputElement {
  const input = mounted?.container.querySelector<HTMLInputElement>(`input[type="checkbox"][value="${id}"]`);
  if (!input) throw new Error(`target ${id} not found`);
  return input;
}

function loginTarget(id: string): HTMLInputElement {
  const input = mounted?.container.querySelector<HTMLInputElement>(`[data-testid="login-test-targets"] input[type="checkbox"][value="${id}"]`);
  if (!input) throw new Error(`login test target ${id} not found`);
  return input;
}

function loginRows(): Element | null {
  return mounted?.container.querySelector('[aria-label="Connection test results"]') ?? null;
}

function loginRow(id: string): Element | null {
  return loginRows()?.querySelector(`[data-asset-id="${id}"]`) ?? null;
}

function resultFor(id: string, patch: Record<string, unknown> = {}) {
  return { assetId: id, reachable: true, durationMs: 5, ...patch };
}

// Answers each per-asset request from a table keyed by asset id.
function answerTestLogin(table: Record<string, Record<string, unknown>>) {
  mocks.testLogin.mockImplementation((ids: string[]) => Promise.resolve({
    results: ids.map((id) => resultFor(id, table[id] ?? {})),
  }));
}

// selectOptionTexts opens the shared Select named by label, reads its options and closes it again.
function selectOptionTexts(label: string): string[] {
  const trigger = inputByLabel<HTMLButtonElement>(label);
  click(trigger);
  const texts = [...mounted!.container.querySelectorAll(`[role="listbox"][aria-label="${label}"] [role="option"]`)].map((option) => option.textContent?.trim() ?? "");
  click(trigger);
  return texts;
}

function inputByLabel<T extends HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement | HTMLButtonElement>(label: string): T {
  const input = mounted?.container.querySelector<T>(`[aria-label="${label}"]`);
  if (!input) throw new Error(`input ${label} not found`);
  return input;
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.assetList.mockResolvedValue(assets.map((item) => ({ ...item })));
  mocks.groupList.mockResolvedValue([{ id: "g1", parentId: null, name: "fleet", sort: 0, createdAt: 1, updatedAt: 1 }]);
  mocks.credentials.mockResolvedValue([{
    id: "cred-1",
    name: "deploy-credential",
    kind: "private_key",
    createdAt: 1,
    updatedAt: 1,
    usedBy: [],
    source: "inline",
    refPath: null,
    hasPassphrase: false,
    secret: "credential-plaintext-must-not-render",
  }]);
  mocks.createId.mockReturnValue("maintenance-batch");
  mocks.cancel.mockResolvedValue({ batchId: "maintenance-batch", canceled: true });
  mocks.bulkEdit.mockResolvedValue({ results: [] });
  mocks.deploy.mockResolvedValue(batch([]));
  mocks.testLogin.mockResolvedValue({ results: [] });
});

afterEach(() => {
  resetBulkMaintenanceRunForTests();
  mounted?.unmount();
  mounted = undefined;
});

describe("BulkMaintenancePanel", () => {
  it("sends CAS versions and field-only edits with per-target results and no credential plaintext", async () => {
    mocks.bulkEdit.mockResolvedValue({
      results: [
        { assetId: "a", updatedAt: 11 },
        { assetId: "b", conflict: true, error: "The asset was updated by another change. Refresh and try again." },
      ],
    });
    await mountPanel();
    click(target("a"));
    click(target("b"));
    await flushUntil(() => selectOptionTexts("Bulk edit groups").length > 2 && selectOptionTexts("Bulk edit credentials").length > 2);
    chooseSelectOption(mounted!.container, "Bulk edit groups", "fleet");
    chooseSelectOption(mounted!.container, "Bulk edit jump hosts", "No jump host");
    chooseSelectOption(mounted!.container, "Bulk edit credentials", "deploy-credential");
    click(inputByLabel("Change tags"));
    setInputValue(inputByLabel("Bulk edit tags"), "web, env:prod");
    click(inputByLabel("Change port"));
    setInputValue(inputByLabel("Bulk edit ports"), "2222");
    clickButton(mounted!.container, "Apply bulk edit");
    await flushUntil(() => mocks.bulkEdit.mock.calls.length === 1
      && (mounted?.container.textContent.includes("version 11") ?? false));

    expect(mocks.bulkEdit).toHaveBeenCalledWith({
      targets: [
        { assetId: "a", expectedUpdatedAt: 10 },
        { assetId: "b", expectedUpdatedAt: 20 },
      ],
      groupId: "g1",
      jumpAssetId: "",
      credentialId: "cred-1",
      tags: "web, env:prod",
      port: 2222,
    });
    expect(mounted!.container.textContent).toContain("The asset was updated by another change");
    expect(mounted!.container.textContent).toContain("deploy-credential");
    expect(mounted!.container.textContent).toContain("cred-1");
    expect(mounted!.container.textContent).not.toContain("credential-plaintext-must-not-render");
  });

  it("attributes test-login results and deploys through one connected session per asset with offline failures", async () => {
    mocks.deploy.mockResolvedValue(batch([
      execResult({ stdout: "NEXTERM_PUBLIC_KEY_ALREADY_PRESENT\n" }),
    ]));
    answerTestLogin({ b: { reachable: false, kind: "refused", error: "connection refused" } });
    await mountPanel();
    click(target("a"));
    click(target("b"));
    setInputValue(inputByLabel("Public key to deploy"), "ssh-ed25519 AAAATEST operator");
    clickButton(mounted!.container, "Deploy public key");
    await flushUntil(() => mocks.deploy.mock.calls.length === 1
      && (mounted?.container.textContent.includes("The public key already exists and was not appended again") ?? false));
    expect(mocks.deploy).toHaveBeenCalledWith({
      batchId: "maintenance-batch",
      sessionIds: ["s-a"],
      publicKey: "ssh-ed25519 AAAATEST operator",
      path: "~/.ssh/authorized_keys",
      timeoutMs: 30000,
      maxConcurrent: 4,
    });
    const offline = mounted!.container.querySelector('[data-asset-id="b"]');
    expect(offline?.textContent).toContain("No connected SSH sessions to reuse");

    click(loginTarget("a"));
    click(loginTarget("b"));
    clickButton(mounted!.container, "Start connection test");
    await flushUntil(() => mocks.testLogin.mock.calls.length === 2 && (loginRow("b")?.textContent.includes("Port blocked") ?? false));
    expect(mocks.testLogin).toHaveBeenCalledWith(["a"], 10000, 1);
    expect(mocks.testLogin).toHaveBeenCalledWith(["b"], 10000, 1);
    expect(loginRow("a")?.textContent).toContain("Sign-in verified");
    expect(loginRow("b")?.textContent).toContain("Port blocked");
  });

  it("classifies every test-login outcome with a plain status and keeps the backend next step", async () => {
    const more = [asset("c", "host-c", 30), asset("d", "host-d", 40), asset("e", "host-e", 50), asset("f", "host-f", 60)];
    mocks.assetList.mockResolvedValue([...assets, ...more].map((item) => ({ ...item })));
    answerTestLogin({
      a: { reachable: false, kind: "network", error: "无法连到 a:22，请检查网络和防火墙" },
      b: { reachable: false, kind: "host_key_changed", error: "指纹和上次记录的不一样" },
      c: { reachable: false, kind: "auth", error: "账号或凭据被拒绝" },
      d: { reachable: false, kind: "vault", error: "请先解锁密码库" },
      e: { reachable: false, kind: "config", error: "资产配置不完整或无效" },
      f: { reachable: false, kind: "host_key_pending", error: "主机指纹暂无被信任（指纹 SHA256:pending）" },
    });
    await mountPanel();
    for (const id of ["a", "b", "c", "d", "e", "f"]) click(loginTarget(id));
    clickButton(mounted!.container, "Start connection test");
    await flushUntil(() => mocks.testLogin.mock.calls.length === 6
      && (loginRows()?.textContent.includes("6 in total") ?? false));
    const loginResults = loginRows();
    const row = (id: string) => loginRow(id);
    expect(row("a")?.textContent).toContain("Network unreachable");
    expect(row("b")?.textContent).toContain("Fingerprint changed");
    expect(row("b")?.getAttribute("data-tone")).toBe("warn");
    expect(row("c")?.textContent).toContain("Sign-in denied");
    expect(row("d")?.textContent).toContain("Credential vault not unlocked");
    expect(row("d")?.textContent).toContain("请先解锁密码库");
    expect(row("e")?.textContent).toContain("Configuration error");
    expect(row("f")?.textContent).toContain("Fingerprint confirmation needed");
    expect(row("f")?.textContent).toContain("SHA256:pending");
    // The panel never offers to trust a host key from a test result.
    expect(row("f")?.querySelector("button")).toBeNull();
    expect(loginResults?.textContent).toContain("6 in total · Verified 0 · Fingerprint confirmation needed 2 · Failed 4");
    // "Credential vault not unlocked" is the friendly status; strip it so only a leaked raw kind can match.
    const shownText = loginResults?.textContent?.replaceAll("Credential vault", "");
    for (const raw of ["network", "host_key_changed", "host_key_pending", "vault"]) {
      expect(shownText).not.toContain(raw);
    }
  });

  it("never shows a port-only result as a verified login", async () => {
    const database = { ...asset("c", "db-c", 30), kind: "mysql" } as Asset;
    mocks.assetList.mockResolvedValue([...assets, database].map((item) => ({ ...item })));
    const { describeLoginResult } = await import("../../features/execbatch/BulkMaintenancePanel");
    const portOnly = describeLoginResult(
      { assetId: "c", reachable: true, kind: "port_only", error: "Only confirms that the port is reachable; the account and password are not verified", durationMs: 3 },
      "mysql",
      "db-c",
    );
    expect(portOnly.tone).toBe("partial");
    expect(portOnly.status).toBe("Port reachable only");
    expect(portOnly.detail).toContain("the account and password are not verified");
    // Even without the backend marker, a reachable kind with no real login path is not a verified login.
    expect(describeLoginResult({ assetId: "c", reachable: true, durationMs: 3 }, "winrm", "w").tone).toBe("partial");
    expect(describeLoginResult({ assetId: "a", reachable: true, durationMs: 3 }, "ssh", "a").tone).toBe("ok");
    const verified = describeLoginResult({ assetId: "c", reachable: true, durationMs: 3 }, "redis", "r", true);
    expect(verified.tone).toBe("ok");
    expect(verified.status).toBe("Signed in to the database");
    expect(verified.detail).toContain("Signed in to the database with the asset's linked credential");
    const anonymous = describeLoginResult({ assetId: "c", reachable: true, durationMs: 3 }, "redis", "r", false);
    expect(anonymous.detail).toContain("The asset has no linked credential");
    expect(anonymous.detail).not.toContain("with the asset's linked credential");
  });

  it("retries only unresolved failures and merges the new results in place", async () => {
    let bAttempts = 0;
    mocks.testLogin.mockImplementation((ids: string[]) => {
      if (ids[0] === "b") {
        bAttempts += 1;
        return Promise.resolve({ results: [bAttempts === 1
          ? resultFor("b", { reachable: false, kind: "timeout", error: "连接 b:22 超时，请检查网络和防火墙", durationMs: 10000 })
          : resultFor("b")] });
      }
      return Promise.resolve({ results: [resultFor(ids[0])] });
    });
    await mountPanel();
    click(loginTarget("a"));
    click(loginTarget("b"));
    clickButton(mounted!.container, "Start connection test");
    await flushUntil(() => mounted?.container.textContent.includes("Retry failed items (1)") ?? false);
    clickButton(mounted!.container, "Retry failed items (1)");
    await flushUntil(() => mocks.testLogin.mock.calls.length === 3
      && (mounted?.container.textContent.includes("Verified 2") ?? false));
    expect(mocks.testLogin).toHaveBeenLastCalledWith(["b"], 10000, 1);
    expect(loginRow("a")?.textContent).toContain("Sign-in verified");
    expect(loginRow("b")?.textContent).toContain("Sign-in verified");
    expect(mounted!.container.textContent).not.toContain("Retry failed items");
  });

  it("offers database assets for testing and reports what was actually verified", async () => {
    const dbAsset = (id: string, kind: string, credId: string | null): Asset => ({ ...asset(id, `db-${id}`, 30), kind, credId } as Asset);
    mocks.assetList.mockResolvedValue([
      ...assets, dbAsset("m", "mysql", "cred-1"), dbAsset("r", "redis", null), dbAsset("w", "winrm", null),
      dbAsset("x", "mongodb", null),
    ].map((item) => ({ ...item })));
    answerTestLogin({
      m: { reachable: false, kind: "tls", error: "MySQL 127.0.0.1 的 TLS 校验没有通过" },
      w: { kind: "port_only", error: "Only confirms that the port is reachable; the account and password are not verified" },
    });
    await mountPanel();
    // SSH-only batch actions never list database assets; the test picker lists the DB kinds with a real login path.
    expect(target("a")).toBeTruthy();
    expect(mounted!.container.querySelector('input[type="checkbox"][value="m"]:not([data-testid="login-test-targets"] *)')).toBeNull();
    expect(loginTarget("m")).toBeTruthy();
    expect(() => loginTarget("w")).toThrow();
    expect(() => loginTarget("x")).toThrow();
    click(loginTarget("m"));
    click(loginTarget("r"));
    clickButton(mounted!.container, "Start connection test");
    await flushUntil(() => mocks.testLogin.mock.calls.length === 2 && (loginRows()?.textContent.includes("2 in total") ?? false));
    expect(loginRow("m")?.textContent).toContain("TLS verification failed");
    expect(loginRow("r")?.textContent).toContain("Signed in to the database");
    expect(loginRow("r")?.textContent).toContain("The asset has no linked credential");
    expect(loginRow("r")?.textContent).not.toContain("Port reachable only");
  });

  it("cancels a running batch, marks the rest as canceled and keeps them out of retry-failed", async () => {
    const pending = new Map<string, (value: unknown) => void>();
    mocks.testLogin.mockImplementation((ids: string[]) => new Promise((resolve) => { pending.set(ids[0], resolve); }));
    const ids = ["a", "b", "c", "d", "e", "f", "g", "h", "i", "j"];
    mocks.assetList.mockResolvedValue(ids.map((id, index) => asset(id, `host-${id}`, index)).map((item) => ({ ...item })));
    await mountPanel();
    for (const id of ids) click(loginTarget(id));
    clickButton(mounted!.container, "Start connection test");
    await flushUntil(() => pending.size === 8);
    // One finishes with a real failure before the cancel.
    pending.get("a")!({ results: [resultFor("a", { reachable: false, kind: "auth", error: "账号或凭据被拒绝" })] });
    await flushUntil(() => loginRow("a") !== null);
    clickButton(mounted!.container, "Cancel test");
    await flushUntil(() => mounted!.container.textContent.includes("Canceled "));
    // No further asset was queued after the cancel, and the UI is free again.
    expect(mocks.testLogin.mock.calls.length).toBeLessThanOrEqual(9);
    const calledBeforeLate = mocks.testLogin.mock.calls.length;
    pending.get("b")!({ results: [resultFor("b")] });
    await flushUntil(() => true);
    expect(mocks.testLogin.mock.calls.length).toBe(calledBeforeLate);
    expect(loginRow("a")?.textContent).toContain("Sign-in denied");
    expect(loginRow("b")?.getAttribute("data-tone")).toBe("canceled");
    expect(loginRow("b")?.textContent).toContain("its result is discarded");
    expect(loginRow("j")?.getAttribute("data-tone")).toBe("canceled");
    expect(loginRow("j")?.textContent).toContain("Testing has not started for this host");
    expect(loginRows()?.textContent).toContain("Failed 1 · Canceled 9");
    // Canceled items are not failures: retry-failed counts only the real failure.
    expect(mounted!.container.textContent).toContain("Retry failed items (1)");
    expect(mounted!.container.textContent).toContain("Test canceled items (9)");

    mocks.testLogin.mockImplementation((requested: string[]) => Promise.resolve({ results: [resultFor(requested[0])] }));
    mocks.testLogin.mockClear();
    clickButton(mounted!.container, "Test canceled items (9)");
    await flushUntil(() => mocks.testLogin.mock.calls.length === 9 && (loginRows()?.textContent.includes("Verified 9") ?? false));
    expect(loginRow("a")?.textContent).toContain("Sign-in denied");
    expect(loginRows()?.textContent).not.toContain("Canceled");
  });

  it("keeps a public-key deployment running when the panel unmounts and shows its result on remount", async () => {
    let finish: (value: ExecBatch) => void = () => undefined;
    mocks.deploy.mockReturnValue(new Promise<ExecBatch>((resolve) => { finish = resolve; }));
    await mountPanel();
    click(target("a"));
    setInputValue(inputByLabel("Public key to deploy"), "ssh-ed25519 AAAATEST operator");
    clickButton(mounted!.container, "Deploy public key");
    await flushUntil(() => mocks.deploy.mock.calls.length === 1);

    mounted?.unmount();
    mounted = undefined;
    expect(mocks.cancel).not.toHaveBeenCalled();

    await mountPanel();
    expect(mounted!.container.querySelector("fieldset input:disabled")).not.toBeNull();
    finish(batch([execResult({ stdout: "NEXTERM_PUBLIC_KEY_ALREADY_PRESENT\n" })]));
    await flushUntil(() => mounted!.container.textContent.includes("The public key already exists and was not appended again"));
    expect(mocks.deploy).toHaveBeenCalledTimes(1);
    expect(mocks.cancel).not.toHaveBeenCalled();
  });

  it("keeps a login test running across an unmount and still honors an explicit cancel afterwards", async () => {
    const pending = new Map<string, (value: unknown) => void>();
    mocks.testLogin.mockImplementation((ids: string[]) => new Promise((resolve) => { pending.set(ids[0], resolve); }));
    const ids = ["a", "b", "c", "d", "e", "f", "g", "h", "i", "j"];
    mocks.assetList.mockResolvedValue(ids.map((id, index) => asset(id, `host-${id}`, index)).map((item) => ({ ...item })));
    await mountPanel();
    for (const id of ids) click(loginTarget(id));
    clickButton(mounted!.container, "Start connection test");
    await flushUntil(() => pending.size === 8);

    mounted?.unmount();
    mounted = undefined;
    // The run keeps going while nothing is mounted: a finished host frees a worker for the next one.
    pending.get("a")!({ results: [resultFor("a")] });
    await flushUntil(() => pending.size === 9);

    await mountPanel();
    await flushUntil(() => loginRow("a") !== null);
    expect(loginRow("a")?.textContent).toContain("Sign-in verified");
    expect(mounted!.container.textContent).toContain("Cancel test");

    clickButton(mounted!.container, "Cancel test");
    await flushUntil(() => mounted!.container.textContent.includes("Canceled "));
    const calls = mocks.testLogin.mock.calls.length;
    pending.get("b")!({ results: [resultFor("b")] });
    await flushUntil(() => true);
    expect(mocks.testLogin.mock.calls.length).toBe(calls);
    expect(loginRow("b")?.getAttribute("data-tone")).toBe("canceled");
  });

  it("cancels a running deployment when the user closes the panel explicitly", async () => {
    mocks.deploy.mockReturnValue(new Promise(() => undefined));
    const onClose = vi.fn();
    mounted = mountWithClient(createElement(BulkMaintenancePanel, { sessions, onClose }));
    await flushUntil(() => mounted?.container.querySelector('input[type="checkbox"][value="a"]') !== null);
    click(target("a"));
    setInputValue(inputByLabel("Public key to deploy"), "ssh-ed25519 AAAATEST operator");
    clickButton(mounted!.container, "Deploy public key");
    await flushUntil(() => mocks.deploy.mock.calls.length === 1);
    click(inputByLabel("Close bulk maintenance"));
    expect(mocks.cancel).toHaveBeenCalledWith("maintenance-batch");
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("cancels a running deployment when the dialog is dismissed with Escape", async () => {
    mocks.deploy.mockReturnValue(new Promise(() => undefined));
    const onClose = vi.fn();
    mounted = mountWithClient(createElement(BulkMaintenanceDialog, { sessions, onClose }));
    await flushUntil(() => document.body.querySelector('input[type="checkbox"][value="a"]') !== null);
    click(document.body.querySelector<HTMLInputElement>('input[type="checkbox"][value="a"]')!);
    setInputValue(document.body.querySelector<HTMLTextAreaElement>('[aria-label="Public key to deploy"]')!, "ssh-ed25519 AAAATEST operator");
    clickButton(document.body, "Deploy public key");
    await flushUntil(() => mocks.deploy.mock.calls.length === 1);
    const dialog = document.body.querySelector('[role="dialog"]')!;
    act(() => {
      dialog.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(mocks.cancel).toHaveBeenCalledWith("maintenance-batch");
  });

  it("shows a request that fails outright as a per-asset result instead of a panel error", async () => {
    mocks.testLogin.mockRejectedValue(new Error("ipc unavailable"));
    await mountPanel();
    click(loginTarget("a"));
    clickButton(mounted!.container, "Start connection test");
    await flushUntil(() => loginRow("a") !== null);
    expect(loginRow("a")?.textContent).toContain("Test error");
    expect(mounted!.container.querySelector('[role="alert"]')).toBeNull();
  });

  it("requires production confirmation before retrying deploy with bound hashes", async () => {
    const targetSetHash = "a".repeat(64);
    const commandHash = "b".repeat(64);
    mocks.deploy
      .mockRejectedValueOnce({
        code: "needs_confirm",
        message: "Batch runs in a production environment require explicit confirmation",
        detail: {
          kind: "exec_batch_production_confirmation",
          batchId: "maintenance-batch",
          targetSetHash,
          commandHash,
          requiredEnvironmentNames: ["production"],
          productionTargets: [{ sessionId: "s-a", sessionName: "session-a", environment: "production" }],
        },
      })
      .mockResolvedValueOnce(batch([
        execResult({ stdout: "NEXTERM_PUBLIC_KEY_BACKUP /home/a/.ssh/authorized_keys.bak\nNEXTERM_PUBLIC_KEY_ADDED\n" }),
      ]));
    await mountPanel();
    click(target("a"));
    setInputValue(inputByLabel("Public key to deploy"), "ssh-ed25519 AAAATEST production");
    clickButton(mounted!.container, "Deploy public key");
    await flushUntil(() => document.body.querySelector('[role="dialog"][aria-label="Confirm production environment Run"]') !== null);
    expect(mocks.deploy).toHaveBeenCalledTimes(1);

    const dialog = document.body.querySelector<HTMLElement>('[role="dialog"][aria-label="Confirm production environment Run"]');
    if (!dialog) throw new Error("production dialog not found");
    const environmentInput = dialog.querySelector<HTMLInputElement>('input[aria-label="Enter the environment name session-a"]');
    if (!environmentInput) throw new Error("typed environment input not found");
    setInputValue(environmentInput, "production");
    clickButton(dialog, "Confirm Run (1)");
    await flushUntil(() => mocks.deploy.mock.calls.length === 2
      && (mounted?.container.textContent.includes("a read-only backup of the original file was created") ?? false));
    expect(mocks.deploy.mock.calls[1][0].productionConfirmation).toEqual({
      confirmed: true,
      targetSetHash,
      commandHash,
      environmentNames: ["production"],
    });
  });
});
