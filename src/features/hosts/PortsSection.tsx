import { useQuery } from "@tanstack/react-query";
import { useCallback, useMemo, useState } from "react";
import { useSessionById, type Workspace } from "../../app/store";
import { hostPortsApi, type HostListener } from "../../ipc/hostPortsApi";
import { describeError } from "../../ui/errorText";
import { IconNetwork, IconRefresh } from "../../ui/icons";
import { forwardAndOpen, targetHostFor } from "../preview/forwardAndOpen";
import { ConnectivityTest } from "./ConnectivityTest";
import { HostSection, SectionHint } from "./HostSections";
import { ListToolbar, Pager, useListFocus, usePaging, type ListFocus } from "./listControls";

import { isLoopback, PORT_SCOPES, SCOPE_LABELS, SCOPE_TITLES, type PortScope } from "./portScope";
import { t } from "../../i18n";
import { formatClock } from "../../ui/format";

// matchesListener tests a listener against every whitespace-separated term of the search, each of which may hit the
// port, protocol, bound address, process name or PID.
function matchesListener(listener: HostListener, terms: string[]): boolean {
  const fields = [String(listener.port), listener.proto, listener.address, listener.process ?? "", listener.pid === undefined ? "" : String(listener.pid)]
    .map((field) => field.toLowerCase());
  return terms.every((term) => fields.some((field) => field.includes(term)));
}

function listenerKey(listener: HostListener): string {
  return `${listener.proto}|${listener.address}|${listener.port}`;
}

