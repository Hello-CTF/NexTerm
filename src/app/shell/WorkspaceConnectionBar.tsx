import { useEffect, useState, type ReactNode } from "react";
import {
  confirmSuspectReconnect,
  isConnectionLostTab,
  isSessionSuspect,
  reconnectWorkspaceConnection,
  useSessionById,
  useUi,
  workspaceConnectionState,
  type AppTab,
  type Workspace,
} from "../store";
import { sessionApi } from "../../ipc/commands";
import { reattachLostTabs } from "../../features/terminal/backgroundSessionsAccess";
import { IconInfo, IconLayers, IconRefresh } from "../../ui/icons";
import { describeError } from "../../ui/errorText";
import { reconnectDialing, reconnectingText, RETRY_DIALING_LABEL, RETRY_NOW_LABEL } from "./reconnectText";
import { t } from "../../i18n";

// The bar stays one row on every width: the message takes the room its actions leave and clamps to two lines (the
// full text stays in its title and in the status text), and the action labels give way to their icons on a narrow
// bar (.nx-conn-bar in shell.css). Only a second action that cannot fit, or opened details, add a row.
const BAR_CLASS =
  "nx-conn-bar flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-b border-[var(--nx-border)] bg-[color-mix(in_srgb,var(--nx-bg-raised)_55%,var(--nx-bg-pane))] py-1 pr-1 pl-2.5 text-xs text-[var(--nx-fg)] pointer-coarse:min-h-[30px] pointer-coarse:py-0";
const ACTION_CLASS = "nx-btn nx-btn-sm max-w-full shrink-0 pointer-coarse:min-h-11 pointer-coarse:min-w-11 pointer-coarse:justify-center pointer-coarse:px-4";

// A tap on a clamped message shows it whole: touch screens have no hover for its title.
function BarText({ text }: { text: string }) {
  const [whole, setWhole] = useState(false);
  return (
    <span
      className={`nx-conn-text min-w-[min(8rem,40%)] flex-1${whole ? " is-whole" : ""}`}
      title={text}
      onClick={() => setWhole((value) => !value)}
    >
      {text}
    </span>
  );
}

// ActionLabel is the button text a narrow bar hides; the button keeps it as its accessible name.
function ActionLabel({ children }: { children: ReactNode }) {
  return <span className="nx-conn-label">{children}</span>;
}

