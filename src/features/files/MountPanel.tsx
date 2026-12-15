import { useEffect, useId, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ask } from "../../ui/dialogs";
import { assetApi, mountApi, systemApi } from "../../ipc/commands";
import { isImeKeyEvent } from "../../ui/DialogHost";
import { describeError } from "../../ui/errorText";
import { useSessionById, useUi } from "../../app/store";
import { mountUnavailableReason } from "../../app/capabilities";
import { DeviceSessionNotice } from "./DeviceSessionNotice";
import { IconArrowLeft, IconChevronRight, IconDrive, IconRefresh, IconTrash } from "../../ui/icons";
import { t as tr } from "../../i18n";
import { rich } from "../../ui/richText";

const FIELD_IDLE_VALIDATION_MS = 500;

function validateRequired(label: string, value: string): string | null {
  if (!value.trim()) return tr("{label} cannot be empty", { label });
  return null;
}

function useMountPanelVisible(sessionId?: string): boolean {
  return useUi((s) => {
    const exists = s.workspaces.some((w) =>
      w.panes.some((p) => p.tabs.some((t) => t.kind === "mount" && t.sessionId === sessionId)),
    );
    if (!exists) return true;
    const workspace =
      s.workspaces.find((w) => w.id === s.activeWorkspaceId) ?? s.workspaces[s.workspaces.length - 1];
    if (!workspace) return true;
    return workspace.panes.some((p) => {
      const active = p.tabs.find((t) => t.id === p.activeTabId) ?? p.tabs[p.tabs.length - 1];
      return active?.kind === "mount" && active.sessionId === sessionId;
    });
  });
}

function MountUnavailable({ reason }: { reason: string }) {
  return (
    <div className="nx-pane">
      <div className="nx-toolbar">
        <IconDrive size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{tr("Disk mount")}</span>
        <span className="nx-badge nx-badge-amber">{tr("Temporarily unavailable")}</span>
      </div>
      <div className="flex min-h-0 flex-1 items-center justify-center px-6">
        <div className="max-w-[560px] text-center">
          <IconDrive size={30} className="mx-auto mb-3 text-neutral-600" />
          <div className="text-[13px] font-semibold text-neutral-200">{tr("Disk mounting is not supported on this platform yet")}</div>
          <p className="mt-2 text-[12px] leading-relaxed text-neutral-500">{reason}</p>
          <p className="mt-2.5 text-[12px] leading-relaxed text-neutral-500">
            {rich(tr("To read and write remote files, use the {files} button in the sidebar (no extra software needs to be installed on this computer)."), {
              files: <span className="text-neutral-300">{tr("\"Files\"")}</span>,
            })}
          </p>
        </div>
      </div>
    </div>
  );
}

export function MountPanel({ sessionId }: { sessionId?: string }) {
  const reason = mountUnavailableReason();
  const deviceSession = useUi(
    (s) => s.sessions.find((x) => x.id === sessionId)?.kind === "device",
  );
  if (reason) return <MountUnavailable reason={reason} />;
  if (deviceSession) return <DeviceSessionNotice feature={tr("Disk mount")} />;
  return <MountPanelInner sessionId={sessionId} />;
}

