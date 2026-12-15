// The detail of a server-side apply conflict: fields other field managers own. Applying again with force takes them over.
export interface KubeFieldConflict {
  field: string;
  message: string;
}

export function getApplyConflicts(cause: unknown): KubeFieldConflict[] | null {
  if (!cause || typeof cause !== "object") return null;
  const { code, detail } = cause as { code?: unknown; detail?: unknown };
  if (code !== "conflict" || !detail || typeof detail !== "object") return null;
  const { kind, conflicts } = detail as { kind?: unknown; conflicts?: unknown };
  if (kind !== "kube_field_conflict" || !Array.isArray(conflicts)) return null;
  return conflicts
    .filter((item): item is { field?: unknown; message?: unknown } => Boolean(item) && typeof item === "object")
    .map((item) => ({ field: String(item.field ?? ""), message: String(item.message ?? "") }));
}

export type ChangeKind = "added" | "removed" | "changed";

// parseChange reads one changed field path of a dry run: "+ path" added, "- path" removed, "~ path" changed.
export function parseChange(change: string): { kind: ChangeKind; path: string } {
  const marker = change.slice(0, 2);
  const path = change.slice(2);
  if (marker === "+ ") return { kind: "added", path };
  if (marker === "- ") return { kind: "removed", path };
  return { kind: "changed", path: marker === "~ " ? path : change };
}

// A minimal multi-document skeleton for Create from YAML.
export const CREATE_TEMPLATE = `apiVersion: v1
kind: ConfigMap
metadata:
  name: example
data:
  key: value
`;
