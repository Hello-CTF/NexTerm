import type { KubeResource, KubeResourceRef, KubeRow, KubeStreamEvent } from "../../ipc/kubeApi";
import { getProductionChallenge, type KubeProductionChallenge } from "../production/productionChallenge";
import { t } from "../../i18n";

export const PODS: KubeResourceRef = { group: "", version: "v1", resource: "pods" };

// The kinds people open most, in this order, ahead of every other discovered kind (CRDs included).
const COMMON = [
  "/pods",
  "apps/deployments",
  "apps/statefulsets",
  "apps/daemonsets",
  "apps/replicasets",
  "batch/jobs",
  "batch/cronjobs",
  "/services",
  "networking.k8s.io/ingresses",
  "/configmaps",
  "/secrets",
  "/persistentvolumeclaims",
  "/persistentvolumes",
  "/nodes",
  "/namespaces",
  "/events",
];

export function resourceKey(ref: KubeResourceRef): string {
  return `${ref.group}/${ref.version}/${ref.resource}`;
}

export function sameResource(a: KubeResourceRef, b: KubeResourceRef): boolean {
  return a.group === b.group && a.version === b.version && a.resource === b.resource;
}

export function resourceLabel(resource: KubeResource): string {
  return resource.group ? `${resource.kind} (${resource.group})` : resource.kind;
}

// orderResources puts the common kinds first and the rest by kind and group. events.k8s.io duplicates core events.
export function orderResources(resources: KubeResource[]): { common: KubeResource[]; other: KubeResource[] } {
  const visible = resources.filter((resource) => resource.group !== "events.k8s.io");
  const rank = (resource: KubeResource) => COMMON.indexOf(`${resource.group}/${resource.resource}`);
  const common = visible.filter((resource) => rank(resource) >= 0).sort((a, b) => rank(a) - rank(b));
  const other = visible
    .filter((resource) => rank(resource) < 0)
    .sort((a, b) => a.kind.localeCompare(b.kind) || a.group.localeCompare(b.group));
  return { common, other };
}

// applyWatchEvent folds one watch change into the listed rows, keyed by uid. New rows go to the end so the list does
// not jump under the pointer.
export function applyWatchEvent(rows: KubeRow[], event: KubeStreamEvent): KubeRow[] {
  if (!event.rows || event.rows.length === 0) return rows;
  let next = rows;
  for (const row of event.rows) {
    const index = next.findIndex((item) => item.uid === row.uid);
    if (event.type === "DELETED") {
      if (index >= 0) next = [...next.slice(0, index), ...next.slice(index + 1)];
    } else if (event.type === "ADDED" || event.type === "MODIFIED") {
      next = index >= 0 ? [...next.slice(0, index), row, ...next.slice(index + 1)] : [...next, row];
    }
  }
  return next;
}

export function isScalable(ref: KubeResourceRef): boolean {
  return ref.group === "apps" && ["deployments", "statefulsets", "replicasets"].includes(ref.resource);
}

export function isRestartable(ref: KubeResourceRef): boolean {
  return ref.group === "apps" && ["deployments", "statefulsets", "daemonsets"].includes(ref.resource);
}

export function cellText(value: unknown): string {
  if (value === null || value === undefined) return "";
  if (typeof value === "string") return value;
  if (typeof value === "number" || typeof value === "boolean") return String(value);
  return JSON.stringify(value);
}

export function getKubeChallenge(cause: unknown): KubeProductionChallenge | null {
  return getProductionChallenge(cause, "kube_production_confirmation");
}

export function kubeConfirmation(challenge: KubeProductionChallenge, environmentNames: string[]) {
  return {
    confirmed: true,
    targetSetHash: challenge.targetSetHash,
    commandHash: challenge.commandHash,
    ...(environmentNames.length > 0 ? { environmentNames } : {}),
  };
}

// The tool tab of the multi-cluster overview: a cluster tab without an asset, one per window.
export const KUBE_OVERVIEW_TAB_ID = "kube-overview";

export function kubeOverviewTab() {
  return { id: KUBE_OVERVIEW_TAB_ID, kind: "kube" as const, title: t("Kubernetes overview"), closable: true };
}

// isPluginTimeout reports that a credential plugin was stopped because its sign-in was not finished.
export function isPluginTimeout(cause: unknown): boolean {
  const error = cause as { code?: unknown; detail?: { kind?: unknown } } | null;
  return error?.code === "timeout" && error.detail?.kind === "kube_exec_plugin_failure";
}