// PortsSection lists the listening ports of a connected workspace's host. It reads only on demand, because the
// command runs on the host. focus asks it to show one port; onShowProcess opens the process that listens.
export function PortsSection({
  workspace,
  visible,
  hostName,
  focus,
  onShowProcess,
}: {
  workspace: Workspace | undefined;
  visible: boolean;
  hostName: string;
  focus?: ListFocus<number> | null;
  onShowProcess?: (pid: number) => void;
}) {
  const session = useSessionById(workspace?.sessionId);
  const sessionId = workspace?.sessionId;
  const connected = Boolean(sessionId) && !workspace?.restorePending && session?.status === "connected";
  // Manual refresh only: no automatic fetch, so opening the page never runs a command on the host.
  const query = useQuery({
    queryKey: ["host-detail", "ports", sessionId],
    queryFn: () => hostPortsApi.list({ sessionId: sessionId ?? "", processes: true }),
    enabled: false,
    retry: false,
  });
  const listeners = useMemo(() => query.data?.listeners ?? [], [query.data]);
  const [queryText, setQueryText] = useState("");
  const [scope, setScope] = useState<PortScope>("all");
  const matched = useMemo(() => {
    const terms = queryText.trim().toLowerCase().split(/\s+/).filter(Boolean);
    return listeners
      .filter((listener) => scope === "all" || (scope === "loopback") === isLoopback(listener.address))
      .filter((listener) => matchesListener(listener, terms))
      .sort((a, b) => a.port - b.port || a.address.localeCompare(b.address) || a.proto.localeCompare(b.proto));
  }, [listeners, queryText, scope]);
  const paging = usePaging(matched, `${queryText}|${scope}`);
  const clearFilters = useCallback(() => {
    setQueryText("");
    setScope("all");
  }, []);
  const highlight = useListFocus({
    focus,
    indexOf: (port) => matched.findIndex((listener) => listener.port === port),
    filtered: queryText !== "" || scope !== "all",
    clearFilters,
    setPage: paging.setPage,
    pageOf: paging.pageOf,
    rowSelector: useCallback((port: number) => `[data-testid="host-ports"] tr[data-port="${port}"]`, []),
  });
  const counts = useMemo(() => {
    const loopback = listeners.filter((listener) => isLoopback(listener.address)).length;
    return { all: listeners.length, exposed: listeners.length - loopback, loopback };
  }, [listeners]);

  return (
    <HostSection
      title={t("Ports")}
      icon={<IconNetwork size={14} />}
      testId="host-ports"
      actions={
        connected && visible ? (
          <>
            {query.dataUpdatedAt > 0 && (
              <span className="nx-hint text-[11px]">{t("Read at {toLocaleTimeString}", { toLocaleTimeString: formatClock(query.dataUpdatedAt) })}</span>
            )}
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-xs"
              aria-label={t("Refresh ports")}
              disabled={query.isFetching}
              onClick={() => void query.refetch()}
            >
              <IconRefresh size={11} className={query.isFetching ? "animate-spin" : ""} />
              {query.data ? t("Refresh") : t("Read")}
            </button>
          </>
        ) : null
      }
    >
      {!connected || !sessionId ? (
        <SectionHint>{t("Open and connect the workspace to view listening ports.")}</SectionHint>
      ) : (
        <>
          {query.isError ? (
            <p className="m-0 text-[12px] text-red-300">{t("Could not read ports: {value}", { value: describeError(query.error) })}</p>
          ) : !query.data ? (
            <SectionHint>{query.isFetching ? t("Reading listening ports…") : t("Click \"Read\" to view listening ports (this runs ss or netstat on the host).")}</SectionHint>
          ) : listeners.length === 0 ? (
            <SectionHint>{t("No listening ports found.")}</SectionHint>
          ) : (
            <>
              <ListToolbar
                label={t("Search ports")}
                placeholder={t("Search by port, address, process or PID; separate multiple conditions with spaces")}
                query={queryText}
                onQuery={setQueryText}
                total={listeners.length}
                matched={matched.length}
                unit={t("items")}
              >
                <div className="nx-segment" role="group" aria-label={t("Port range")}>
                  {PORT_SCOPES.map((key) => (
                    <button
                      key={key}
                      type="button"
                      className={`nx-segment-item ${scope === key ? "is-active" : ""}`}
                      aria-pressed={scope === key}
                      title={SCOPE_TITLES[key]}
                      onClick={() => setScope(key)}
                    >
                      {SCOPE_LABELS[key]} {counts[key]}
                    </button>
                  ))}
                </div>
              </ListToolbar>
              {matched.length === 0 ? (
                <SectionHint>{t("No matching ports.")}</SectionHint>
              ) : (
                <div className="overflow-x-auto">
                  <table className="nx-table w-full text-[12px]">
                    <thead>
                      <tr>
                        <th>{t("Ports")}</th>
                        <th>{t("Protocol")}</th>
                        <th>{t("Bind address")}</th>
                        <th>{t("Process")}</th>
                        <th />
                      </tr>
                    </thead>
                    <tbody>
                      {paging.shown.map((l) => (
                        <tr
                          key={listenerKey(l)}
                          data-port={l.port}
                          className={highlight === l.port ? "is-focused" : undefined}
                        >
                          <td className="nx-mono">{l.port}</td>
                          <td>{l.proto}</td>
                          <td className="nx-mono">
                            {l.address}
                            {isLoopback(l.address) && <span className="nx-badge ml-1.5">{t("This machine only")}</span>}
                          </td>
                          <td>
                            {l.process || l.pid !== undefined ? (
                              <span className="inline-flex items-center gap-1">
                                <span>{l.process ?? "-"}</span>
                                {l.pid !== undefined &&
                                  (onShowProcess ? (
                                    <button
                                      type="button"
                                      className="nx-link nx-mono"
                                      title={t("View in the process list")}
                                      aria-label={t("View process {pid}", { pid: l.pid })}
                                      onClick={() => onShowProcess(l.pid as number)}
                                    >
                                      {l.pid}
                                    </button>
                                  ) : (
                                    <span className="nx-mono">({l.pid})</span>
                                  ))}
                              </span>
                            ) : (
                              "-"
                            )}
                          </td>
                          <td className="whitespace-nowrap text-right">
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
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
              <Pager label={t("Port pagination")} page={paging.page} pages={paging.pages} onPage={paging.setPage} />
            </>
          )}
          <SectionHint>{t("When run as a non-root user, lsof/ss can only list ports of the current user's processes, so the process column may be empty.")}</SectionHint>
          {query.data?.truncated && <SectionHint>{t("There are many ports; only some are shown.")}</SectionHint>}
          <ConnectivityTest sessionId={sessionId} hostName={hostName} assetId={workspace?.assetId} />
        </>
      )}
    </HostSection>
  );
}
