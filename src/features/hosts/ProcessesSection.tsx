import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useSessionById, type Workspace } from "../../app/store";
import { hostPortsApi, type HostListener } from "../../ipc/hostPortsApi";
import { hostProcessesApi, type HostProcess } from "../../ipc/hostProcessesApi";
import { confirmDialog } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { IconActivity, IconChevronDown, IconChevronRight, IconRefresh } from "../../ui/icons";
import { forwardAndOpen, targetHostFor } from "../preview/forwardAndOpen";
import { useAssetProductionClassification } from "../production/productionSettings";
import { HostSection, SectionHint } from "./HostSections";
import { ListToolbar, Pager, useListFocus, usePaging, type ListFocus } from "./listControls";
import { buildRows, type ProcessSort } from "./processTree";
import { t } from "../../i18n";
import { joinNames } from "../../ui/listText";

const AUTO_REFRESH_MS = 5000;
const COLUMN_LABELS: Record<string, string> = { cpu: "CPU", mem: t("RAM"), user: t("User"), elapsed: t("Uptime") };
const CPU_TITLE = t("POSIX: percentage of a single core, so multithreaded processes can exceed 100; Windows: share of all CPUs.");
const WINDOWS_CRITICAL = new Set(["csrss", "wininit", "smss", "services", "lsass", "winlogon"]);

function isCriticalWindows(p: HostProcess, platform: string | undefined): boolean {
  if (platform !== "windows") return false;
  if (p.pid === 4) return true;
  return WINDOWS_CRITICAL.has(p.name.toLowerCase().replace(/\.exe$/, ""));
}

function formatElapsed(p: HostProcess): string {
  if (p.elapsedSec < 0) return p.elapsed || "-";
  const s = p.elapsedSec;
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (d > 0) return t("{d}d {h}h", { d, h });
  if (h > 0) return t("{h}h {m}m", { h, m });
  if (m > 0) return t("{m}m {value}s", { m, value: s % 60 });
  return t("{s}s", { s });
}

function formatRss(kib: number): string {
  if (kib >= 1048576) return `${(kib / 1048576).toFixed(1)} GiB`;
  if (kib >= 1024) return `${(kib / 1024).toFixed(1)} MiB`;
  return `${kib} KiB`;
}

