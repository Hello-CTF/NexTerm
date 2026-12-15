import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { assetApi, vaultApi, type Asset, type SessionInfo } from "../../ipc/commands";
import {
  createExecBatchId,
  type ExecBatchResult,
} from "../../ipc/execBatchApi";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { IconClose, IconEdit, IconKey, IconPlay, IconPlug, IconServer } from "../../ui/icons";
import { assetTagValues } from "../explorer/assetSearch";
import { ask } from "../../ui/dialogs";
import { inheritanceChangesOnMove, moveConfirmationText } from "../explorer/groupInheritance";
import { ProductionConfirmationDialog } from "./ProductionConfirmationDialog";
import { TargetSetPicker, type TargetSetPickerTarget } from "./TargetSetPicker";
import {
  maintenanceApi,
  type AssetBulkEditIPCRequest,
  type AssetProbeResultDTO,
  type DeployPublicKeyRequest,
} from "./maintenanceApi";
import {
  cancelBulkLogin,
  discardBulkMaintenanceRun,
  clearBulkProduction,
  clearBulkRunError,
  releaseBulkMaintenanceView,
  runBulkDeploy,
  runBulkLogin,
  setBulkDeployResults,
  useBulkMaintenanceRun,
} from "./bulkMaintenanceRunStore";
import { t, translateMessage } from "../../i18n";
import { withNote } from "../../ui/listText";

const MAX_TARGETS = 64;
// Per-asset requests are issued by a small worker pool so a cancel can stop queueing between assets.
const LOGIN_TIMEOUT_MS = 10000;
const DATABASE_KINDS = new Set(["mysql", "postgres", "redis"]);

export type MaintenanceResult = {
  assetId: string;
  label: string;
  ok: boolean;
  detail: string;
};

function assetEnvCount(asset: Asset): number {
  const env = asset.options.env;
  return env && typeof env === "object" && !Array.isArray(env) ? Object.keys(env).length : 0;
}

export function maintenanceTargets(assets: readonly Asset[]): TargetSetPickerTarget[] {
  return assets.filter((asset) => asset.kind === "ssh" && !asset.builtin).map((asset) => ({
    id: asset.id,
    label: asset.name,
    sessionName: asset.name,
    endpoint: asset.host ? `${asset.username ? `${asset.username}@` : ""}${asset.host}${asset.port ? `:${asset.port}` : ""}` : null,
    tags: assetTagValues(asset.tags),
    workspaceNames: [],
    envCount: assetEnvCount(asset),
  }));
}

// Connection-test targets: SSH hosts get a real handshake and login; database assets get a
// real login only for the kinds the database workspace can open.
export function loginTestTargets(assets: readonly Asset[]): TargetSetPickerTarget[] {
  return assets.filter((asset) => (asset.kind === "ssh" || DATABASE_KINDS.has(asset.kind)) && !asset.builtin).map((asset) => ({
    id: asset.id,
    label: asset.name,
    sessionName: asset.name,
    endpoint: asset.host ? `${asset.username ? `${asset.username}@` : ""}${asset.host}${asset.port ? `:${asset.port}` : ""}` : null,
    tags: [assetKindLabel(asset.kind), ...assetTagValues(asset.tags)],
    workspaceNames: [],
    envCount: assetEnvCount(asset),
  }));
}

function assetKindLabel(kind: string): string {
  switch (kind) {
    case "mysql": return "MySQL";
    case "postgres": return "PostgreSQL";
    case "redis": return "Redis";
    default: return kind.toUpperCase();
  }
}

function assignment(choice: string): string | undefined {
  if (choice === "keep") return undefined;
  if (choice === "clear") return "";
  return choice.startsWith("id:") ? choice.slice(3) : undefined;
}

function markerLines(result: ExecBatchResult): Set<string> {
  return new Set(result.stdout.split(/\r?\n/).map((line) => line.trim().split(/\s+/, 1)[0]));
}

type LoginTone = "ok" | "partial" | "warn" | "fail" | "canceled";

export type LoginResult = {
  assetId: string;
  label: string;
  tone: LoginTone;
  status: string;
  detail: string;
  retryable: boolean;
};

