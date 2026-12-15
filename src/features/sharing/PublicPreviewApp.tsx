import { useCallback, useEffect, useRef, useState } from "react";
import {
  PreviewConnection,
  type PreviewControl,
  type PreviewControlState,
  type PreviewFailure,
  type PreviewReady,
  type PreviewViewerEntry,
  snapshotEscape,
} from "./previewApi";
import { PublicShareTerminal, type PublicShareTerminalHandle } from "./PublicShareTerminal";
import { previewViewerName } from "./previewViewerName";
import { t } from "../../i18n";

// The display name a viewer chose, kept per browser so it is sent again on the next visit.
const VIEWER_NAME_KEY = "nexterm.preview.viewerName";
const VIEWER_NAME_MAX = 32;
// While the PTY follows this viewer's window, a window resize is sent once it held still this long.
const FIT_RESIZE_SETTLE_MS = 200;

function readStoredName(): string {
  try {
    return window.localStorage.getItem(VIEWER_NAME_KEY) ?? "";
  } catch {
    return "";
  }
}

function storeName(name: string): void {
  try {
    if (name) window.localStorage.setItem(VIEWER_NAME_KEY, name);
    else window.localStorage.removeItem(VIEWER_NAME_KEY);
  } catch {
  }
}

type PreviewPhase =
  | { kind: "connecting" }
  | { kind: "live"; ready: PreviewReady }
  | { kind: "error"; title: string; detail: string; retryable: boolean }
  | { kind: "ended" }
  | { kind: "disconnected" };

interface ErrorCopy {
  title: string;
  detail: string;
  retryable: boolean;
}

const CONNECT_FAILED_COPY: ErrorCopy = {
  title: t("Cannot connect to the preview terminal"),
  detail: t("The link may be invalid, expired, or revoked, or there may be a network problem. Check that the link is complete and try again."),
  retryable: true,
};

function errorCopy(failure: PreviewFailure): ErrorCopy {
  switch (failure.code) {
    case "expired":
      return { title: t("The preview link has expired"), detail: t("Ask the sharer to generate the link again before opening it."), retryable: false };
    case "revoked":
      return { title: t("The preview link was revoked"), detail: t("The sharer has stopped this share; ask them whether they will share it again."), retryable: false };
    case "not_found":
      return { title: t("The preview link is not valid"), detail: t("Check that the link is complete, or ask the sharer about the preview status."), retryable: false };
    case "ended":
      return { title: t("The preview has ended"), detail: t("The session was closed or exited by the sharer."), retryable: false };
    case "kicked":
      return { title: t("You were removed from the preview"), detail: t("The sharer disconnected your preview."), retryable: false };
    case "offline":
      return { title: t("Device temporarily unreachable"), detail: t("The device hosting this terminal can’t be reached right now. Please try again later."), retryable: true };
    default:
      return {
        title: failure.message || t("The preview is temporarily unavailable"),
        detail: t("Refresh the page and try again later."),
        retryable: false,
      };
  }
}

function formatExpiry(expiresAt: number): string | null {
  if (!Number.isFinite(expiresAt) || expiresAt <= 0) return null;
  const date = new Date(expiresAt);
  if (Number.isNaN(date.getTime())) return null;
  return t("Valid until {toLocaleString}", { toLocaleString: date.toLocaleString() });
}

// ViewerControl is who controls the terminal as this viewer sees it; revoked lasts until until (Unix ms). offline only
// ever comes as a reply and never becomes the shown state.
interface ViewerControl {
  state: Exclude<PreviewControlState, "offline">;
  holder?: PreviewViewerEntry;
  fit: boolean;
  until?: number;
}

const INITIAL_CONTROL: ViewerControl = { state: "owner", fit: false };

function holderName(control: ViewerControl): string {
  return control.holder ? previewViewerName(control.holder) : t("Another guest");
}

