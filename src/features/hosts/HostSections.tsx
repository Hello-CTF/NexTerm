// Sections of the host detail page. Each reads one existing API for one host and never connects on its own:
// listings that need a connection say so and wait for the user to open the workspace.

import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  connectAsset,
  DB_KIND_LABEL,
  dbKindOf,
  nextTabId,
  sessionStatusText,
  useSessionById,
  useUi,
  type Workspace,
} from "../../app/store";
import { dbApi, dockerApi, type Asset } from "../../ipc/commands";
import { createExecBatchId, execBatchApi, type ExecBatchHealthResult } from "../../ipc/execBatchApi";
import { describeError } from "../../ui/errorText";
import { IconActivity, IconBox, IconDatabase, IconPlay, IconRefresh, IconTerminal } from "../../ui/icons";
import { useBackgroundSessionsAccess } from "../terminal/backgroundSessionsAccess";
import { formatUptime } from "../fleet/format";
import { useInheritsJump } from "../explorer/groupInheritance";
import { databaseWorkspaceOf, hasJump, hasProxyCommand, hostAddress } from "./hostDetail";
import { t, translateMessage } from "../../i18n";
import { labeled } from "../../ui/listText";

const MAX_CONTAINERS = 12;
const MAX_SCHEMAS = 24;
const HEALTH_TIMEOUT_MS = 30_000;

export function HostSection({
  title,
  icon,
  actions,
  children,
  testId,
  className,
}: {
  title: string;
  icon: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  testId?: string;
  // className adds grid placement, such as spanning the whole row.
  className?: string;
}) {
  return (
    <section className={`nx-card flex min-w-0 flex-col gap-2 !p-3${className ? ` ${className}` : ""}`} aria-label={title} data-testid={testId}>
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <span className="shrink-0 text-neutral-500">{icon}</span>
        <h3 className="nx-card-title m-0">{title}</h3>
        <span className="nx-spacer" />
        {actions}
      </div>
      {children}
    </section>
  );
}

export function SectionHint({ children }: { children: ReactNode }) {
  return <p className="nx-hint m-0 text-[12px]">{children}</p>;
}

function isConnected(status: string | undefined): boolean {
  return status === "connected";
}

const TAB_KIND_LABEL: Record<string, string> = {
  terminal: t("Terminal"),
  files: t("Files"),
  log: t("Logs"),
  mount: t("Mount"),
  forward: t("Port forwarding"),
  docker: t("Containers"),
  background: t("Background sessions"),
};

