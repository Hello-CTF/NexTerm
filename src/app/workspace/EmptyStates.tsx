import { useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { connectAsset, reopenRemoteDesktopTab, useUi, openTerminalTab } from "../store";
import {
  backgroundTabKey,
  backgroundTabName,
  resolveHostGate,
  takeOverBackgroundTab,
  useBackgroundSessionsAccess,
  useHostBackgroundListing,
  workspaceSessionMatches,
  type BackgroundTab,
} from "../../features/terminal/backgroundSessionsAccess";
import { formatBinding, useKeybindings } from "../keybindings";
import { useShell } from "../shell";
import { sessionApi } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { describeError, ownError } from "../../ui/errorText";
import { assetApi, type Asset } from "../../ipc/commands";
import { useAssetVisibility } from "../../features/explorer/assetVisibility";
import { useConnectHistory } from "../../features/explorer/connectHistory";
import { relativeTime } from "../../features/fleet/format";
import { Lazy } from "../../ui/LazyBoundary";
import { AssetEditor } from "../lazyPanels";
import { SshImportDialog } from "../../features/explorer/SshImportDialog";
import { IconCommand, IconDownload, IconPlus, IconSearch, IconTerminal, Logo, assetIcon } from "../../ui/icons";
import { assetKindName, recentConnections } from "./recentConnections";
import { t } from "../../i18n";

function EmptyCard({ title, subtitle, children }: { title: string; subtitle?: string; children?: ReactNode }) {
  return (
    <div className="flex h-full items-center justify-center bg-neutral-900 px-6">
      <div className="flex w-[300px] flex-col items-center gap-3.5 rounded-xl border border-neutral-800/70 bg-neutral-950/45 px-6 py-7 text-center">
        <div className="nx-empty-icon">
          <IconTerminal size={18} />
        </div>
        <div>
          <div className="text-[13.5px] font-semibold tracking-tight text-neutral-100">{title}</div>
          {subtitle && <div className="mt-1 text-[11.5px] text-neutral-500">{subtitle}</div>}
        </div>
        {children}
      </div>
    </div>
  );
}

// An empty pane of a remote desktop workspace: terminals do not belong here, so the only action reopens the desktop.
function RemoteWorkspaceEmpty({ workspaceId, paneId }: { workspaceId: string; paneId?: string }) {
  const workspace = useUi((s) => s.workspaces.find((item) => item.id === workspaceId));
  const [busy, setBusy] = useState(false);
  if (!workspace) return null;
  if (workspace.deletedTarget) {
    return <EmptyCard title={t("The remote desktop is closed")} subtitle={t("The asset for \"{title}\" has been deleted and it cannot be reconnected.", { title: workspace.title })} />;
  }
  const openElsewhere = workspace.panes.some((pane) => pane.tabs.some((tab) => tab.kind === "remote"));
  if (openElsewhere) return <EmptyCard title={t("This pane is empty")} subtitle={t("The remote desktop is open in another pane.")} />;
  const reconnect = () => {
    setBusy(true);
    void reopenRemoteDesktopTab(workspaceId, paneId)
      .then((result) => {
        if (!result.ok && result.error) useUi.getState().pushToast("error", result.error);
      })
      .finally(() => setBusy(false));
  };
  return (
    <EmptyCard title={t("The remote desktop is closed")} subtitle={t("The connection of \"{title}\" was lost.", { title: workspace.title })}>
      <button type="button" className="nx-btn nx-btn-primary" disabled={busy} onClick={reconnect}>
        {busy ? t("Connecting…") : t("Reconnect")}
      </button>
    </EmptyCard>
  );
}

// An empty pane of a database workspace: a terminal here would open on this device, not on the database, so the only
// action reopens the database view in this pane.
function DatabaseWorkspaceEmpty({ workspaceId, paneId }: { workspaceId: string; paneId?: string }) {
  const workspace = useUi((s) => s.workspaces.find((item) => item.id === workspaceId));
  const [busy, setBusy] = useState(false);
  if (!workspace) return null;
  if (workspace.deletedTarget) {
    return <EmptyCard title={t("This pane is empty")} subtitle={t("The asset for \"{title}\" has been deleted and it cannot be reconnected.", { title: workspace.title })} />;
  }
  const openElsewhere = workspace.panes.some((pane) => pane.tabs.some((tab) => tab.kind === "db"));
  const assetId = workspace.assetId;
  if (openElsewhere || !assetId) {
    return <EmptyCard title={t("This pane is empty")} subtitle={t("Open the panel you need from the left sidebar or the jump palette.")} />;
  }
  const reopen = () => {
    setBusy(true);
    // The reopened view lands in the workspace's focused pane, which is this one.
    if (paneId) useUi.getState().setActivePane(paneId, workspaceId);
    void assetApi
      .get(assetId)
      // connectAsset reports its own failures.
      .then((asset) => connectAsset(asset))
      .catch((error: unknown) => useUi.getState().pushToast("error", describeError(error)))
      .finally(() => setBusy(false));
  };
  return (
    <EmptyCard title={t("Database closed")} subtitle={t("The database panel of \"{title}\" is closed.", { title: workspace.title })}>
      <button type="button" className="nx-btn nx-btn-primary" disabled={busy} onClick={reopen}>
        {busy ? t("Connecting…") : t("Reopen database")}
      </button>
    </EmptyCard>
  );
}

// workspaceId scopes the empty state to a pane of that workspace; without it this is the no-workspace fallback.
export function WorkspaceEmpty({ onNew, workspaceId, paneId }: { onNew: () => void; workspaceId?: string; paneId?: string }) {
  const kind = useUi((s) => (workspaceId ? s.workspaces.find((item) => item.id === workspaceId)?.kind : undefined));
  if (workspaceId && kind === "remote") return <RemoteWorkspaceEmpty workspaceId={workspaceId} paneId={paneId} />;
  if (workspaceId && kind === "db") return <DatabaseWorkspaceEmpty workspaceId={workspaceId} paneId={paneId} />;
  // A tools workspace holds several kinds of panels; the sidebar and the jump palette open the one wanted, and a
  // terminal button here would open a local terminal in another workspace.
  if (kind === "tools" || kind === "ai") return <EmptyCard title={t("This pane is empty")} subtitle={t("Open the panel you need from the left sidebar or the jump palette.")} />;
  return (
    <EmptyCard title={t("No terminals")}>
      <button className="nx-btn nx-btn-primary" onClick={onNew}>
        <IconPlus size={14} />
        {t("New terminal")}
      </button>
      {workspaceId && kind === "session" && <HostBackgroundTerminals workspaceId={workspaceId} paneId={paneId} />}
    </EmptyCard>
  );
}

const BACKGROUND_LIST_LIMIT = 5;

// HostBackgroundTerminals lists the host's Persistent terminal that run without a tab here, so opening a saved host (which opens
// no terminal by itself) offers taking one over next to starting a new one. It shares the activity-bar badge's host
// listing poll: right after connecting, the host's durable helper may still be starting and list nothing yet.
function HostBackgroundTerminals({ workspaceId, paneId }: { workspaceId: string; paneId?: string }) {
  const workspace = useUi((s) => s.workspaces.find((item) => item.id === workspaceId));
  const access = useBackgroundSessionsAccess(workspace);
  const [busy, setBusy] = useState<string | null>(null);
  const [retryToken, setRetryToken] = useState(0);
  const { tabs } = useHostBackgroundListing(workspace, access, true, retryToken);

  if (tabs.length === 0) return null;
  const takeOver = async (tab: BackgroundTab) => {
    const key = backgroundTabKey(tab);
    setBusy(key);
    try {
      const result = await takeOverBackgroundTab(tab, {
        // Leaving the workspace while the session list loads drops the takeover instead of pulling the user back.
        isCurrent: () => useUi.getState().activeWorkspaceId === workspaceId,
        guard: (session) => {
          // A listing up to one refresh old may name a session this workspace no longer holds.
          const owner = useUi.getState().workspaces.find((item) => item.id === workspaceId);
          const remoteOwner = resolveHostGate(owner, session, {}).remoteOwner;
          if (!owner || owner.sessionId !== session.id || (remoteOwner && !workspaceSessionMatches(owner, session, {}))) {
            throw ownError(t("This terminal does not belong to the current host. Reconnect before taking it over."));
          }
          // The takeover adds the tab to the active pane right after this check: make that the pane that was used.
          if (paneId && owner.panes.some((pane) => pane.id === paneId)) useUi.getState().setActivePane(paneId, workspaceId);
        },
      });
      if (!result.ok && "error" in result) {
        useUi.getState().pushToast("error", t("Takeover failed: {error}", { error: result.error }));
        setRetryToken((value) => value + 1);
      }
    } finally {
      setBusy((current) => (current === key ? null : current));
    }
  };
  const shown = tabs.slice(0, BACKGROUND_LIST_LIMIT);
  return (
    <section aria-label={t("Persistent terminals running in the background")} className="w-full border-t border-neutral-800/70 pt-3 text-left">
      <div className="mb-1 text-[11.5px] font-medium text-neutral-500">{t("Persistent terminals running in the background")}</div>
      <ul className="flex flex-col gap-1">
        {shown.map((tab) => {
          const key = backgroundTabKey(tab);
          const name = backgroundTabName(tab);
          return (
            <li key={key} className="flex items-center gap-2">
              <IconTerminal size={13} className="shrink-0 text-neutral-500" />
              <span className="min-w-0 flex-1 truncate text-[12px] text-neutral-200" title={name}>
                {name}
              </span>
              <button
                type="button"
                className="nx-btn nx-btn-outline nx-btn-xs shrink-0"
                aria-label={t("Take over {name}", { name })}
                disabled={busy !== null}
                onClick={() => void takeOver(tab)}
              >
                {t("Take over")}
              </button>
            </li>
          );
        })}
      </ul>
      {tabs.length > shown.length && (
        <div className="mt-1 text-[11px] text-neutral-500">
          {t("{count} more in \"Background sessions\"", { count: tabs.length - shown.length })}
        </div>
      )}
    </section>
  );
}

export function EmptyState({ onLocal, onPalette }: { onLocal?: () => void; onPalette?: () => void }) {
  const setSessions = useUi((s) => s.setSessions);
  const bindings = useKeybindings();
  const mobile = useShell() === "mobile";
  return (
    <div className="flex h-full flex-col items-center justify-center gap-5 bg-neutral-900 px-6">
      <Logo size={52} />
      <div className="text-center">
        <div className="text-[17px] font-semibold tracking-tight text-neutral-100">NexTerm</div>
        <div className="mt-1 text-xs text-neutral-500">
          {t("SSH, WinRM, files, Docker, databases, and AI in one workbench")}
        </div>
      </div>
      <div className="flex items-center gap-2">
        {!mobile && (
          <button
            className="nx-btn nx-btn-primary"
            onClick={() => {
              if (onLocal) {
                onLocal();
                return;
              }
              void sessionApi.connectLocal().then((s) => {
                setSessions([...useUi.getState().sessions.filter((x) => x.id !== s.id), s]);
                void openTerminalTab(s);
              });
            }}
          >
            <IconTerminal size={14} />
            {t("Open local terminal")}
          </button>
        )}
        {onPalette && (
          <button className="nx-btn nx-btn-outline" onClick={onPalette}>
            <IconCommand size={14} />
            {t("Jump palette")}
          </button>
        )}
      </div>
      <div className="flex flex-wrap items-center justify-center gap-x-3 gap-y-1 text-[11px] text-neutral-500">
        {(
          [
            ["newTerminal", t("New terminal")],
            ["quickConnect", t("Quick connect")],
            ["commandPalette", t("Jump palette")],
            ["toggleSidebar", t("Left sidebar")],
            ["toggleAiSidebar", t("AI sidebar")],
          ] as const
        ).map(([id, label]) => (
          <span key={id} className="inline-flex items-center gap-1">
            <span className="nx-kbd">{formatBinding(bindings[id])}</span>
            {label}
          </span>
        ))}
      </div>
    </div>
  );
}

function RecentRow({ asset, at, onOpen }: { asset: Asset; at: number; onOpen: () => void }) {
  const Icon = assetIcon(asset.kind, typeof asset.options?.icon === "string" ? asset.options.icon : undefined);
  const detail = asset.kind === "local" ? t("This computer") : asset.host?.trim() || assetKindName(asset.kind);
  return (
    <button
      type="button"
      className="flex w-full items-center gap-2.5 rounded-md px-2.5 py-2 text-left transition-colors hover:bg-neutral-800/70 focus-visible:bg-neutral-800/70"
      onClick={onOpen}
    >
      <Icon size={15} className="shrink-0 text-neutral-400" />
      <span className="min-w-0 flex-1">
        <span className="block truncate text-[12.5px] text-neutral-100">{asset.name}</span>
        <span className="block truncate text-[11px] text-neutral-500">
          {assetKindName(asset.kind)} · {detail}
        </span>
      </span>
      <span className="shrink-0 text-[11px] text-neutral-500">{relativeTime(at, Date.now())}</span>
    </button>
  );
}

// WelcomePage is the empty workspace state: recent connections from the connect history, a quick connect entry, a new
// asset entry and, before any asset exists, a short first-run guide.
export function WelcomePage({
  onLocal,
  onQuickConnect,
  onPalette,
}: {
  onLocal?: () => void;
  onQuickConnect?: () => void;
  onPalette?: () => void;
}) {
  const setSessions = useUi((s) => s.setSessions);
  const bindings = useKeybindings();
  const mobile = useShell() === "mobile";
  const queryClient = useQueryClient();
  const assets = useQuery({ queryKey: ["assets"], queryFn: () => assetApi.list() });
  const history = useConnectHistory((s) => s.entries);
  const hiddenIds = useAssetVisibility((s) => s.hiddenIds);
  const [creating, setCreating] = useState(false);
  const [importing, setImporting] = useState(false);
  // Importing reads ~/.ssh/config on this machine, which only the desktop app can do.
  const canImportSsh = !WEB && !mobile;

  const list = assets.data ?? [];
  const recent = recentConnections(list, history, { hiddenIds, mobile });
  const firstRun = assets.isSuccess && list.filter((asset) => asset.kind !== "local").length === 0;
  const openLocal = () => {
    if (onLocal) {
      onLocal();
      return;
    }
    void sessionApi.connectLocal().then((s) => {
      setSessions([...useUi.getState().sessions.filter((x) => x.id !== s.id), s]);
      void openTerminalTab(s);
    });
  };
  const onSaved = (asset?: Asset) => {
    setCreating(false);
    void queryClient.invalidateQueries({ queryKey: ["assets"] });
    void queryClient.invalidateQueries({ queryKey: ["asset-search"] });
    void queryClient.invalidateQueries({ queryKey: ["groups"] });
    void queryClient.invalidateQueries({ queryKey: ["credentials"] });
    if (asset) void connectAsset(asset);
  };

  return (
    <div className="flex h-full flex-col items-center gap-5 overflow-y-auto bg-neutral-900 px-6 py-8" data-testid="welcome-page">
      <div className="m-auto flex w-full max-w-md flex-col items-center gap-5">
        <Logo size={48} />
        <div className="text-center">
          <div className="text-[17px] font-semibold tracking-tight text-neutral-100">NexTerm</div>
          <div className="mt-1 text-xs text-neutral-500">{t("SSH, WinRM, remote desktop, files, Docker, databases, and AI in one workbench")}</div>
        </div>
        <div className="flex flex-wrap items-center justify-center gap-2">
          {onQuickConnect && (
            <button className="nx-btn nx-btn-primary" onClick={onQuickConnect}>
              <IconSearch size={14} />
              {t("Quick connect")}
            </button>
          )}
          <button className={onQuickConnect ? "nx-btn nx-btn-outline" : "nx-btn nx-btn-primary"} onClick={() => setCreating(true)}>
            <IconPlus size={14} />
            {t("New asset")}
          </button>
          {!mobile && (
            <button className="nx-btn nx-btn-outline" onClick={openLocal}>
              <IconTerminal size={14} />
              {t("Open local terminal")}
            </button>
          )}
          {onPalette && (
            <button className="nx-btn nx-btn-outline" onClick={onPalette}>
              <IconCommand size={14} />
              {t("Jump palette")}
            </button>
          )}
        </div>

        {firstRun ? (
          <section aria-label={t("Get started")} className="w-full rounded-xl border border-neutral-800/70 bg-neutral-950/45 px-4 py-3.5">
            <div className="text-[12.5px] font-semibold text-neutral-100">{t("Get started")}</div>
            <p className="mt-2 text-[12px] text-neutral-400">
              {onQuickConnect && !WEB ? t("Connect right after creating an asset. For a one-off connection, enter user@host in \"Quick connect\".") : t("Connect right after creating an asset.")}
            </p>
            {canImportSsh && (
              <div className="mt-3 flex flex-col items-start gap-1.5">
                <button className="nx-btn nx-btn-primary nx-btn-sm" onClick={() => setImporting(true)}>
                  <IconDownload size={13} />
                  {t("Import from SSH config")}
                </button>
                <span className="text-[11px] text-neutral-500">{t("Import the hosts in ~/.ssh/config as assets.")}</span>
              </div>
            )}
          </section>
        ) : (
          <section aria-label={t("Recent connections")} className="w-full">
            <div className="mb-1 px-2.5 text-[11.5px] font-medium text-neutral-500">{t("Recent connections")}</div>
            {assets.isPending ? (
              <div className="nx-hint px-2.5 py-2" role="status">
                {t("Loading…")}
              </div>
            ) : assets.isError ? (
              <div className="nx-hint px-2.5 py-2" role="status">
                {t("Cannot load the asset list, so recent connections are unavailable.")}
              </div>
            ) : recent.length === 0 ? (
              <div className="nx-hint px-2.5 py-2">{t("No connection history yet. Hosts you have connected to appear here.")}</div>
            ) : (
              <ul className="flex flex-col">
                {recent.map(({ asset, at }) => (
                  <li key={asset.id}>
                    <RecentRow asset={asset} at={at} onOpen={() => void connectAsset(asset)} />
                  </li>
                ))}
              </ul>
            )}
          </section>
        )}

        {!mobile && (
          <div className="flex flex-wrap items-center justify-center gap-x-3 gap-y-1 text-[11px] text-neutral-500">
            {(
              [
                ["quickConnect", t("Quick connect")],
                ["newTerminal", t("New terminal")],
                ["commandPalette", t("Jump palette")],
                ["toggleSidebar", t("Left sidebar")],
              ] as const
            ).map(([id, label]) => (
              <span key={id} className="inline-flex items-center gap-1">
                <span className="nx-kbd">{formatBinding(bindings[id])}</span>
                {label}
              </span>
            ))}
          </div>
        )}
      </div>
      {creating && (
        <Lazy fallback="none" overlay>
          <AssetEditor kind="asset" onClose={() => setCreating(false)} onSaved={onSaved} />
        </Lazy>
      )}
      {importing && <SshImportDialog onClose={() => setImporting(false)} />}
    </div>
  );
}
