import { useEffect, useMemo, useState } from "react";
import type { SessionInfo } from "../../ipc/commands";
import { createExecBatchId } from "../../ipc/execBatchApi";
import {
  servicesApi,
  type ActionRequest,
  type ListRequest,
  type ServiceOperationBatch,
} from "../../ipc/servicesApi";
import { IconPlay, IconRefresh, IconServer } from "../../ui/icons";
import { Select } from "../../ui/Select";
import { TargetSetPicker, type TargetSetPickerTarget } from "../execbatch/TargetSetPicker";
import { OperationFeedback, OperationProductionDialog } from "./OperationFeedback";
import { ServiceJournal } from "./ServiceJournal";
import { ServiceOperationResults } from "./ServiceOperationResults";
import {
  bulkActionsFor,
  filterServiceUnits,
  isWindowsHost,
  SERVICE_ACTION_LABELS,
  serviceResultMessage,
  SYSTEMD_ROW_ACTIONS,
  WINDOWS_ROW_ACTIONS,
  windowsStartModeLabel,
  windowsStateLabel,
  windowsStateTone,
  type ServiceStateFilter,
} from "./model";
import { useExecOperation } from "./useExecOperation";
import { t } from "../../i18n";

const MAX_TARGETS = 64;

type ServiceRequest = ListRequest | ActionRequest;