// Status label, tone and retry eligibility per backend result kind. The backend message
// already carries the next step, so the label only names the outcome.
const LOGIN_FAILURE_KINDS: Record<string, { status: string; tone: LoginTone; retryable: boolean }> = {
  host_key_pending: { status: t("Fingerprint confirmation needed"), tone: "warn", retryable: true },
  host_key_changed: { status: t("Fingerprint changed"), tone: "warn", retryable: true },
  auth: { status: t("Sign-in denied"), tone: "fail", retryable: true },
  credential: { status: t("Credential unavailable"), tone: "fail", retryable: true },
  vault: { status: t("Credential vault not unlocked"), tone: "fail", retryable: true },
  refused: { status: t("Port blocked"), tone: "fail", retryable: true },
  timeout: { status: t("Connection timed out"), tone: "fail", retryable: true },
  dns: { status: t("Domain name resolution failed"), tone: "fail", retryable: true },
  unreachable: { status: t("Network unreachable"), tone: "fail", retryable: true },
  network: { status: t("Network unreachable"), tone: "fail", retryable: true },
  proxy: { status: t("Proxy connection failed"), tone: "fail", retryable: true },
  handshake: { status: t("Protocol handshake failed"), tone: "fail", retryable: true },
  config: { status: t("Configuration error"), tone: "fail", retryable: false },
  tls: { status: t("TLS verification failed"), tone: "fail", retryable: true },
  database: { status: t("Database unavailable"), tone: "fail", retryable: true },
  tunnel: { status: t("Jump host unavailable"), tone: "fail", retryable: true },
  canceled: { status: t("Canceled"), tone: "canceled", retryable: false },
  not_found: { status: t("The asset does not exist"), tone: "fail", retryable: false },
  unsupported: { status: t("Testing is not supported"), tone: "fail", retryable: false },
  internal: { status: t("Test error"), tone: "fail", retryable: true },
};

const LOGIN_TONE_CLASS: Record<LoginTone, string> = {
  ok: "text-green-300",
  partial: "text-amber-300",
  warn: "text-amber-300",
  fail: "text-red-300",
  canceled: "text-neutral-400",
};

function canceledLoginResult(assetId: string, label: string, inFlight: boolean): LoginResult {
  return {
    assetId, label, tone: "canceled", status: t("Canceled"), retryable: false,
    detail: inFlight
      ? t("Canceled. The check request for this host was already sent and its result is discarded; you can retest it separately later")
      : t("Canceled. Testing has not started for this host"),
  };
}

export function describeLoginResult(
  result: AssetProbeResultDTO,
  assetKind: string | undefined,
  label: string,
  hasCredential = true,
): LoginResult {
  const base = { assetId: result.assetId, label };
  if (result.reachable) {
    const database = assetKind !== undefined && DATABASE_KINDS.has(assetKind);
    if (result.kind === "port_only" || (assetKind !== "ssh" && assetKind !== "docker" && assetKind !== "local" && !database)) {
      return {
        ...base, tone: "partial", status: t("Port reachable only"), retryable: false,
        detail: result.error
          ? withNote(translateMessage(result.error), t("{durationMs} ms", { durationMs: result.durationMs }))
          : t("Only confirms that the port is reachable; the account and password are not verified ({durationMs} ms)", { durationMs: result.durationMs }),
      };
    }
    if (assetKind === "local") {
      return { ...base, tone: "ok", status: t("Available on this device"), retryable: false, detail: t("Local terminals do not require sign-in") };
    }
    if (database) {
      return {
        ...base, tone: "ok", status: t("Signed in to the database"), retryable: false,
        detail: hasCredential
          ? t("Signed in to the database with the asset's linked credential and passed the connectivity check; no SQL was run ({durationMs} ms)", { durationMs: result.durationMs })
          : t("Connected and passed the connectivity check. The asset has no linked credential, so it signed in without a password; no SQL was run ({durationMs} ms)", { durationMs: result.durationMs }),
      };
    }
    return {
      ...base, tone: "ok", status: t("Sign-in verified"), retryable: false,
      detail: t("Connected; the host fingerprint and sign-in credentials were both verified ({durationMs} ms)", { durationMs: result.durationMs }),
    };
  }
  const known = result.kind ? LOGIN_FAILURE_KINDS[result.kind] : undefined;
  return {
    ...base,
    tone: known?.tone ?? "fail",
    status: known?.status ?? t("Connection failed"),
    retryable: known?.retryable ?? true,
    detail: result.error ? translateMessage(result.error) : t("No failure reason was returned. Try again."),
  };
}

