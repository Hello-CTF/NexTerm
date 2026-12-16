import type { ForwardSpec } from "../../ipc/commands";
import type { KubeColumn } from "../../ipc/generated/types";

export const LOOPBACK = "127.0.0.1";

export function isKubeForward(forward: ForwardSpec): boolean {
  return forward.kind === "kube" && Boolean(forward.kube);
}

// kubeForwardTarget names what a kube forward reaches, such as "service apps/web:8080".
export function kubeForwardTarget(forward: ForwardSpec): string {
  const target = forward.kube?.target;
  if (!target) return `${forward.targetHost ?? ""}:${forward.targetPort ?? ""}`;
  return `${target.kind} ${target.namespace}/${target.name}:${target.port}`;
}

// kubeForwardEndpoint is the pod port the target resolved to, such as "pod web-1:8000".
export function kubeForwardEndpoint(forward: ForwardSpec): string {
  const endpoint = forward.kube?.endpoint;
  return endpoint ? `pod ${endpoint.pod}:${endpoint.port}` : "";
}

// firstPort reads the first port number of a table row, from a service's "Port(s)" column ("80/TCP,443:30443/TCP").
export function firstPort(columns: KubeColumn[], cells: unknown[]): number | null {
  const index = columns.findIndex((column) => column.name.toLowerCase().startsWith("port"));
  if (index < 0) return null;
  const match = /^(\d+)/.exec(String(cells[index] ?? "").trim());
  if (!match) return null;
  const port = Number(match[1]);
  return port >= 1 && port <= 65535 ? port : null;
}

export function isExposureRisk(cause: unknown): boolean {
  if (!cause || typeof cause !== "object") return false;
  const { code, detail } = cause as { code?: unknown; detail?: unknown };
  return code === "needs_confirm" && Boolean(detail) && typeof detail === "object" && (detail as { risk?: unknown }).risk === "unauthenticated_exposed_kube_forward";
}

// kubeForwardCommand describes a kube forward in the production confirmation, as kubectl would run it.
export function kubeForwardCommand(target: { namespace: string; kind: string; name: string; port: number }): string {
  return `kubectl port-forward -n ${target.namespace} ${target.kind}/${target.name} :${target.port}`;
}
