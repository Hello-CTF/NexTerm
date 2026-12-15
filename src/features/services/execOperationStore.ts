import { execBatchApi, type ProductionConfirmation } from "../../ipc/execBatchApi";
import { getProductionChallenge, type ExecBatchProductionChallenge } from "../production/productionChallenge";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";

// Batch operations (services, process finder) are owned by this module rather than by the view that started
// them, so unmounting the view (view switch, dock collapse) detaches from the run instead of canceling it.
// A remounted view re-attaches by scope. Only an explicit cancel stops the batch.

export interface OperationRequest {
  batchId: string;
  productionConfirmation?: ProductionConfirmation | null;
}

export interface OperationSlot<Request extends OperationRequest = OperationRequest, Result = unknown> {
  result: Result | null;
  error: string | null;
  cancelError: string | null;
  runningId: string | null;
  canceling: boolean;
  production: { request: Request; challenge: ExecBatchProductionChallenge; summary: string } | null;
  // Last successful run that the mounted view has not consumed yet.
  completion: { request: Request; result: Result } | null;
}

const EMPTY: OperationSlot = {
  result: null, error: null, cancelError: null, runningId: null, canceling: false, production: null, completion: null,
};

const slots = new Map<string, OperationSlot>();
const listeners = new Map<string, Set<() => void>>();

export function getOperationSlot<Request extends OperationRequest, Result>(scope: string): OperationSlot<Request, Result> {
  return (slots.get(scope) ?? EMPTY) as unknown as OperationSlot<Request, Result>;
}

function patch(scope: string, next: Partial<OperationSlot>) {
  slots.set(scope, { ...getOperationSlot(scope), ...next });
  for (const listener of [...(listeners.get(scope) ?? [])]) listener();
}

export function subscribeOperation(scope: string, listener: () => void): () => void {
  let set = listeners.get(scope);
  if (!set) listeners.set(scope, (set = new Set()));
  const mine = set;
  mine.add(listener);
  return () => {
    mine.delete(listener);
    if (mine.size > 0) return;
    listeners.delete(scope);
    // Nobody is watching and nothing is in flight: drop the finished state so a later open starts clean.
    if (getOperationSlot(scope).runningId === null) slots.delete(scope);
  };
}

export async function executeOperation<Request extends OperationRequest, Result>(
  scope: string,
  executor: (request: Request) => Promise<Result>,
  request: Request,
  summary: string,
): Promise<void> {
  if (getOperationSlot(scope).runningId) return;
  patch(scope, {
    runningId: request.batchId, canceling: false, result: null, error: null, cancelError: null, production: null, completion: null,
  });
  const current = () => getOperationSlot(scope).runningId === request.batchId;
  try {
    const result = await executor(request);
    if (current()) patch(scope, { result, completion: { request, result } });
  } catch (cause) {
    if (!current()) return;
    const challenge = getProductionChallenge(cause, "exec_batch_production_confirmation");
    if (challenge?.batchId === request.batchId) {
      const unconfirmed = { ...request };
      delete unconfirmed.productionConfirmation;
      patch(scope, { production: { request: unconfirmed, challenge, summary } });
    } else {
      patch(scope, { error: describeError(cause) });
    }
  } finally {
    if (current()) patch(scope, { runningId: null, canceling: false });
  }
}

export async function cancelOperation(scope: string): Promise<void> {
  const slot = getOperationSlot(scope);
  const active = slot.runningId;
  if (!active || slot.canceling) return;
  patch(scope, { canceling: true, cancelError: null });
  try {
    await execBatchApi.cancel(active);
  } catch (cause) {
    if (getOperationSlot(scope).runningId === active) {
      patch(scope, { cancelError: t("Cancel failed: {value}", { value: describeError(cause) }) });
    }
  } finally {
    if (getOperationSlot(scope).runningId === active) patch(scope, { canceling: false });
  }
}

export function clearOperationProduction(scope: string) {
  if (getOperationSlot(scope).production) patch(scope, { production: null });
}

export function consumeOperationCompletion(scope: string) {
  if (getOperationSlot(scope).completion) patch(scope, { completion: null });
}

// Account switch or logout: cancel what is running and drop every slot so nothing reaches the next account.
export function resetOperationStore() {
  const running = [...slots.values()].map((slot) => slot.runningId).filter((id): id is string => id !== null);
  const watching = [...listeners.values()].flatMap((set) => [...set]);
  slots.clear();
  for (const id of running) void Promise.resolve(execBatchApi.cancel(id)).catch(() => undefined);
  for (const listener of watching) listener();
}

export function resetOperationStoreForTests() {
  slots.clear();
  listeners.clear();
}
