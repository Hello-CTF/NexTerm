import { useCallback, useEffect, useMemo, useState } from "react";
import { assetApi, type Asset } from "../../ipc/commands";
import {
  grantApi,
  type AiDeviceGrant,
  type AiGrantKind,
  type AiGrantRule,
  type AiGrantRuleAction,
} from "../../ipc/grantApi";
import { fleetClient } from "../fleet/clients";
import type { FleetDevice } from "../../ipc/fleetApi";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { useAuth } from "../auth/store";
import { IconChevronRight, IconClose, IconLoader, IconPlus, IconSearch } from "../../ui/icons";
import { formatDateTime, t as tr } from "../../i18n";
import { joinNames, labeled } from "../../ui/listText";

const KIND_LABEL: Record<AiGrantKind, string> = {
  terminal_write: tr("Terminal input"),
  session_exec: tr("Run commands"),
  db_query: tr("Database query"),
};

// GRANT_QUESTION asks before a grant is turned on, one whole question per kind.
const GRANT_QUESTION: Record<AiGrantKind, (name: string, storeName: string) => string> = {
  terminal_write: (name, storeName) => tr("Stop asking when the AI types ordinary content into a terminal on \"{name}\"?\n\nDoes not apply in read-only mode, scheduled tasks or production; the grant does not cover high-risk or undeterminable operations, and forbidden operations are always refused. The grant is saved in {storeName} and can be turned off at any time.", { name, storeName }),
  session_exec: (name, storeName) => tr("Stop asking when the AI runs ordinary commands on \"{name}\"?\n\nDoes not apply in read-only mode, scheduled tasks or production; the grant does not cover high-risk or undeterminable operations, and forbidden operations are always refused. The grant is saved in {storeName} and can be turned off at any time.", { name, storeName }),
  db_query: (name, storeName) => tr("Stop asking when the AI queries this database on \"{name}\"?\n\nDoes not apply in read-only mode, scheduled tasks or production; the grant does not cover high-risk or undeterminable operations, and forbidden operations are always refused. The grant is saved in {storeName} and can be turned off at any time.", { name, storeName }),
};

const KIND_HINT: Record<AiGrantKind, string> = {
  terminal_write: tr("Stop asking when the AI types ordinary content into a terminal"),
  session_exec: tr("Stop asking when the AI runs ordinary commands"),
  db_query: tr("Stop asking when the AI queries this database"),
};

// Database assets support exactly one grant kind: db_query covers the AI
// database tools on connections resolved to that asset, never an SSH tunnel
// asset or an inline connection.
const TERMINAL_KINDS: AiGrantKind[] = ["session_exec", "terminal_write"];
const DB_KINDS: AiGrantKind[] = ["db_query"];

const RULE_ACTION_OPTIONS: { value: AiGrantRuleAction; label: string; needsPath: boolean }[] = [
  { value: "edit_file", label: tr("Modify files"), needsPath: true },
  { value: "write_file", label: tr("Write files"), needsPath: true },
];

const RULE_ACTION_LABEL: Record<AiGrantRuleAction, string> = {
  write_file: tr("Write files"),
  edit_file: tr("Modify files"),
  exec_commands: tr("Run commands"),
  send_keys: tr("Send keys"),
};

// Mirrors the backend labels for command-rule kinds; unknown kinds render as-is.
const COMMAND_KIND_LABEL: Record<string, string> = {
  sudo: tr("sudo elevation"),
  write_fs: tr("File write"),
  service: tr("Service and system settings changes"),
  docker_mutate: tr("Docker container changes"),
  package: tr("Package install and uninstall"),
  process: tr("New terminal"),
  db_write: tr("Database write"),
  shell_pipe: tr("Pipe execution"),
  schedule: tr("Scheduled reminders"),
  cron_job: tr("Scheduled tasks"),
  terminal_subscribe: tr("Terminal subscriptions"),
  perm: tr("Permission and ownership changes"),
  shell_history: tr("Read shell history"),
};

const RULE_EXPIRY_OPTIONS: { value: string; label: string; millis: number }[] = [
  { value: "1d", label: tr("1 day"), millis: 86_400_000 },
  { value: "1h", label: tr("1 hour"), millis: 3600_000 },
  { value: "7d", label: tr("7 days"), millis: 7 * 86_400_000 },
  { value: "30d", label: tr("30 days"), millis: 30 * 86_400_000 },
  { value: "0", label: tr("Permanent"), millis: 0 },
];

