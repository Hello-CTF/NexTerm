import { useCallback, useEffect, useRef, useState } from "react";
import {
  createHostShareConnection,
  type HostShareConnection,
  type HostShareFailure,
  type HostShareReady,
} from "../../ipc/hostShareApi";
import { describeError } from "../../ui/errorText";
import { PublicShareTerminal, type PublicShareTerminalHandle } from "./PublicShareTerminal";
import { t, translateMessage } from "../../i18n";

type HostSharePhase =
  | { kind: "connecting" }
  | { kind: "live"; ready: HostShareReady }
  | { kind: "error"; title: string; detail: string; retryable: boolean }
  | { kind: "ended" }
  | { kind: "disconnected" };

interface ErrorCopy {
  title: string;
  detail: string;
  retryable: boolean;
}

const CONNECT_FAILED: ErrorCopy = {
  title: t("Cannot connect to the shared terminal"),
  detail: t("The share may have expired or been revoked, or the device may be offline or the sign-in may have expired. Try again later."),
  retryable: true,
};

function errorCopy(failure: HostShareFailure): ErrorCopy {
  switch (failure.code) {
    case "expired":
      return { title: t("Host sharing has expired"), detail: t("Ask the sharer to start sharing again."), retryable: false };
    case "forbidden":
    case "not_found":
      return { title: t("Host sharing is unavailable"), detail: (failure.message ? translateMessage(failure.message) : "") || t("The share was revoked, or the current account has no access."), retryable: false };
    case "disconnected":
      return { title: t("The shared terminal connection was lost"), detail: (failure.message ? translateMessage(failure.message) : "") || t("The device may be offline. Restore the connection and try again."), retryable: true };
    case "read_only":
      return { title: t("This share is read-only"), detail: (failure.message ? translateMessage(failure.message) : "") || t("Input is disabled. You can only view the output."), retryable: false };
    default:
      return { title: t("The shared terminal is temporarily unavailable"), detail: (failure.message ? translateMessage(failure.message) : "") || t("Try again later."), retryable: false };
  }
}

export interface HostShareTerminalAppProps {
  deviceId: string;
  deviceName: string;
  ownerUsername: string;
  onClose: () => void;
}

export function HostShareTerminalApp({ deviceId, deviceName, ownerUsername, onClose }: HostShareTerminalAppProps) {
  const [phase, setPhase] = useState<HostSharePhase>({ kind: "connecting" });
  const [attempt, setAttempt] = useState(0);
  const phaseRef = useRef<HostSharePhase>(phase);
  phaseRef.current = phase;
  const terminalRef = useRef<PublicShareTerminalHandle | null>(null);
  const connectionRef = useRef<HostShareConnection | null>(null);

  useEffect(() => {
    let disposed = false;
    let ready = false;
    try {
      const connection = createHostShareConnection(deviceId, {
        onReady: (info) => {
          if (disposed) return;
          ready = true;
          setPhase({ kind: "live", ready: info });
        },
        onOutput: (bytes) => {
          if (!disposed) terminalRef.current?.write(bytes);
        },
        onError: (failure) => {
          if (!disposed) setPhase({ kind: "error", ...errorCopy(failure) });
        },
        onClose: (info) => {
          if (disposed) return;
          if (ready) {
            setPhase((current) => {
              if (current.kind === "error" || current.kind === "ended") return current;
              return info.wasClean && info.code === 1000 ? { kind: "ended" } : { kind: "disconnected" };
            });
          } else {
            setPhase((current) => current.kind === "error" ? current : { kind: "error", ...CONNECT_FAILED });
          }
        },
      });
      connectionRef.current = connection;
    } catch (error) {
      setPhase({
        kind: "error",
        title: t("Cannot connect to the shared terminal"),
        detail: describeError(error),
        retryable: true,
      });
    }
    return () => {
      disposed = true;
      connectionRef.current?.close();
      connectionRef.current = null;
    };
  }, [deviceId, attempt]);

  const handleInput = useCallback((data: string) => {
    const current = phaseRef.current;
    if (current.kind !== "live" || current.ready.permission !== "read_write") return;
    connectionRef.current?.sendInput(data);
  }, []);

  const handleTerminal = useCallback((handle: PublicShareTerminalHandle) => {
    terminalRef.current = handle;
  }, []);

  const retry = useCallback(() => {
    terminalRef.current?.reset();
    setPhase({ kind: "connecting" });
    setAttempt((value) => value + 1);
  }, []);

  const writable = phase.kind === "live" && phase.ready.permission === "read_write";

  return (
    <div className="nx-fullscreen-safe-bottom fixed inset-0 z-50 flex flex-col bg-[#101217] text-neutral-200" role="dialog" aria-modal="true" aria-label={t("Host sharing")}>
      <header className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-neutral-800 px-3 py-2">
        <span className="min-w-0 truncate text-sm font-medium text-neutral-100">{t("Host sharing · {deviceName}", { deviceName })}</span>
        <span className="nx-hint text-xs">{t("From {ownerUsername}", { ownerUsername })}</span>
        {phase.kind === "live" && (
          <span className={`nx-badge shrink-0 ${writable ? "nx-badge-green" : ""}`}>{writable ? t("Read and write") : t("Read-only")}</span>
        )}
        <div className="nx-spacer" />
        <button type="button" className="nx-btn nx-btn-outline nx-btn-sm shrink-0" onClick={onClose}>{t("Close")}</button>
      </header>
      <main className="relative min-h-0 flex-1">
        <PublicShareTerminal onInput={handleInput} onHandle={handleTerminal} readOnly={!writable} />
        {phase.kind !== "live" && (
          <div className="absolute inset-0 flex items-center justify-center bg-[#101217]/95 p-4">
            <div className="w-full max-w-sm text-center">
              {phase.kind === "connecting" && <p className="text-sm text-neutral-400">{t("Connecting to shared terminal…")}</p>}
              {phase.kind === "error" && (
                <>
                  <p className="text-base font-medium text-neutral-100">{phase.title}</p>
                  <p className="mt-2 text-sm text-neutral-400">{phase.detail}</p>
                  {phase.retryable && <button type="button" className="nx-btn nx-btn-primary mt-4" onClick={retry}>{t("Reconnect")}</button>}
                </>
              )}
              {phase.kind === "ended" && (
                <>
                  <p className="text-base font-medium text-neutral-100">{t("The shared terminal has ended")}</p>
                  <p className="mt-2 text-sm text-neutral-400">{t("The terminal is closed. You can reopen it when you need it again.")}</p>
                </>
              )}
              {phase.kind === "disconnected" && (
                <>
                  <p className="text-base font-medium text-neutral-100">{t("Disconnected")}</p>
                  <p className="mt-2 text-sm text-neutral-400">{t("The connection was interrupted by network fluctuation, the device going offline, or a change in account status.")}</p>
                  <button type="button" className="nx-btn nx-btn-primary mt-4" onClick={retry}>{t("Reconnect")}</button>
                </>
              )}
            </div>
          </div>
        )}
      </main>
    </div>
  );
}
