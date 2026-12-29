import { useCallback, useEffect, useRef, useState } from "react";
import { privacyApi, privacyBroken, supportedPrivacyPrecision, type PrivacyConfig, type PrivacyInstallation, type PrivacyPrecision, type PrivacyStatus } from "../../ipc/privacy";
import { WEB } from "../../ipc/env";
import { useUi } from "../../app/store";
import { DownloadProgress } from "../../ui/DownloadProgress";
import { Select } from "../../ui/Select";
import { confirmDialog } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { formatBytes } from "../../ui/format";
import { IconRefresh, IconShield } from "../../ui/icons";
import { useAuth } from "../auth/store";
import { SummaryDialog } from "./SummaryDialog";
import { SyncScopeBadge } from "./SyncScopeBadge";
import { modelDisplayName } from "./privacyModel";
import { t, translateMessage } from "../../i18n";
import { joinSentences } from "../../ui/listText";

const installationSize = (item: PrivacyInstallation) => Object.values(item.files).reduce((sum, file) => sum + file.size, 0);
const keyOf = (item: { revision: string; precision: PrivacyPrecision }) => `${item.revision}:${item.precision}`;

export function PrivacyCard() {
  const owner = useAuth((state) => state.user?.id) ?? "local";
  return <PrivacyCardBody key={owner} />;
}