const ASSET_KIND_LABEL: Record<string, string> = {
  ssh: "SSH",
  winrm: "WinRM",
  local: tr("Local terminal"),
  docker: "Docker",
  mysql: "MySQL",
  postgres: "PostgreSQL",
  redis: "Redis",
  telnet: "Telnet",
  device: tr("Device"),
};

const DB_ASSET_KINDS = new Set(["mysql", "postgres", "redis"]);
const SEARCH_LIMIT = 6;

// Grant targets are real assets plus fleet devices, the latter keyed by the
// device/<id> pseudo asset id used by the guard store and device sessions.
type GrantTarget = { id: string; name: string; kind: string };

function ruleScopeText(rule: AiGrantRule): string {
  const action = RULE_ACTION_LABEL[rule.action as AiGrantRuleAction] ?? rule.action;
  if (rule.path) return `${action} ${rule.path}`;
  const parts = (rule.kinds ?? []).map((kind) =>
    kind === "program" ? tr("{join} command", { join: joinNames((rule.programs ?? [])) }) : (COMMAND_KIND_LABEL[kind] ?? kind),
  );
  return parts.length > 0 ? labeled(action, joinNames(parts)) : action;
}

function ruleExpiryText(rule: AiGrantRule, now: number): string {
  const expiresAt = rule.expiresAt ?? 0;
  if (expiresAt === 0) return tr("Permanent");
  if (expiresAt <= now) return tr("Expired");
  return tr("Expires {toLocaleDateString}", { toLocaleDateString: formatDateTime(expiresAt) });
}

function kindsOf(target: GrantTarget): AiGrantKind[] {
  return DB_ASSET_KINDS.has(target.kind) ? DB_KINDS : TERMINAL_KINDS;
}

interface GrantState {
  grants: Record<string, AiDeviceGrant>;
  rules: AiGrantRule[];
  setGrant: (target: GrantTarget, kind: AiGrantKind, on: boolean) => Promise<void>;
  addRule: (target: GrantTarget, action: AiGrantRuleAction, path: string, expiry: string, unattended: boolean) => Promise<boolean>;
  revokeRule: (rule: AiGrantRule) => Promise<void>;
  revokeAll: (target: GrantTarget) => Promise<void>;
  busy: string | null;
}

