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
  title: t("无法连接预览终端"),
  detail: t("链接可能无效、已过期或已撤销，也可能是网络异常。请核对链接是否完整后重试。"),
  retryable: true,
};

function errorCopy(failure: PreviewFailure): ErrorCopy {
  switch (failure.code) {
    case "expired":
      return { title: t("预览链接已过期"), detail: t("请让分享者重新生成链接后再打开。"), retryable: false };
    case "revoked":
      return { title: t("预览链接已撤销"), detail: t("分享者已停止本次分享，可向其确认是否重新分享。"), retryable: false };
    case "not_found":
      return { title: t("预览链接无效"), detail: t("请核对链接是否完整，或向分享者确认预览状态。"), retryable: false };
    case "ended":
      return { title: t("预览已结束"), detail: t("会话已被分享者关闭或退出。"), retryable: false };
    case "kicked":
      return { title: t("你已被移出预览"), detail: t("分享者断开了你的预览连接。"), retryable: false };
    case "offline":
      return { title: t("设备暂时不可达"), detail: t("托管该终端的设备当前无法连接，请稍后重试。"), retryable: true };
    default:
      return {
        title: failure.message || t("预览暂时不可用"),
        detail: t("请稍后刷新页面重试。"),
        retryable: false,
      };
  }
}

function formatExpiry(expiresAt: number): string | null {
  if (!Number.isFinite(expiresAt) || expiresAt <= 0) return null;
  const date = new Date(expiresAt);
  if (Number.isNaN(date.getTime())) return null;
  return t("有效期至 {toLocaleString}", { toLocaleString: date.toLocaleString() });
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
  return control.holder ? previewViewerName(control.holder) : t("另一位访客");
}

function controlBadge(writable: boolean, control: ViewerControl): { text: string; tone: string } {
  if (!writable) return { text: t("只读"), tone: "bg-sky-900/60 text-sky-300" };
  switch (control.state) {
    case "guest":
      return { text: t("你正在控制"), tone: "bg-emerald-900/60 text-emerald-300" };
    case "busy":
      return { text: t("{name} 控制中", { name: holderName(control) }), tone: "bg-amber-900/60 text-amber-300" };
    case "revoked":
      return { text: t("分享者已收回控制"), tone: "bg-amber-900/60 text-amber-300" };
    default:
      return { text: t("分享者控制中"), tone: "bg-neutral-800 text-neutral-300" };
  }
}

// replyHint explains why the server refused an input frame.
function replyHint(control: PreviewControl): string | null {
  switch (control.state) {
    case "owner":
      return t("分享者正在输入，请稍后再试");
    case "busy":
      return control.holder
        ? t("{name} 正在控制终端，对方停止输入后可接手", { name: previewViewerName(control.holder) })
        : t("另一位访客正在控制终端，对方停止输入后可接手");
    case "revoked":
      return t("分享者已收回控制，稍后可再次输入");
    case "offline":
      return control.reason === "too_large" ? t("输入过大，未发送给分享者") : t("分享者的桌面暂时无法接收输入，请稍后再试");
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
    setReadOnlyHint(message || t("输入未被接受：当前没有控制权"));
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
    setCopyHint(error ? t("复制失败，请长按或右键手动复制") : t("已复制 {length} 个字符", { length: text.length }));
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
      ? t("{name} 正在控制终端，对方停止输入后可接手", { name: holderName(control) })
      : writable && control.state === "revoked"
        ? t("分享者已收回控制，稍后可再次输入")
        : null;
  const watchers = viewers.map((viewer) => (viewer.id === selfId ? t("{name}（你）", { name: previewViewerName(viewer) }) : previewViewerName(viewer)));

  return (
    <div className="flex h-dvh w-full flex-col overflow-hidden bg-[#101217] text-neutral-200">
      <header className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-neutral-800 px-3 py-2">
        <span className="text-sm font-medium text-neutral-100">{t("NexTerm 预览")}</span>
        {badge && (
          <span className={`max-w-full truncate rounded-full px-2 py-0.5 text-xs ${badge.tone}`} data-preview-control={control.state}>
            {badge.text}
          </span>
        )}
        {!writable && live && control.state === "busy" && (
          <span className="max-w-full truncate text-xs text-neutral-400">{t("{name} 控制中", { name: holderName(control) })}</span>
        )}
        {writable && control.state === "guest" && (
          <button
            type="button"
            className="rounded-md border border-neutral-700 px-2 py-0.5 text-xs min-h-8 text-neutral-200 hover:bg-neutral-800"
            title={control.fit ? t("让终端恢复分享者的窗口大小") : t("让终端改用你的窗口大小，分享者随后按比例显示")}
            data-preview-fit-toggle={control.fit ? "host" : "me"}
            onClick={toggleFit}
          >
            {control.fit ? t("恢复分享者大小") : t("按我的窗口大小")}
          </button>
        )}
        {expiry && <span className="text-xs text-neutral-500">{expiry}</span>}
        {live && (
          <div className="ml-auto flex min-w-0 flex-wrap items-center gap-2">
            {viewers.length > 0 && (
              <span className="truncate text-xs text-neutral-400" title={watchers.join("\n")} data-preview-presence="">
                {t("{count} 人在看", { count: viewers.length })}
              </span>
            )}
            <input
              type="text"
              className="w-28 min-w-0 rounded border border-neutral-700 bg-neutral-900 px-2 py-0.5 text-xs min-h-8 text-neutral-200 placeholder:text-neutral-600"
              aria-label={t("你的名字")}
              placeholder={t("你的名字")}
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
                  <p className="text-sm text-neutral-400">{t("正在连接预览终端…")}</p>
                  <p className="mt-2 text-xs text-neutral-600">{t("首次连接可能需要几秒")}</p>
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
                      {t("重新连接")}
                    </button>
                  )}
                </>
              )}
              {phase.kind === "ended" && (
                <>
                  <p className="text-base font-medium text-neutral-100">{t("预览已结束")}</p>
                  <p className="mt-2 text-sm text-neutral-400">{t("会话已被分享者关闭或退出。如需继续查看，请让分享者重新发起预览。")}</p>
                </>
              )}
              {phase.kind === "disconnected" && (
                <>
                  <p className="text-base font-medium text-neutral-100">{t("连接已断开")}</p>
                  <p className="mt-2 text-sm text-neutral-400">{t("网络波动导致连接中断，可尝试重新连接。")}</p>
                  <button
                    type="button"
                    className="mt-4 rounded-md bg-indigo-600 px-4 py-2 text-sm min-h-10 text-white hover:bg-indigo-500"
                    onClick={retry}
                  >
                    {t("重新连接")}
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