function controlBadge(writable: boolean, control: ViewerControl): { text: string; tone: string } {
  if (!writable) return { text: t("Read-only"), tone: "bg-sky-900/60 text-sky-300" };
  switch (control.state) {
    case "guest":
      return { text: t("You are in control"), tone: "bg-emerald-900/60 text-emerald-300" };
    case "busy":
      return { text: t("{name} in control", { name: holderName(control) }), tone: "bg-amber-900/60 text-amber-300" };
    case "revoked":
      return { text: t("The sharer took control back"), tone: "bg-amber-900/60 text-amber-300" };
    default:
      return { text: t("Sharer is in control"), tone: "bg-neutral-800 text-neutral-300" };
  }
}

// replyHint explains why the server refused an input frame.
function replyHint(control: PreviewControl): string | null {
  switch (control.state) {
    case "owner":
      return t("The sharer is typing; try again in a moment");
    case "busy":
      return control.holder
        ? t("{name} is controlling the terminal; you can take over once they stop typing", { name: previewViewerName(control.holder) })
        : t("Another guest is controlling the terminal; you can take over once they stop typing");
    case "revoked":
      return t("The sharer took control back; you can type again shortly");
    case "offline":
      return control.reason === "too_large" ? t("The input is too large and was not sent to the sharer") : t("The sharer's desktop cannot take input right now. Try again later");
    default:
      return null;
  }
}

