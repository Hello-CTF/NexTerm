import { useEffect, useState } from "react";
import { localHelperApi, type LocalTerminalMode } from "../../ipc/commands";
import { forgetLocalDurableReadiness, useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { refreshLocalHelperStatus, useLocalHelperStatus } from "../terminal/localHelperStatus";
import { SyncScopeBadge } from "./SyncScopeBadge";
import { t } from "../../i18n";

const LOCAL_MODE_OPTIONS: { value: LocalTerminalMode; label: string }[] = [
  { value: "durable", label: t("Persistent terminal") },
  { value: "regular", label: t("Temporary terminal") },
];

const STATE_TEXT: Record<string, string> = {
  idle: t("Not running"),
  starting: t("Starting"),
  ready: t("Running"),
  failed: t("Failed to start"),
};

function sessionCount(activeSessions: number | undefined, activityKnown: boolean | undefined): string {
  return activityKnown === false ? t("Sessions of unknown number") : t("{count} sessions", { count: activeSessions ?? 0 });
}

// LocalHelperSettings shows the local helper that keeps local terminals running after the app exits, lets this
// device keep local terminals regular, and asks for consent before a helper of another build, and every session
// in it, is restarted.
export function LocalHelperSettings() {
  const status = useLocalHelperStatus();
  const pushToast = useUi((s) => s.pushToast);
  const [busy, setBusy] = useState(false);
  const [mode, setMode] = useState<LocalTerminalMode | null>(null);
  const enabled = Boolean(status && status.state !== "disabled");

  useEffect(() => {
    if (!enabled) return;
    let cancelled = false;
    void Promise.resolve()
      .then(() => localHelperApi.getMode())
      .then((value) => { if (!cancelled) setMode(value); })
      .catch((error) => {
        if (!cancelled) pushToast("error", t("Failed to read the local terminal mode: {value}", { value: describeError(error) }));
      });
    return () => { cancelled = true; };
  }, [enabled, pushToast]);

  if (!status || !enabled) return null;

  const chooseMode = async (value: LocalTerminalMode) => {
    if (busy || value === mode) return;
    setBusy(true);
    try {
      setMode(await localHelperApi.setMode(value));
      forgetLocalDurableReadiness();
    } catch (error) {
      pushToast("error", t("Failed to save the local terminal mode: {value}", { value: describeError(error) }));
    } finally {
      setBusy(false);
    }
  };

  const restart = async () => {
    if (busy || !status.consentToken) return;
    const sessions = sessionCount(status.activeSessions, status.activityKnown);
    const ok = await ask(
      t("Restarting the local persistent terminal component ends its running {sessions}; unsaved work is lost.\nNew local terminals afterward use the current component version. Restart?", { sessions }),
      { title: t("Restart local persistent terminal component"), kind: "warning" },
    );
    if (!ok) return;
    setBusy(true);
    try {
      await localHelperApi.restart(status.consentToken);
      pushToast("info", t("The persistent terminal component on this device was restarted"));
    } catch (error) {
      pushToast("error", describeError(error));
    } finally {
      await refreshLocalHelperStatus();
      setBusy(false);
    }
  };

  const endUnreachable = async () => {
    if (busy || !status.unreachableToken) return;
    const sessions = sessionCount(status.activeSessions, status.activityKnown);
    const ok = await ask(
      t("The local persistent terminal component cannot be reached. Ending it ends its running {sessions}; they cannot be recovered and unsaved work is lost.\nA new component starts afterward. End it?", { sessions }),
      { title: t("End unreachable persistent terminal component"), kind: "warning" },
    );
    if (!ok) return;
    setBusy(true);
    try {
      await localHelperApi.endUnreachable(status.unreachableToken);
      pushToast("info", t("The unreachable persistent terminal component was ended"));
    } catch (error) {
      pushToast("error", describeError(error));
    } finally {
      await refreshLocalHelperStatus();
      setBusy(false);
    }
  };

  const retry = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await localHelperApi.retry();
    } catch (error) {
      pushToast("error", describeError(error));
    } finally {
      await refreshLocalHelperStatus();
      setBusy(false);
    }
  };

  const badge = status.state === "ready" ? "nx-badge nx-badge-green" : status.state === "starting" || status.state === "idle" ? "nx-badge" : "nx-badge nx-badge-amber";
  const restartable = status.consentToken && status.updateAvailable;
  return (
    <div data-local-helper-state={status.state}>
      <div className="nx-setting-label mb-1.5 flex flex-wrap items-center gap-2">
        {t("Local terminal mode")}
        <SyncScopeBadge scope="local" />
        <span className={badge}>{t("Persistent terminal component: {state}", { state: STATE_TEXT[status.state] ?? status.state })}</span>
        {status.updateAvailable && <span className="nx-badge nx-badge-blue">{t("Update available")}</span>}
      </div>
      <div className="nx-segment" role="group" aria-label={t("Local terminal mode")} aria-busy={busy}>
        {LOCAL_MODE_OPTIONS.map((option) => (
          <button
            key={option.value}
            type="button"
            className={`nx-segment-item ${mode === option.value ? "is-active" : ""}`}
            aria-pressed={mode === option.value}
            disabled={busy || mode === null}
            onClick={() => void chooseMode(option.value)}
          >
            {option.label}
          </button>
        ))}
      </div>
      <p className="nx-hint mt-1.5">
        {mode === "regular"
          ? t("Terminals created on this device end when you quit NexTerm, including those opened by the AI and scheduled tasks.")
          : t("Terminals created on this device keep running after you quit NexTerm, including those opened by the AI and scheduled tasks.")}
      </p>
      {status.reason && status.state !== "idle" && <p className="nx-hint mt-1.5 text-amber-300">{status.reason}</p>}
      {status.warning && <p className="nx-hint mt-1.5 text-amber-300">{status.warning}</p>}
      {restartable && (
        <button type="button" className="nx-btn nx-btn-danger nx-btn-sm mt-2" disabled={busy} onClick={() => void restart()}>
          {t("Restart persistent terminal component (ends {value})", { value: sessionCount(status.activeSessions, status.activityKnown) })}</button>
      )}
      {status.unreachable && status.unreachableToken && (
        <button type="button" className="nx-btn nx-btn-danger nx-btn-sm mt-2" disabled={busy} onClick={() => void endUnreachable()}>
          {t("End unreachable persistent terminal component (ends {value})", { value: sessionCount(status.activeSessions, status.activityKnown) })}
        </button>
      )}
      {status.state === "failed" && (
        <button type="button" className="nx-btn nx-btn-outline nx-btn-sm mt-2" disabled={busy} onClick={() => void retry()}>
          {t("Retry starting the persistent terminal component")}
        </button>
      )}
    </div>
  );
}
