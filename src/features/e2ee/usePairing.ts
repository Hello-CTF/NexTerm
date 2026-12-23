import { useCallback, useEffect, useRef, useState } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type { E2EEPairing, E2EEPairResult, E2EEProblem } from "../../ipc/generated/types";
import { usePolling } from "../../app/usePolling";
import { describeError } from "../../ui/errorText";

const POLL_MS = 2000;

/** The flow has ended; nothing moves it on any more. */
export function pairingOver(pairing: E2EEPairing | null): boolean {
  return pairing?.state === "done" || pairing?.state === "failed";
}

/** The approval may be on its way to the account, so ending the flow could not take it back. */
function decided(pairing: E2EEPairing): boolean {
  return pairing.state === "finishing" || pairingOver(pairing);
}

export interface PairingFlow {
  pairing: E2EEPairing | null;
  /** Only the answer that started the flow has it. A flow that was open before has none and cannot show its QR code. */
  qrText: string;
  /** performance.now() at which the current request ends. */
  until: number;
  problem: E2EEProblem | null;
  error: string | null;
  busy: boolean;
  run: (action: () => Promise<E2EEPairResult>) => Promise<E2EEPairResult | null>;
}

/**
 * The approval that is open on this device. The backend holds it; this hook starts nothing by itself and only asks how
 * it goes on, and only while the page is visible. Codes and the QR text live in this state alone and go with it.
 */
export function usePairing(): PairingFlow {
  const [pairing, setPairing] = useState<E2EEPairing | null>(null);
  const [qrText, setQrText] = useState("");
  const [until, setUntil] = useState(0);
  const [stepProblem, setStepProblem] = useState<E2EEProblem | null>(null);
  const [pollProblem, setPollProblem] = useState<E2EEProblem | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const live = useRef(true);
  const latest = useRef<E2EEPairing | null>(null);
  const running = useRef(false);
  // Rises with every action, so that the answer of a poll sent before it is not shown after it.
  const actions = useRef(0);

  const show = useCallback((result: E2EEPairResult, polled: boolean) => {
    const before = latest.current;
    const next = result.pairing;
    // Another step was still running: nothing was done, and the approval is as open as before.
    if (before && !next && result.problem?.reason === "syncing") {
      setStepProblem(result.problem);
      setError(null);
      return;
    }
    // Another window opened its own approval. Nothing here may act on it, and it is not cancelled with this window.
    if ((polled || result.problem) && before && next && next.id !== before.id) {
      latest.current = null;
      setPairing(null);
      setQrText("");
      setStepProblem(null);
      setPollProblem({ reason: "busy", message: "" });
      return;
    }
    latest.current = next;
    setPairing(next);
    if (next) setUntil(performance.now() + next.expiresInMs);
    if (result.qrText) setQrText(result.qrText);
    else if (next?.id !== before?.id || pairingOver(next)) setQrText("");
    if (!polled) {
      setStepProblem(result.problem ?? null);
      setPollProblem(null);
    } else {
      if (next?.state !== before?.state || next?.id !== before?.id) setStepProblem(null);
      // The backend dropped the flow without a word.
      setPollProblem(result.problem ?? (before && !next ? { reason: "no_request", message: "" } : null));
    }
    setError(null);
  }, []);

  const run = useCallback(async (action: () => Promise<E2EEPairResult>) => {
    if (running.current) return null;
    running.current = true;
    actions.current += 1;
    setBusy(true);
    try {
      const result = await action();
      if (!live.current) {
        // The window was closed meanwhile: nobody would see the flow any more.
        if (result.pairing && !decided(result.pairing)) void e2eeApi.pairCancel(result.pairing.id).catch(() => undefined);
        return null;
      }
      show(result, false);
      return result;
    } catch (cause) {
      if (live.current) setError(describeError(cause));
      return null;
    } finally {
      running.current = false;
      if (live.current) setBusy(false);
    }
  }, [show]);

  usePolling(async () => {
    if (running.current) return;
    const sent = actions.current;
    try {
      const result = await e2eeApi.pairPoll();
      if (live.current && sent === actions.current) show(result, true);
    } catch (cause) {
      if (live.current && sent === actions.current) setError(describeError(cause));
    }
  }, { intervalMs: POLL_MS, immediate: false, enabled: pairing !== null && !pairingOver(pairing) });

  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
      const open = latest.current;
      // Leaving the page gives up. A decided approval goes on, and the card offers to finish it.
      if (open && !decided(open) && !running.current) void e2eeApi.pairCancel(open.id).catch(() => undefined);
      latest.current = null;
    };
  }, []);

  return { pairing, qrText, until, problem: stepProblem ?? pollProblem, error, busy, run };
}