export function summarizeLoginResults(results: readonly LoginResult[]): string {
  const count = (tone: LoginTone) => results.filter((result) => result.tone === tone).length;
  const parts = [t("{length} in total", { length: results.length }), t("Verified {value}", { value: count("ok") })];
  if (count("partial") > 0) parts.push(t("Port reachable only {value}", { value: count("partial") }));
  if (count("warn") > 0) parts.push(t("Fingerprint confirmation needed {value}", { value: count("warn") }));
  parts.push(t("Failed {value}", { value: count("fail") }));
  if (count("canceled") > 0) parts.push(t("Canceled {value}", { value: count("canceled") }));
  return parts.join(" · ");
}

function loginResultsText(results: readonly LoginResult[]): string {
  return results.map((result) => `${result.label}\t${result.status}\t${result.detail}`).join("\n");
}

function deployResult(result: ExecBatchResult): { ok: boolean; detail: string } {
  if (result.status !== "success") {
    return { ok: false, detail: result.error || result.stderr || t("Run failed ({status})", { status: result.status }) };
  }
  const markers = markerLines(result);
  if (markers.has("NEXTERM_PUBLIC_KEY_ALREADY_PRESENT")) return { ok: true, detail: t("The public key already exists and was not appended again") };
  if (markers.has("NEXTERM_PUBLIC_KEY_ADDED")) {
    return {
      ok: true,
      detail: markers.has("NEXTERM_PUBLIC_KEY_BACKUP") ? t("The public key was appended; a read-only backup of the original file was created") : t("The public key was appended to a new file"),
    };
  }
  return { ok: false, detail: t("The remote host did not return a deployment completion marker. Check authorized_keys.") };
}

function MaintenanceResults({ title, results }: { title: string; results: MaintenanceResult[] }) {
  return (
    <div className="mt-2 rounded border border-neutral-800/70 px-2 py-1.5" aria-label={title}>
      <div className="mb-1 text-[11px] font-medium text-neutral-300">{title}</div>
      {results.map((result) => (
        <div key={result.assetId} className="flex items-start gap-2 border-t border-neutral-800/50 py-1.5 text-[11px] first:border-t-0" data-asset-id={result.assetId}>
          <span className="w-36 shrink-0 truncate text-neutral-300" title={result.assetId}>{result.label}</span>
          <span className={result.ok ? "shrink-0 text-green-300" : "shrink-0 text-red-300"}>{result.ok ? t("Success") : t("Failed")}</span>
          <span className={`min-w-0 flex-1 whitespace-pre-wrap break-all ${result.ok ? "text-neutral-400" : "text-red-300"}`}>{result.detail}</span>
        </div>
      ))}
    </div>
  );
}

function isRetryable(result: LoginResult): boolean {
  return result.tone !== "ok" && result.tone !== "partial" && result.tone !== "canceled" && result.retryable;
}

function LoginResults({
  results,
  busy,
  onRetry,
  onResume,
}: {
  results: LoginResult[];
  busy: boolean;
  onRetry: () => void;
  onResume: () => void;
}) {
  const [copied, setCopied] = useState<"ok" | "failed" | null>(null);
  const retryable = results.filter(isRetryable).length;
  const canceled = results.filter((result) => result.tone === "canceled").length;
  useEffect(() => {
    if (copied === null) return;
    const timer = window.setTimeout(() => setCopied(null), copied === "failed" ? 8000 : 3500);
    return () => window.clearTimeout(timer);
  }, [copied]);
  const copy = async () => {
    try {
      await copyText(loginResultsText(results));
      setCopied("ok");
    } catch {
      setCopied("failed");
    }
  };
  return (
    <div className="mt-2 rounded border border-neutral-800/70 px-2 py-1.5" aria-label={t("Connection test results")}>
      <div className="mb-1 flex flex-wrap items-center gap-2 text-[11px]">
        <span className="font-medium text-neutral-300" role="status">{summarizeLoginResults(results)}</span>
        <span className="flex-1" />
        {retryable > 0 && (
          <button type="button" className="nx-btn nx-btn-sm" disabled={busy} onClick={onRetry}>{t("Retry failed items ({retryable})", { retryable })}</button>
        )}
        {canceled > 0 && (
          <button type="button" className="nx-btn nx-btn-sm" disabled={busy} onClick={onResume}>{t("Test canceled items ({canceled})", { canceled })}</button>
        )}
        <button type="button" className="nx-btn nx-btn-sm" onClick={() => void copy()}>
          {copied === "ok" ? t("Copied") : copied === "failed" ? t("Copy failed") : t("Copy results")}
        </button>
      </div>
      {results.map((result) => (
        <div key={result.assetId} className="flex items-start gap-2 border-t border-neutral-800/50 py-1.5 text-[11px] first:border-t-0" data-asset-id={result.assetId} data-tone={result.tone}>
          <span className="w-36 shrink-0 truncate text-neutral-300" title={result.assetId}>{result.label}</span>
          <span className={`w-24 shrink-0 ${LOGIN_TONE_CLASS[result.tone]}`}>{result.status}</span>
          <span className="min-w-0 flex-1 whitespace-pre-wrap break-all text-neutral-400">{result.detail}</span>
        </div>
      ))}
    </div>
  );
}

