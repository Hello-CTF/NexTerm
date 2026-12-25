import { useEffect, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { kubeApi, type KubeExecPlugin, type KubeResource, type KubeResourceRef, type KubeRow } from "../../ipc/kubeApi";
import { WEB } from "../../ipc/env";
import { useUi } from "../../app/store";
import { ask, promptText } from "../../ui/dialogs";
import { describeError, isConnectionUnconfirmed } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { t, translateMessage } from "../../i18n";
import { ProductionConfirmationDialog } from "../execbatch/ProductionConfirmationDialog";
import { ProductionEnvironmentBadge } from "../production/ProductionWarning";
import { useAssetProductionClassification } from "../production/productionSettings";
import type { KubeProductionChallenge } from "../production/productionChallenge";
import { KubeExec, KubeLogs } from "./KubeStreams";
import {
  PODS,
  cellText,
  getKubeChallenge,
  isRestartable,
  isScalable,
  kubeConfirmation,
  orderResources,
  resourceKey,
  resourceLabel,
  sameResource,
} from "./kubeModel";
import { useKubeTable } from "./useKubeTable";
import { KubeCreateDialog, KubeEditDialog, type ProductionChallengeHandler } from "./KubeYamlDialogs";
import { KubePortForward } from "./KubePortForward";
import { firstPort } from "./kubeForward";
import { KubeHelm } from "./KubeHelm";
import { KubeSignIn } from "./KubeSignIn";
import { clearKubeFocus, requestKubeConnect, takeKubeConnect, useKubeConnect, useKubeFocus, type KubeFocusTarget } from "./kubeFocus";
import { disabledReasonProps } from "../../app/disabledReason";
import { formatClock } from "../../ui/format";
import { tabListKeys } from "../../ui/rovingKeys";

const SERVICES: KubeResourceRef = { group: "", version: "v1", resource: "services" };

const ALL_NAMESPACES = "*";

// execPluginOf reads the exec plugin a cluster asks to run before it may sign in on this machine.
function execPluginOf(cause: unknown): KubeExecPlugin | null {
  if (!cause || typeof cause !== "object") return null;
  const { code, detail } = cause as { code?: unknown; detail?: unknown };
  if (code !== "needs_confirm" || !detail || typeof detail !== "object") return null;
  const { kind, plugin } = detail as { kind?: unknown; plugin?: KubeExecPlugin };
  if (kind !== "kube_exec_plugin_approval" || !plugin || typeof plugin.command !== "string") return null;
  const list = (value: unknown) => (Array.isArray(value) ? value.map(String) : []);
  return { command: plugin.command, args: list(plugin.args), env: list(plugin.env), hash: String(plugin.hash ?? "") };
}

type DetailTab = "yaml" | "events" | "logs" | "shell";

interface PendingProduction {
  challenge: KubeProductionChallenge;
  summary: string;
  retry: (environmentNames: string[]) => void;
}

// KubePanel is the asset-bound cluster view: a namespace and kind picker, the server-side table of the chosen kind
// (watched while visible) and the details of the selected object.
export function KubePanel({ assetId, visible }: { assetId: string; visible: boolean }) {
  const pushToast = useUi((state) => state.pushToast);
  const production = useAssetProductionClassification(assetId);
  const info = useQuery({ queryKey: ["kube-info", assetId], queryFn: () => kubeApi.info(assetId, false, takeKubeConnect(assetId)), retry: false, refetchOnWindowFocus: false });
  const namespaces = useQuery({
    queryKey: ["kube-namespaces", assetId],
    queryFn: () => kubeApi.namespaces(assetId),
    retry: false,
    refetchOnWindowFocus: false,
    enabled: info.isSuccess,
  });
  const [namespace, setNamespace] = useState<string | null>(null);
  const [resource, setResource] = useState<KubeResourceRef>(PODS);
  const [filter, setFilter] = useState("");
  const [selectedUid, setSelectedUid] = useState<string | null>(null);
  const [pending, setPending] = useState<PendingProduction | null>(null);
  const [yamlDialog, setYamlDialog] = useState<"edit" | "create" | "forward" | null>(null);
  const [view, setView] = useState<"resources" | "helm">("resources");
  // An object asked for from outside the tab (a cross-cluster search hit), selected once its kind is listed.
  const focus = useKubeFocus((state) => state.requests[assetId]);
  const [pendingObject, setPendingObject] = useState<KubeFocusTarget | null>(null);
  const challengeYaml: ProductionChallengeHandler = (challenge, summary, retry) => setPending({ challenge, summary, retry });

  const currentNamespace = namespace ?? info.data?.defaultNamespace ?? "default";
  const resources = useMemo(() => info.data?.resources ?? [], [info.data]);
  const current: KubeResource | undefined = resources.find((item) => sameResource(item, resource));
  const listNamespace = current && !current.namespaced ? "" : currentNamespace === ALL_NAMESPACES ? "" : currentNamespace;
  const table = useKubeTable(assetId, info.isSuccess ? resource : null, listNamespace, visible && view === "resources");
  const selected = table.rows.find((row) => row.uid === selectedUid) ?? null;
  // Permissions are checked in the namespace of the selected object, so "All namespaces" does not ask for cluster-wide rights.
  const accessNamespace = selected?.namespace ?? listNamespace;
  const access = useQuery({
    queryKey: ["kube-access", assetId, resourceKey(resource), accessNamespace],
    queryFn: () => kubeApi.access(assetId, resource, accessNamespace),
    enabled: info.isSuccess,
    retry: false,
    refetchOnWindowFocus: false,
  });

  const rows = useMemo(() => {
    const needle = filter.trim().toLowerCase();
    if (!needle) return table.rows;
    return table.rows.filter((row) => `${row.namespace ?? ""}/${row.name}`.toLowerCase().includes(needle));
  }, [table.rows, filter]);
  // On a short touch pane the panel scrolls; the details of the row just chosen come into view.
  const detailRef = useRef<HTMLDivElement>(null);
  const detailUid = selected?.uid;
  useEffect(() => {
    if (detailUid) detailRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [detailUid]);
  useEffect(() => setSelectedUid(null), [resource, listNamespace]);
  useEffect(() => {
    if (!focus) return;
    clearKubeFocus(assetId, focus.nonce);
    setView("resources");
    setResource(focus.resource);
    if (focus.namespace) setNamespace(focus.namespace);
    setFilter("");
    setPendingObject({ resource: focus.resource, namespace: focus.namespace, name: focus.name });
  }, [assetId, focus]);
  // Declared after the reset above, so a selection made in the same commit as a kind change survives it.
  useEffect(() => {
    if (!pendingObject || table.loading || table.listedKey !== `${resourceKey(resource)}|${listNamespace}`) return;
    if (!sameResource(pendingObject.resource, resource)) return;
    const row = table.rows.find((item) => item.name === pendingObject.name && (item.namespace ?? "") === pendingObject.namespace);
    setPendingObject(null);
    if (row) setSelectedUid(row.uid);
    else pushToast("info", t("{name} is not in the list: it may be gone, or beyond the rows shown", { name: pendingObject.name }));
  }, [pendingObject, table.loading, table.listedKey, table.rows, resource, listNamespace, pushToast]);

  // Opening the cluster again while its tab is there connects anew; a tab that just mounted joins its first read.
  const connectRequest = useKubeConnect((state) => state.requests[assetId]);
  const refetchInfo = info.refetch;
  const { reload: reloadTable, unconfirmed: tableRefused } = table;
  useEffect(() => {
    if (connectRequest === undefined) return;
    void refetchInfo({ cancelRefetch: false }).then((result) => {
      if (tableRefused && result.isSuccess) reloadTable();
    });
  }, [connectRequest, refetchInfo, reloadTable, tableRefused]);

  // A retry after an error is a new connection, during which the plugin may ask for a sign-in too.
  if (info.isLoading || (info.error && info.isFetching)) {
    return (
      <div className="flex flex-col gap-2 p-4 text-sm text-neutral-400">
        <div>{t("Connecting to the cluster…")}</div>
        <KubeSignIn assetId={assetId} />
      </div>
    );
  }
  const plugin = execPluginOf(info.error);
  if (plugin) {
    return (
      <div className="flex max-w-xl flex-col items-start gap-2 p-4 text-sm" data-testid="kube-exec-plugin">
        <div>{t("This cluster's kubeconfig signs in by running a program on this computer. Allow it only if you trust this command:")}</div>
        <pre className="w-full whitespace-pre-wrap break-all rounded bg-neutral-950 p-2 font-mono text-[11px] text-neutral-200">
          {[plugin.command, ...plugin.args].join(" ")}
        </pre>
        {plugin.env.length > 0 && (
          <>
            <div>{t("It runs with these environment variables from the kubeconfig:")}</div>
            <pre
              className="w-full whitespace-pre-wrap break-all rounded bg-neutral-950 p-2 font-mono text-[11px] text-neutral-200"
              data-testid="kube-exec-plugin-env"
            >
              {plugin.env.join("\n")}
            </pre>
          </>
        )}
        <div className="flex gap-2">
          <button
            type="button"
            className="nx-btn nx-btn-primary"
            onClick={() =>
              void kubeApi
                .approveExecPlugin(plugin.command, plugin.args, plugin.env)
                .then(() => requestKubeConnect(assetId))
                .catch((cause) => pushToast("error", describeError(cause)))
            }
          >
            {t("Allow on this computer")}
          </button>
        </div>
      </div>
    );
  }
  const unconfirmed = info.error ? isConnectionUnconfirmed(info.error) : table.unconfirmed;
  if (info.error || unconfirmed) {
    return (
      <div className="flex flex-col items-start gap-2 p-4 text-sm">
        <div className={`select-text whitespace-pre-wrap break-words ${unconfirmed ? "text-amber-300" : "text-red-300"}`}>
          {info.error ? describeError(info.error) : table.error}
        </div>
        <button type="button" className={`nx-btn ${unconfirmed ? "nx-btn-primary" : "nx-btn-outline"}`} onClick={() => requestKubeConnect(assetId)}>
          {unconfirmed ? t("Connect") : t("Retry")}
        </button>
      </div>
    );
  }

  const { common, other } = orderResources(resources);
  const kindOptions = [...common, ...other].map((item) => ({ value: resourceKey(item), label: resourceLabel(item) }));
  const namespaceOptions = [
    { value: ALL_NAMESPACES, label: t("All namespaces") },
    ...(namespaces.data ?? (currentNamespace !== ALL_NAMESPACES ? [currentNamespace] : [])).map((name) => ({ value: name, label: name })),
  ];
  const can = access.data ?? { delete: true, patch: true, scale: true, exec: true, logs: true, portForward: true, checked: false };
  const chooseNamespace = (value: string) => {
    setPendingObject(null);
    setNamespace(value);
  };
  const forwardKind = sameResource(resource, PODS) ? "pod" : sameResource(resource, SERVICES) ? "service" : null;

  // guarded runs a mutating action; a production challenge opens the typed confirmation and runs it again.
  const guarded = (summary: string, run: (confirmation?: unknown) => Promise<unknown>, done: string) => {
    const attempt = (confirmation?: unknown) => {
      run(confirmation)
        .then(() => pushToast("success", done))
        .catch((cause) => {
          const challenge = getKubeChallenge(cause);
          if (challenge) {
            setPending({ challenge, summary, retry: (names) => attempt(kubeConfirmation(challenge, names)) });
            return;
          }
          pushToast("error", describeError(cause));
        });
    };
    attempt();
  };

  const deleteRow = async (row: KubeRow) => {
    const label = `${current?.kind ?? resource.resource} ${row.namespace ? `${row.namespace}/` : ""}${row.name}`;
    if (!(await ask(t("Delete {label}? This cannot be undone.", { label }), { kind: "warning", confirmLabel: t("Delete") }))) return;
    guarded(`kubectl delete ${resource.resource} ${row.name}`, (confirmation) => kubeApi.delete(assetId, resource, row.namespace ?? "", row.name, confirmation), t("Deleted {name}", { name: row.name }));
  };
  const scaleRow = async (row: KubeRow) => {
    let current: number;
    try {
      current = await kubeApi.replicas(assetId, resource, row.namespace ?? "", row.name);
    } catch (cause) {
      pushToast("error", describeError(cause));
      return;
    }
    const value = await promptText(t("Replicas for {name}", { name: row.name }), String(current));
    if (value === null) return;
    const replicas = Number(value.trim());
    if (!Number.isInteger(replicas) || replicas < 0) {
      pushToast("error", t("The replica count must be a whole number of 0 or more"));
      return;
    }
    if (replicas === current) return;
    // Scaling down stops pods; scaling to zero stops all of them.
    if (replicas < current) {
      const question =
        replicas === 0
          ? t("Scale {name} to 0? All of its pods will be stopped.", { name: row.name })
          : t("Scale {name} down from {current} to {replicas}? The extra pods will be stopped.", { name: row.name, current, replicas });
      if (!(await ask(question, { kind: "warning", confirmLabel: t("Scale replicas") }))) return;
    }
    guarded(`kubectl scale ${resource.resource} ${row.name} --replicas=${replicas}`, (confirmation) => kubeApi.scale(assetId, resource, row.namespace ?? "", row.name, replicas, confirmation), t("Scaled {name} to {replicas}", { name: row.name, replicas }));
  };
  const restartRow = async (row: KubeRow) => {
    if (!(await ask(t("Restart the pods of {name}?", { name: row.name }), { kind: "warning", confirmLabel: t("Restart"), danger: false }))) return;
    guarded(`kubectl rollout restart ${resource.resource} ${row.name}`, (confirmation) => kubeApi.restart(assetId, resource, row.namespace ?? "", row.name, confirmation), t("Restarted {name}", { name: row.name }));
  };

  const denied = t("Your cluster permissions do not allow this");
  return (
    <div className="flex h-full min-h-0 flex-col gap-2 p-3 text-sm pointer-coarse:overflow-y-auto" data-testid="kube-panel">
      <KubeSignIn assetId={assetId} />
      <div className="flex flex-wrap items-center gap-2">
        {production && <ProductionEnvironmentBadge environment={production.environment} production={production.production} />}
        <span className="text-xs text-neutral-500">{info.data?.version}</span>
        <button type="button" className="nx-btn nx-btn-outline" aria-pressed={view === "helm"} onClick={() => setView(view === "helm" ? "resources" : "helm")}>
          {view === "helm" ? t("Resources") : t("Helm releases")}
        </button>
        {view === "helm" && <Select ariaLabel={t("Namespace")} value={currentNamespace} options={namespaceOptions} onChange={chooseNamespace} />}
      </div>
      {view === "helm" && (
        <KubeHelm assetId={assetId} namespace={currentNamespace === ALL_NAMESPACES ? "" : currentNamespace} onProductionChallenge={challengeYaml} />
      )}
      {view === "resources" && (
        <>
          <div className="flex flex-wrap items-center gap-2">
            <Select
              ariaLabel={t("Resource kind")}
              value={resourceKey(resource)}
              options={kindOptions}
              onChange={(key) => {
                const next = resources.find((item) => resourceKey(item) === key);
                if (!next) return;
                // The user's own choice replaces an object a search asked for that is not listed yet.
                setPendingObject(null);
                setResource({ group: next.group, version: next.version, resource: next.resource });
              }}
            />
            {(!current || current.namespaced) && (
              <Select ariaLabel={t("Namespace")} value={currentNamespace} options={namespaceOptions} onChange={chooseNamespace} />
            )}
            <input className="nx-input w-48" placeholder={t("Filter by name")} aria-label={t("Filter by name")} value={filter} onChange={(event) => setFilter(event.target.value)} />
            <button type="button" className="nx-btn nx-btn-outline" onClick={table.reload}>{t("Refresh")}</button>
            <button type="button" className="nx-btn nx-btn-outline" onClick={() => setYamlDialog("create")}>{t("Create from YAML")}</button>
            {table.loading && <span className="text-xs text-neutral-500">{t("Loading…")}</span>}
            {table.watchError && <span className="text-xs text-amber-300">{table.watchError}</span>}
            {table.retryAt !== null && (
              <span className="text-xs text-amber-300" data-testid="kube-retrying">
                {t("Retrying at {time}", { time: formatClock(table.retryAt) })}
              </span>
            )}
          </div>
          {info.data?.partialErrors && info.data.partialErrors.length > 0 && (
            <div className="text-xs text-amber-300">{t("Some API groups could not be read: {groups}", { groups: info.data.partialErrors.join(", ") })}</div>
          )}
          {table.error && <div className="whitespace-pre-wrap break-words text-xs text-red-300">{translateMessage(table.error)}</div>}
          {table.truncated && <div className="text-xs text-amber-300">{t("Only the first rows are shown; narrow the namespace to see the rest")}</div>}
          <div className="min-h-0 flex-1 overflow-auto rounded border border-neutral-800 pointer-coarse:min-h-44">
            <table className="w-full text-left text-xs pointer-coarse:[&_td]:h-10" data-testid="kube-table">
              <thead className="sticky top-0 bg-neutral-900">
                <tr>
                  {listNamespace === "" && current?.namespaced && <th className="whitespace-nowrap px-2 py-1">{t("Namespace")}</th>}
                  {table.columns.filter((column) => column.priority === 0).map((column) => (
                    <th key={column.name} className="whitespace-nowrap px-2 py-1" title={column.description}>{column.name}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => (
                  <tr
                    key={row.uid}
                    tabIndex={0}
                    aria-selected={row.uid === selectedUid}
                    className={`cursor-pointer border-t border-neutral-800/60 ${row.uid === selectedUid ? "bg-neutral-800" : "hover:bg-neutral-900"}`}
                    onClick={() => setSelectedUid(row.uid)}
                    onKeyDown={(event) => {
                      if (event.key === "Enter") setSelectedUid(row.uid);
                      if (event.key === "ArrowDown") (event.currentTarget.nextElementSibling as HTMLElement | null)?.focus();
                      if (event.key === "ArrowUp") (event.currentTarget.previousElementSibling as HTMLElement | null)?.focus();
                    }}
                  >
                    {listNamespace === "" && current?.namespaced && <td className="whitespace-nowrap px-2 py-1 text-neutral-400">{row.namespace}</td>}
                    {table.columns.map((column, index) => column.priority === 0 && (
                      <td key={column.name} className="whitespace-nowrap px-2 py-1">{cellText(row.cells[index])}</td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
            {!table.loading && !table.error && rows.length === 0 && <div className="p-3 text-xs text-neutral-500">{t("No resources")}</div>}
          </div>
          {selected && (
            <div ref={detailRef} className="flex h-[45%] min-h-0 flex-col gap-2 rounded border border-neutral-800 p-2 pointer-coarse:min-h-72 pointer-coarse:shrink-0">
              <div className="flex items-center gap-2 pointer-coarse:flex-wrap">
                <span className="min-w-0 flex-1 truncate font-medium pointer-coarse:min-w-40" title={`${selected.namespace ? `${selected.namespace}/` : ""}${selected.name}`}>
                  {selected.namespace ? `${selected.namespace}/` : ""}
                  {selected.name}
                </span>
                <button type="button" className="nx-btn nx-btn-outline" {...disabledReasonProps(can.patch, denied)} onClick={() => setYamlDialog("edit")}>{t("Edit")}</button>
                {/* Port forwarding is desktop only: in the browser its port would open on the NexTerm host. */}
                {forwardKind && !WEB && (
                  <button type="button" className="nx-btn nx-btn-outline" {...disabledReasonProps(can.portForward, denied)} onClick={() => setYamlDialog("forward")}>{t("Port forward")}</button>
                )}
                {isScalable(resource) && (
                  <button type="button" className="nx-btn nx-btn-outline" {...disabledReasonProps(can.scale, denied)} onClick={() => void scaleRow(selected)}>{t("Scale replicas")}</button>
                )}
                {isRestartable(resource) && (
                  <button type="button" className="nx-btn nx-btn-outline" {...disabledReasonProps(can.patch, denied)} onClick={() => void restartRow(selected)}>{t("Restart")}</button>
                )}
                <button type="button" className="nx-btn nx-btn-danger" {...disabledReasonProps(can.delete, denied)} onClick={() => void deleteRow(selected)}>{t("Delete")}</button>
                <button type="button" className="nx-btn nx-btn-ghost" aria-label={t("Close details")} onClick={() => setSelectedUid(null)}>×</button>
              </div>
              <KubeDetail
                key={selected.uid}
                assetId={assetId}
                resource={resource}
                row={selected}
                canExec={can.exec}
                canLogs={can.logs}
                onProductionChallenge={(challenge, retry) => setPending({ challenge, summary: `kubectl exec ${selected.name}`, retry })}
              />
            </div>
          )}
        </>
      )}
      {yamlDialog === "edit" && selected && (
        <KubeEditDialog
          assetId={assetId}
          resource={resource}
          namespace={selected.namespace ?? ""}
          name={selected.name}
          onClose={() => setYamlDialog(null)}
          onProductionChallenge={challengeYaml}
        />
      )}
      {yamlDialog === "forward" && selected && forwardKind && (
        <KubePortForward
          assetId={assetId}
          namespace={selected.namespace ?? ""}
          kind={forwardKind}
          name={selected.name}
          defaultPort={firstPort(table.columns, selected.cells)}
          onClose={() => setYamlDialog(null)}
          onProductionChallenge={challengeYaml}
        />
      )}
      {yamlDialog === "create" && (
        <KubeCreateDialog
          assetId={assetId}
          namespace={currentNamespace === ALL_NAMESPACES ? "" : currentNamespace}
          onClose={() => setYamlDialog(null)}
          onProductionChallenge={challengeYaml}
        />
      )}
      {pending && (
        <ProductionConfirmationDialog
          challenge={pending.challenge}
          contentHash={pending.challenge.commandHash}
          command={pending.summary}
          onCancel={() => setPending(null)}
          onConfirm={(names) => {
            const current = pending;
            setPending(null);
            current.retry(names);
          }}
        />
      )}
    </div>
  );
}

function KubeDetail({
  assetId,
  resource,
  row,
  canExec,
  canLogs,
  onProductionChallenge,
}: {
  assetId: string;
  resource: KubeResourceRef;
  row: KubeRow;
  canExec: boolean;
  canLogs: boolean;
  onProductionChallenge: (challenge: KubeProductionChallenge, retry: (environmentNames: string[]) => void) => void;
}) {
  const isPod = sameResource(resource, PODS);
  const [tab, setTab] = useState<DetailTab>("yaml");
  const namespace = row.namespace ?? "";
  const yaml = useQuery({
    queryKey: ["kube-yaml", assetId, resourceKey(resource), namespace, row.name],
    queryFn: () => kubeApi.get(assetId, resource, namespace, row.name),
    enabled: tab === "yaml",
    retry: false,
  });
  const events = useQuery({
    queryKey: ["kube-events", assetId, row.uid],
    queryFn: () => kubeApi.events(assetId, namespace, row.uid),
    enabled: tab === "events",
    retry: false,
  });
  const containers = useQuery({
    queryKey: ["kube-containers", assetId, namespace, row.name],
    queryFn: () => kubeApi.containers(assetId, namespace, row.name),
    enabled: isPod && (tab === "logs" || tab === "shell"),
    retry: false,
  });
  const tabs: { id: DetailTab; label: string; disabled?: boolean }[] = [
    { id: "yaml", label: t("YAML") },
    { id: "events", label: t("Events") },
    ...(isPod ? [{ id: "logs" as const, label: t("Logs"), disabled: !canLogs }, { id: "shell" as const, label: t("Shell"), disabled: !canExec }] : []),
  ];
  const containerNames = containers.data?.containers ?? [];
  // The permissions can take away the open tab; the list then stays reachable by its first tab that is left.
  const tabStop = (tabs.find((item) => item.id === tab && !item.disabled) ?? tabs.find((item) => !item.disabled))?.id;
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2">
      {/* The arrows only move the focus: opening Logs starts a stream and leaving Shell ends it. */}
      <div role="tablist" className="flex gap-1" onKeyDown={(event) => tabListKeys(event, { activate: false })}>
        {tabs.map((item) => (
          <button
            key={item.id}
            type="button"
            role="tab"
            aria-selected={tab === item.id}
            tabIndex={tabStop === item.id ? 0 : -1}
            disabled={item.disabled}
            title={item.disabled ? t("Your cluster permissions do not allow this") : undefined}
            className={`nx-btn ${tab === item.id ? "nx-btn-primary" : "nx-btn-ghost"}`}
            onClick={() => setTab(item.id)}
          >
            {item.label}
          </button>
        ))}
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        {tab === "yaml" &&
          (yaml.error ? (
            <div className="text-xs text-red-300">{describeError(yaml.error)}</div>
          ) : (
            <pre data-testid="kube-yaml" className="whitespace-pre rounded bg-neutral-950 p-2 font-mono text-[11px] text-neutral-200">{yaml.data ?? t("Loading…")}</pre>
          ))}
        {tab === "events" &&
          (events.error ? (
            <div className="text-xs text-red-300">{describeError(events.error)}</div>
          ) : events.data && events.data.length === 0 ? (
            <div className="text-xs text-neutral-500">{t("No events")}</div>
          ) : (
            <ul className="space-y-1 text-xs">
              {(events.data ?? []).map((event, index) => (
                <li key={index} className={event.type === "Warning" ? "text-amber-300" : "text-neutral-300"}>
                  <span className="text-neutral-500">{event.last}</span> {event.reason}
                  {event.count > 1 ? ` ×${event.count}` : ""}: {event.message}
                </li>
              ))}
            </ul>
          ))}
        {tab === "logs" && containers.data && <KubeLogs assetId={assetId} namespace={namespace} pod={row.name} containers={containerNames} />}
        {tab === "shell" && containers.data && (
          <KubeExec assetId={assetId} namespace={namespace} pod={row.name} containers={containerNames} onProductionChallenge={onProductionChallenge} />
        )}
        {(tab === "logs" || tab === "shell") && containers.error && <div className="text-xs text-red-300">{describeError(containers.error)}</div>}
      </div>
    </div>
  );
}