// SessionsSection lists the host workspace's tabs; selecting one switches to it.
export function SessionsSection({ workspace }: { workspace: Workspace | undefined }) {
  const session = useSessionById(workspace?.sessionId);
  const backgroundAvailable = useBackgroundSessionsAccess(workspace);
  const setActiveTab = useUi((state) => state.setActiveTab);
  const tabs = workspace?.panes.flatMap((pane) => pane.tabs) ?? [];
  const openBackground = () => {
    if (!workspace?.sessionId) return;
    useUi.getState().addTab({
      id: `background-${workspace.id}`,
      kind: "background",
      title: t("Background sessions"),
      sessionId: workspace.sessionId,
      closable: true,
    });
  };
  const status = workspace?.restorePending ? t("Not connected") : workspace?.sessionId ? sessionStatusText(session?.status) : t("Not connected");
  return (
    <HostSection
      title={t("Sessions")}
      icon={<IconTerminal size={14} />}
      testId="host-sessions"
      actions={
        backgroundAvailable && workspace?.sessionId ? (
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" onClick={openBackground}>
            {t("Background sessions")}
          </button>
        ) : null
      }
    >
      {!workspace ? (
        <SectionHint>{t("The workspace for this host has not been opened yet.")}</SectionHint>
      ) : (
        <>
          <div className="flex min-w-0 items-baseline gap-1 text-[12px] text-neutral-400">
            <span className="min-w-0 truncate" title={workspace.title}>
              {t("Workspace \"{title}\"", { title: workspace.title })}</span>
            <span className="shrink-0">
              · <span data-testid="host-session-status">{status}</span>
            </span>
          </div>
          {tabs.length === 0 ? (
            <SectionHint>{t("No tabs in the workspace yet.")}</SectionHint>
          ) : (
            <ul className="m-0 flex list-none flex-col gap-0.5 p-0">
              {tabs.map((tab) => (
                <li key={tab.id}>
                  <button
                    type="button"
                    className="nx-row nx-row-oneline w-full text-left"
                    title={tab.title}
                    onClick={() => setActiveTab(tab.id)}
                  >
                    <span className="nx-row-name min-w-0 flex-auto truncate">{tab.title}</span>
                    <span className="nx-hint shrink-0 text-[11px]">{TAB_KIND_LABEL[tab.kind] ?? tab.kind}</span>
                  </button>
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </HostSection>
  );
}

// ContainersSection reads the host's containers through the workspace session; it needs a connected workspace.
export function ContainersSection({ workspace, visible }: { workspace: Workspace | undefined; visible: boolean }) {
  const session = useSessionById(workspace?.sessionId);
  const sessionId = workspace?.sessionId;
  const connected = Boolean(sessionId) && !workspace?.restorePending && isConnected(session?.status);
  const query = useQuery({
    queryKey: ["host-detail", "containers", sessionId],
    queryFn: () => dockerApi.ps(sessionId ?? ""),
    enabled: visible && connected,
    retry: false,
    staleTime: 15_000,
  });
  const openDocker = () => {
    if (!sessionId) return;
    useUi.getState().addTab({ id: nextTabId(`docker-${sessionId}`), kind: "docker", title: t("Containers"), sessionId, closable: true });
  };
  const containers = query.data ?? [];
  return (
    <HostSection
      title={t("Containers")}
      icon={<IconBox size={14} />}
      testId="host-containers"
      actions={
        connected ? (
          <>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-xs"
              aria-label={t("Refresh containers")}
              disabled={query.isFetching}
              onClick={() => void query.refetch()}
            >
              <IconRefresh size={11} className={query.isFetching ? "animate-spin" : ""} />
            </button>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" onClick={openDocker}>
              {t("Container management")}
            </button>
          </>
        ) : null
      }
    >
      {!connected ? (
        <SectionHint>{t("Open and connect the workspace to view containers.")}</SectionHint>
      ) : query.isError ? (
        <p className="m-0 text-[12px] text-red-300">{t("Could not read containers: {value}", { value: describeError(query.error) })}</p>
      ) : query.isPending ? (
        <SectionHint>{t("Reading containers…")}</SectionHint>
      ) : containers.length === 0 ? (
        <SectionHint>{t("No containers.")}</SectionHint>
      ) : (
        <>
          <ul className="m-0 flex list-none flex-col gap-1 p-0 text-[12px]">
            {containers.slice(0, MAX_CONTAINERS).map((container) => (
              <li key={container.id} className="flex min-w-0 items-center gap-2">
                <span
                  className={`nx-dot shrink-0 ${container.state === "running" ? "text-green-400" : "text-neutral-500"}`}
                  aria-hidden="true"
                />
                <span className="min-w-0 flex-auto truncate text-neutral-200" title={container.name}>
                  {container.name}
                </span>
                <span className="nx-hint min-w-0 max-w-[45%] shrink truncate text-[11px]" title={container.image}>
                  {container.image}
                </span>
                <span className="nx-hint shrink-0 text-[11px]">{container.state}</span>
              </li>
            ))}
          </ul>
          {containers.length > MAX_CONTAINERS && (
            <SectionHint>{t("{value} more containers; view them in container management.", { value: containers.length - MAX_CONTAINERS })}</SectionHint>
          )}
        </>
      )}
    </HostSection>
  );
}

// SchemaList reads the schemas of an open, connected database workspace.
function SchemaList({ connId, visible }: { connId: string; visible: boolean }) {
  const query = useQuery({
    queryKey: ["host-detail", "schemas", connId],
    queryFn: () => dbApi.schemas(connId),
    enabled: visible,
    retry: false,
    staleTime: 30_000,
  });
  if (query.isError) return <div className="text-[11.5px] text-red-300">{t("Could not read the database list: {value}", { value: describeError(query.error) })}</div>;
  if (query.isPending) return <div className="nx-hint text-[11.5px]">{t("Reading database list…")}</div>;
  const schemas = query.data ?? [];
  if (schemas.length === 0) return <div className="nx-hint text-[11.5px]">{t("No visible databases.")}</div>;
  return (
    <div className="flex flex-wrap gap-1" aria-label={t("Database list")}>
      {schemas.slice(0, MAX_SCHEMAS).map((schema) => (
        <span key={schema} className="nx-badge max-w-full truncate" title={schema}>
          {schema}
        </span>
      ))}
      {schemas.length > MAX_SCHEMAS && <span className="nx-hint text-[11px]">{t("Another {value}", { value: schemas.length - MAX_SCHEMAS })}</span>}
    </div>
  );
}

function DatabaseRow({ database, relation, visible }: { database: Asset; relation?: string; visible: boolean }) {
  const workspace = useUi((state) => databaseWorkspaceOf(state.workspaces, database.id));
  const dbKind = dbKindOf(database.kind);
  const open = Boolean(workspace?.connId) && !workspace?.restorePending;
  const address = hostAddress({ host: database.host, port: database.port, username: null });
  return (
    <li className="flex min-w-0 flex-col gap-1 border-t border-neutral-800/60 pt-1.5 first:border-t-0 first:pt-0">
      <div className="flex min-w-0 flex-wrap items-center gap-2 text-[12px]">
        <span className="min-w-0 max-w-full truncate font-medium text-neutral-100" title={database.name}>{database.name}</span>
        {dbKind && <span className="nx-badge shrink-0">{DB_KIND_LABEL[dbKind]}</span>}
        {address && <span className="nx-hint min-w-0 max-w-full truncate text-[11px]" title={address}>{address}</span>}
        {relation && <span className="nx-badge shrink-0">{relation}</span>}
        <span className="nx-spacer" />
        <span className={`shrink-0 text-[11px] ${open ? "text-green-300" : "text-neutral-500"}`}>{open ? t("Connected") : t("Not connected")}</span>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
          aria-label={`${open ? t("Switch to") : t("Open")} ${database.name}`}
          onClick={() => void connectAsset(database)}
        >
          <IconPlay size={11} />
          {open ? t("Switch") : t("Open")}
        </button>
      </div>
      {open && workspace?.connId && dbKind !== "redis" && <SchemaList connId={workspace.connId} visible={visible} />}
    </li>
  );
}

// DatabasesSection lists database assets on this host; an open connection also lists its schemas.
export function DatabasesSection({
  databases,
  relations,
  visible,
  emptyHint,
}: {
  databases: readonly Asset[];
  // relations maps a database id to why it is listed (same address or via this host).
  relations?: Readonly<Record<string, string>>;
  visible: boolean;
  emptyHint: string;
}) {
  return (
    <HostSection title={t("Databases")} icon={<IconDatabase size={14} />} testId="host-databases">
      {databases.length === 0 ? (
        <SectionHint>{emptyHint}</SectionHint>
      ) : (
        <ul className="m-0 flex list-none flex-col gap-1.5 p-0">
          {databases.map((database) => (
            <DatabaseRow key={database.id} database={database} relation={relations?.[database.id]} visible={visible} />
          ))}
        </ul>
      )}
    </HostSection>
  );
}

function percent(value: number | null | undefined): string {
  return value === null || value === undefined ? "—" : `${value.toFixed(1)}%`;
}

// SshHealthSection probes an SSH host on demand with the fleet health check; it reuses the open workspace session.
export function SshHealthSection({
  asset,
  workspace,
}: {
  asset: Asset;
  workspace: Workspace | undefined;
}) {
  const assetId = asset.id;
  const inheritsJump = useInheritsJump(asset);
  const viaJump = hasJump(asset) || inheritsJump;
  const session = useSessionById(workspace?.sessionId);
  const sessionId = isConnected(session?.status) ? session?.id : undefined;
  const [result, setResult] = useState<ExecBatchHealthResult | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [running, setRunning] = useState(false);
  const pending = useRef<{ batchId: string; assetId: string } | null>(null);

  // A different host or an unmounted page drops the pending probe and its result.
  useEffect(() => {
    setResult(null);
    setError(null);
    setRunning(false);
    return () => {
      const current = pending.current;
      pending.current = null;
      if (current) void execBatchApi.healthCancel(current.batchId).catch(() => undefined);
    };
  }, [assetId]);

  const probe = useCallback(async () => {
    if (pending.current) return;
    const request = { batchId: createExecBatchId(), assetId };
    pending.current = request;
    setRunning(true);
    setError(null);
    try {
      const batch = await execBatchApi.healthProbe({
        batchId: request.batchId,
        targets: [{ assetId, ...(sessionId ? { sessionId } : {}) }],
        timeoutMs: HEALTH_TIMEOUT_MS,
        maxConcurrent: 1,
        userStarted: true,
      });
      if (pending.current !== request) return;
      setResult(batch.results.find((item) => item.assetId === assetId) ?? null);
    } catch (cause) {
      if (pending.current === request) setError(describeError(cause));
    } finally {
      if (pending.current === request) {
        pending.current = null;
        setRunning(false);
      }
    }
  }, [assetId, sessionId]);

  const rows: { label: string; value: string }[] = result
    ? [
        { label: t("Load"), value: result.load1 == null ? "—" : `${result.load1.toFixed(2)} / ${result.load5?.toFixed(2) ?? "—"} / ${result.load15?.toFixed(2) ?? "—"}` },
        { label: t("RAM"), value: percent(result.memoryUsedPercent) },
        { label: t("Disk"), value: percent(result.diskUsedPercent) },
        { label: t("Uptime"), value: result.uptimeSeconds == null ? "—" : formatUptime(result.uptimeSeconds) },
      ]
    : [];
  return (
    <HostSection
      title={t("Metrics")}
      icon={<IconActivity size={14} />}
      testId="host-metrics"
      actions={
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={running} onClick={() => void probe()}>
          <IconRefresh size={11} className={running ? "animate-spin" : ""} />
          {result ? t("Recheck") : t("Check")}
        </button>
      }
    >
      {error ? (
        <p className="m-0 text-[12px] text-red-300">{t("Check failed: {error}", { error })}</p>
      ) : running && !result ? (
        <SectionHint>{t("Checking…")}</SectionHint>
      ) : !result ? (
        <>
          <SectionHint>
            {sessionId
              ? t("Reads load, memory, disk, and uptime through the current session.")
              : t("While not connected, only reachability is checked. Open a workspace to read load, memory, disk and uptime.")}
          </SectionHint>
          {viaJump && !sessionId && <SectionHint>{t("This host connects through a jump host, so checking will sign in to the jump host.")}</SectionHint>}
          {!viaJump && !sessionId && hasProxyCommand(asset) && <SectionHint>{t("This host connects through a ProxyCommand, so checking will run that command on this computer.")}</SectionHint>}
        </>
      ) : result.notChecked ? (
        <SectionHint>{t("Not checked automatically: reaching this host runs a command or signs in to a jump host.")}</SectionHint>
      ) : !result.reachable ? (
        <p className="m-0 text-[12px] text-red-300">{result.error ? t("Host unreachable: {error}", { error: translateMessage(result.error) }) : t("Host unreachable")}</p>
      ) : result.error ? (
        <div className="flex flex-col gap-1 text-[12px]">
          <span className="text-green-300">{t("Reachable")}</span>
          <span className="nx-hint">{translateMessage(result.error)}</span>
        </div>
      ) : (
        <>
          <dl className="m-0 grid grid-cols-2 gap-x-4 gap-y-1.5 text-[12px]">
            {rows.map((row) => (
              <div key={row.label} className="min-w-0">
                <dt className="nx-hint text-[11px]">{row.label}</dt>
                <dd className="m-0 break-words font-mono text-neutral-100">{row.value}</dd>
              </div>
            ))}
          </dl>
          {result.metricErrors?.map((item) => (
            <div key={item.metric} className="text-[11px] text-red-300">
              {labeled(item.metric, item.error)}
            </div>
          ))}
        </>
      )}
    </HostSection>
  );
}
