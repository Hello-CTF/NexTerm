import { useSyncExternalStore } from "react";
import { execBatchApi, type ExecBatch } from "../../ipc/execBatchApi";
import { getProductionChallenge, type ExecBatchProductionChallenge } from "../production/productionChallenge";
import { describeError } from "../../ui/errorText";
import { maintenanceApi, type DeployPublicKeyRequest } from "./maintenanceApi";
import type { LoginResult, MaintenanceResult } from "./BulkMaintenancePanel";

// Public-key deployment and login tests are owned by this module, not by BulkMaintenancePanel. The panel sits
// under views that unmount for unrelated reasons (the left dock swaps when a connection completes, narrow
// screens collapse it), so unmounting detaches from a run instead of canceling it. A remounted panel
// re-attaches to the in-flight run. A login test stops only through cancelBulkLogin (an explicit action).

export interface BulkMaintenanceRunState {
  busy: "deploy" | "login" | null;
  error: string | null;
  deployResults: MaintenanceResult[];
  loginResults: LoginResult[];
  loginProgress: { done: number; total: number } | null;
  production: { request: DeployPublicKeyRequest; challenge: ExecBatchProductionChallenge } | null;
}

const IDLE: BulkMaintenanceRunState = {
  busy: null, error: null, deployResults: [], loginResults: [], loginProgress: null, production: null,
};

const LOGIN_CONCURRENCY = 8;

let state: BulkMaintenanceRunState = IDLE;
const listeners = new Set<() => void>();

type LoginRun = { canceled: boolean; settled: Set<string>; inFlight: Set<string>; pending: string[]; canceledResult: LoginRunOptions["canceledResult"] };

let loginRun: LoginRun | null = null;
let activeDeploy: string | null = null;

function patch(next: Partial<BulkMaintenanceRunState>) {
  state = { ...state, ...next };
  for (const listener of [...listeners]) listener();
}

export function getBulkMaintenanceRun(): BulkMaintenanceRunState {
  return state;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useBulkMaintenanceRun(): BulkMaintenanceRunState {
  return useSyncExternalStore(subscribe, getBulkMaintenanceRun, getBulkMaintenanceRun);
}

export function clearBulkRunError() {
  if (state.error !== null) patch({ error: null });
}

export function clearBulkProduction() {
  if (state.production !== null) patch({ production: null });
}

export function setBulkDeployResults(deployResults: MaintenanceResult[]) {
  patch({ deployResults });
}

// Called when the panel unmounts: finished state is dropped so the next open starts clean, a live run is kept.
export function releaseBulkMaintenanceView() {
  if (state.busy === null) {
    state = IDLE;
    for (const listener of [...listeners]) listener();
  }
}

export interface DeployRunOptions {
  request: DeployPublicKeyRequest;
  offline: MaintenanceResult[];
  toResults: (batch: ExecBatch) => MaintenanceResult[];
  failureResults: (message: string) => MaintenanceResult[];
}

export async function runBulkDeploy(options: DeployRunOptions): Promise<void> {
  const { request } = options;
  if (activeDeploy) return;
  activeDeploy = request.batchId;
  patch({ busy: "deploy", error: null, deployResults: [], production: null });
  try {
    const batch = await maintenanceApi.deployPublicKey(request);
    if (activeDeploy !== request.batchId) return;
    patch({ deployResults: [...options.offline, ...options.toResults(batch)] });
  } catch (cause) {
    if (activeDeploy !== request.batchId) return;
    const challenge = getProductionChallenge(cause, "exec_batch_production_confirmation");
    if (challenge?.batchId === request.batchId) {
      const unconfirmed = { ...request };
      delete unconfirmed.productionConfirmation;
      patch({ production: { request: unconfirmed, challenge } });
    } else {
      const message = describeError(cause);
      patch({ error: message, deployResults: options.failureResults(message) });
    }
  } finally {
    if (activeDeploy === request.batchId) {
      activeDeploy = null;
      patch({ busy: null });
    }
  }
}

export interface LoginRunOptions {
  ids: string[];
  merge: boolean;
  // Probes one asset; must resolve to a result and never reject.
  probe: (id: string) => Promise<LoginResult>;
  canceledResult: (id: string, inFlight: boolean) => LoginResult;
}

export async function runBulkLogin(options: LoginRunOptions): Promise<void> {
  const { ids, merge, probe } = options;
  if (state.busy || ids.length === 0) return;
  const run: LoginRun = { canceled: false, settled: new Set(), inFlight: new Set(), pending: ids, canceledResult: options.canceledResult };
  loginRun = run;
  const order = new Map(ids.map((id, index) => [id, index]));
  const settle = (fresh: LoginResult) => {
    run.settled.add(fresh.assetId);
    const current = state.loginResults;
    const exists = current.some((result) => result.assetId === fresh.assetId);
    const next = exists
      ? current.map((result) => (result.assetId === fresh.assetId ? fresh : result))
      : [...current, fresh];
    patch({
      loginResults: merge ? next : next.sort((x, y) => (order.get(x.assetId) ?? 0) - (order.get(y.assetId) ?? 0)),
      loginProgress: { done: run.settled.size, total: ids.length },
    });
  };
  patch({
    error: null,
    busy: "login",
    loginResults: merge ? state.loginResults : [],
    loginProgress: { done: 0, total: ids.length },
  });
  let cursor = 0;
  const worker = async () => {
    while (!run.canceled && cursor < ids.length) {
      const id = ids[cursor++];
      run.inFlight.add(id);
      try {
        const result = await probe(id);
        if (run.canceled) return;
        settle(result);
      } finally {
        run.inFlight.delete(id);
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(LOGIN_CONCURRENCY, ids.length) }, worker));
  if (loginRun === run && !run.canceled) {
    loginRun = null;
    patch({ busy: null, loginProgress: null });
  }
}

// Cancel stops queueing and releases the UI at once. Requests already sent cannot be
// interrupted (each is bounded by the probe timeout), so their late results are dropped.
export function cancelBulkLogin() {
  const run = loginRun;
  if (!run || run.canceled) return;
  run.canceled = true;
  loginRun = null;
  const current = state.loginResults;
  const have = new Set(current.map((result) => result.assetId));
  const added = run.pending
    .filter((id) => !run.settled.has(id))
    .filter((id) => !have.has(id) || current.find((result) => result.assetId === id)?.tone === "canceled")
    .map((id) => run.canceledResult(id, run.inFlight.has(id)));
  const replaced = new Set(added.map((result) => result.assetId));
  patch({
    loginResults: [...current.filter((result) => !replaced.has(result.assetId)), ...added],
    busy: null,
    loginProgress: null,
  });
}

// Stops everything this store runs and returns to idle. Explicit close, account switch and logout use it;
// plain unmounting only releases.
export function discardBulkMaintenanceRun() {
  cancelBulkLogin();
  const deploy = activeDeploy;
  activeDeploy = null;
  if (deploy) void Promise.resolve(execBatchApi.cancel(deploy)).catch(() => undefined);
  state = IDLE;
  for (const listener of [...listeners]) listener();
}

export function resetBulkMaintenanceRunForTests() {
  if (loginRun) loginRun.canceled = true;
  loginRun = null;
  activeDeploy = null;
  state = IDLE;
}
