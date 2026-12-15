import { useEffect, useMemo, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { openTerminalTab } from "../../app/store";
import type { SessionInfo } from "../../ipc/commands";
import { createExecBatchId } from "../../ipc/execBatchApi";
import { forwardRuleApi } from "../../ipc/forwardRuleApi";
import {
  servicesApi,
  type FindRequest,
  type FinderBatch,
  type FinderMatch,
  type KillRequest,
  type ServiceOperationBatch,
} from "../../ipc/servicesApi";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { IconNetwork, IconSearch, IconTerminal, IconTrash } from "../../ui/icons";
import { TargetSetPicker, type TargetSetPickerTarget } from "../execbatch/TargetSetPicker";
import { OperationFeedback, OperationProductionDialog } from "./OperationFeedback";
import { ServiceOperationResults } from "./ServiceOperationResults";
import {
  formatListenAddress,
  listenerTargetHost,
  matchCommand,
  matchPID,
  parseLocalListenPort,
} from "./model";
import { useExecOperation } from "./useExecOperation";
import { t, translateMessage } from "../../i18n";

const MAX_TARGETS = 64;

type QueryKind = "port" | "process" | "regex";

interface ForwardDraft {
  sessionId: string;
  assetId: string;
  host: string;
  address: string;
  port: number;
  listenPort: string;
}

export function ProcessFinderPanel({
  targets,
  sessions,
  metadataError,
}: {
  targets: readonly TargetSetPickerTarget[];
  sessions: SessionInfo[];
  metadataError?: string | null;
}) {
  const queryClient = useQueryClient();
  const [selected, setSelected] = useState<string[]>([]);
  const [queryKind, setQueryKind] = useState<QueryKind>("process");
  const [queryValue, setQueryValue] = useState("nginx");
  const [sudo, setSudo] = useState(true);
  const [rowError, setRowError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [forwardDraft, setForwardDraft] = useState<ForwardDraft | null>(null);
  const [forwardBusy, setForwardBusy] = useState(false);

  const finder = useExecOperation<FindRequest, FinderBatch>(servicesApi.find, "process-finder");
  const killer = useExecOperation<KillRequest, ServiceOperationBatch>(servicesApi.kill, "process-killer");
  const busy = finder.running || killer.running || forwardBusy;

  useEffect(() => {
    const available = new Set(targets.map((target) => target.id));
    setSelected((current) => current.filter((id) => available.has(id)));
  }, [targets]);

  const selectedIds = useMemo(
    () => targets.filter((target) => selected.includes(target.id)).map((target) => target.id),
    [selected, targets],
  );

  const find = () => {
    setRowError(null);
    setMessage(null);
    setForwardDraft(null);
    if (selectedIds.length === 0) {
      setRowError(t("Choose at least one connected SSH or managed device session"));
      return;
    }
    if (!queryValue.trim()) {
      setRowError(t("Enter a port, process name, or regex"));
      return;
    }
    void finder.execute({
      batchId: createExecBatchId(), sessionIds: selectedIds,
      query: { kind: queryKind, value: queryValue.trim() }, sudo, timeoutMs: 30000, maxConcurrent: 4,
    }, `find ${queryKind} ${queryValue.trim()}`);
  };

  const openTerminal = async (sessionId: string) => {
    const session = sessions.find((candidate) => candidate.id === sessionId);
    setRowError(null);
    setMessage(null);
    if (!session) {
      setRowError(t("This session is no longer available. Query again before opening the terminal."));
      return;
    }
    try {
      await openTerminalTab(session);
      setMessage(t("Opened the terminal of {name}", { name: session.name }));
    } catch (cause) {
      setRowError(t("Failed to open terminal: {value}", { value: describeError(cause) }));
    }
  };

  const beginForward = (sessionId: string, host: string, match: FinderMatch) => {
    setRowError(null);
    setMessage(null);
    const session = sessions.find((candidate) => candidate.id === sessionId);
    const listener = match.listener;
    if (!session?.assetId) {
      setRowError(t("A temporary SSH session has no asset ID, so a forwarding rule cannot be saved"));
      return;
    }
    if (!listener || listener.port < 1) {
      setRowError(t("This process row has no listening port to forward"));
      return;
    }
    setForwardDraft({
      sessionId,
      assetId: session.assetId,
      host,
      address: listenerTargetHost(listener.address),
      port: listener.port,
      listenPort: String(listener.port),
    });
  };

  const saveForward = async () => {
    const draft = forwardDraft;
    if (!draft || forwardBusy) return;
    const listenPort = parseLocalListenPort(draft.listenPort);
    setRowError(null);
    setMessage(null);
    if (!listenPort) {
      setRowError(t("The local listening port must be an integer from 1 to 65535"));
      return;
    }
    setForwardBusy(true);
    try {
      const rule = await forwardRuleApi.save({
        assetId: draft.assetId,
        name: `${draft.host} ${draft.address}:${draft.port}`,
        listenPort,
        targetHost: draft.address,
        targetPort: draft.port,
      });
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["forwardRules"] }),
        queryClient.invalidateQueries({ queryKey: ["forwards"] }),
      ]);
      setForwardDraft(null);
      setMessage(t("Saved forwarding rule 127.0.0.1:{listenPort} → {targetHost}:{targetPort}; not started automatically", { listenPort: rule.listenPort, targetHost: rule.targetHost, targetPort: rule.targetPort }));
    } catch (cause) {
      setRowError(t("Failed to save forwarding rule: {value}", { value: describeError(cause) }));
    } finally {
      setForwardBusy(false);
    }
  };

  useEffect(() => {
    if (!message) return;
    const timer = window.setTimeout(() => setMessage(null), 4500);
    return () => window.clearTimeout(timer);
  }, [message]);

  const kill = async (sessionId: string, host: string, match: FinderMatch) => {
    const pid = matchPID(match);
    if (pid <= 0 || busy) return;
    setRowError(null);
    setMessage(null);
    const confirmed = await ask(
      t("Send SIGTERM to PID {pid} on {host}?\n\n{value}\n\nProduction hosts need a second confirmation. Canceling will not run kill.", { host, pid, value: matchCommand(match) }),
      { title: t("Confirm killing the process"), kind: "warning" },
    );
    if (!confirmed) return;
    void killer.execute({
      batchId: createExecBatchId(), sessionId, pid, sudo, timeoutMs: 30000,
    }, `kill -TERM -- ${pid}`);
  };

  const result = finder.result;
  const matchCount = result?.hosts.reduce((count, host) => count + host.matches.length, 0) ?? 0;

  return (
    <section className="flex min-h-0 flex-1 flex-col" aria-label={t("Port and process lookup")} data-testid="process-finder-panel">
      <form className="flex max-h-[52%] min-h-[220px] flex-col gap-3 overflow-y-auto border-b border-neutral-800/70 px-3 py-3" onSubmit={(event) => {
        event.preventDefault();
        find();
      }}>
        <TargetSetPicker
          targets={targets}
          selectedIds={selectedIds}
          onChange={(ids) => {
            setSelected(ids);
            finder.clearProduction();
          }}
          disabled={busy}
          maxTargets={MAX_TARGETS}
          metadataError={metadataError}
          legend={t("Port / process target")}
          searchAriaLabel={t("Search port process targets")}
        />
        <div className="flex flex-wrap items-end gap-2">
          <div className="flex flex-col gap-1 text-[11px] text-neutral-500">
            {t("Query type")}
            <Select className="w-32" value={queryKind} disabled={busy} ariaLabel={t("Process query type")} onChange={(value) => {
              const kind = value as QueryKind;
              setQueryKind(kind);
              setQueryValue(kind === "port" ? "8080" : kind === "regex" ? "nginx|postgres" : "nginx");
              finder.clearProduction();
            }} options={[
              { value: "port", label: t("Ports") }, { value: "process", label: t("Process name") }, { value: "regex", label: t("Regex (RE2)") },
            ]} />
          </div>
          <label className="flex min-w-52 flex-1 flex-col gap-1 text-[11px] text-neutral-500">
            {t("Query")}
            <input className="nx-input font-mono text-xs" value={queryValue} disabled={busy} aria-label={t("Port process query")} onChange={(event) => {
              setQueryValue(event.target.value);
              finder.clearProduction();
            }} />
          </label>
          <label className="flex cursor-pointer items-center gap-2 pb-2 text-[11px] text-neutral-400">
            <input type="checkbox" className="accent-blue-500" checked={sudo} disabled={busy} onChange={(event) => {
              setSudo(event.target.checked);
              finder.clearProduction();
              killer.clearProduction();
            }} />
            {t("Use sudo -n to read full process information")}
          </label>
          <span className="nx-spacer" />
          <button type="submit" className="nx-btn nx-btn-primary" disabled={busy || targets.length === 0}>
            <IconSearch size={13} />{t("Find")}
          </button>
        </div>
        <div className="text-[11px] text-neutral-500">
          {t("Each host runs ss -ltnp (netstat -ltnp if missing) and ps -eo pid,user,%cpu,%mem,etime,args. Filtering is done on the server, and the query is never passed to a shell for parsing.")}
        </div>
      </form>

      <OperationFeedback {...finder} onCancel={() => void finder.cancel()} />
      <OperationFeedback {...killer} onCancel={() => void killer.cancel()} />
      <OperationProductionDialog pending={finder.production} onConfirm={finder.confirmProduction} onCancel={finder.clearProduction} />
      <OperationProductionDialog pending={killer.production} onConfirm={killer.confirmProduction} onCancel={killer.clearProduction} />
      {rowError && <div role="alert" className="border-b border-red-900/50 px-3 py-1.5 text-[11px] text-red-300">{rowError}</div>}
      {message && <div role="status" className="border-b border-neutral-800/70 px-3 py-1.5 text-[11px] text-green-300">{message}</div>}

      {forwardDraft && (
        <form className="flex flex-wrap items-end gap-2 border-b border-neutral-800/70 bg-neutral-900/30 px-3 py-2" aria-label={t("Create forwarding rule")} onSubmit={(event) => {
          event.preventDefault();
          void saveForward();
        }}>
          <span className="pb-2 text-[11px] text-neutral-400">{t("{host} · target {address}:{port}", { host: forwardDraft.host, address: forwardDraft.address, port: forwardDraft.port })}</span>
          <label className="flex flex-col gap-1 text-[11px] text-neutral-500">{t("Local listening port")}
            <input className="nx-input nx-input-sm w-28 font-mono" value={forwardDraft.listenPort} aria-label={t("Local listening port")} inputMode="numeric" onChange={(event) => setForwardDraft({ ...forwardDraft, listenPort: event.target.value })} />
          </label>
          <button type="submit" className="nx-btn nx-btn-primary nx-btn-sm" disabled={forwardBusy}><IconNetwork size={12} />{forwardBusy ? t("Saving…") : t("Save rule")}</button>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={forwardBusy} onClick={() => setForwardDraft(null)}>{t("Cancel")}</button>
          <span className="pb-2 text-[10px] text-neutral-500">{t("Save only; do not start automatically")}</span>
        </form>
      )}

      <div className="min-h-0 flex-1 overflow-auto">
        {!result ? (
          <div className="px-3 py-8 text-center text-[11px] text-neutral-500">{t("Enter a query and choose targets. Results are listed by host, including missing tools and sudo failures.")}</div>
        ) : (
          <>
            <div className="flex flex-wrap items-center gap-2 border-b border-neutral-800/70 px-3 py-2 text-[11px]">
              <span className="font-medium text-neutral-200">{t("{matchCount} matches", { matchCount })}</span>
              <span className="nx-hint">{t("Batch {batchId}", { batchId: result.batchId })}</span>
              {result.hosts.some((host) => host.result.truncated) && <span className="nx-badge nx-badge-amber">{t("Some output was truncated; matches may be incomplete")}</span>}
            </div>
            {result.hosts.map((host) => {
              const hostName = host.result.sessionName || host.result.sessionId;
              const hostIncomplete = host.result.status !== "success" || Boolean(host.listenerError) || Boolean(host.processError) || host.result.truncated;
              return (
                <section key={host.result.sessionId} className="border-b border-neutral-800/70" data-session-id={host.result.sessionId}>
                  <div className="flex flex-wrap items-center gap-2 bg-neutral-900/20 px-3 py-2 text-[11px]">
                    <h3 className="font-medium text-neutral-200">{hostName}</h3>
                    <span className="nx-hint">{t("Listener: {value} · {length} matches", { value: host.listenerTool || t("Unavailable"), length: host.matches.length })}</span>
                    {host.result.truncated && <span className="nx-badge nx-badge-amber">{t("Output truncated: results for this host are incomplete")}</span>}
                    <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => void openTerminal(host.result.sessionId)}><IconTerminal size={11} />{t("Terminal")}</button>
                  </div>
                  {host.listenerError && <div role="alert" className="whitespace-pre-wrap break-all px-3 py-1 text-[11px] text-red-300">{t("Listener query failed: {listenerError}", { listenerError: translateMessage(host.listenerError) })}</div>}
                  {host.processError && <div role="alert" className="whitespace-pre-wrap break-all px-3 py-1 text-[11px] text-red-300">{t("Process query failed: {processError}", { processError: translateMessage(host.processError) })}</div>}
                  {host.result.status !== "success" && !host.listenerError && !host.processError && (
                    <div role="alert" className="px-3 py-1 text-[11px] text-red-300">{host.result.error || host.result.stderr || host.result.status}</div>
                  )}
                  {host.matches.length === 0 ? (
                    hostIncomplete ? (
                      <div role="alert" className="px-3 py-2 text-[11px] text-amber-300">
                        {host.result.truncated ? t("Output truncated; it is unclear whether more lines match.") : t("Probe failed, so it cannot be confirmed whether any lines match.")}
                      </div>
                    ) : (
                      <div className="px-3 py-2 text-[11px] text-neutral-500">{t("No matching lines on this host.")}</div>
                    )
                  ) : (
                    <div className="nx-cards-wrap overflow-x-auto px-3 pb-2">
                      <table className="nx-table nx-table-cards min-w-[1080px]">
                        <thead><tr><th>{t("Type")}</th><th>{t("Listener")}</th><th>PID</th><th>{t("User")}</th><th>%CPU</th><th>%MEM</th><th>{t("Elapsed time")}</th><th>{t("Process")}</th><th>{t("Row actions")}</th></tr></thead>
                        <tbody>
                          {host.matches.map((match, index) => {
                            const pid = matchPID(match);
                            const listener = match.listener;
                            const process = match.process;
                            return (
                              <tr key={`${match.kind}-${pid}-${listener?.port ?? 0}-${index}`} data-pid={pid || undefined}>
                                <td data-label={t("Type")}>{match.kind === "listener" ? t("Listener") : t("Process")}</td>
                                <td data-label={t("Listener")} className="nx-mono">{listener ? formatListenAddress(listener.address, listener.port) : "—"}</td>
                                <td data-label="PID" className="nx-mono">{pid || "—"}</td>
                                <td data-label={t("User")}>{process?.user ?? "—"}</td><td data-label="%CPU">{process?.cpu ?? "—"}</td><td data-label="%MEM">{process?.memory ?? "—"}</td><td data-label={t("Elapsed time")}>{process?.elapsed ?? "—"}</td>
                                <td data-label={t("Process")} className="max-w-96 truncate font-mono text-neutral-400" title={matchCommand(match)}>{matchCommand(match)}</td>
                                <td data-label="">
                                  <div className="flex flex-nowrap gap-1 @max-[640px]:flex-wrap">
                                    <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => void openTerminal(host.result.sessionId)}><IconTerminal size={11} />{t("Terminal")}</button>
                                    {listener && <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busy} onClick={() => beginForward(host.result.sessionId, hostName, match)}><IconNetwork size={11} />{t("Forward")}</button>}
                                    <button type="button" className="nx-btn nx-btn-danger nx-btn-xs" disabled={busy || pid <= 0} title={pid <= 0 ? t("No PIDs available") : t("Send SIGTERM after confirming")} onClick={() => void kill(host.result.sessionId, hostName, match)}><IconTrash size={11} />kill</button>
                                  </div>
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  )}
                </section>
              );
            })}
          </>
        )}
        {killer.result && <ServiceOperationResults batch={killer.result} title={t("Process end results (per host)")} />}
      </div>
    </section>
  );
}