export function BulkMaintenancePanel({ sessions, onClose }: { sessions: SessionInfo[]; onClose?: () => void }) {
  const qc = useQueryClient();
  const assetsQuery = useQuery({ queryKey: ["assets"], queryFn: () => assetApi.list(), retry: false });
  const groupsQuery = useQuery({ queryKey: ["groups"], queryFn: () => assetApi.groupList(), retry: false });
  const credentialsQuery = useQuery({ queryKey: ["credentials"], queryFn: () => vaultApi.listCredentials(), retry: false });
  const assets = useMemo(() => assetsQuery.data ?? [], [assetsQuery.data]);
  const targets = useMemo(() => maintenanceTargets(assets), [assets]);
  const loginTargets = useMemo(() => loginTestTargets(assets), [assets]);
  const [selected, setSelected] = useState<string[]>([]);
  // Deploy and login-test runs live in bulkMaintenanceRunStore so they survive this view unmounting.
  const run = useBulkMaintenanceRun();
  const { deployResults, loginResults, loginProgress, production } = run;
  const [editing, setEditing] = useState(false);
  const [localError, setLocalError] = useState<string | null>(null);
  const busy = editing ? "edit" : run.busy;
  const error = localError ?? run.error;
  const setError = (message: string | null) => {
    setLocalError(message);
    if (message === null) clearBulkRunError();
  };
  const setProduction = (value: null) => { if (value === null) clearBulkProduction(); };
  const [editResults, setEditResults] = useState<MaintenanceResult[]>([]);
  const [loginSelected, setLoginSelected] = useState<string[]>([]);
  const [groupChoice, setGroupChoice] = useState("keep");
  const [jumpChoice, setJumpChoice] = useState("keep");
  const [credentialChoice, setCredentialChoice] = useState("keep");
  const [tagsEnabled, setTagsEnabled] = useState(false);
  const [tags, setTags] = useState("");
  const [portEnabled, setPortEnabled] = useState(false);
  const [port, setPort] = useState("22");
  const [publicKey, setPublicKey] = useState("");
  const [authorizedKeysPath, setAuthorizedKeysPath] = useState("~/.ssh/authorized_keys");
  useEffect(() => {
    const available = new Set(targets.map((target) => target.id));
    setSelected((current) => current.filter((id) => available.has(id)));
  }, [targets]);

  useEffect(() => {
    const available = new Set(loginTargets.map((target) => target.id));
    setLoginSelected((current) => current.filter((id) => available.has(id)));
  }, [loginTargets]);

  // Unmounting only detaches: runs continue in the store and a remounted panel re-attaches to them.
  useEffect(() => releaseBulkMaintenanceView, []);

  const selectedAssets = targets.filter((target) => selected.includes(target.id))
    .map((target) => assets.find((asset) => asset.id === target.id))
    .filter((asset): asset is Asset => asset !== undefined);
  const sessionByAsset = useMemo(() => {
    const map = new Map<string, SessionInfo>();
    for (const session of sessions) {
      if (session.kind !== "ssh" || session.status !== "connected" || !session.assetId || map.has(session.assetId)) continue;
      map.set(session.assetId, session);
    }
    return map;
  }, [sessions]);
  const resultLabel = (assetId: string) => assets.find((asset) => asset.id === assetId)?.name ?? assetId;

  const groupNames = useMemo(() => new Map((groupsQuery.data ?? []).map((group) => [group.id, group.name])), [groupsQuery.data]);

  const applyBulkEdit = async () => {
    if (busy) return;
    setError(null);
    setEditResults([]);
    if (selectedAssets.length === 0) {
      setError(t("Choose at least one SSH asset"));
      return;
    }
    if (selectedAssets.length > MAX_TARGETS) {
      setError(t("Maintain up to {MAX_TARGETS} assets at a time", { MAX_TARGETS }));
      return;
    }
    const request: AssetBulkEditIPCRequest = {
      targets: selectedAssets.map((asset) => ({ assetId: asset.id, expectedUpdatedAt: asset.updatedAt })),
    };
    const groupId = assignment(groupChoice);
    const jumpAssetId = assignment(jumpChoice);
    const credentialId = assignment(credentialChoice);
    if (groupId !== undefined) request.groupId = groupId;
    if (jumpAssetId !== undefined) request.jumpAssetId = jumpAssetId;
    if (credentialId !== undefined) request.credentialId = credentialId;
    if (tagsEnabled) request.tags = tags;
    if (portEnabled) {
      const value = Number(port);
      if (!Number.isInteger(value) || value < 1 || value > 65535) {
        setError(t("The port must be between 1 and 65535"));
        return;
      }
      request.port = value;
    }
    if (request.groupId === undefined && request.jumpAssetId === undefined && request.credentialId === undefined
      && request.tags === undefined && request.port === undefined) {
      setError(t("Choose at least one field to change"));
      return;
    }
    setEditing(true);
    try {
      if (groupId !== undefined) {
        // Moving hosts into a group can change which credential, authentication or jump they use.
        const target = groupId === "" ? null : groupId;
        const moved = await Promise.all(selectedAssets.map(async (asset) => ({
          name: asset.name,
          targetName: target === null ? t("Root directory") : groupNames.get(target) ?? t("Target group"),
          changes: await inheritanceChangesOnMove(asset, target),
        })));
        const affected = moved.filter((line) => line.changes.length > 0);
        if (affected.length > 0 && !(await ask(moveConfirmationText(affected), { kind: "warning" }))) return;
      }
      const response = await maintenanceApi.bulkEdit(request);
      setEditResults(response.results.map((result) => ({
        assetId: result.assetId,
        label: resultLabel(result.assetId),
        ok: !result.error,
        detail: result.error || t("Updated (version {updatedAt})", { updatedAt: result.updatedAt }),
      })));
      await qc.invalidateQueries({ queryKey: ["assets"] });
      void qc.invalidateQueries({ queryKey: ["asset-search"] });
      void qc.invalidateQueries({ queryKey: ["credentials"] });
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setEditing(false);
    }
  };

  const runDeploy = async (request: DeployPublicKeyRequest) => {
    const sessionAssets = new Map(request.sessionIds.map((sessionId) => {
      const assetId = [...sessionByAsset.entries()].find(([, session]) => session.id === sessionId)?.[0] ?? sessionId;
      return [sessionId, assetId] as const;
    }));
    const offline = selectedAssets.filter((asset) => !sessionByAsset.has(asset.id)).map((asset) => ({
      assetId: asset.id, label: asset.name, ok: false, detail: t("No connected SSH sessions to reuse"),
    }));
    setLocalError(null);
    await runBulkDeploy({
      request,
      offline,
      toResults: (batch) => batch.results.map((result) => {
        const assetId = result.assetId || sessionAssets.get(result.sessionId) || result.sessionId;
        const outcome = deployResult(result);
        return { assetId, label: resultLabel(assetId), ...outcome };
      }),
      failureResults: (message) => selectedAssets.map((asset) => ({ assetId: asset.id, label: asset.name, ok: false, detail: message })),
    });
  };

  const deploy = () => {
    if (busy) return;
    setError(null);
    if (selectedAssets.length === 0) {
      setError(t("Choose at least one SSH asset"));
      return;
    }
    if (!publicKey.trim()) {
      setError(t("Paste the OpenSSH public key to deploy"));
      return;
    }
    if (selectedAssets.length > MAX_TARGETS) {
      setError(t("Maintain up to {MAX_TARGETS} assets at a time", { MAX_TARGETS }));
      return;
    }
    const sessionIds = selectedAssets.map((asset) => sessionByAsset.get(asset.id)?.id).filter((id): id is string => id !== undefined);
    if (sessionIds.length === 0) {
      setBulkDeployResults(selectedAssets.map((asset) => ({ assetId: asset.id, label: asset.name, ok: false, detail: t("No connected SSH sessions to reuse") })));
      return;
    }
    void runDeploy({
      batchId: createExecBatchId(),
      sessionIds,
      publicKey: publicKey.trim(),
      path: authorizedKeysPath,
      timeoutMs: 30000,
      maxConcurrent: 4,
    });
  };

  const runLoginTest = async (ids: string[], merge: boolean) => {
    if (busy) return;
    setError(null);
    if (ids.length === 0) return;
    if (ids.length > MAX_TARGETS) {
      setError(t("Test up to {MAX_TARGETS} assets at a time", { MAX_TARGETS }));
      return;
    }
    await runBulkLogin({
      ids,
      merge,
      probe: async (id) => {
        const target = assets.find((candidate) => candidate.id === id);
        try {
          const response = await maintenanceApi.testLogin([id], LOGIN_TIMEOUT_MS, 1);
          const result = response.results.find((candidate) => candidate.assetId === id) ?? response.results[0]
            ?? { assetId: id, reachable: false, kind: "internal", error: "", durationMs: 0 };
          return describeLoginResult(result, target?.kind, resultLabel(id), Boolean(target?.credId));
        } catch (cause) {
          return describeLoginResult(
            { assetId: id, reachable: false, kind: "internal", error: describeError(cause), durationMs: 0 },
            target?.kind, resultLabel(id),
          );
        }
      },
      canceledResult: (id, inFlight) => canceledLoginResult(id, resultLabel(id), inFlight),
    });
  };

  const startLoginTest = (ids: string[], merge: boolean) => {
    void runLoginTest(ids, merge);
  };

  const testLogin = () => {
    if (busy) return;
    if (loginSelected.length === 0) {
      setError(t("Choose at least one asset to test"));
      return;
    }
    startLoginTest(loginSelected, false);
  };

  const retryLogin = () => startLoginTest(loginResults.filter(isRetryable).map((result) => result.assetId), true);
  const resumeCanceled = () => startLoginTest(loginResults.filter((result) => result.tone === "canceled").map((result) => result.assetId), true);

  return (
    <section className="nx-pane" aria-label={t("Bulk host maintenance")} data-testid="bulk-maintenance-panel">
      <div className="nx-toolbar nx-wrap-toolbar flex-wrap">
        <IconServer size={14} className="text-neutral-500" />
        <h2 className="nx-toolbar-title">{t("Bulk host maintenance")}</h2>
        <span className="nx-hint">{t("Select by SSH asset · results returned per target")}</span>
        {onClose && (
          <>
            <span className="nx-spacer" />
            <button type="button" className="nx-icon-btn nx-icon-btn-sm" aria-label={t("Close bulk maintenance")} onClick={() => { discardBulkMaintenanceRun(); onClose(); }}>
              <IconClose size={13} />
            </button>
          </>
        )}
      </div>
      <div className="px-3 pb-3">
        <TargetSetPicker
          targets={targets}
          selectedIds={selected}
          onChange={(ids) => {
            setSelected(ids);
            setProduction(null);
          }}
          disabled={busy !== null || production !== null}
          maxTargets={MAX_TARGETS}
          legend={t("SSH assets")}
          emptyMessage={t("No SSH assets to maintain. Create an asset in the asset tree first.")}
          searchAriaLabel={t("Search bulk maintenance targets")}
          metadataError={assetsQuery.isError ? describeError(assetsQuery.error) : null}
        />
        {error && <div role="alert" className="mb-3 text-[11px] text-red-300">{error}</div>}

        <details className="mb-2 rounded border border-neutral-800/70 p-2.5" open>
          <summary className="cursor-pointer text-[12px] font-medium text-neutral-200"><IconEdit size={12} className="mr-1 inline" />{t("Bulk edit")}</summary>
          <div className="mt-3 grid gap-2 md:grid-cols-2">
            <div className="flex flex-col gap-1 text-[11px] text-neutral-500">{t("Group")}
              <Select ariaLabel={t("Bulk edit groups")} value={groupChoice} onChange={setGroupChoice} options={[
                { value: "keep", label: t("Do not change") }, { value: "clear", label: t("Move to ungrouped") },
                ...(groupsQuery.data ?? []).map((group) => ({ value: `id:${group.id}`, label: group.name })),
              ]} />
            </div>
            <div className="flex flex-col gap-1 text-[11px] text-neutral-500">{t("Jump host")}
              <Select ariaLabel={t("Bulk edit jump hosts")} value={jumpChoice} onChange={setJumpChoice} options={[
                { value: "keep", label: t("Do not change") }, { value: "clear", label: t("No jump host") },
                ...assets.filter((asset) => asset.kind === "ssh" || asset.kind === "docker").map((asset) => ({
                  value: `id:${asset.id}`, label: withNote(asset.name, asset.host ?? asset.id),
                })),
              ]} />
            </div>
            <div className="flex flex-col gap-1 text-[11px] text-neutral-500">{t("Credential identifier (plaintext is not shown)")}
              <Select ariaLabel={t("Bulk edit credentials")} value={credentialChoice} onChange={setCredentialChoice} options={[
                { value: "keep", label: t("Do not change") }, { value: "clear", label: t("Clear credential binding") },
                ...(credentialsQuery.data ?? []).map((credential) => ({
                  value: `id:${credential.id}`, label: withNote(credential.name, `${credential.kind} · ${credential.id}`),
                })),
              ]} />
            </div>
            <label className="flex flex-col gap-1 text-[11px] text-neutral-500">{t("Ports")}
              <span className="flex items-center gap-2">
                <input type="checkbox" aria-label={t("Change port")} checked={portEnabled} onChange={(event) => setPortEnabled(event.target.checked)} />
                <input className="nx-input" type="number" aria-label={t("Bulk edit ports")} min={1} max={65535} value={port} disabled={!portEnabled} onChange={(event) => setPort(event.target.value)} />
              </span>
            </label>
            <label className="flex flex-col gap-1 text-[11px] text-neutral-500 md:col-span-2">{t("Tags (comma-separated, replaced in bulk)")}
              <span className="flex items-center gap-2">
                <input type="checkbox" aria-label={t("Change tags")} checked={tagsEnabled} onChange={(event) => setTagsEnabled(event.target.checked)} />
                <input className="nx-input" aria-label={t("Bulk edit tags")} value={tags} disabled={!tagsEnabled} onChange={(event) => setTags(event.target.value)} />
              </span>
            </label>
          </div>
          <div className="mt-2 text-[10px] text-neutral-500">{t("Shows only the credential name, type and ID, and never returns or records plaintext; targets with concurrent-edit conflicts can be refreshed and retried individually.")}</div>
          <button type="button" className="nx-btn nx-btn-primary mt-3" disabled={busy !== null} onClick={() => void applyBulkEdit()}>
            {busy === "edit" ? t("Editing…") : t("Apply bulk edit")}
          </button>
          {editResults.length > 0 && <MaintenanceResults title={t("Bulk edit results by target")} results={editResults} />}
        </details>

        <details className="mb-2 rounded border border-neutral-800/70 p-2.5">
          <summary className="cursor-pointer text-[12px] font-medium text-neutral-200"><IconKey size={12} className="mr-1 inline" />{t("Deploy public key")}</summary>
          <div className="mt-3 flex flex-col gap-2">
            <label className="flex flex-col gap-1 text-[11px] text-neutral-500">{t("OpenSSH public key (single line)")}
              <textarea className="nx-input min-h-20 font-mono text-xs" aria-label={t("Public key to deploy")} value={publicKey} onChange={(event) => { setPublicKey(event.target.value); setProduction(null); }} />
            </label>
            <label className="flex flex-col gap-1 text-[11px] text-neutral-500">{t("authorized_keys path")}
              <input className="nx-input font-mono text-xs" aria-label={t("authorized_keys path")} value={authorizedKeysPath} onChange={(event) => { setAuthorizedKeysPath(event.target.value); setProduction(null); }} />
            </label>
            <div className="text-[10px] text-neutral-500">{t("Public keys that already exist are not added again, the original file is backed up before writing, and only connected sessions are used.")}</div>
            <button type="button" className="nx-btn nx-btn-primary self-start" disabled={busy !== null} onClick={deploy}>
              <IconPlay size={12} />{busy === "deploy" ? t("Deploying…") : t("Deploy public key")}
            </button>
          </div>
          {deployResults.length > 0 && <MaintenanceResults title={t("Public key deployment results per target")} results={deployResults} />}
        </details>

        <details className="rounded border border-neutral-800/70 p-2.5">
          <summary className="cursor-pointer text-[12px] font-medium text-neutral-200"><IconPlug size={12} className="mr-1 inline" />{t("Connection test")}</summary>
          <div className="mt-2 text-[10px] text-neutral-500">
            {t("Verifies only that sign-in works, without running commands or SQL; an untrusted host fingerprint must first be confirmed in a terminal. Other types only check the port and are marked \"Port reachable only\".")}
          </div>
          <div className="mt-2" data-testid="login-test-targets">
            <TargetSetPicker
              targets={loginTargets}
              selectedIds={loginSelected}
              onChange={setLoginSelected}
              disabled={busy !== null}
              maxTargets={MAX_TARGETS}
              legend={t("Test host")}
              emptyMessage={t("No assets to test.")}
              searchAriaLabel={t("Search hosts to test")}
              metadataError={assetsQuery.isError ? describeError(assetsQuery.error) : null}
            />
            {selected.length > 0 && (
              <button
                type="button"
                className="nx-btn nx-btn-sm mb-2"
                disabled={busy !== null}
                onClick={() => setLoginSelected(selected)}
              >{t("Use the {length} SSH assets selected above", { length: selected.length })}</button>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button type="button" className="nx-btn" disabled={busy !== null} onClick={testLogin}>
              {busy === "login" ? t("Testing {value}/{value2}…", { value: loginProgress?.done ?? 0, value2: loginProgress?.total ?? 0 }) : t("Start connection test")}
            </button>
            {busy === "login" && (
              <button type="button" className="nx-btn" onClick={cancelBulkLogin}>{t("Cancel test")}</button>
            )}
            {busy === "login" && <span className="text-[10px] text-neutral-500">{t("Waits up to 10 seconds per host. Results of requests already sent are discarded after canceling.")}</span>}
          </div>
          {loginResults.length > 0 && (
            <LoginResults results={loginResults} busy={busy !== null} onRetry={retryLogin} onResume={resumeCanceled} />
          )}
        </details>
      </div>

      {production && (
        <ProductionConfirmationDialog
          challenge={production.challenge}
          contentHash={production.challenge.commandHash}
          command={t("Append public key to {authorizedKeysPath}:\n{publicKey}", { authorizedKeysPath: production.request.path ?? authorizedKeysPath, publicKey: production.request.publicKey })}
          onCancel={() => setProduction(null)}
          onConfirm={(environmentNames) => void runDeploy({
            ...production.request,
            productionConfirmation: {
              confirmed: true,
              targetSetHash: production.challenge.targetSetHash,
              commandHash: production.challenge.commandHash,
              ...(environmentNames ? { environmentNames } : {}),
            },
          })}
        />
      )}
    </section>
  );
}

export function BulkMaintenanceDialog({ sessions, onClose }: { sessions: SessionInfo[]; onClose: () => void }) {
  const modalRef = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(true, modalRef, { initialFocus: () => modalRef.current });
  // Closing is an explicit user action, so it stops a live run; unmounting alone does not.
  const close = () => {
    discardBulkMaintenanceRun();
    onClose();
  };
  return createPortal(
    <div className="nx-overlay" onClick={close}>
      <div
        ref={modalRef}
        className="nx-modal flex max-h-[min(88vh,100%)] nx-modal-lg flex-col"
        role="dialog"
        aria-modal="true"
        aria-label={t("Bulk host maintenance")}
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => {
          event.stopPropagation();
          if (!layer.isTopmost()) return;
          if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
            event.preventDefault();
            close();
            return;
          }
          trapOverlayTab(event, modalRef.current);
        }}
      >
        <div className="min-h-0 overflow-y-auto">
          <BulkMaintenancePanel sessions={sessions} onClose={close} />
        </div>
      </div>
    </div>,
    document.body,
  );
}