function PrivacyCardBody() {
  const pushToast = useUi((state) => state.pushToast);
  const [status, setStatus] = useState<PrivacyStatus | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [enabling, setEnabling] = useState(false);
  const [checkError, setCheckError] = useState("");
  const mounted = useRef(true);
  const autoChecked = useRef(false);
  // undefined until the first status arrives: a completion already recorded then is stale, not news.
  const notifiedCompletion = useRef<string | undefined>(undefined);
  const requestGeneration = useRef(0);
  const refresh = useCallback(async () => {
    const generation = ++requestGeneration.current;
    try {
      const value = await privacyApi.status();
      if (mounted.current && generation === requestGeneration.current) { setStatus(value); setError(""); }
    } catch (cause) {
      if (mounted.current && generation === requestGeneration.current) setError(describeError(cause));
    }
  }, []);
  useEffect(() => {
    mounted.current = true;
    void refresh();
    return () => { mounted.current = false; };
  }, [refresh]);
  useEffect(() => {
    if (!status?.download.running || busy) return;
    const timer = window.setInterval(() => { void refresh(); }, 1000);
    return () => window.clearInterval(timer);
  }, [refresh, status?.download.running, busy]);
  useEffect(() => {
    if (!status || autoChecked.current || status.latest || !status.canManage) return;
    autoChecked.current = true;
    void privacyApi.checkUpdates()
      .then(() => refresh())
      .catch((cause) => { if (mounted.current) setCheckError(describeError(cause)); });
  }, [status, refresh]);

  const run = async (action: () => Promise<void>) => {
    requestGeneration.current++;
    setBusy(true); setError(""); setCheckError("");
    try { await action(); } catch (cause) {
      if (mounted.current) setError(describeError(cause));
    } finally { if (mounted.current) { setBusy(false); setEnabling(false); } }
  };
  const configure = async (config: PrivacyConfig) => {
    if (config.enabled) setEnabling(true);
    const next = await privacyApi.configure(config);
    if (mounted.current) setStatus(next);
  };
  const remove = async (item: PrivacyInstallation) => {
    if (!(await confirmDialog(t("Delete the model {value} {version} {toUpperCase} ({value2})?", { value: modelDisplayName(item), version: item.version, toUpperCase: item.precision.toUpperCase(), value2: formatBytes(installationSize(item)) })))) return;
    await run(async () => { const next = await privacyApi.remove(item.revision, item.precision); if (mounted.current) setStatus(next); });
  };

  const config = status?.config;
  const selected = config?.revision ? keyOf(config) : "";
  const progress = status?.download.progress;
  const broken = status ? privacyBroken(status) : false;
  const missingSelection = !!status && !!selected && !status.installed.some((item) => keyOf(item) === selected);
  const currentInstallation = status?.installed.find((item) => keyOf(item) === selected);
  const completed = status?.download.completed;
  const completedKey = completed ? keyOf({ revision: completed.revision, precision: status?.download.precision ?? supportedPrivacyPrecision }) : "";
  const noModelHint = status && !status.canManage && status.installed.length === 0 ? t("Ask a super administrator to download the model") : t("Model not downloaded yet");
  const hasLatest = !!status?.latest && status.installed.some((item) => item.revision === status.latest?.revision);
  // A download always fetches the latest release in the only precision the engine runs.
  const downloadTarget = `${modelDisplayName(status?.latest)}${status?.latest ? ` ${status.latest.version}` : ""}`;
  const downloadSize = status?.latestSizes?.[supportedPrivacyPrecision];

  useEffect(() => {
    if (!status) return;
    if (notifiedCompletion.current === undefined) {
      notifiedCompletion.current = completedKey;
      return;
    }
    if (!completed || !completedKey || notifiedCompletion.current === completedKey) return;
    notifiedCompletion.current = completedKey;
    pushToast("success", t("Model {value} {version} {toUpperCase} download complete", { value: modelDisplayName(completed), version: completed.version, toUpperCase: status.download.precision.toUpperCase() }));
  }, [completed, completedKey, pushToast, status]);

  return (
    <section id="settings-ai-privacy" className="nx-card scroll-mt-12">
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("AI data masking")}</span>
        <span className="nx-badge">{t("Local processing")}</span>
        {!WEB && <SyncScopeBadge scope="local" />}
      </div>
      <p className="nx-hint mb-3">
        {WEB
          ? t("Sensitive text is replaced with placeholders on this NexTerm server before sending to the AI. Images are sent as-is.")
          : t("Sensitive text is replaced with placeholders on this device before sending to the AI. Images are sent as-is; enable separately on each device.")}
      </p>
      {error && <div role="alert" className="nx-alert nx-alert-danger mb-3 text-[12px]">{error}</div>}
      {!status || !config ? (
        <button type="button" className="nx-btn nx-btn-outline" onClick={() => void refresh()}>{t("Load privacy settings")}</button>
      ) : (
        <div className="flex flex-col gap-3">
          {broken ? (
            <div role="alert" className="nx-alert nx-alert-danger text-[12px]">
              {joinSentences([
                t("Masking is on, but the selected model is unavailable: {reason}.", { reason: status.selection?.error ?? t("Unknown reason") }),
                t("All AI requests are blocked until masking is restored or turned off."),
                ...(status.canManage ? [] : [t("Ask a super administrator to download the model.")]),
              ])}
            </div>
          ) : null}
          <label className="flex cursor-pointer items-center gap-3">
            <div className="min-w-0 flex-1">
              <div className="text-[12.5px] text-neutral-200">{t("Enable masking")}</div>
              <p className="nx-hint mt-0.5">
                {enabling
                  ? t("Verifying and loading the local model…")
                  : !config.enabled && (!selected || missingSelection)
                    ? noModelHint
                    : t("AI requests are blocked when the model is unavailable and are never sent in plaintext.")}
              </p>
            </div>
            <input type="checkbox" className="h-4 w-4 shrink-0" checked={config.enabled}
              disabled={busy || (!config.enabled && (!selected || missingSelection))}
              onChange={(event) => void run(() => configure({ ...config, enabled: event.target.checked }))} />
          </label>
          <div className="border-t border-neutral-800/60 pt-3">
            <div className="text-[12.5px] text-neutral-200">{t("Local model")}</div>
            <SummaryDialog
              manageable={status.canManage || status.installed.length > 0}
              buttonLabel={status.installed.length === 0 ? t("Download model") : t("Manage")}
              title={t("Manage local masking models")}
              description={t("Choose, download, and delete local privacy models.")}
              summary={
                <>
                  <span className="block truncate">
                    {currentInstallation
                      ? `${modelDisplayName(currentInstallation)} · ${currentInstallation.precision.toUpperCase()} · ${currentInstallation.version} · ${formatBytes(installationSize(currentInstallation))}`
                      : noModelHint}
                    {status.installed.length > 0 ? t(" · {length} downloaded", { length: status.installed.length }) : ""}
                  </span>
                  {status.latest && status.installed.length > 0 && !hasLatest && <span className="nx-badge nx-badge-green mt-1">{t("Can update to {version}", { version: status.latest.version })}</span>}
                </>
              }
            >
              <div className="flex flex-col gap-3">
                {status.installed.length > 0 || missingSelection ? (
                  <label className="flex flex-col gap-1 text-xs text-neutral-400">
                    {t("Current model")}
                    <Select ariaLabel={t("Local privacy model in use")} value={selected} disabled={busy}
                      options={[
                        ...(missingSelection ? [{ value: selected, label: t("{value} · {toUpperCase} · {value2} (file missing)", { value: modelDisplayName(config), toUpperCase: config.precision.toUpperCase(), value2: config.version || config.revision.slice(0, 7) }), disabled: true }] : []),
                        ...status.installed.map((item) => ({
                          value: keyOf(item),
                          label: `${modelDisplayName(item)} · ${item.precision.toUpperCase()} · ${item.version}`,
                          description: formatBytes(installationSize(item)),
                        })),
                      ]}
                      onChange={(value) => {
                        const installation = status.installed.find((item) => keyOf(item) === value);
                        if (installation) void run(() => configure({ ...config, ...installation }));
                      }} />
                  </label>
                ) : null}
                {status.canManage ? (
                  <div className="flex flex-col gap-1.5">
                    <div className="text-xs text-neutral-400">{t("Download {downloadTarget}", { downloadTarget })}</div>
                    <div className="flex flex-wrap items-center gap-2">
                      <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" disabled={busy || status.download.running}
                        onClick={() => void run(async () => { const next = await privacyApi.download(supportedPrivacyPrecision); if (mounted.current) setStatus(next); })}>
                        {downloadSize ? t("Download (about {value})", { value: formatBytes(downloadSize) }) : t("Download")}
                      </button>
                      <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={busy}
                        onClick={() => void run(async () => { await privacyApi.checkUpdates(); await refresh(); })}>
                        <IconRefresh size={12} />{t("Check for updates")}
                      </button>
                    </div>
                    <p className="nx-hint text-[11px]">{t("Masking is not enabled automatically after the download.")}</p>
                  </div>
                ) : (
                  <p className="nx-hint text-[11.5px]">{t("The model is downloaded and managed on the server by a super administrator.")}</p>
                )}
                {status.installed.length > 0 && (
                  <div className="flex flex-col gap-1 border-t border-neutral-800/60 pt-2">
                    <div className="text-xs text-neutral-400">{t("Downloaded · {value} in total", { value: formatBytes(status.diskUsage) })}</div>
                    {status.installed.map((item) => {
                      const inUse = config.enabled && keyOf(item) === selected;
                      return (
                        <div key={keyOf(item)} className="flex items-center justify-between gap-2 text-[11.5px]">
                          <span>{modelDisplayName(item)} · {item.precision.toUpperCase()} · {item.version} · {formatBytes(installationSize(item))}{keyOf(item) === selected ? t(" · Current") : ""}</span>
                          {status.canManage && (
                            <span className="flex shrink-0 items-center gap-1.5">
                              {inUse && <span className="nx-hint text-[11px]">{t("In use")}</span>}
                              <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busy || status.download.running || inUse}
                                title={inUse ? t("In use. Turn off data masking or switch to another model first.") : undefined}
                                onClick={() => void remove(item)}>{t("Delete")}</button>
                            </span>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            </SummaryDialog>
          </div>
          {checkError && <p className="nx-hint text-[11.5px]">{t("Unable to check for model updates right now: {checkError}", { checkError })}</p>}
          {status.newerIncompatible && (
            <p className="nx-hint text-[11.5px]">{t("The new version {version} requires updating NexTerm first.", { version: status.newerIncompatible.version })}</p>
          )}
          {/* Download state stays on the main panel so progress, completion and failures are never hidden in the dialog. */}
          {status.download.running && (
            <DownloadProgress label={t("Downloading {downloadTarget} · {toUpperCase}", { downloadTarget, toUpperCase: status.download.precision.toUpperCase() })}
              transferred={progress?.downloaded ?? 0} total={progress?.total ?? 0}
              cancelDisabled={busy} onCancel={() => void run(async () => { await privacyApi.cancelDownload(); await refresh(); })} />
          )}
          {!status.download.running && completed && selected !== completedKey && (
            <div role="status" className="flex flex-wrap items-center gap-2 text-[12px] text-green-300">
              <span>{t("Downloaded {value} {version} {toUpperCase}", { value: modelDisplayName(completed), version: completed.version, toUpperCase: status.download.precision.toUpperCase() })}</span>
              <button type="button" className="nx-btn nx-btn-outline nx-btn-xs" disabled={busy}
                onClick={() => void run(() => configure({ ...config, ...completed, precision: status.download.precision }))}>{t("Use this model")}</button>
            </div>
          )}
          {!status.download.running && status.download.canceled && (
            <p role="status" className="nx-hint text-[11.5px]">{translateMessage(status.download.error ?? "")}</p>
          )}
          {!status.download.running && status.download.error && !status.download.canceled && (
            <div role="alert" className="nx-alert nx-alert-danger text-[12px]">
              <div>{translateMessage(status.download.error)}</div>
              {status.download.detail && <div className="mt-0.5 break-words font-mono text-[11px] opacity-70">{status.download.detail}</div>}
            </div>
          )}
          <p className="nx-hint text-[11px]">{t("Models are downloaded from the official source. Masking may miss items or produce false positives; do not rely on it alone.")}</p>
        </div>
      )}
    </section>
  );
}
