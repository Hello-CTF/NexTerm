import { t } from "../../i18n";

// summarizeAudit turns an audit record into one readable line for the list: the host or target first, then what was
// done (tool and arguments, command, path, sign-in method and reason, administrator route and target). The full
// payload stays in the expanded details; the line never carries the user agent or internal ids and hashes.

type Payload = Record<string, unknown>;

export interface AuditSummaryNames {
  // The host or device name resolved from the record's asset id.
  host?: string | null;
}

const LINE_VALUE_MAX = 80;
const FALLBACK_PAIRS = 4;

// Keys that never appear on the line: client details, ids that only matter in the details, and hashes.
const HIDDEN_KEYS = new Set([
  "user_agent",
  "actor_id",
  "owner_id",
  "ownerId",
  "call_id",
  "callId",
  "run_id",
  "runId",
  "requester",
  "username_hash",
  "idempotenceKey",
  "authorizationId",
  "targetSetHash",
  "commandHash",
  "inputHash",
  "contentHash",
  "baseContentHash",
  "token_id",
  "tokenId",
]);

const AUTH_PREFIXES = ["login_", "logout", "session_revoke", "password_", "totp_"];

function asObject(value: unknown): Payload | null {
  return value !== null && typeof value === "object" && !Array.isArray(value) ? (value as Payload) : null;
}

function clip(text: string, max = LINE_VALUE_MAX): string {
  const flat = text.replace(/\s+/g, " ").trim();
  return flat.length > max ? `${flat.slice(0, max - 1)}…` : flat;
}

function scalar(value: unknown): string | null {
  if (typeof value === "string") {
    const text = clip(value);
    return text === "" ? null : text;
  }
  if (typeof value === "number" && Number.isFinite(value)) return String(value);
  if (typeof value === "boolean") return String(value);
  return null;
}

function values(p: Payload, keys: string[]): string[] {
  return keys.map((k) => scalar(p[k])).filter((v): v is string => v !== null);
}

function pairs(p: Payload, max = FALLBACK_PAIRS): string {
  const out: string[] = [];
  for (const [key, value] of Object.entries(p)) {
    if (out.length >= max) break;
    if (HIDDEN_KEYS.has(key)) continue;
    const text = scalar(value);
    if (text !== null) out.push(`${key}=${text}`);
  }
  return out.join(" ");
}

function argv(value: unknown): string | null {
  if (!Array.isArray(value)) return null;
  const parts = value.filter((v): v is string => typeof v === "string");
  return parts.length > 0 ? clip(parts.join(" ")) : null;
}

function argsPreview(args: unknown): string {
  const text = scalar(args);
  if (text !== null) return text;
  const obj = asObject(args);
  if (!obj) return "";
  const command = scalar(obj.command) ?? argv(obj.command) ?? scalar(obj.cmd);
  if (command !== null) return command;
  const path = scalar(obj.path);
  if (path !== null) return path;
  return pairs(obj, 3);
}

function payloadHost(p: Payload): string | null {
  const direct = scalar(p.cluster) ?? scalar(p.host) ?? scalar(p.target) ?? scalar(p.hostname);
  if (direct !== null) return direct;
  const targets = Array.isArray(p.productionTargets) ? p.productionTargets.map(asObject).filter((t): t is Payload => t !== null) : [];
  const first = targets.map((t) => scalar(t.hostname) ?? scalar(t.sessionName)).find((v) => v !== null);
  if (!first) return null;
  return targets.length > 1 ? `${first} +${targets.length - 1}` : first;
}

function detail(kind: string, p: Payload): string {
  if (kind === "exec" || kind === "mcp_call" || kind === "takeover") {
    const tool = scalar(p.tool);
    const args = argsPreview(p.args);
    const head = [tool, args].filter(Boolean).join(" ");
    const tail = kind === "mcp_call" ? values(p, ["client", "error"]) : [];
    const line = [head, ...tail].filter(Boolean).join(" · ");
    if (line) return line;
  }
  if (AUTH_PREFIXES.some((prefix) => kind.startsWith(prefix))) {
    return values(p, ["method", "stage", "reason", "purpose", "client_ip"]).join(" · ");
  }
  if (kind.startsWith("e2ee_switch_")) return p.disable === true ? t("Turn off encryption") : t("Turn on encryption");
  // Only ids of the session and the device; the details show them.
  if (kind.startsWith("e2ee_")) return "";
  if (kind.startsWith("admin_") || kind.startsWith("mcp_token_")) {
    const target = scalar(p.target_user_id);
    return [...values(p, ["route", "token"]), target ? `→ ${target}` : ""].filter(Boolean).join(" · ");
  }
  if (kind === "write_file" || kind === "edit_file") return values(p, ["path", "outcome"]).join(" · ");
  if (kind === "docker_action") return values(p, ["action", "container"]).join(" ");
  if (kind.startsWith("docker_compose")) return values(p, ["action", "project"]).join(" ");
  if (kind === "device_alert_fired" || kind === "device_alert_resolved") {
    const [rule, value, threshold] = [scalar(p.rule), scalar(p.value), scalar(p.threshold)];
    return [rule, value !== null && threshold !== null ? `${value} / ${threshold}` : value].filter(Boolean).join(" ");
  }
  if (kind.startsWith("device_") || kind.startsWith("share_") || kind.startsWith("host_share_")) {
    const line = values(p, ["action", "recipient", "viewer_name", "permission", "outcome", "reason"]).join(" · ");
    if (line) return line;
  }
  if (kind.startsWith("remotedesktop_")) return values(p, ["protocol", "error", "reason"]).join(" · ");
  if (kind.startsWith("kube_")) {
    const op = asObject(p.operation);
    const command = op ? argv(op.command) : null;
    const resource = op ? values(op, ["namespace", "name"]).join("/") : "";
    return [command ?? resource, scalar(p.error)].filter(Boolean).join(" · ");
  }
  if (kind === "outcome") {
    return [scalar(p.kind), argsPreview(p.canonicalArguments), scalar(p.outcome) ?? scalar(p.state)].filter(Boolean).join(" · ");
  }
  const command = scalar(p.command);
  if (command !== null) return [command, scalar(p.error)].filter(Boolean).join(" · ");
  if (kind === "mount") return values(p, ["remote", "point", "error"]).join(" → ");
  return pairs(p);
}

export function summarizeAudit(kind: string, payload: unknown, names: AuditSummaryNames = {}): string {
  const p = asObject(payload);
  if (!p) {
    const text = scalar(payload) ?? argv(payload);
    return [names.host, text].filter(Boolean).join(" · ");
  }
  const host = names.host || payloadHost(p);
  let body = detail(kind, p);
  // The host taken from the payload is already on the line; drop a fallback pair that only repeats it.
  if (host && !names.host && (body === `host=${host}` || body === `target=${host}` || body === `cluster=${host}`)) body = "";
  return [host, body].filter(Boolean).join(" · ");
}

// prettyValue is how one payload value reads in the expanded details: strings as written, everything else as JSON.
export function prettyValue(value: unknown): string {
  if (typeof value === "string") return value;
  if (value === undefined) return "";
  return JSON.stringify(value, null, 2) ?? String(value);
}