// WorkspaceConnectionBar is the workspace-level connection notice: it follows the host session of the active
// workspace whatever tab is open, and is the only reconnect surface for the host. While the host is not connected
// it always shows, whatever the active tab is: terminal panes only say they wait for the host and never offer a
// reconnect of their own.
export function WorkspaceConnectionBar({
  ws,
  activeTab,
}: {
  ws: Workspace | null | undefined;
  activeTab: AppTab | null;
}) {
  const session = useSessionById(ws?.sessionId);
  const state = useUi((s) => workspaceConnectionState(ws, s.sessions));
  const [now, setNow] = useState(() => Date.now());
  const [busy, setBusy] = useState(false);
  const [detailsOpen, setDetailsOpen] = useState(false);
  // retryKey is the status the user pressed "retry now" on; a newer status (the attempt failed or succeeded) ends it.
  const [retryKey, setRetryKey] = useState<string | null>(null);
  const reconnecting = state === "reconnecting";
  const statusKey = `${session?.status}|${session?.attempt ?? 0}|${String(session?.nextRetryAt ?? "")}`;
  const retrying = reconnecting && retryKey === statusKey;
  const suspect = isSessionSuspect(session?.status, session?.liveness);
  useEffect(() => {
    if (!reconnecting) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [reconnecting]);

  useEffect(() => {
    if (retryKey === null) return;
    // A retry the backend could not act on (the session left reconnecting there first) must not leave the button
    // stuck; a real attempt reports a newer status long before this.
    const timer = window.setTimeout(() => setRetryKey(null), 30_000);
    return () => window.clearTimeout(timer);
  }, [retryKey]);

  if (!ws || ws.deletedTarget) return null;
  const reattach = async (tabIds: string[]) => {
    if (busy) return;
    setBusy(true);
    try {
      const outcome = await reattachLostTabs(tabIds);
      const { pushToast } = useUi.getState();
      if (outcome.waiting > 0) pushToast("info", t("The host is not connected. Reconnect before taking over"));
      if (outcome.failed > 0) pushToast("error", t("{failed} terminals could not be taken over again: {value}", { failed: outcome.failed, value: outcome.error ?? t("Unknown error") }));
    } finally {
      setBusy(false);
    }
  };
  const openBackground = () => {
    if (!ws.sessionId) return;
    useUi.getState().addTab({ id: `background-${ws.id}`, kind: "background", title: t("Background sessions"), sessionId: ws.sessionId, closable: true });
  };
  if (state === "connecting") {
    return (
      <div
        role="status"
        data-testid="workspace-connection-bar"
        data-state={state}
        className={BAR_CLASS}
      >
        <IconRefresh size={12} className="shrink-0 animate-spin text-[var(--nx-fg-tertiary)]" aria-hidden="true" />
        <BarText text={t("Connecting to {name}", { name: ws.title })} />
      </div>
    );
  }
  if (state !== "disconnected" && state !== "failed" && state !== "reconnecting" && !suspect) {
    // The host session is up, but durable terminals may have lost their attachment (the stream stopped without proof
    // the process ended). They stay recoverable from the host, so say so and offer to take them back.
    const lost = ws.panes.flatMap((pane) => pane.tabs).filter(isConnectionLostTab);
    if (state !== "connected" || lost.length === 0) return null;
    if (lost.length === 1 && activeTab?.id === lost[0].id) return null;
    return (
      <div
        role="status"
        data-testid="workspace-connection-bar"
        data-state="terminals-lost"
        className={BAR_CLASS}
      >
        <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-amber-500" aria-hidden="true" />
        <BarText text={t("{length} terminal connections were lost; processes on the host may still be running", { length: lost.length })} />
        <button
          type="button"
          className={`${ACTION_CLASS} nx-btn-primary`}
          aria-label={t("Take over again")}
          title={t("Take over again")}
          disabled={busy}
          onClick={() => void reattach(lost.map((tab) => tab.id))}
        >
          <IconRefresh size={13} className={busy ? "animate-spin" : undefined} />
          <ActionLabel>{t("Take over again")}</ActionLabel>
        </button>
        <button
          type="button"
          className={`${ACTION_CLASS} nx-btn-ghost`}
          aria-label={t("View in background sessions")}
          title={t("View in background sessions")}
          onClick={openBackground}
        >
          <IconLayers size={13} />
          <ActionLabel>{t("View in background sessions")}</ActionLabel>
        </button>
      </div>
    );
  }
  const reason = session?.error?.trim();
  const reconnect = async () => {
    if (busy) return;
    setBusy(true);
    try {
      // A suspect link may still be alive, so dropping ordinary terminals needs the user's consent.
      if (suspect && !(await confirmSuspectReconnect(ws.id))) return;
      await reconnectWorkspaceConnection(ws.id);
    } finally {
      setBusy(false);
    }
  };
  const retryNow = () => {
    if (!ws.sessionId || retrying) return;
    setRetryKey(statusKey);
    void sessionApi.reconnectNow(ws.sessionId).catch((err: unknown) => {
      setRetryKey(null);
      // The session may be gone from the backend; the fresh list then turns this into an ordinary reconnect.
      void useUi.getState().resyncSessions({ silent: true });
      useUi.getState().pushToast("error", t("Retry failed: {value}", { value: describeError(err) }));
    });
  };
  const dialing = reconnecting && reconnectDialing(session, now, retrying);
  const dot = reconnecting || suspect ? "bg-[var(--nx-fg-tertiary)]" : "bg-red-500";
  const message = reconnecting
    ? reconnectingText(session, now, retrying)
    : suspect
      ? t("Connection unstable")
      : t("Connection to {title} was lost", { title: ws.title });
  const showReason = Boolean(reason) && !reconnecting && !suspect;
  const actionLabel = reconnecting
    ? dialing ? RETRY_DIALING_LABEL : RETRY_NOW_LABEL
    : suspect ? t("Reconnect now") : t("Reconnect");
  return (
    <div
      role="status"
      data-testid="workspace-connection-bar"
      data-state={state}
      className={BAR_CLASS}
    >
      <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${dot}`} aria-hidden="true" />
      <BarText text={message} />
      {showReason && (
        <button
          type="button"
          className={`${ACTION_CLASS} nx-btn-ghost`}
          aria-label={t("View details")}
          aria-expanded={detailsOpen}
          aria-controls={`nx-conn-reason-${ws.id}`}
          title={t("View details")}
          onClick={() => setDetailsOpen((open) => !open)}
        >
          <IconInfo size={13} />
          <ActionLabel>{t("View details")}</ActionLabel>
        </button>
      )}
      <button
        type="button"
        className={`${ACTION_CLASS} nx-btn-primary`}
        aria-label={actionLabel}
        title={actionLabel}
        disabled={reconnecting ? dialing : busy}
        onClick={reconnecting ? retryNow : () => void reconnect()}
      >
        <IconRefresh size={13} className={(reconnecting ? dialing : busy) ? "animate-spin" : undefined} />
        <ActionLabel>{actionLabel}</ActionLabel>
      </button>
      {showReason && (
        <div
          id={`nx-conn-reason-${ws.id}`}
          hidden={!detailsOpen}
          className="nx-conn-reason basis-full pb-1 text-[var(--nx-fg-tertiary)]"
        >
          {reason}
        </div>
      )}
    </div>
  );
}