function MountPanelInner({ sessionId }: { sessionId?: string }) {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const visible = useMountPanelVisible(sessionId);
  const session = useSessionById(sessionId);
  const localSession = session?.kind === "local";
  const assetId = session?.assetId ?? null;
  const platform = useQuery({
    queryKey: ["system-platform"],
    queryFn: () => systemApi.platform(),
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
  const windows = platform.data === "windows";
  const asset = useQuery({
    queryKey: ["asset", assetId],
    queryFn: () => assetApi.get(assetId as string),
    enabled: assetId !== null,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
  const assetPrefill = (() => {
    const host = asset.data?.host?.trim() ?? "";
    if (!host) return "";
    if (windows) return `\\\\${host}\\`;
    const bracketed = host.includes(":") ? `[${host}]` : host;
    const username = asset.data?.username?.trim();
    return `${username ? `${username}@` : ""}${bracketed}:`;
  })();
  const [localPoint, setLocalPoint] = useState("");
  const localPointEdited = useRef(false);
  const [remotePath, setRemotePath] = useState("");
  const remotePathEdited = useRef(false);
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [credsOpen, setCredsOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [removing, setRemoving] = useState<Set<string>>(() => new Set());
  const localPointErrorId = useId();
  const remotePathErrorId = useId();
  const credsPanelId = useId();
  const localPointRef = useRef<HTMLInputElement>(null);
  const remotePathRef = useRef<HTMLInputElement>(null);
  const [localPointError, setLocalPointError] = useState<string | null>(null);
  const [remotePathError, setRemotePathError] = useState<string | null>(null);
  const localPointTimer = useRef<number | null>(null);
  const remotePathTimer = useRef<number | null>(null);
  const localPointValueRef = useRef(localPoint);
  localPointValueRef.current = localPoint;
  const remotePathValueRef = useRef(remotePath);
  remotePathValueRef.current = remotePath;

  useEffect(() => {
    if (!localPointEdited.current) setLocalPoint(windows ? "Z:" : "");
  }, [windows]);

  useEffect(() => {
    if (!remotePathEdited.current) setRemotePath(assetPrefill);
  }, [assetPrefill]);

  useEffect(
    () => () => {
      if (localPointTimer.current !== null) window.clearTimeout(localPointTimer.current);
      if (remotePathTimer.current !== null) window.clearTimeout(remotePathTimer.current);
    },
    [],
  );

  const onLocalPointChange = (value: string) => {
    localPointEdited.current = true;
    setLocalPoint(value);
    if (localPointTimer.current !== null) window.clearTimeout(localPointTimer.current);
    localPointTimer.current = window.setTimeout(() => {
      localPointTimer.current = null;
      setLocalPointError(validateRequired(tr("Mount point"), value));
    }, FIELD_IDLE_VALIDATION_MS);
  };
  const onLocalPointBlur = () => {
    if (localPointTimer.current !== null) {
      window.clearTimeout(localPointTimer.current);
      localPointTimer.current = null;
    }
    setLocalPointError(validateRequired(tr("Mount point"), localPointValueRef.current));
  };
  const onRemotePathChange = (value: string) => {
    remotePathEdited.current = true;
    setRemotePath(value);
    if (remotePathTimer.current !== null) window.clearTimeout(remotePathTimer.current);
    remotePathTimer.current = window.setTimeout(() => {
      remotePathTimer.current = null;
      setRemotePathError(validateRequired(tr("Remote path"), value));
    }, FIELD_IDLE_VALIDATION_MS);
  };
  const onRemotePathBlur = () => {
    if (remotePathTimer.current !== null) {
      window.clearTimeout(remotePathTimer.current);
      remotePathTimer.current = null;
    }
    setRemotePathError(validateRequired(tr("Remote path"), remotePathValueRef.current));
  };

  const mounts = useQuery({
    queryKey: ["mounts", sessionId],
    queryFn: () =>
      sessionId ? mountApi.list({ sessionId, forceRefresh: true }) : Promise.resolve([]),
    enabled: visible && Boolean(sessionId),
    refetchInterval: visible && sessionId ? 15000 : false,
  });

  const refresh = () => void qc.invalidateQueries({ queryKey: ["mounts", sessionId] });

  const create = async () => {
    if (!sessionId || localSession) {
      pushToast("info", tr("Connect an SSH asset before mounting"));
      return;
    }
    const pointErr = validateRequired(tr("Mount point"), localPoint);
    const pathErr = validateRequired(tr("Remote path"), remotePath);
    setLocalPointError(pointErr);
    setRemotePathError(pathErr);
    if (pointErr || pathErr) {
      if (pointErr) localPointRef.current?.focus();
      else remotePathRef.current?.focus();
      return;
    }
    setBusy(true);
    try {
      await mountApi.create({
        sessionId,
        remotePath: remotePath.trim(),
        localPoint: localPoint.trim(),
        username: username || undefined,
        password: password || undefined,
      });
      pushToast("success", tr("Mounted {trim}. Remote files are accessible on this computer", { trim: localPoint.trim() }));
      remotePathEdited.current = false;
      setRemotePath(assetPrefill);
      setUsername("");
      setPassword("");
      setCredsOpen(false);
      refresh();
    } catch (e) {
      pushToast("error", tr("Mount failed: {value}. Check the remote path and credentials and try again.", { value: describeError(e) }));
    } finally {
      setBusy(false);
    }
  };

  const remove = async (point: string) => {
    if (removing.has(point)) return;
    if (!(await ask(tr("Unmount {point}?\n\nAfter unmounting, this device can no longer access remote files through this mount point. Remote files are not deleted.", { point }), { kind: "warning" }))) return;
    if (removing.has(point)) return;
    setRemoving((prev) => new Set(prev).add(point));
    try {
      await mountApi.remove(point, sessionId);
      refresh();
      pushToast("success", tr("Unmounted mount point {point}", { point }));
    } catch (e) {
      pushToast("error", tr("Failed to unmount {point}: {value}. Make sure no program is using the mount point, then try again.", { point, value: describeError(e) }));
    } finally {
      setRemoving((prev) => {
        const next = new Set(prev);
        next.delete(point);
        return next;
      });
    }
  };

  const list = (mounts.data ?? []).filter(
    (mount) =>
      mount.sessionId === sessionId && "managed" in mount && mount.managed === true,
  );
  const mountsFailed = mounts.isError && !mounts.data;

  return (
    <div className="nx-pane">
      <div className="nx-toolbar nx-wrap-toolbar">
        <IconDrive size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{tr("Disk mount")}</span>
        <span className="nx-hint">{tr("Mounts managed by this session, refreshed every 15 seconds")}</span>
        <div className="nx-spacer" />
        <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={refresh}>
          <IconRefresh size={13} />
          {tr("Rescan")}
        </button>
      </div>

      <div className="min-h-0 flex-1 overflow-auto">
        <table className="nx-table">
          <thead>
            <tr>
              <th style={{ width: 110 }}>{tr("Local mount point")}</th>
              <th>{tr("Remote path")}</th>
              <th style={{ width: 90 }} />
            </tr>
          </thead>
          <tbody>
            {!sessionId ? (
              <tr>
                <td colSpan={3} className="nx-table-empty">
                  {tr("Connect an SSH asset to view mounts")}
                </td>
              </tr>
            ) : mounts.isPending ? (
              <tr>
                <td colSpan={3} className="nx-table-empty">
                  {tr("Loading mount list…")}
                </td>
              </tr>
            ) : mountsFailed ? (
              <tr>
                <td colSpan={3} className="nx-table-empty">
                  <span className="text-red-300">{tr("Could not load the mount list: {value}", { value: describeError(mounts.error) })}</span>
                  <button
                    className="nx-btn nx-btn-ghost nx-btn-sm ml-2"
                    onClick={() => void mounts.refetch()}
                  >
                    <IconRefresh size={12} />
                    {tr("Retry")}
                  </button>
                </td>
              </tr>
            ) : list.length === 0 ? (
              <tr>
                <td colSpan={3} className="nx-table-empty">
                  {tr("This session has no mount points yet. Create one below")}
                </td>
              </tr>
            ) : (
              list.map((m) => (
              <tr key={`${m.localPoint}-${m.remote}`}>
                <td className="nx-mono font-semibold text-neutral-100">{m.localPoint}</td>
                <td className="nx-mono">{m.remote}</td>
                <td className="nx-right">
                  <button
                    className="nx-btn nx-btn-danger nx-btn-xs"
                    disabled={removing.has(m.localPoint)}
                    onClick={() => void remove(m.localPoint)}
                  >
                    {removing.has(m.localPoint) ? <IconRefresh size={11} className="animate-spin" /> : <IconTrash size={11} />}
                    {removing.has(m.localPoint) ? tr("Unmounting…") : tr("Unmount")}
                  </button>
                </td>
              </tr>
              ))
            )}
          </tbody>
        </table>
      </div>

      <div className="shrink-0 border-t border-neutral-800/60 bg-neutral-950/40 p-3">
        <div className="mb-2.5 flex flex-wrap items-center gap-2 text-[11px] text-neutral-500">
          <IconArrowLeft size={12} />
          {asset.data?.name ? tr("New mount · Default target is the current asset \"{name}\"", { name: asset.data.name }) : tr("New mount")}
          <span>·</span>
          <span>
            {rich(tr("Windows uses {windowsSource} → {windowsTarget}; Linux uses {linuxSource} → {linuxTarget} (requires sshfs)"), {
              windowsSource: <span className="nx-code">\\host\share</span>,
              windowsTarget: <span className="nx-code">Z:</span>,
              linuxSource: <span className="nx-code">user@host:/path</span>,
              linuxTarget: <span className="nx-code">/mnt/point</span>,
            })}
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <div className="w-[110px] shrink-0">
            <input
              ref={localPointRef}
              className="nx-input nx-input-sm font-mono"
              value={localPoint}
              onChange={(e) => onLocalPointChange(e.target.value)}
              onBlur={onLocalPointBlur}
              placeholder={windows ? "Z:" : "/mnt/point"}
              aria-label={tr("Local mount point")}
              autoComplete="off"
              aria-invalid={localPointError ? true : undefined}
              aria-describedby={localPointError ? localPointErrorId : undefined}
            />
            {localPointError && (
              <p id={localPointErrorId} role="alert" className="mt-1 break-words text-[11px] text-red-400">
                {localPointError}
              </p>
            )}
          </div>
          <span className="text-neutral-600">→</span>
          <div className="min-w-[220px] flex-1 max-[560px]:min-w-[140px]">
            <input
              ref={remotePathRef}
              className="nx-input nx-input-sm font-mono"
              value={remotePath}
              onChange={(e) => onRemotePathChange(e.target.value)}
              onBlur={onRemotePathBlur}
              placeholder={windows ? "\\\\10.0.0.8\\share" : "user@host:/data"}
              aria-label={tr("Remote path")}
              autoComplete="off"
              aria-invalid={remotePathError ? true : undefined}
              aria-describedby={remotePathError ? remotePathErrorId : undefined}
              onKeyDown={(e) => e.key === "Enter" && !isImeKeyEvent(e) && void create()}
            />
            {remotePathError && (
              <p id={remotePathErrorId} role="alert" className="mt-1 break-words text-[11px] text-red-400">
                {remotePathError}
              </p>
            )}
          </div>
          <button
            className="nx-btn nx-btn-primary nx-btn-sm"
            disabled={busy || !sessionId || localSession}
            title={!sessionId || localSession ? tr("Connect an SSH asset first") : undefined}
            onClick={() => void create()}
          >
            {busy ? <IconRefresh size={13} className="animate-spin" /> : null}
            {busy ? tr("Mounting…") : tr("Mount")}
          </button>
        </div>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs mt-2"
          aria-expanded={credsOpen}
          aria-controls={credsPanelId}
          onClick={() => setCredsOpen((v) => !v)}
        >
          <IconChevronRight size={11} className={credsOpen ? "rotate-90" : ""} />
          {tr("Use different credentials (optional)")}
          {!credsOpen && (username !== "" || password !== "") && (
            <span className="nx-badge nx-badge-green">{tr("Configured")}</span>
          )}
        </button>
        {credsOpen && (
          <div id={credsPanelId} className="mt-2 flex flex-wrap items-center gap-2">
            <input
              className="nx-input nx-input-sm w-[150px]"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              placeholder={tr("Username (optional)")}
              aria-label={tr("Mount username (optional)")}
              autoComplete="off"
            />
            <input
              type="password"
              className="nx-input nx-input-sm w-[150px]"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder={tr("Password (optional)")}
              aria-label={tr("Mount password (optional)")}
              autoComplete="off"
            />
          </div>
        )}
        <div className="nx-hint mt-2">
          {!sessionId ? (
            tr("No SSH session is available. Connect an SSH asset first, then mount.")
          ) : localSession ? (
            tr("This is a \"This device\" session, so an SSH mount cannot be created. Connect an SSH asset first.")
          ) : (
            <>
              {tr("The username and password are used for this mount only and are not saved. If left empty, Linux uses local keys or ssh-agent, and Windows uses the current sign-in credentials.")}
            </>
          )}
        </div>
      </div>
    </div>
  );
}