// ProcessesSection lists the processes of a connected workspace's host. It reads only on demand (or on the
// opt-in 5 second timer), because the command runs on the host. focus asks it to show one PID, reading the list
// first when it has none; onShowPort opens a listening port in the ports list.
export function ProcessesSection({
  workspace,
  visible,
  hostName,
  focus,
  onShowPort,
}: {
  workspace: Workspace | undefined;
  visible: boolean;
  hostName: string;
  focus?: ListFocus<number> | null;
  onShowPort?: (port: number) => void;
}) {
  const session = useSessionById(workspace?.sessionId);
  const sessionId = workspace?.sessionId;
  const connected = Boolean(sessionId) && !workspace?.restorePending && session?.status === "connected";
  const production = useAssetProductionClassification(workspace?.assetId)?.production === true;
  const queryClient = useQueryClient();
  const query = useQuery({
    queryKey: ["host-detail", "processes", sessionId],
    queryFn: () => hostProcessesApi.list({ sessionId: sessionId ?? "" }),
    enabled: false,
    retry: false,
  });
  // Same key as PortsSection, so both sections show one result.
  const portsKey = useMemo(() => ["host-detail", "ports", sessionId], [sessionId]);
  const portsQuery = useQuery({
    queryKey: portsKey,
    queryFn: () => hostPortsApi.list({ sessionId: sessionId ?? "", processes: true }),
    enabled: false,
    retry: false,
  });
  const [portsError, setPortsError] = useState(false);
  const [autoRefresh, setAutoRefresh] = useState(false);
  const [queryText, setQueryText] = useState("");
  const [sort, setSort] = useState<ProcessSort>("cpu");
  const [tree, setTree] = useState(false);
  const [collapsed, setCollapsed] = useState<ReadonlySet<number>>(new Set());
  const [busyPid, setBusyPid] = useState<number | null>(null);
  const [killMessage, setKillMessage] = useState<{ ok: boolean; text: string } | null>(null);
  const loading = useRef(false);
  const pendingRefresh = useRef(false);

  // queueIfBusy: run one more refresh after the current one instead of dropping the request.
  const refresh = useCallback(async (queueIfBusy = false) => {
    if (!sessionId) return;
    if (loading.current) {
      if (queueIfBusy) pendingRefresh.current = true;
      return;
    }
    loading.current = true;
    try {
      do {
        pendingRefresh.current = false;
        const ports = queryClient
          .fetchQuery({
            queryKey: portsKey,
            queryFn: () => hostPortsApi.list({ sessionId, processes: true }),
            staleTime: 0,
          })
          .then(() => setPortsError(false))
          .catch(() => setPortsError(true));
        await Promise.all([query.refetch(), ports]);
      } while (pendingRefresh.current);
    } finally {
      loading.current = false;
    }
  }, [sessionId, queryClient, portsKey, query.refetch]); // eslint-disable-line react-hooks/exhaustive-deps

  const active = connected && visible;
  const refreshRef = useRef(refresh);
  refreshRef.current = refresh;
  useEffect(() => {
    if (!autoRefresh || !active) return;
    const id = setInterval(() => {
      if (!document.hidden) void refreshRef.current();
    }, AUTO_REFRESH_MS);
    const onVisibility = () => {
      if (!document.hidden) void refreshRef.current();
    };
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      clearInterval(id);
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [autoRefresh, active]);

  const processes = query.data?.processes;
  const rows = useMemo(
    () => (processes ? buildRows(processes, { query: queryText, sort, tree, collapsed }) : []),
    [processes, queryText, sort, tree, collapsed],
  );
  const listeners = useMemo<HostListener[]>(() => portsQuery.data?.listeners ?? [], [portsQuery.data]);
  const portsByPid = useMemo(() => {
    const map = new Map<number, HostListener[]>();
    for (const l of listeners) {
      if (l.pid === undefined) continue;
      const list = map.get(l.pid);
      if (list) list.push(l);
      else map.set(l.pid, [l]);
    }
    return map;
  }, [listeners]);
  const partial = new Set(query.data?.partial ?? []);
  const skippedRows = query.data?.skippedRows ?? 0;
  const platform = query.data?.platform;
  const missing = (col: string) => partial.has(col);

  const toggle = (pid: number) =>
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (!next.delete(pid)) next.add(pid);
      return next;
    });

  const kill = async (p: HostProcess, force: boolean) => {
    if (!sessionId) return;
    setKillMessage(null);
    setBusyPid(p.pid);
    try {
      const request = { sessionId, pid: p.pid, ppid: p.ppid, name: p.argName ?? p.name, started: p.started, force };
      const plan = await hostProcessesApi.kill({ ...request, dryRun: true });
      const warning = production ? t("[Production host] This command will run on a production host. Make sure the target is correct.\n\n") : "";
      const note = force ? t("\n\nForce-killing terminates the process directly and gives it no chance to clean up.") : "";
      const ok = await confirmDialog(
        force
          ? t("{warning}Will force quit process {name} (PID {pid}) on {hostName}, running:\n{command}{note}", { warning, hostName, name: p.name, pid: p.pid, command: plan.command, note })
          : t("{warning}Will end process {name} (PID {pid}) on {hostName}, running:\n{command}{note}", { warning, hostName, name: p.name, pid: p.pid, command: plan.command, note }),
      );
      if (!ok) return;
      const result = await hostProcessesApi.kill(request);
      if (result.ok) {
        setKillMessage({
          ok: true,
          text: result.auditError
            ? t("Executed, but writing the audit record failed: {auditError}", { auditError: result.auditError })
            : t("Sent {signal} to process {name} (PID {pid}).", { name: p.name, pid: p.pid, signal: result.signal }),
        });
        void refresh(true);
      } else {
        const detail = result.output || t("Command unsuccessful");
        setKillMessage({
          ok: false,
          text: result.auditError ? t("{detail} (executed, but writing the audit record failed: {auditError})", { detail, auditError: result.auditError }) : detail,
        });
      }
    } catch (e) {
      setKillMessage({ ok: false, text: describeError(e) });
    } finally {
      setBusyPid(null);
    }
  };

  const paging = usePaging(rows, `${queryText}|${sort}|${tree}`);
  const clearFilters = useCallback(() => setQueryText(""), []);
  // A PID asked for before the list was read: read it once, then find the row.
  const requested = useRef<number | null>(null);
  useEffect(() => {
    if (!focus || requested.current === focus.nonce || query.data || !connected) return;
    requested.current = focus.nonce;
    void refresh();
  }, [focus, query.data, connected, refresh]);
  const highlight = useListFocus({
    focus,
    indexOf: (pid) => rows.findIndex((row) => row.process.pid === pid),
    filtered: queryText !== "",
    clearFilters,
    setPage: paging.setPage,
    pageOf: paging.pageOf,
    rowSelector: useCallback((pid: number) => `[data-testid="host-processes"] tr[data-pid="${pid}"]`, []),
  });
  const fetching = query.isFetching;
  return (
    <HostSection
      title={t("Process")}
      icon={<IconActivity size={14} />}
      testId="host-processes"
      actions={
        connected && visible ? (
          <>
            {query.dataUpdatedAt > 0 && (
              <span className="nx-hint text-[11px]">{t("Read at {toLocaleTimeString}", { toLocaleTimeString: new Date(query.dataUpdatedAt).toLocaleTimeString() })}</span>
            )}
            <label className="flex items-center gap-1 text-[12px] text-neutral-400">
              <input
                type="checkbox"
                aria-label={t("Auto refresh (5 s)")}
                checked={autoRefresh}
                onChange={(e) => setAutoRefresh(e.target.checked)}
              />
              {t("Auto refresh (5 s)")}
            </label>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-xs"
              aria-label={t("Refresh processes")}
              disabled={fetching}
              onClick={() => void refresh()}
            >
              <IconRefresh size={11} className={fetching ? "animate-spin" : ""} />
              {query.data ? t("Refresh") : t("Read")}
            </button>
          </>
        ) : null
      }
    >
      {!connected || !sessionId ? (
        <SectionHint>{t("Open and connect the workspace to view processes.")}</SectionHint>
      ) : (
        <>
          {query.isError ? (
            <p className="m-0 text-[12px] text-red-300">{t("Could not read processes: {value}", { value: describeError(query.error) })}</p>
          ) : !query.data ? (
            <SectionHint>{fetching ? t("Reading process list…") : t("Click \"Read\" to view the process list (this runs ps or an equivalent command on the host).")}</SectionHint>
          ) : (
            <>
              <ListToolbar
                label={t("Search processes")}
                placeholder={t("Search by name, command, user or PID")}
                query={queryText}
                onQuery={setQueryText}
                total={processes?.length ?? 0}
                matched={queryText ? rows.length : processes?.length ?? 0}
                unit={t("items")}
              >
                <div className="nx-segment" role="group" aria-label={t("Sort")}>
                  {(["cpu", "mem"] as const).map((k) => (
                    <button
                      key={k}
                      type="button"
                      className={`nx-segment-item ${sort === k ? "is-active" : ""}`}
                      aria-pressed={sort === k}
                      onClick={() => setSort(k)}
                    >
                      {k === "cpu" ? "CPU" : t("RAM")}
                    </button>
                  ))}
                </div>
                <label className="flex items-center gap-1 text-[12px] text-neutral-400">
                  <input type="checkbox" aria-label={t("Tree")} checked={tree} onChange={(e) => setTree(e.target.checked)} />
                  {t("Tree")}
                </label>
              </ListToolbar>
              {partial.size > 0 && (
                <SectionHint>
                  {t("Not provided by this host: {join}", { join: joinNames([...partial].map((c) => COLUMN_LABELS[c] ?? c)) })}
                </SectionHint>
              )}
              {skippedRows > 0 && <SectionHint>{t("{skippedRows} lines could not be parsed and were skipped.", { skippedRows })}</SectionHint>}
              {rows.length === 0 ? (
                <SectionHint>{queryText ? t("No matching processes.") : t("No processes found.")}</SectionHint>
              ) : (
                <div className="overflow-x-auto">
                  <table className="nx-table w-full text-[12px]">
                    <thead>
                      <tr>
                        <th>PID</th>
                        <th>{t("Name")}</th>
                        <th>{t("User")}</th>
                        <th title={CPU_TITLE}>CPU%</th>
                        <th>{t("RAM")}</th>
                        <th>{t("Uptime")}</th>
                        <th>{t("Status")}</th>
                        <th>{t("Listening port")}</th>
                        <th />
                      </tr>
                    </thead>
                    <tbody>
                      {paging.shown.map(({ process: p, depth, hasChildren, expanded }) => {
                        const ports = portsByPid.get(p.pid) ?? [];
                        return (
                          <tr key={p.pid} data-pid={p.pid} className={highlight === p.pid ? "is-focused" : undefined}>
                            <td className="nx-mono">{p.pid}</td>
                            <td title={p.command}>
                              <span className="inline-flex items-center gap-0.5" style={{ paddingLeft: depth * 14 }}>
                                {tree &&
                                  (hasChildren ? (
                                    <button
                                      type="button"
                                      className="nx-btn nx-btn-ghost nx-btn-xs"
                                      aria-label={`${expanded ? t("Collapse") : t("Expand")} ${p.pid}`}
                                      aria-expanded={expanded}
                                      onClick={() => toggle(p.pid)}
                                    >
                                      {expanded ? <IconChevronDown size={11} /> : <IconChevronRight size={11} />}
                                    </button>
                                  ) : (
                                    <span className="inline-block w-[22px]" />
                                  ))}
                                {p.name}
                              </span>
                            </td>
                            <td>{missing("user") ? "-" : p.user || "-"}</td>
                            <td className="nx-mono">{missing("cpu") ? "-" : p.cpu.toFixed(1)}</td>
                            <td className="nx-mono">
                              {missing("mem") ? "-" : `${p.mem.toFixed(1)}% · ${formatRss(p.rssKiB)}`}
                            </td>
                            <td>{missing("elapsed") ? "-" : formatElapsed(p)}</td>
                            <td>{p.zombie ? t("Zombie") : p.stat || "-"}</td>
                            <td>
                              {ports.length === 0
                                ? "-"
                                : ports.map((l) => (
                                    <span key={`${l.proto}|${l.address}|${l.port}`} className="mr-1 inline-flex items-center gap-0.5">
                                      {onShowPort ? (
                                        <button
                                          type="button"
                                          className="nx-link nx-mono"
                                          title={t("View in the port list")}
                                          aria-label={t("View port {port}", { port: l.port })}
                                          onClick={() => onShowPort(l.port)}
                                        >
                                          {l.port}
                                        </button>
                                      ) : (
                                        <span className="nx-mono">{l.port}</span>
                                      )}
                                      <button
                                        type="button"
                                        className="nx-btn nx-btn-ghost nx-btn-xs"
                                        aria-label={t("Forward and open {port}", { port: l.port })}
                                        onClick={() =>
                                          void forwardAndOpen({ sessionId, host: targetHostFor(l, listeners), port: l.port })
                                        }
                                      >
                                        {t("Forward and open")}
                                      </button>
                                    </span>
                                  ))}
                            </td>
                            <td className="whitespace-nowrap">
                              {p.pid > 1 && !isCriticalWindows(p, platform) && (
                                <>
                                  <button
                                    type="button"
                                    className="nx-btn nx-btn-ghost nx-btn-xs"
                                    aria-label={t("End process {pid}", { pid: p.pid })}
                                    title={p.zombie ? t("The zombie process has exited; end its parent process") : undefined}
                                    disabled={busyPid !== null || p.zombie}
                                    onClick={() => void kill(p, false)}
                                  >
                                    {t("End")}
                                  </button>
                                  <button
                                    type="button"
                                    className="nx-btn nx-btn-ghost nx-btn-xs"
                                    aria-label={t("Force quit process {pid}", { pid: p.pid })}
                                    disabled={busyPid !== null || p.zombie}
                                    onClick={() => void kill(p, true)}
                                  >
                                    {t("Force quit")}
                                  </button>
                                </>
                              )}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
              <Pager label={t("Process pagination")} page={paging.page} pages={paging.pages} onPage={paging.setPage} />
            </>
          )}
          {query.data?.truncated && <SectionHint>{t("There are many processes; only some are shown.")}</SectionHint>}
          {portsError && <SectionHint>{t("Failed to read ports, so the listening ports column is unavailable.")}</SectionHint>}
          {killMessage && (
            <p
              className={`m-0 whitespace-pre-wrap break-all text-[12px] ${killMessage.ok ? "text-green-300" : "text-red-300"}`}
              role="status"
            >
              {killMessage.text}
            </p>
          )}
        </>
      )}
    </HostSection>
  );
}