// GrantPanel manages long-term AI grants: the AI's current host first, then
// only the hosts that already hold a grant or rule, and a search to grant
// another host. Every other host stays out of the list.
export function GrantPanel({ currentAssetId }: { currentAssetId?: string }) {
  const pushToast = useUi((s) => s.pushToast);
  // Grants are owner-scoped server-side: a logged-in account manages only its
  // own grants, while desktop and explicit open deployments share one
  // instance-wide grant state.
  const account = useAuth((s) => s.user);
  const scopeNote = account
    ? tr("The authorization applies to the current account only.")
    : tr("The authorization applies to all sessions of this NexTerm instance. Use it only for trusted hosts.");
  const storeName = account ? tr("Current account") : tr("This NexTerm instance");
  const [assets, setAssets] = useState<Asset[] | null>(null);
  const [devices, setDevices] = useState<FleetDevice[]>([]);
  const [grants, setGrants] = useState<Record<string, AiDeviceGrant>>({});
  const [rules, setRules] = useState<AiGrantRule[]>([]);
  const [busy, setBusy] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [expanded, setExpanded] = useState<string | null>(null);
  const [query, setQuery] = useState("");
  const [picked, setPicked] = useState<string | null>(null);

  const reload = useCallback(async () => {
    try {
      const [assetRows, grantRows, ruleRows, deviceRows] = await Promise.all([
        assetApi.list(),
        grantApi.list(),
        grantApi.ruleList(),
        // Fleet enumeration is additive: when the fleet link is unavailable
        // (e.g. desktop logged out) the panel degrades to asset-only targets.
        fleetClient().devices().then(
          (r) => r.devices ?? [],
          () => [] as FleetDevice[],
        ),
      ]);
      const map: Record<string, AiDeviceGrant> = {};
      for (const grant of grantRows ?? []) map[grant.deviceId] = grant;
      setAssets(assetRows ?? []);
      setDevices(deviceRows);
      setGrants(map);
      setRules(ruleRows ?? []);
      setLoadError(null);
    } catch (e) {
      setLoadError(describeError(e));
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [reload]);

  // Revoked devices can no longer host sessions, so they are not offered as
  // targets; rules that still reference them render by their id.
  const targets: GrantTarget[] = useMemo(
    () => [
      // Remote desktops are not terminals or databases: there is nothing an AI grant could run on them.
      ...(assets ?? []).filter((asset) => asset.kind !== "rdp" && asset.kind !== "vnc"),
      ...devices.filter((d) => d.revoked_at === 0).map((d) => ({ id: `device/${d.id}`, name: d.name, kind: "device" })),
    ],
    [assets, devices],
  );
  const targetOf = (id: string): GrantTarget => targets.find((t) => t.id === id) ?? { id, name: id, kind: "" };

  const setGrant = async (target: GrantTarget, kind: AiGrantKind, on: boolean) => {
    const current = grants[target.id]?.kinds ?? [];
    const next = on ? [...new Set([...current, kind])] : current.filter((k) => k !== kind);
    if (on) {
      const confirmed = await ask(
        GRANT_QUESTION[kind](target.name, storeName),
        { title: tr("Turn on authorization without confirmation"), kind: "warning" },
      );
      if (!confirmed) return;
    }
    setBusy(target.id);
    try {
      if (next.length === 0) {
        await grantApi.revoke(target.id);
        setGrants((prev) => {
          const copy = { ...prev };
          delete copy[target.id];
          return copy;
        });
      } else {
        const saved = await grantApi.set(target.id, next as AiGrantKind[]);
        setGrants((prev) => ({ ...prev, [target.id]: saved }));
      }
      pushToast("success", on ? tr("{kind} on \"{name}\" no longer requires confirmation", { name: target.name, kind: KIND_LABEL[kind] }) : tr("{kind} on \"{name}\" is back to per-use confirmation", { name: target.name, kind: KIND_LABEL[kind] }));
    } catch (e) {
      pushToast("error", on ? tr("Failed to turn on the authorization: {error}", { error: describeError(e) }) : tr("Failed to turn off the authorization: {error}", { error: describeError(e) }));
    } finally {
      setBusy(null);
    }
  };

  const addRule = async (target: GrantTarget, action: AiGrantRuleAction, path: string, expiry: string, unattended: boolean) => {
    const needsPath = RULE_ACTION_OPTIONS.find((o) => o.value === action)?.needsPath ?? true;
    const pattern = path.trim();
    if (needsPath && pattern === "") return false;
    const option = RULE_EXPIRY_OPTIONS.find((o) => o.value === expiry) ?? RULE_EXPIRY_OPTIONS[0];
    const scope = needsPath ? `${RULE_ACTION_LABEL[action]} ${pattern}` : RULE_ACTION_LABEL[action];
    const confirmed = await ask(
      tr("Add a grant rule for \"{name}\"?\n\nScope: {scope}\nValid for: {label}\n\nMatching ordinary operations will no longer ask; the rule does not apply in read-only mode or on production, and it does not cover high-risk or undeterminable operations.{value}", { name: target.name, scope, label: option.label, value: unattended ? tr("\n\nMatching actions will also be allowed automatically when scheduled tasks run.") : "" }),
      { title: tr("Add authorization rule"), kind: "warning" },
    );
    if (!confirmed) return false;
    setBusy(target.id);
    try {
      const saved = await grantApi.ruleSet(target.id, action, needsPath ? pattern : "", option.millis === 0 ? 0 : Date.now() + option.millis, unattended);
      setRules((prev) => [...prev.filter((r) => r.id !== saved.id), saved]);
      pushToast("success", tr("Added rule: {name} {scope}", { name: target.name, scope }));
      return true;
    } catch (e) {
      pushToast("error", tr("Failed to add rule: {value}", { value: describeError(e) }));
      return false;
    } finally {
      setBusy(null);
    }
  };

  const revokeRule = async (rule: AiGrantRule) => {
    setBusy(rule.deviceId);
    try {
      await grantApi.ruleRevoke(rule.id);
      setRules((prev) => prev.filter((r) => r.id !== rule.id));
      pushToast("success", tr("Revoked rule: {value}", { value: ruleScopeText(rule) }));
    } catch (e) {
      pushToast("error", tr("Failed to revoke rule: {value}", { value: describeError(e) }));
    } finally {
      setBusy(null);
    }
  };

  const revokeAll = async (target: GrantTarget) => {
    const targetRules = rules.filter((r) => r.deviceId === target.id);
    setBusy(target.id);
    try {
      if (grants[target.id]) await grantApi.revoke(target.id);
      for (const rule of targetRules) await grantApi.ruleRevoke(rule.id);
      setGrants((prev) => {
        const copy = { ...prev };
        delete copy[target.id];
        return copy;
      });
      setRules((prev) => prev.filter((r) => r.deviceId !== target.id));
      pushToast("success", tr("Revoked all authorizations for \"{name}\"", { name: target.name }));
    } catch (e) {
      pushToast("error", tr("Failed to revoke authorization: {value}", { value: describeError(e) }));
      void reload();
    } finally {
      setBusy(null);
    }
  };

  const state: GrantState = { grants, rules, setGrant, addRule, revokeRule, revokeAll, busy };

  if (loadError) {
    return (
      <div className="flex items-center gap-1.5 text-[11px] text-red-400">
        <span className="min-w-0 flex-1">{tr("Could not read grants: {loadError}", { loadError })}</span>
        <button className="nx-btn nx-btn-outline nx-btn-xs" onClick={() => void reload()}>
          {tr("Retry")}
        </button>
      </div>
    );
  }
  if (assets === null) {
    return (
      <div className="flex items-center gap-1.5 py-1 text-[11px] text-neutral-500">
        <IconLoader size={12} />
        {tr("Reading authorizations…")}
      </div>
    );
  }

  const current = currentAssetId ? targets.find((t) => t.id === currentAssetId) : undefined;
  const authorizedIds = [...new Set([...Object.keys(grants), ...rules.map((r) => r.deviceId)])].filter((id) => id !== current?.id);
  const authorized = authorizedIds.map(targetOf).sort((a, b) => a.name.localeCompare(b.name));
  const needle = query.trim().toLowerCase();
  const matches = needle
    ? targets.filter((t) => t.id !== current?.id && !authorizedIds.includes(t.id) && t.name.toLowerCase().includes(needle)).slice(0, SEARCH_LIMIT)
    : [];
  const pickedTarget = picked && !authorizedIds.includes(picked) && picked !== current?.id ? targetOf(picked) : null;

  return (
    <div className="flex flex-col gap-2">
      {current && (
        <div className="rounded-lg border border-neutral-800/60 px-2 py-1.5">
          <div className="mb-1 flex items-center gap-1.5">
            <span className="text-[10.5px] text-neutral-500">{tr("Current host")}</span>
            <span className="min-w-0 flex-1 truncate text-[11.5px] text-neutral-200">{current.name}</span>
            <span className="nx-count">{ASSET_KIND_LABEL[current.kind] ?? current.kind}</span>
          </div>
          <HostGrantEditor target={current} state={state} />
        </div>
      )}

      <div>
        <div className="mb-1 flex items-center gap-1.5 text-[11px] text-neutral-300">
          {current ? tr("Other authorized hosts") : tr("Authorized hosts")}
          <span className="nx-count">{authorized.length}</span>
        </div>
        {authorized.length === 0 && <div className="nx-hint text-[10.5px]">{tr("No other hosts have confirmation-free authorization enabled.")}</div>}
        {authorized.map((target) => {
          const open = expanded === target.id;
          const grant = grants[target.id];
          const ruleCount = rules.filter((r) => r.deviceId === target.id).length;
          const summary = joinNames([
            ...(grant?.kinds ?? []).map((k) => KIND_LABEL[k as AiGrantKind] ?? k),
            ...(ruleCount > 0 ? [tr("{ruleCount} rules", { ruleCount })] : []),
          ]);
          return (
            <div key={target.id} className="mb-1 rounded-lg border border-neutral-800/60">
              <div className="flex items-center gap-1.5 px-2 py-1">
                <button
                  type="button"
                  className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
                  aria-expanded={open}
                  onClick={() => setExpanded(open ? null : target.id)}
                >
                  <IconChevronRight size={10} className={`shrink-0 text-neutral-500 ${open ? "rotate-90" : ""}`} />
                  <span className="min-w-0 truncate text-[11.5px] text-neutral-200">{target.name}</span>
                  <span className="min-w-0 flex-1 truncate text-[10.5px] text-green-300/90">{summary}</span>
                </button>
                <button
                  className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
                  disabled={busy === target.id}
                  title={tr("Revoke all no-confirmation authorizations and rules for the current host")}
                  aria-label={tr("Revoke all no-confirmation authorizations and rules for \"{name}\"", { name: target.name })}
                  onClick={() => void revokeAll(target)}
                >
                  {busy === target.id ? tr("Processing…") : tr("Revoke")}
                </button>
              </div>
              {open && (
                <div className="border-t border-neutral-800/60 px-2 py-1.5">
                  <HostGrantEditor target={target} state={state} />
                </div>
              )}
            </div>
          );
        })}
      </div>

      <div>
        <div className="relative">
          <IconSearch size={11} className="pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-neutral-500" />
          <input
            className="nx-input w-full py-0.5 pl-6 text-[11px]"
            placeholder={tr("Grant access to another host: search host name")}
            aria-label={tr("Search hosts to authorize")}
            value={query}
            onChange={(event) => {
              setQuery(event.target.value);
              setPicked(null);
            }}
          />
        </div>
        {matches.length > 0 && !pickedTarget && (
          <div className="mt-1 flex flex-col" role="group" aria-label={tr("Matching hosts")}>
            {matches.map((target) => (
              <button
                key={target.id}
                type="button"
                className="nx-menu-item w-full"
                onClick={() => setPicked(target.id)}
              >
                <span className="nx-menu-label">{target.name}</span>
                <span className="nx-menu-hint">{ASSET_KIND_LABEL[target.kind] ?? target.kind}</span>
              </button>
            ))}
          </div>
        )}
        {needle && matches.length === 0 && !pickedTarget && <div className="nx-hint mt-1 text-[10.5px]">{tr("No matching unauthorized hosts.")}</div>}
        {pickedTarget && (
          <div className="mt-1 rounded-lg border border-neutral-800/60 px-2 py-1.5">
            <div className="mb-1 flex items-center gap-1.5">
              <span className="min-w-0 flex-1 truncate text-[11.5px] text-neutral-200">{pickedTarget.name}</span>
              <span className="nx-count">{ASSET_KIND_LABEL[pickedTarget.kind] ?? pickedTarget.kind}</span>
              <button className="nx-icon-btn nx-icon-btn-sm" title={tr("Cancel")} aria-label={tr("Deselect {name}", { name: pickedTarget.name })} onClick={() => setPicked(null)}>
                <IconClose size={10} />
              </button>
            </div>
            <HostGrantEditor target={pickedTarget} state={state} />
          </div>
        )}
      </div>

      <div className="text-[10px] leading-relaxed text-neutral-500">{scopeNote}</div>
    </div>
  );
}

function HostGrantEditor({ target, state }: { target: GrantTarget; state: GrantState }) {
  const [formOpen, setFormOpen] = useState(false);
  const [action, setAction] = useState<AiGrantRuleAction>("edit_file");
  const [path, setPath] = useState("");
  const [expiry, setExpiry] = useState(RULE_EXPIRY_OPTIONS[0].value);
  const [unattended, setUnattended] = useState(false);
  const grant = state.grants[target.id];
  const rules = state.rules.filter((r) => r.deviceId === target.id);
  const busy = state.busy === target.id;
  const now = Date.now();
  const database = DB_ASSET_KINDS.has(target.kind);
  const needsPath = RULE_ACTION_OPTIONS.find((o) => o.value === action)?.needsPath ?? true;

  return (
    <div className="flex flex-col gap-1">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="text-[10.5px] text-neutral-500">{tr("No confirmation")}</span>
        {kindsOf(target).map((kind) => {
          const on = grant?.kinds.includes(kind) ?? false;
          return (
            <label key={kind} className="flex cursor-pointer items-center gap-1 text-[11px] text-neutral-300" title={KIND_HINT[kind]}>
              <input
                type="checkbox"
                className="h-3.5 w-3.5"
                aria-label={tr("{name}: {value} without confirmation", { name: target.name, value: KIND_LABEL[kind] })}
                checked={on}
                disabled={busy}
                onChange={(event) => void state.setGrant(target, kind, event.target.checked)}
              />
              {KIND_LABEL[kind]}
            </label>
          );
        })}
      </div>
      {!database && (
        <>
          {rules.map((rule) => (
            <div key={rule.id} className="flex items-center gap-1.5 text-[11px]">
              <span className="min-w-0 flex-1 truncate font-mono text-neutral-300" title={ruleScopeText(rule)}>
                {ruleScopeText(rule)}
              </span>
              {rule.unattended && (
                <span className="nx-count shrink-0" title={tr("Matching actions are also approved automatically when scheduled tasks run")}>
                  {tr("Scheduled tasks allowed")}
                </span>
              )}
              <span className={`shrink-0 text-[10.5px] ${(rule.expiresAt ?? 0) !== 0 && (rule.expiresAt ?? 0) <= now ? "text-red-300" : "text-neutral-500"}`}>
                {ruleExpiryText(rule, now)}
              </span>
              <button
                className="nx-icon-btn nx-icon-btn-sm shrink-0"
                title={tr("Revoke rule: {value}", { value: ruleScopeText(rule) })}
                aria-label={tr("Revoke rule: {value}", { value: ruleScopeText(rule) })}
                disabled={busy}
                onClick={() => void state.revokeRule(rule)}
              >
                <IconClose size={10} />
              </button>
            </div>
          ))}
          {formOpen ? (
            <div className="flex flex-wrap items-center gap-1">
              <Select
                className="w-32 shrink-0"
                triggerClassName="nx-input nx-select-trigger py-0.5 text-[11px]"
                ariaLabel={tr("Rule actions")}
                value={action}
                onChange={(value) => setAction(value as AiGrantRuleAction)}
                options={RULE_ACTION_OPTIONS.map((opt) => ({ value: opt.value, label: opt.label }))}
              />
              {needsPath && (
                <input
                  className="nx-input min-w-28 flex-1 py-0.5 font-mono text-[11px]"
                  placeholder="/etc/nginx/**"
                  aria-label={tr("Rule path scope")}
                  value={path}
                  onChange={(event) => setPath(event.target.value)}
                />
              )}
              <Select
                className="w-28 shrink-0"
                triggerClassName="nx-input nx-select-trigger py-0.5 text-[11px]"
                ariaLabel={tr("Rule validity period")}
                value={expiry}
                onChange={setExpiry}
                options={RULE_EXPIRY_OPTIONS.map((opt) => ({ value: opt.value, label: opt.label }))}
              />
              <label className="flex cursor-pointer items-center gap-1 text-[10.5px] text-neutral-400" title={tr("When checked, scheduled jobs also automatically allow matching operations when they run")}>
                <input
                  type="checkbox"
                  className="h-3.5 w-3.5"
                  aria-label={tr("Allow scheduled jobs to use this rule")}
                  checked={unattended}
                  onChange={(event) => setUnattended(event.target.checked)}
                />
                {tr("Allow scheduled jobs to use")}
              </label>
              <button
                className="nx-btn nx-btn-outline nx-btn-xs"
                disabled={busy || (needsPath && path.trim() === "")}
                onClick={() =>
                  void state.addRule(target, action, path, expiry, unattended).then((saved) => {
                    if (saved) {
                      setPath("");
                      setUnattended(false);
                      setFormOpen(false);
                    }
                  })
                }
              >
                {tr("Add")}
              </button>
              <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => setFormOpen(false)}>
                {tr("Cancel")}
              </button>
            </div>
          ) : (
            <button
              type="button"
              className="flex w-fit items-center gap-1 text-[10.5px] text-neutral-500 hover:text-neutral-300"
              title={tr("Skip confirmation only for matching paths or operations, for example allow changes only to files under /etc/nginx/**")}
              onClick={() => setFormOpen(true)}
            >
              <IconPlus size={10} />
              {tr("Add path rule")}
            </button>
          )}
        </>
      )}
    </div>
  );
}
