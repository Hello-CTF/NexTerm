import { useCallback, useEffect, useRef, useSyncExternalStore } from "react";
import {
  cancelOperation,
  clearOperationProduction,
  consumeOperationCompletion,
  executeOperation,
  getOperationSlot,
  subscribeOperation,
  type OperationRequest,
} from "./execOperationStore";

export type { OperationRequest } from "./execOperationStore";

// `scope` identifies the operation across remounts of the view; two live views must not share one.
export function useExecOperation<Request extends OperationRequest, Result>(
  executor: (request: Request) => Promise<Result>,
  scope: string,
  onComplete?: (request: Request, result: Result) => void,
) {
  // A stable subscribe: resubscribing on every render would drop an idle slot between renders.
  const subscribe = useCallback((listener: () => void) => subscribeOperation(scope, listener), [scope]);
  const slot = useSyncExternalStore(subscribe, () => getOperationSlot<Request, Result>(scope));
  const onCompleteRef = useRef(onComplete);
  onCompleteRef.current = onComplete;

  const { completion } = slot;
  useEffect(() => {
    if (!completion) return;
    onCompleteRef.current?.(completion.request, completion.result);
    consumeOperationCompletion(scope);
  }, [completion, scope]);

  const execute = (request: Request, summary: string) => executeOperation(scope, executor, request, summary);

  const confirmProduction = (environmentNames?: string[]) => {
    const pending = slot.production;
    if (!pending || slot.runningId) return;
    void executeOperation(
      scope,
      executor,
      {
        ...pending.request,
        productionConfirmation: {
          confirmed: true,
          targetSetHash: pending.challenge.targetSetHash,
          commandHash: pending.challenge.commandHash,
          ...(environmentNames ? { environmentNames } : {}),
        },
      },
      pending.summary,
    );
  };

  return {
    result: slot.result,
    error: slot.error,
    cancelError: slot.cancelError,
    running: slot.runningId !== null,
    runningId: slot.runningId,
    canceling: slot.canceling,
    production: slot.production,
    execute,
    confirmProduction,
    clearProduction: () => clearOperationProduction(scope),
    cancel: () => cancelOperation(scope),
  };
}
