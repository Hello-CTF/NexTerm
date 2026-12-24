import { useEffect, useRef, useState } from "react";
import { describeError } from "../../ui/errorText";
import { setTerminalPortDiscovery, useTerminalPrefs, type TerminalPortDiscovery } from "../../app/preferences";
import { SyncScopeBadge } from "../settings/SyncScopeBadge";
import {
  DEFAULT_FORWARD_RECOVERY_SETTINGS,
  isAutoStartEligible,
  useForwardSettingsApi,
  type ForwardRecoverySettings,
  type ForwardRecoverySkip,
  type ForwardRuleSettings,
  type ForwardSettingsApi,
} from "./forwardSettingsApi";
import { t, translateMessage } from "../../i18n";
import { joinClauses, joinNames } from "../../ui/listText";
import { useUi } from "../../app/store";
import { connectSkippedHost } from "./ForwardStartupRecovery";

const PORT_DISCOVERY_OPTIONS: { value: TerminalPortDiscovery; label: string }[] = [
  { value: "off", label: t("Close") },
  { value: "on", label: t("Turn on") },
];

// PortDiscoverySetting is the account preference that offers a one-click forward for ports a connected host starts
// listening on. It is a forwarding feature, shown with the forward settings and in the settings view.
export function PortDiscoverySetting() {
  const { portDiscovery } = useTerminalPrefs();
  return (
    <div data-setting="terminal-port-discovery">
      <div className="nx-setting-label mb-1.5 flex items-center gap-2">
        {t("Port discovery")}
        <SyncScopeBadge scope="sync" />
      </div>
      <div className="nx-segment" role="group" aria-label={t("Port discovery")}>
        {PORT_DISCOVERY_OPTIONS.map((option) => (
          <button
            key={option.value}
            type="button"
            className={`nx-segment-item ${portDiscovery === option.value ? "is-active" : ""}`}
            aria-pressed={portDiscovery === option.value}
            onClick={() => setTerminalPortDiscovery(option.value)}
          >
            {option.label}
          </button>
        ))}
      </div>
      <p className="nx-hint mt-1.5">{t("Runs ss/netstat on the remote side every 10 seconds (this is kept in audit records) and offers one-click forwarding when new ports appear.")}</p>
    </div>
  );
}

interface SettingsSnapshot {
  api: ForwardSettingsApi;
  rules: ForwardRuleSettings[];
  recovery: ForwardRecoverySettings;
  error: string | null;
}

interface BusyOp {
  generation: number;
  opId: number;
  key: string;
}