export function PublicPreviewApp({ token }: { token: string }) {
  const [phase, setPhase] = useState<PreviewPhase>({ kind: "connecting" });
  const [attempt, setAttempt] = useState(0);
  const [copyHint, setCopyHint] = useState<string | null>(null);
  const [control, setControl] = useState<ViewerControl>(INITIAL_CONTROL);
  const [viewers, setViewers] = useState<PreviewViewerEntry[]>([]);
  const [viewerName, setViewerName] = useState(readStoredName);
  const [readOnlyHint, setReadOnlyHint] = useState<string | null>(null);
  const [inputHint, setInputHint] = useState<string | null>(null);
  const inputHintTimerRef = useRef<number | null>(null);
  // The viewer asked the PTY to follow its window; window resizes are then sent while it holds control.
  const wantFitRef = useRef(false);
  const fitTimerRef = useRef<number | null>(null);
  const terminalRef = useRef<PublicShareTerminalHandle | null>(null);
  const connectionRef = useRef<PreviewConnection | null>(null);
  const phaseRef = useRef<PreviewPhase>(phase);
  phaseRef.current = phase;
  const copyHintTimerRef = useRef<number | null>(null);
  const readOnlyHintedRef = useRef(false);
  const readOnlyHintTimerRef = useRef<number | null>(null);

  const showReadOnlyHint = useCallback((message: string) => {
    if (readOnlyHintedRef.current) return;
    readOnlyHintedRef.current = true;
    setReadOnlyHint(message || t("Input not accepted: you do not have control right now"));
    readOnlyHintTimerRef.current = window.setTimeout(() => {
      readOnlyHintTimerRef.current = null;
      setReadOnlyHint(null);
    }, 3000);
  }, []);

  const showInputHint = useCallback((message: string) => {
    setInputHint(message);
    if (inputHintTimerRef.current !== null) window.clearTimeout(inputHintTimerRef.current);
    inputHintTimerRef.current = window.setTimeout(() => {
      inputHintTimerRef.current = null;
      setInputHint(null);
    }, 3000);
  }, []);

  useEffect(() => {
    let ready = false;
    let disposed = false;
    wantFitRef.current = false;
    const connection = new PreviewConnection(token, {
      onReady: (info) => {
        ready = true;
        readOnlyHintedRef.current = false;
        setControl(INITIAL_CONTROL);
        setViewers([]);
        setPhase({ kind: "live", ready: info });
        if (info.cols > 0 && info.rows > 0) terminalRef.current?.setHostSize(info.cols, info.rows);
        const stored = readStoredName();
        if (stored) connection.setName(stored);
      },
      onSnapshot: (snapshot) => {
        terminalRef.current?.reset();
        // The snapshot was taken at the host's size: render that grid before writing it.
        if (snapshot.cols > 0 && snapshot.rows > 0) terminalRef.current?.setHostSize(snapshot.cols, snapshot.rows);
        terminalRef.current?.write(new TextEncoder().encode(snapshotEscape(snapshot)));
      },
      onOutput: (bytes) => terminalRef.current?.write(bytes),
      onResize: (size) => terminalRef.current?.setHostSize(size.cols, size.rows),
      onPresence: (list) => setViewers(list),
      onControl: (update) => {
        if (update.state === "guest") readOnlyHintedRef.current = false;
        if (update.reply) {
          const hint = replyHint(update);
          if (hint) showInputHint(hint);
        }
        // An undelivered input says nothing about who controls the terminal.
        if (update.state === "offline") return;
        const state = update.state;
        if (state !== "guest") wantFitRef.current = false;
        setControl((current) => {
          // A reply repeating the current state carries neither holder nor until: it keeps what the session pushed,
          // so a revoked state still ends when its cooldown runs out (the session does not announce that end).
          const same = update.reply === true && state === current.state;
          const until = update.until ?? (same ? current.until : undefined);
          return {
            state,
            holder: update.holder ?? (same ? current.holder : undefined),
            // A reply carries no fit; it keeps the state the session last pushed.
            fit: update.reply ? state === "guest" && current.fit : update.fit === true,
            ...(until !== undefined ? { until } : {}),
          };
        });
      },
      onError: (failure) => {
        if (failure.code === "read_only") {
          showReadOnlyHint(failure.message);
          return;
        }
        setPhase({ kind: "error", ...errorCopy(failure) });
      },
      onClose: (info) => {
        if (disposed) return;
        if (ready) {
          setPhase((current) => {
            if (current.kind === "error" || current.kind === "ended") return current;
            return info.wasClean && info.code === 1000 ? { kind: "ended" } : { kind: "disconnected" };
          });
        } else {
          setPhase((current) => (current.kind === "error" ? current : { kind: "error", ...CONNECT_FAILED_COPY }));
        }
      },
    });
    connectionRef.current = connection;
    return () => {
      disposed = true;
      connectionRef.current = null;
      connection.close();
    };
  }, [token, attempt, showReadOnlyHint, showInputHint]);

  useEffect(() => {
    return () => {
      if (copyHintTimerRef.current !== null) window.clearTimeout(copyHintTimerRef.current);
      if (readOnlyHintTimerRef.current !== null) window.clearTimeout(readOnlyHintTimerRef.current);
      if (inputHintTimerRef.current !== null) window.clearTimeout(inputHintTimerRef.current);
      if (fitTimerRef.current !== null) window.clearTimeout(fitTimerRef.current);
    };
  }, []);

  // A revoked state ends on its own when the cooldown runs out.
  const revokedUntil = control.state === "revoked" ? control.until : undefined;
  useEffect(() => {
    if (revokedUntil === undefined) return;
    const timer = window.setTimeout(
      () => setControl((current) => (current.state === "revoked" ? { state: "owner", fit: false } : current)),
      Math.max(0, revokedUntil - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [revokedUntil]);

  const sendFitMe = useCallback(() => {
    const grid = terminalRef.current?.localGrid();
    if (grid) connectionRef.current?.fitMe(grid.cols, grid.rows);
  }, []);

  // While the PTY follows this window, the window's new size follows each resize.
  useEffect(() => {
    if (!control.fit) return;
    const onResize = () => {
      if (!wantFitRef.current) return;
      if (fitTimerRef.current !== null) window.clearTimeout(fitTimerRef.current);
      fitTimerRef.current = window.setTimeout(() => {
        fitTimerRef.current = null;
        if (wantFitRef.current) sendFitMe();
      }, FIT_RESIZE_SETTLE_MS);
    };
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, [control.fit, sendFitMe]);

  const toggleFit = useCallback(() => {
    if (control.fit) {
      wantFitRef.current = false;
      connectionRef.current?.fitHost();
      return;
    }
    wantFitRef.current = true;
    sendFitMe();
  }, [control.fit, sendFitMe]);

  const commitName = useCallback((value: string) => {
    const name = value.trim().slice(0, VIEWER_NAME_MAX);
    setViewerName(name);
    storeName(name);
    connectionRef.current?.setName(name);
  }, []);

  // Input is gated purely by permission: when live and read_write, keys always go out via sendInput as binary frames,
  // arbitrated frame by frame by the server, with control frames refreshing badges and hints; keys under read permission
  // are dropped on the spot and never enter any send path.
  const handleInput = useCallback((data: string) => {
    const connection = connectionRef.current;
    const current = phaseRef.current;
    if (!connection) return;
    if (current.kind !== "live" || current.ready.permission !== "read_write") return;
    connection.sendInput(new TextEncoder().encode(data));
  }, []);

  const handleSelectionCopy = useCallback((text: string, error: unknown | null) => {
    if (copyHintTimerRef.current !== null) window.clearTimeout(copyHintTimerRef.current);
    setCopyHint(error ? t("Copy failed. Long-press or right-click to copy manually.") : t("Copied {length} characters", { length: text.length }));
    copyHintTimerRef.current = window.setTimeout(() => {
      copyHintTimerRef.current = null;
      setCopyHint(null);
    }, 1500);
  }, []);

  const handleTerminal = useCallback((handle: PublicShareTerminalHandle) => {
    terminalRef.current = handle;
  }, []);

  const retry = useCallback(() => {
    setPhase({ kind: "connecting" });
    setAttempt((value) => value + 1);
  }, []);

  const live = phase.kind === "live";
  const writable = live && phase.ready.permission === "read_write";
  const badge = live ? controlBadge(writable, control) : null;
  const expiry = live ? formatExpiry(phase.ready.expiresAt) : null;
  const selfId = live ? phase.ready.viewerId : "";
  const banner =
    writable && control.state === "busy"
      ? t("{name} is controlling the terminal; you can take over once they stop typing", { name: holderName(control) })
      : writable && control.state === "revoked"
        ? t("The sharer took control back; you can type again shortly")
        : null;
  const watchers = viewers.map((viewer) => (viewer.id === selfId ? t("{name} (you)", { name: previewViewerName(viewer) }) : previewViewerName(viewer)));

  return (
    <div className="flex h-dvh w-full flex-col overflow-hidden bg-[#101217] text-neutral-200">
      <header className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-neutral-800 px-3 py-2">
        <span className="text-sm font-medium text-neutral-100">{t("NexTerm preview")}</span>
        {badge && (
          <span className={`max-w-full truncate rounded-full px-2 py-0.5 text-xs ${badge.tone}`} data-preview-control={control.state}>
            {badge.text}
          </span>
        )}
        {!writable && live && control.state === "busy" && (
          <span className="max-w-full truncate text-xs text-neutral-400">{t("{name} in control", { name: holderName(control) })}</span>
        )}
        {writable && control.state === "guest" && (
          <button
            type="button"
            className="rounded-md border border-neutral-700 px-2 py-0.5 text-xs min-h-8 text-neutral-200 hover:bg-neutral-800"
            title={control.fit ? t("Return the terminal to the sharer's window size") : t("Size the terminal to your window; the sharer then sees it scaled")}
            data-preview-fit-toggle={control.fit ? "host" : "me"}
            onClick={toggleFit}
          >
            {control.fit ? t("Restore sharer's size") : t("Fit to my window")}
          </button>
        )}
        {expiry && <span className="text-xs text-neutral-500">{expiry}</span>}
        {live && (
          <div className="ml-auto flex min-w-0 flex-wrap items-center gap-2">
            {viewers.length > 0 && (
              <span className="truncate text-xs text-neutral-400" title={watchers.join("\n")} data-preview-presence="">
                {t("{count} watching", { count: viewers.length })}
              </span>
            )}
            <input
              type="text"
              className="w-28 min-w-0 rounded border border-neutral-700 bg-neutral-900 px-2 py-0.5 text-xs min-h-8 text-neutral-200 placeholder:text-neutral-600"
              aria-label={t("Your name")}
              placeholder={t("Your name")}
              maxLength={VIEWER_NAME_MAX}
              defaultValue={viewerName}
              key={viewerName}
              data-preview-name=""
              onBlur={(event) => {
                if (event.currentTarget.value.trim() !== viewerName) commitName(event.currentTarget.value);
              }}
              onKeyDown={(event) => {
                if (event.key === "Enter") event.currentTarget.blur();
              }}
            />
          </div>
        )}
      </header>
      {live && banner && (
        <div className="border-b border-amber-900/50 bg-amber-950/70 px-3 py-1.5 text-xs text-amber-200" data-preview-banner="">
          {banner}
        </div>
      )}
      <main className="relative min-h-0 flex-1">
        <PublicShareTerminal
          onInput={handleInput}
          onSelectionCopy={handleSelectionCopy}
          onHandle={handleTerminal}
          readOnly={!writable}
          followHost
        />
        {phase.kind !== "live" && (
          <div className="absolute inset-0 flex items-center justify-center bg-[#101217]/95 p-4">
            <div className="w-full max-w-sm text-center">
              {phase.kind === "connecting" && (
                <>
                  <p className="text-sm text-neutral-400">{t("Connecting to preview terminal…")}</p>
                  <p className="mt-2 text-xs text-neutral-600">{t("The first connection may take a few seconds")}</p>
                </>
              )}
              {phase.kind === "error" && (
                <>
                  <p className="text-base font-medium text-neutral-100">{phase.title}</p>
                  <p className="mt-2 text-sm text-neutral-400">{phase.detail}</p>
                  {phase.retryable && (
                    <button
                      type="button"
                      className="mt-4 rounded-md bg-indigo-600 px-4 py-2 text-sm min-h-10 text-white hover:bg-indigo-500"
                      onClick={retry}
                    >
                      {t("Reconnect")}
                    </button>
                  )}
                </>
              )}
              {phase.kind === "ended" && (
                <>
                  <p className="text-base font-medium text-neutral-100">{t("The preview has ended")}</p>
                  <p className="mt-2 text-sm text-neutral-400">{t("The session was closed or exited by the sharer. To keep watching, ask the sharer to start a new preview.")}</p>
                </>
              )}
              {phase.kind === "disconnected" && (
                <>
                  <p className="text-base font-medium text-neutral-100">{t("Disconnected")}</p>
                  <p className="mt-2 text-sm text-neutral-400">{t("Network fluctuation interrupted the connection. Try reconnecting.")}</p>
                  <button
                    type="button"
                    className="mt-4 rounded-md bg-indigo-600 px-4 py-2 text-sm min-h-10 text-white hover:bg-indigo-500"
                    onClick={retry}
                  >
                    {t("Reconnect")}
                  </button>
                </>
              )}
            </div>
          </div>
        )}
        {inputHint && !readOnlyHint && (
          <div className="pointer-events-none absolute bottom-10 left-1/2 max-w-[90%] -translate-x-1/2 rounded-full bg-amber-900/95 px-3 py-1 text-center text-xs text-amber-100 shadow-lg">
            {inputHint}
          </div>
        )}
        {readOnlyHint && (
          <div className="pointer-events-none absolute bottom-10 left-1/2 -translate-x-1/2 rounded-full bg-amber-900/95 px-3 py-1 text-xs text-amber-100 shadow-lg">
            {readOnlyHint}
          </div>
        )}
        {copyHint && (
          <div className="pointer-events-none absolute bottom-3 left-1/2 -translate-x-1/2 rounded-full bg-neutral-800/95 px-3 py-1 text-xs text-neutral-200 shadow-lg">
            {copyHint}
          </div>
        )}
      </main>
    </div>
  );
}
