import { useEffect, useId, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { assetApi } from "../../ipc/commands";
import {
  inventoryApi,
  type InventoryDiscoveryDTO,
  type InventorySource,
  type InventorySyncDTO,
} from "../../ipc/inventoryApi";
import { WEB } from "../../ipc/env";
import { useUi, useSessionList } from "../../app/store";
import { useAuth } from "../auth/store";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { IconAlert, IconLoader, IconServer, IconXCircle } from "../../ui/icons";
import { inventoryExecTarget, inventorySourceLabel, inventoryTargetText } from "./inventory";
import { InventoryTargetActions, targetExecutable, type InventoryTargetSession } from "./InventoryTargetActions";
import { Select } from "../../ui/Select";
import { useServerAccountRestrictions } from "../auth/useServerAccountRestrictions";
import { HOST_APP_LIMIT_TEXT, hostAppLimits } from "./hostAppLimits";
import { ServerRestrictionNote } from "../auth/ServerRestrictionNote";
import { t } from "../../i18n";

const SOURCE_ORDER: InventorySource[] = ["ssh-config", "docker-context", "kubernetes"];
const SOURCE_LABEL: Record<InventorySource, string> = {
  "ssh-config": t("SSH config file"),
  "docker-context": "Docker contexts",
  kubernetes: "Kubernetes",
};
const DEFAULT_GROUP: Record<InventorySource, string> = {
  "ssh-config": "ssh-config",
  "docker-context": "docker-contexts",
  kubernetes: "kubernetes",
};

type Busy = "discover" | "sync" | "watch" | null;

export function InventoryDialog({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient();
  const groups = useQuery({ queryKey: ["groups"], queryFn: () => assetApi.groupList(), refetchOnWindowFocus: false });
  const watchQuery = useQuery({
    queryKey: ["inventory-ssh-watch"],
    queryFn: () => inventoryApi.sshWatchStatus(),
    refetchOnWindowFocus: false,
  });
  // All three sources read server files or tools, which a multi-user server refuses for account users.
  const { restricted: serverLimited, text: serverText } = useServerAccountRestrictions();
  const sourceRestriction: Record<InventorySource, string> = {
    "ssh-config": serverText.importSshServerPath,
    "docker-context": serverText.importDockerContext,
    kubernetes: serverText.importKubeconfig,
  };
  const localToolsUnavailable = hostAppLimits().localTools;
  const [source, setSource] = useState<InventorySource>("ssh-config");
  const [path, setPath] = useState("");
  const [groupId, setGroupId] = useState("");
  const [discovery, setDiscovery] = useState<InventoryDiscoveryDTO | null>(null);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [result, setResult] = useState<InventorySyncDTO | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<Busy>(null);
  const [execKey, setExecKey] = useState<string | null>(null);
  const modalRef = useRef<HTMLDivElement>(null);
  const pathRef = useRef<HTMLInputElement>(null);
  const titleId = useId();
  const pathId = useId();
  const layer = useOverlayFocus(true, modalRef, { initialFocus: () => pathRef.current });

  // The exec target actions bind every operation to the account that
  // launched it: the owner key matches the IPC owner derivation (the
  // account's user id, or the shared desktop default when ownerless), and
  // the session select offers the account's own Docker-host sessions.
  const user = useAuth((state) => state.user);
  const ownerKey = user?.id ?? "default";
  const sessions = useSessionList();

  // Async completions must not outlive the account that started them: after every await, shared
  // side effects (query-cache writes, invalidations, refetches) require the dialog to still be
  // mounted on the same account epoch. A stale completion does nothing at all — the account-epoch
  // remount in the asset tree replaces the whole dialog on a switch, so the old instance's state
  // is irrelevant and only the new account's cache may be written.
  const accountEpoch = useUi((state) => state.accountEpoch);
  const mountedRef = useRef(false);
  const epochRef = useRef(accountEpoch);
  useEffect(() => {
    mountedRef.current = true;
    epochRef.current = accountEpoch;
    return () => {
      mountedRef.current = false;
    };
  }, [accountEpoch]);
  const isStale = (epoch: number) => !mountedRef.current || epochRef.current !== epoch;

  const refreshAssets = () => {
    void qc.invalidateQueries({ queryKey: ["assets"] });
    void qc.invalidateQueries({ queryKey: ["groups"] });
    void qc.invalidateQueries({ queryKey: ["asset-search"] });
  };

  const runDiscover = async () => {
    if (serverLimited) return;
    const epoch = accountEpoch;
    setBusy("discover");
    setError(null);
    setResult(null);
    try {
      const response = await inventoryApi.discover(source, source === "ssh-config" ? path : undefined);
      if (isStale(epoch)) return;
      const normalized = { ...response, items: response.items ?? [], warnings: response.warnings ?? [] };
      setDiscovery(normalized);
      setSelected(new Set(normalized.items.map((item) => item.key)));
    } catch (cause) {
      if (isStale(epoch)) return;
      setDiscovery(null);
      setSelected(new Set());
      setError(describeError(cause));
    } finally {
      if (!isStale(epoch)) setBusy(null);
    }
  };

  const runSync = async () => {
    if (serverLimited) return;
    // The epoch is captured at entry: a confirmation that resolves after an account switch must
    // never reach inventoryApi.sync — empty keys would soft-delete the new account's assets, and
    // no post-hoc staleness check can undo that call.
    const epoch = accountEpoch;
    if (source !== "ssh-config" && selected.size === 0) {
      const confirmed = await ask(
        t("No hosts are selected this time. Continuing will remove all assets this source imported under the current account. Manually added assets and assets from other sources are not affected."),
        { title: t("Sync as an empty list"), kind: "warning" },
      );
      if (!confirmed || isStale(epoch)) return;
    }
    setBusy("sync");
    setError(null);
    try {
      const response = await inventoryApi.sync({
        source,
        ...(source === "ssh-config" ? { path } : {}),
        ...(groupId ? { groupId } : {}),
        ...(source === "ssh-config" ? {} : { keys: [...selected] }),
      });
      if (isStale(epoch)) return;
      setResult({ ...response, warnings: response.warnings ?? [] });
      refreshAssets();
    } catch (cause) {
      if (isStale(epoch)) return;
      setError(describeError(cause));
    } finally {
      if (!isStale(epoch)) setBusy(null);
    }
  };

  const setWatch = async (enabled: boolean) => {
    if (serverLimited && enabled) return;
    const epoch = accountEpoch;
    setBusy("watch");
    setError(null);
    try {
      const status = await inventoryApi.setSshWatch({
        enabled,
        ...(enabled && path.trim() ? { path: path.trim() } : {}),
        ...(enabled && groupId ? { groupId } : {}),
      });
      if (isStale(epoch)) return;
      qc.setQueryData(["inventory-ssh-watch"], status);
      if (status.lastResult) setResult({ ...status.lastResult, warnings: status.lastResult.warnings ?? [] });
      refreshAssets();
    } catch (cause) {
      if (isStale(epoch)) return;
      setError(describeError(cause));
      void watchQuery.refetch();
    } finally {
      if (!isStale(epoch)) setBusy(null);
    }
  };

  const watching = watchQuery.data?.watching === true;
  const watchedPath = watchQuery.data?.path;
  const watchedGroupId = watchQuery.data?.groupId;
  useEffect(() => {
    if (!watching) return;
    setPath(watchedPath ?? "");
    setGroupId(watchedGroupId ?? "");
  }, [watching, watchedPath, watchedGroupId]);
  const items = discovery?.items ?? [];
  const selectedCount = source === "ssh-config" ? items.length : selected.size;
  const dockerSessions: InventoryTargetSession[] = sessions
    .filter((session) => session.kind === "docker")
    .map((session) => ({ id: session.id, name: session.name, assetId: session.assetId }));

  return (
    <div className="nx-overlay" onClick={busy ? undefined : onClose}>
      <div
        ref={modalRef}
        className="nx-modal flex nx-modal-md flex-col"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => {
          event.stopPropagation();
          if (!layer.isTopmost()) return;
          if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event) && !busy) {
            event.preventDefault();
            onClose();
            return;
          }
          trapOverlayTab(event, modalRef.current);
        }}
      >
        <div className="nx-modal-header shrink-0">
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">{t("Sync the host list from an external source")}</span>
        </div>
        <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
          <p className="nx-hint mb-3">
            {t("Additions, edits and deletions in the source sync to the selected group, and hosts deleted from the source are removed here too. Manually added hosts are not affected.")}
          </p>
          <div className="nx-segment mb-3" aria-label={t("Inventory source")}>
            {SOURCE_ORDER.map((item) => (
              <button
                key={item}
                type="button"
                className={`nx-segment-item ${source === item ? "is-active" : ""}`}
                disabled={busy !== null || serverLimited || (localToolsUnavailable && item !== "ssh-config")}
                title={serverLimited ? sourceRestriction[item] : localToolsUnavailable && item !== "ssh-config" ? HOST_APP_LIMIT_TEXT.localTools : undefined}
                onClick={() => {
                  setSource(item);
                  setDiscovery(null);
                  setSelected(new Set());
                  setResult(null);
                  setError(null);
                  setExecKey(null);
                }}
              >
                {SOURCE_LABEL[item]}
              </button>
            ))}
          </div>
          {serverLimited && SOURCE_ORDER.map((item) => <ServerRestrictionNote key={item} text={sourceRestriction[item]} />)}
          {localToolsUnavailable && <ServerRestrictionNote text={HOST_APP_LIMIT_TEXT.localTools} />}

          <div className="nx-form-row">
            <label className="nx-label" htmlFor="inventory-group">{t("Sync to group")}</label>
            <Select
              id="inventory-group"
              ariaLabel={t("Sync to group")}
              value={groupId}
              disabled={busy !== null || (source === "ssh-config" && watching)}
              options={[
                { value: "", label: t("Create or reuse the \"{value}\" group", { value: DEFAULT_GROUP[source] }) },
                ...(groups.data ?? []).map((group) => ({ value: group.id, label: group.name })),
              ]}
              onChange={setGroupId}
            />
          </div>

          {source === "ssh-config" && (
            <div className="nx-form-row">
              <label className="nx-label" htmlFor={pathId}>{t("SSH config file")}</label>
              <input
                id={pathId}
                ref={pathRef}
                className="nx-input font-mono text-[12px]"
                value={path}
                disabled={busy !== null || watching || serverLimited}
                onChange={(event) => setPath(event.target.value)}
                placeholder="~/.ssh/config"
                autoComplete="off"
              />
              <div className="nx-hint mt-1.5">
                {t("Leave empty to use ~/.ssh/config. Files it includes with Include are read as well.")}
              </div>
              <div className="mt-2 flex flex-wrap items-center gap-2">
                <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={busy !== null || (serverLimited && !watching)} onClick={() => void setWatch(!watching)}>
                  {busy === "watch" ? <IconLoader size={12} className="animate-spin" /> : null}
                  {watching ? t("Turn off auto sync") : t("Sync now and turn on auto sync")}
                </button>
                {watching && watchQuery.data?.path && <span className="nx-badge nx-badge-green">{t("Following {path}", { path: watchQuery.data.path })}</span>}
              </div>
              <div className="nx-hint mt-1.5">
                {t("Checks the file every 2 seconds and syncs changes. If the file is deleted, the hosts synced from it are removed.")}
              </div>
              {watchQuery.data?.lastError && <div className="mt-2 text-[12px] text-red-300" role="alert">{t("Background sync failed: {lastError}", { lastError: watchQuery.data.lastError })}</div>}
            </div>
          )}

          {source === "docker-context" && (
            <div className="nx-hint mb-3">{t("Reads the output of docker context ls and does not change any context. A synced context is only a record: you can view it and run one-off commands, but you cannot open a terminal.")}</div>
          )}
          {source === "kubernetes" && (
            <div className="nx-hint mb-3">{t("Reads kubectl contexts and the pods under the current context, and does not change the cluster. You can run one-off commands on a pod, but you cannot open an interactive terminal.")}</div>
          )}

          {error && (
            <div className="mb-3 flex items-start gap-2 rounded-md border border-red-500/25 bg-red-500/10 px-3 py-2 text-[12px] text-red-300" role="alert">
              <IconXCircle size={14} className="mt-0.5 shrink-0" /><span>{error}</span>
            </div>
          )}

          {busy === "discover" && <div className="nx-empty" role="status"><IconLoader size={16} className="animate-spin" />{t("Reading source…")}</div>}

          {discovery && busy !== "discover" && (
            <section aria-label={t("Hosts found in {value}", { value: inventorySourceLabel(source) })}>
              <div className="mb-2 flex flex-wrap items-center gap-2 text-[12px] text-neutral-400">
                <span>{t("{length} found · {selectedCount} will be synced", { length: items.length, selectedCount })}</span>
                {source !== "ssh-config" && items.length > 0 && (
                  <>
                    <button type="button" className="nx-link" onClick={() => setSelected(new Set(items.map((item) => item.key)))}>{t("Select all")}</button>
                    <button type="button" className="nx-link" onClick={() => setSelected(new Set())}>{t("Deselect all")}</button>
                  </>
                )}
              </div>
              {items.length === 0 ? (
                <div className="nx-empty"><IconServer size={18} /><span className="text-[12px] text-neutral-400">{t("No hosts were found in the source. Syncing now will remove hosts previously synced from it.")}</span></div>
              ) : (
                <div className="flex max-h-[320px] flex-col gap-1.5 overflow-y-auto">
                  {items.map((item) => {
                    const target = inventoryTargetText(item.options);
                    const execTarget = inventoryExecTarget(item.options);
                    const executable = execTarget !== null && targetExecutable(item.kind, execTarget);
                    return (
                      <div key={item.key} className="rounded-md border border-neutral-800/70 bg-neutral-950/40">
                        <div className="flex items-start gap-2 px-3 py-2 text-[12px]">
                          <label className="flex min-w-0 flex-1 items-start gap-2">
                            {source !== "ssh-config" ? (
                              <input
                                type="checkbox"
                                className="mt-0.5 shrink-0"
                                aria-label={t("Select inventory item {name}", { name: item.name })}
                                checked={selected.has(item.key)}
                                onChange={(event) => {
                                  setSelected((current) => {
                                    const next = new Set(current);
                                    if (event.target.checked) next.add(item.key);
                                    else next.delete(item.key);
                                    return next;
                                  });
                                }}
                              />
                            ) : <span className="w-3 shrink-0" />}
                            <span className="min-w-0 flex-1">
                              <span className="break-all font-mono text-neutral-100">{item.name}</span>
                              <span className="ml-2 text-neutral-500">{item.kind}</span>
                              <div className="mt-0.5 break-all text-[11px] text-neutral-500">
                                {item.host || target || t("Record only, cannot connect")}
                              </div>
                            </span>
                          </label>
                          {executable && (
                            <button
                              type="button"
                              className="nx-link shrink-0"
                              aria-expanded={execKey === item.key}
                              onClick={() => setExecKey((current) => (current === item.key ? null : item.key))}
                            >
                              {execKey === item.key ? t("Collapse") : t("Run commands")}
                            </button>
                          )}
                        </div>
                        {executable && execKey === item.key && (
                          <div className="border-t border-neutral-800/70 px-3 py-2">
                            <InventoryTargetActions
                              kind={item.kind}
                              target={execTarget}
                              ownerKey={ownerKey}
                              sessions={dockerSessions}
                              requireSession={WEB && item.kind === "docker-context"}
                            />
                          </div>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}
              {source !== "ssh-config" && <div className="nx-hint mt-2">{t("Only the checked items are synced; checked items that were synced before and are now unchecked are removed from the asset tree. Manually added hosts and other sources are not affected.")}</div>}
            </section>
          )}

          {result && (
            <div className="mt-3" role="status">
              <div className="flex flex-wrap gap-1.5">
                <span className="nx-badge nx-badge-green">{t("Added {created}", { created: result.created })}</span>
                <span className="nx-badge">{t("Updated {updated}", { updated: result.updated })}</span>
                <span className="nx-badge nx-badge-amber">{t("Removed {removed}", { removed: result.removed })}</span>
                <span className="nx-badge">{t("Unchanged {unchanged}", { unchanged: result.unchanged })}</span>
              </div>
            </div>
          )}
          {(result?.warnings.length || discovery?.warnings.length) ? (
            <div className="mt-3 rounded-md border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-[11.5px] text-amber-300">
              <div className="mb-1 flex items-center gap-1"><IconAlert size={12} />{t("Note")}</div>
              {(result?.warnings.length ? result.warnings : discovery?.warnings ?? []).map((warning, index) => <div key={index}>{warning}</div>)}
            </div>
          ) : null}
        </div>
        <div className="nx-modal-footer shrink-0">
          <button type="button" className="nx-btn nx-btn-ghost" disabled={busy !== null} onClick={onClose}>{t("Close")}</button>
          <div className="nx-spacer" />
          <button type="button" className="nx-btn nx-btn-outline" disabled={busy !== null || serverLimited} onClick={() => void runDiscover()}>
            {busy === "discover" ? t("Reading…") : discovery ? t("Reload") : t("Preview")}
          </button>
          <button type="button" className="nx-btn nx-btn-primary" disabled={busy !== null || serverLimited || !discovery} onClick={() => void runSync()}>
            {busy === "sync" ? t("Syncing…") : source === "ssh-config" ? t("Sync all") : t("Sync selected hosts")}
          </button>
        </div>
      </div>
    </div>
  );
}
