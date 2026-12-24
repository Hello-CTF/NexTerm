import { call } from "./commands";
import { createJsonChannel, disposeChannel } from "./events";
import type {
  KubeAccess,
  KubeApplyRequest,
  KubeCreateRequest,
  KubeClusterInfo,
  KubeconfigContext,
  KubeEvent,
  KubePodContainers,
  KubeResourceRef,
  KubeRow,
  KubeTable,
} from "./generated/types";
import { bytesToBase64 } from "../ui/base64";

export type { KubeAccess, KubeClusterInfo, KubeconfigContext, KubeEvent, KubePodContainers, KubeResourceRef, KubeRow, KubeTable };
export type {
  HelmPlanObject,
  HelmRelease,
  HelmReleaseDetail,
  HelmReleaseList,
  HelmUninstallPlan,
  HelmUninstallResult,
  KubeClusterSummary,
  KubeSearchQuery,
  KubeSearchResult,
  KubeApplyResult,
  KubeCreateItem,
  KubeCreateResult,
  KubeExecPlugin,
  KubeResource,
} from "./generated/types";

// The asset kind of a Kubernetes cluster. "kubernetes" is the older inventory record kind and never connects.
export const KUBE_ASSET_KIND = "k8s";

// Events of a watch, log or exec stream. A watch sends ADDED/MODIFIED/DELETED rows and ends with RESYNC; logs and exec
// send data and end with end (exec carries the exit code).
export interface KubeStreamEvent {
  type: "ADDED" | "MODIFIED" | "DELETED" | "RESYNC" | "data" | "end";
  rows?: KubeRow[];
  data?: string;
  code?: number;
  message?: string;
}

export interface KubeStream {
  streamId: string;
  close: () => void;
}

function parseEvent(raw: Record<string, unknown>): KubeStreamEvent | null {
  return typeof raw.type === "string" ? (raw as unknown as KubeStreamEvent) : null;
}

// openStream calls a stream command with a fresh JSON channel. close() ends the stream and releases the channel; it is
// safe to call more than once and after the stream ended.
async function openStream(
  start: (channel: unknown) => Promise<{ streamId: string }>,
  onEvent: (event: KubeStreamEvent) => void,
): Promise<KubeStream> {
  let closed = false;
  let streamId = "";
  const channel = createJsonChannel((raw) => {
    if (closed) return;
    const event = parseEvent(raw);
    if (event) onEvent(event);
  });
  const close = () => {
    if (closed) return;
    closed = true;
    if (streamId) void call("kube_stream_close", { streamId }).catch(() => undefined);
    disposeChannel(channel);
  };
  try {
    streamId = (await start(channel)).streamId;
  } catch (error) {
    closed = true;
    disposeChannel(channel);
    throw error;
  }
  if (closed) void call("kube_stream_close", { streamId }).catch(() => undefined);
  return { streamId, close };
}

export function decodeStreamData(event: KubeStreamEvent): Uint8Array {
  if (!event.data) return new Uint8Array();
  const binary = atob(event.data);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

export const kubeApi = {
  parseKubeconfig: (kubeconfig: string) => call("kube_kubeconfig_parse", { kubeconfig }),
  approveExecPlugin: (command: string, args: string[], env: string[] = []) => call("kube_exec_plugin_approve", { command, args, env }),
  // connect says that the user opens the cluster now; without it a cluster nobody connected to here is refused.
  info: (assetId: string, refresh = false, connect = false) =>
    call("kube_info", connect ? { assetId, refresh, connect } : { assetId, refresh }),
  namespaces: (assetId: string) => call("kube_namespaces", { assetId }),
  // overview reads the health summary of the given clusters, or of every cluster asset when none are given.
  overview: (assetIds?: string[]) => call("kube_overview", assetIds && assetIds.length > 0 ? { assetIds } : {}),
  search: (query: { kind: string; namespace?: string; name: string; assetIds?: string[] }) => call("kube_search", query),
  helmReleases: (assetId: string, namespace: string) => call("kube_helm_releases", { assetId, namespace }),
  helmHistory: (assetId: string, namespace: string, name: string) => call("kube_helm_history", { assetId, namespace, name }),
  helmRelease: (assetId: string, namespace: string, name: string, revision = 0) =>
    call("kube_helm_release", { assetId, namespace, name, ...(revision > 0 ? { revision } : {}) }),
  helmUninstallPlan: (assetId: string, namespace: string, name: string) => call("kube_helm_uninstall_plan", { assetId, namespace, name }),
  helmUninstall: (assetId: string, namespace: string, name: string, digest: string, confirmWide: boolean, productionConfirmation?: unknown) =>
    call("kube_helm_uninstall", { assetId, namespace, name, digest, confirmWide, productionConfirmation }),
  list: (assetId: string, resource: KubeResourceRef, namespace: string) => call("kube_list", { assetId, resource, namespace }),
  get: (assetId: string, resource: KubeResourceRef, namespace: string, name: string) =>
    call("kube_get", { assetId, resource, namespace, name }),
  editYaml: (assetId: string, resource: KubeResourceRef, namespace: string, name: string) =>
    call("kube_edit_yaml", { assetId, resource, namespace, name }),
  apply: (request: KubeApplyRequest) => call("kube_apply", request),
  create: (request: KubeCreateRequest) => call("kube_create", request),
  events: (assetId: string, namespace: string, uid: string) => call("kube_events", { assetId, namespace, uid }),
  access: (assetId: string, resource: KubeResourceRef, namespace: string) => call("kube_access", { assetId, resource, namespace }),
  containers: (assetId: string, namespace: string, pod: string) => call("kube_containers", { assetId, namespace, pod }),
  delete: (assetId: string, resource: KubeResourceRef, namespace: string, name: string, productionConfirmation?: unknown) =>
    call("kube_delete", { assetId, resource, namespace, name, productionConfirmation }),
  scale: (assetId: string, resource: KubeResourceRef, namespace: string, name: string, replicas: number, productionConfirmation?: unknown) =>
    call("kube_scale", { assetId, resource, namespace, name, replicas, productionConfirmation }),
  replicas: (assetId: string, resource: KubeResourceRef, namespace: string, name: string) =>
    call("kube_replicas", { assetId, resource, namespace, name }),
  restart: (assetId: string, resource: KubeResourceRef, namespace: string, name: string, productionConfirmation?: unknown) =>
    call("kube_restart", { assetId, resource, namespace, name, productionConfirmation }),
  watch: (
    request: { assetId: string; resource: KubeResourceRef; namespace: string; resourceVersion: string },
    onEvent: (event: KubeStreamEvent) => void,
  ) => openStream((channel) => call("kube_watch", { ...request, channel }), onEvent),
  logs: (
    request: { assetId: string; namespace: string; pod: string; container?: string; tailLines?: number; follow?: boolean; timestamps?: boolean },
    onEvent: (event: KubeStreamEvent) => void,
  ) => openStream((channel) => call("kube_logs", { ...request, channel }), onEvent),
  exec: (
    request: { assetId: string; namespace: string; pod: string; container?: string; command: string[]; cols: number; rows: number; productionConfirmation?: unknown },
    onEvent: (event: KubeStreamEvent) => void,
  ) => openStream((channel) => call("kube_exec", { ...request, channel }), onEvent),
  execInput: (streamId: string, data: Uint8Array) => call("kube_exec_input", { streamId, data: bytesToBase64(data) }),
  execResize: (streamId: string, cols: number, rows: number) => call("kube_exec_resize", { streamId, cols, rows }),
};