// The panel isolates every read and write by API/account generation: a new
// generation clears the previous snapshot immediately (old controls stay
// hidden and disabled until the new generation loads), and late completions
// only land when their originating generation is still current. Busy state
// belongs to one operation at a time — a write's finally may only clear its
// own operation, so a previous generation's late completion can never unlock
// the current generation's in-flight write.
export function ForwardSettingsPanel() {
  const pushToast = useUi((state) => state.pushToast);
  const api = useForwardSettingsApi();
  const [snapshot, setSnapshot] = useState<SettingsSnapshot | null>(null);
  const [skipped, setSkipped] = useState<ForwardRecoverySkip[]>([]);
  const [busy, setBusy] = useState<BusyOp | null>(null);
  const generationRef = useRef(0);
  const opSeqRef = useRef(0);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      generationRef.current += 1;
    };
  }, []);

  useEffect(() => {
    generationRef.current += 1;
    const generation = generationRef.current;
    setSnapshot(null);
    setBusy(null);
    void (async () => {
      try {
        const [listed, settings] = await Promise.all([api.listRules(), api.getRecoverySettings()]);
        if (generationRef.current !== generation || !mountedRef.current) return;
        setSnapshot({ api, rules: listed, recovery: settings, error: null });
      } catch (e) {
        if (generationRef.current !== generation || !mountedRef.current) return;
        setSnapshot({ api, rules: [], recovery: DEFAULT_FORWARD_RECOVERY_SETTINGS, error: describeError(e) });
      }
    })();
  }, [api]);

  const loaded = snapshot !== null && snapshot.api === api;
  const rules = loaded ? snapshot.rules : null;
  const recovery = loaded ? snapshot.recovery : null;
  const error = loaded ? snapshot.error : null;

  const beginOp = (key: string): BusyOp | null => {
    if (busy !== null) return null;
    const op: BusyOp = { generation: generationRef.current, opId: ++opSeqRef.current, key };
    setBusy(op);
    return op;
  };

  const isCurrentOp = (op: BusyOp): boolean =>
    mountedRef.current && generationRef.current === op.generation && opSeqRef.current === op.opId;

  const endOp = (op: BusyOp): void => {
    if (!mountedRef.current) return;
    setBusy((current) =>
      current && current.generation === op.generation && current.opId === op.opId ? null : current,
    );
  };

  const toggleAutoStart = async (rule: ForwardRuleSettings, next: boolean) => {
    if (!isAutoStartEligible(rule)) return;
    const op = beginOp(rule.id);
    if (op === null) return;
    try {
      await api.setRuleAutoStart(rule.id, next);
      if (!isCurrentOp(op)) return;
      setSnapshot((current) =>
        current && current.api === api
          ? { ...current, rules: current.rules.map((r) => (r.id === rule.id ? { ...r, autoStart: next } : r)) }
          : current,
      );
    } catch (e) {
      if (!isCurrentOp(op)) return;
      setSnapshot((current) => (current && current.api === api ? { ...current, error: describeError(e) } : current));
    } finally {
      endOp(op);
    }
  };

  const toggleRecovery = async (enabled: boolean) => {
    if (recovery === null) return;
    const op = beginOp("recovery");
    if (op === null) return;
    try {
      await api.setRecoverySettings({ ...recovery, enabled });
      if (!isCurrentOp(op)) return;
      setSnapshot((current) =>
        current && current.api === api ? { ...current, recovery: { ...current.recovery, enabled } } : current,
      );
    } catch (e) {
      if (!isCurrentOp(op)) return;
      setSnapshot((current) => (current && current.api === api ? { ...current, error: describeError(e) } : current));
    } finally {
      endOp(op);
    }
  };

  const recoverNow = async () => {
    if (recovery === null || !recovery.enabled) return;
    const op = beginOp("recover");
    if (op === null) return;
    setSkipped([]);
    try {
      const skips = await api.recoverNow();
      if (!isCurrentOp(op)) return;
      setSkipped(Array.isArray(skips) ? skips : []);
    } catch (e) {
      if (!isCurrentOp(op)) return;
      setSnapshot((current) => (current && current.api === api ? { ...current, error: describeError(e) } : current));
    } finally {
      endOp(op);
    }
  };

  // The outcome only carries the asset id; show the names of its saved rules
  // when there are any so the user can tell which host was skipped.
  const skippedLabel = (assetId: string): string => {
    const names = (rules ?? []).filter((rule) => rule.assetId === assetId).map((rule) => rule.name);
    return names.length > 0 ? `${joinNames(names)} (${assetId})` : assetId;
  };

  return (
    <section aria-label={t("Forwarding settings")} className="flex flex-col gap-3 text-[12px]">
      <div>
        <div className="mb-1 font-medium text-neutral-200">{t("Auto-start rules")}</div>
        <div className="nx-hint mb-2">
          {t("Local fixed-port forwards only; they listen on 127.0.0.1 only and are not exposed externally. SOCKS5, remote forwards and public listeners do not support auto-start.")}
        </div>
        {rules === null ? (
          <div role="status" className="text-[11px] text-neutral-500">{t("Loading…")}</div>
        ) : rules.length === 0 ? (
          <div className="text-[11px] text-neutral-500">{t("No saved forwarding rules")}</div>
        ) : (
          <div className="flex flex-col gap-1.5">
            {rules.map((rule) => (
              <div
                key={rule.id}
                className="flex flex-wrap items-center gap-2 rounded border border-neutral-800/70 px-2 py-1.5 text-[11px]"
              >
                <span className="min-w-0 flex-1 truncate font-medium text-neutral-200" title={rule.name}>
                  {rule.name}
                </span>
                <span className="nx-mono min-w-0 max-w-full break-all text-neutral-500">
                  {rule.listenHost}:{rule.listenPort} → {rule.targetHost}:{rule.targetPort}
                </span>
                {isAutoStartEligible(rule) ? (
                  <button
                    type="button"
                    role="switch"
                    aria-checked={rule.autoStart}
                    aria-label={t("Auto-start {name}", { name: rule.name })}
                    className="nx-btn nx-btn-ghost nx-btn-xs"
                    disabled={busy !== null}
                    onClick={() => void toggleAutoStart(rule, !rule.autoStart)}
                  >
                    {rule.autoStart ? t("On") : t("Off")}
                  </button>
                ) : (
                  <span className="text-[11px] text-neutral-500">{t("Only local 127.0.0.1 rules support auto-start")}</span>
                )}
              </div>
            ))}
          </div>
        )}
      </div>

      <div>
        <div className="mb-1 font-medium text-neutral-200">{t("Restore on startup")}</div>
        <div className="mb-2 flex items-center gap-2">
          <button
            type="button"
            role="switch"
            aria-checked={recovery?.enabled ?? false}
            aria-label={t("Restore forwarding automatically on startup")}
            className="nx-btn nx-btn-ghost nx-btn-xs"
            disabled={busy !== null || recovery === null}
            onClick={() => void toggleRecovery(!(recovery?.enabled ?? false))}
          >
            {recovery?.enabled ? t("On") : t("Off")}
          </button>
          <span className="text-[11px] text-neutral-500">{t("Off by default")}</span>
        </div>
        <ul className="nx-hint list-inside list-disc space-y-0.5">
          <li>{t("Restore only the rules marked to start automatically")}</li>
          <li>{t("Connect to at most {value} hosts at a time", { value: recovery?.maxConcurrentConnections ?? DEFAULT_FORWARD_RECOVERY_SETTINGS.maxConcurrentConnections })}</li>
          <li>{t("Skip production environment assets automatically")}</li>
        </ul>
        {recovery?.enabled && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-xs mt-2"
            disabled={busy !== null}
            onClick={() => void recoverNow()}
          >
            {t("Restore now")}
          </button>
        )}
      </div>

      {skipped.length > 0 && (
        <div role="status" className="text-[11px] text-amber-300">
          {t("Skipped {count}: {items}", {
            count: skipped.length,
            items: joinClauses(skipped.map((skip) => `${skip.unconfirmed ?? skippedLabel(skip.assetId)} — ${translateMessage(skip.reason)}`)),
          })}
          {skipped.filter((skip) => skip.unconfirmed).map((skip) => (
            <button
              key={skip.assetId}
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-xs mt-1 mr-1"
              onClick={() => void connectSkippedHost(skip.assetId, pushToast)}
            >
              {t("Connect to {name}", { name: skip.unconfirmed ?? "" })}
            </button>
          ))}
        </div>
      )}

      {error && (
        <div role="alert" className="text-[11px] text-red-300">
          {error}
        </div>
      )}
    </section>
  );
}