export function ServicesPanel({
  targets,
  sessions,
  metadataError,
}: {
  targets: readonly TargetSetPickerTarget[];
  sessions: SessionInfo[];
  metadataError?: string | null;
}) {
  const [selected, setSelected] = useState<string[]>([]);
  const [sudo, setSudo] = useState(true);
  const [unitName, setUnitName] = useState("nginx.service");
  const [bulkAction, setBulkAction] = useState("restart");
  const [filter, setFilter] = useState("");
  const [stateFilter, setStateFilter] = useState<ServiceStateFilter>("all");
  const [listBatch, setListBatch] = useState<ServiceOperationBatch | null>(null);
  const [actionBatch, setActionBatch] = useState<ServiceOperationBatch | null>(null);
  const [journal, setJournal] = useState<{ sessionId: string; host: string; unit: string } | null>(null);

  const operation = useExecOperation<ServiceRequest, ServiceOperationBatch>(async (request) => {
    if ("action" in request) return servicesApi.action(request);
    return servicesApi.list(request);
  }, "services", (request, batch) => {
    if ("action" in request) setActionBatch(batch);
    else {
      setListBatch(batch);
      setActionBatch(null);
    }
  });

  useEffect(() => {
    const available = new Set(targets.map((target) => target.id));
    setSelected((current) => current.filter((id) => available.has(id)));
  }, [targets]);

  const selectedIds = useMemo(
    () => targets.filter((target) => selected.includes(target.id)).map((target) => target.id),
    [selected, targets],
  );

  const execute = (request: ServiceRequest, summary: string) => {
    void operation.execute(request, summary);
  };

  const load = () => {
    if (selectedIds.length === 0) {
      return;
    }
    setJournal(null);
    execute({
      batchId: createExecBatchId(), sessionIds: selectedIds, sudo, timeoutMs: 30000, maxConcurrent: 4,
    }, windowsSelected ? "Get-CimInstance Win32_Service" : "systemctl list-units --type=service --all");
  };

  const windowsActionSummary = (action: string, unit: string, sessionIds: string[]) => {
    const windows = sessionIds.every((id) => listBatch?.hosts.some((host) => host.result.sessionId === id && isWindowsHost(host)));
    return windows ? `${SERVICE_ACTION_LABELS[action] ?? action} ${unit}` : `systemctl ${action} -- ${unit}`;
  };

  const runAction = (action: string, unit: string, sessionIds: string[]) => {
    if (!unit.trim() || sessionIds.length === 0) return;
    setJournal(null);
    execute({
      batchId: createExecBatchId(), sessionIds, unit: unit.trim(), action, sudo, timeoutMs: 30000, maxConcurrent: 4,
    }, windowsActionSummary(action, unit.trim(), sessionIds));
  };

  const bulkActions = bulkActionsFor(selectedIds, listBatch?.hosts);
  const bulkActionValue = bulkActions.includes(bulkAction) ? bulkAction : "restart";
  const windowsSelected = bulkActions === WINDOWS_ROW_ACTIONS;

  const selectionError = selectedIds.length === 0 ? t("Choose at least one connected SSH or managed device session") : null;

  return (
    <section className="flex min-h-0 flex-1 flex-col" aria-label={t("systemd and Windows service management")} data-testid="services-panel">
      <div className="flex max-h-[52%] min-h-[220px] flex-col gap-3 overflow-y-auto border-b border-neutral-800/70 px-3 py-3">
        <TargetSetPicker
          targets={targets}
          selectedIds={selectedIds}
          onChange={(ids) => {
            setSelected(ids);
            operation.clearProduction();
          }}
          disabled={operation.running}
          maxTargets={MAX_TARGETS}
          metadataError={metadataError}
          legend={t("Service management targets")}
          searchAriaLabel={t("Search service management targets")}
        />
        <div className="flex flex-wrap items-end gap-2">
          <label className="flex min-w-52 flex-1 flex-col gap-1 text-[11px] text-neutral-500">
            {windowsSelected ? t("Service name across targets") : t("Units across targets")}
            <input
              className="nx-input font-mono text-xs"
              value={unitName}
              disabled={operation.running}
              aria-label={t("Bulk service units")}
              placeholder={windowsSelected ? "Spooler" : "nginx.service"}
              onChange={(event) => {
                setUnitName(event.target.value);
                operation.clearProduction();
              }}
            />
          </label>
          <div className="flex flex-col gap-1 text-[11px] text-neutral-500">
            {t("Actions")}
            <Select className="w-28" value={bulkActionValue} disabled={operation.running} ariaLabel={t("Bulk service actions")} onChange={(value) => {
              setBulkAction(value);
              operation.clearProduction();
            }} options={bulkActions.map((action) => ({ value: action, label: SERVICE_ACTION_LABELS[action] ?? action }))} />
          </div>
          <label className="flex cursor-pointer items-center gap-2 pb-2 text-[11px] text-neutral-400">
            <input type="checkbox" className="accent-blue-500" checked={sudo} disabled={operation.running} onChange={(event) => {
              setSudo(event.target.checked);
              operation.clearProduction();
            }} />
            {t("Use sudo -n when permission is needed")}
          </label>
          <span className="nx-spacer" />
          <button type="button" className="nx-btn" disabled={operation.running || targets.length === 0} onClick={() => {
            if (selectionError) {
              setListBatch(null);
              return;
            }
            load();
          }}>
            <IconRefresh size={13} />{t("Load services")}
          </button>
          <button type="button" className="nx-btn nx-btn-primary" disabled={operation.running || targets.length === 0 || !unitName.trim()} onClick={() => runAction(bulkActionValue, unitName, selectedIds)}>
            <IconPlay size={13} />{t("Apply to selected targets")}
          </button>
        </div>
        <div className="text-[11px] leading-relaxed text-neutral-500">
          {t("sudo runs non-interactively only; if a password is required or sudo is unavailable, it is shown in that host's result. status and journal are read-only, and write operations are covered by batch run production safety. Windows hosts are managed through PowerShell without sudo; operate on Windows and Linux hosts separately.")}
        </div>
        {selectionError && <div className="text-[11px] text-amber-300" role="status">{selectionError}</div>}
      </div>

      <OperationFeedback {...operation} onCancel={() => void operation.cancel()} />
      <OperationProductionDialog pending={operation.production} onConfirm={operation.confirmProduction} onCancel={operation.clearProduction} />

      {!journal && listBatch && (
        <div className="flex flex-wrap items-center gap-2 border-b border-neutral-800/70 px-3 py-2">
          <IconServer size={13} className="text-neutral-500" />
          <input className="nx-input nx-input-sm w-full sm:w-64" value={filter} placeholder={t("Filter unit / service name / description / status")} aria-label={t("Filter services")} onChange={(event) => setFilter(event.target.value)} />
          <Select className="w-32" value={stateFilter} ariaLabel={t("Service status filter")} onChange={(value) => setStateFilter(value as ServiceStateFilter)} options={[
            { value: "all", label: t("All statuses") }, { value: "running", label: t("Running") }, { value: "failed", label: t("Failed") },
            { value: "inactive", label: t("Not running") }, { value: "other", label: t("Other") },
          ]} />
          <span className="nx-hint">{t("Batch {batchId}", { batchId: listBatch.batchId })}</span>
        </div>
      )}

      {journal ? (
        <ServiceJournal
          session={sessions.find((session) => session.id === journal.sessionId) ?? { id: journal.sessionId, assetId: null, name: journal.host, kind: "ssh", status: "connected", tabs: [], createdAt: 0 }}
          host={journal.host}
          unit={journal.unit}
          onClose={() => setJournal(null)}
        />
      ) : (
        <div className="min-h-0 flex-1 overflow-auto">
          {!listBatch ? (
            <div className="px-3 py-8 text-center text-[11px] text-neutral-500">{t("Choose hosts and load systemd services or Windows services. Linux hosts that do not use systemd are marked \"Not supported\".")}</div>
          ) : listBatch.hosts.map((host) => {
            const windows = isWindowsHost(host);
            const units = filterServiceUnits(host.units, filter, stateFilter, windows);
            const hostName = host.result.sessionName || host.result.sessionId;
            return (
              <article key={host.result.sessionId} className="border-b border-neutral-800/70 px-3 py-3" data-session-id={host.result.sessionId}>
                <div className="mb-2 flex flex-wrap items-center gap-2 text-[11px]">
                  <h3 className="font-medium text-neutral-200">{hostName}</h3>
                  {host.systemd === "unsupported" ? <span className="nx-badge nx-badge-amber">{t("Not supported: the host has no systemd")}</span> : (
                    <span className={host.result.status === "success" ? "text-green-300" : "text-red-300"}>{host.result.status === "success" ? (windows ? t("{length} Windows services", { length: host.units.length }) : t("{length} service units", { length: host.units.length })) : t("Failed to load")}</span>
                  )}
                  {host.result.truncated && <span className="nx-badge nx-badge-amber">{t("Output truncated; the list may be incomplete")}</span>}
                  <span className="nx-hint">{host.result.sessionId}</span>
                </div>
                {host.result.status !== "success" && (
                  <div role="alert" className="mb-2 whitespace-pre-wrap break-all text-[11px] text-red-300">{serviceResultMessage(host)}</div>
                )}
                {host.result.status === "success" && units.length === 0 && (
                  <div className="py-2 text-[11px] text-neutral-500">{t("No service units match the current filter.")}</div>
                )}
                {units.length > 0 && (
                  windows ? (
                    <div className="nx-cards-wrap overflow-x-auto">
                      <table className="nx-table nx-table-cards nx-table-fixed min-w-[1120px]" data-platform="windows">
                        <thead><tr><th className="w-1/5">{t("Service name")}</th><th className="w-24">{t("Status")}</th><th className="w-28">{t("Startup type")}</th><th className="w-16">PID</th><th>{t("Display name")}</th><th className="w-[560px]">{t("Actions")}</th></tr></thead>
                        <tbody>
                          {units.map((unit) => (
                            <tr key={unit.name} data-unit={unit.name}>
                              <td data-label="" className="truncate font-mono text-neutral-200" title={unit.name}>{unit.name}</td>
                              <td data-label={t("Status")} className={windowsStateTone(unit.active)}>{windowsStateLabel(unit.active)}</td>
                              <td data-label={t("Startup type")}>{windowsStartModeLabel(unit.startMode)}</td>
                              <td data-label="PID">{unit.pid ? unit.pid : ""}</td>
                              <td data-label={t("Display name")} className="truncate text-neutral-400" title={unit.description}>{unit.description}</td>
                              <td data-label="">
                                <div className="flex flex-nowrap gap-1 @max-[640px]:flex-wrap">
                                  {WINDOWS_ROW_ACTIONS.map((action) => (
                                    <button key={action} type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={operation.running} onClick={() => runAction(action, unit.name, [host.result.sessionId])}>{SERVICE_ACTION_LABELS[action]}</button>
                                  ))}
                                </div>
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  ) : (
                  <div className="nx-cards-wrap overflow-x-auto">
                    <table className="nx-table nx-table-cards nx-table-fixed min-w-[1120px]">
                      <thead><tr><th className="w-1/4">Unit</th><th className="w-20">LOAD</th><th className="w-20">ACTIVE</th><th className="w-24">SUB</th><th>{t("Description")}</th><th className="w-[490px]">{t("Actions")}</th></tr></thead>
                      <tbody>
                        {units.map((unit) => (
                          <tr key={unit.name} data-unit={unit.name}>
                            <td data-label="" className="truncate font-mono text-neutral-200" title={unit.name}>{unit.name}</td>
                            <td data-label="LOAD">{unit.load}</td><td data-label="ACTIVE" className={unit.active === "failed" ? "text-red-300" : unit.active === "active" ? "text-green-300" : "text-neutral-400"}>{unit.active}</td><td data-label="SUB">{unit.sub}</td>
                            <td data-label={t("Description")} className="truncate text-neutral-400" title={unit.description}>{unit.description}</td>
                            <td data-label="">
                              <div className="flex flex-nowrap gap-1 @max-[640px]:flex-wrap">
                                {SYSTEMD_ROW_ACTIONS.map((action) => (
                                  <button key={action} type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={operation.running} onClick={() => runAction(action, unit.name, [host.result.sessionId])}>{SERVICE_ACTION_LABELS[action]}</button>
                                ))}
                                <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={operation.running} onClick={() => setJournal({ sessionId: host.result.sessionId, host: hostName, unit: unit.name })}>journal</button>
                              </div>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                  )
                )}
              </article>
            );
          })}
          {actionBatch && <ServiceOperationResults batch={actionBatch} title={t("Per-target service action results")} />}
        </div>
      )}
    </section>
  );
}
