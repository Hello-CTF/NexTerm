import { useMemo, useState, type ReactNode } from "react";
import { isHostWorkspace, restoreClosedTab, useUi } from "../../app/store";
import { useClosedTabs } from "../../app/closedTabs";
import { PortsSection } from "../hosts/PortsSection";
import { HostMonitorSection } from "./HostMonitorSection";
import { IconChevronDown, IconChevronRight, IconClose, IconFile, IconFolder, IconSparkles } from "../../ui/icons";
import { hostToolsSupported } from "../explorer/assetKindFields";
import { t } from "../../i18n";

const FILE_LIMIT = 10;

export interface SessionSidebarProps {
  workspaceId: string | null;
  storeTabId: string;
  kernelTabId: string | null;
  title: string;
  visible: boolean;
  // Already wired command block panel, or null when this terminal records no command blocks.
  commandBlocks: ReactNode | null;
  // Shown in a dialog instead of beside the terminal, which brings its own title, close button and width.
  sheet?: boolean;
  onClose: () => void;
}

interface OpenFile {
  tabId: string;
  path: string;
}

function baseName(path: string): string {
  const trimmed = path.replace(/[\\/]+$/, "");
  const i = Math.max(trimmed.lastIndexOf("/"), trimmed.lastIndexOf("\\"));
  return i >= 0 ? trimmed.slice(i + 1) || trimmed : trimmed;
}

function Collapsible({ label, children }: { label: string; children: ReactNode }) {
  const [open, setOpen] = useState(true);
  return (
    <div className="shrink-0 border-b border-neutral-800/60">
      <button
        type="button"
        className="flex w-full items-center gap-1 px-2.5 py-1.5 text-left text-[11.5px] font-semibold text-neutral-200 hover:bg-neutral-900"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        {open ? <IconChevronDown size={12} /> : <IconChevronRight size={12} />}
        {label}
      </button>
      {open && <div className="min-w-0 px-2.5 pb-2">{children}</div>}
    </div>
  );
}

function FileRow({ path, onClick }: { path: string; onClick: () => void }) {
  return (
    <button
      type="button"
      className="flex w-full min-w-0 items-center gap-1.5 rounded px-1 py-0.5 text-left text-[11.5px] text-neutral-300 hover:bg-neutral-800"
      title={path}
      onClick={onClick}
    >
      <IconFile size={11} className="shrink-0 text-neutral-500" />
      <span className="min-w-0 truncate">{baseName(path)}</span>
    </button>
  );
}

export function SessionSidebar({ workspaceId, storeTabId, kernelTabId, title, visible, commandBlocks, sheet = false, onClose }: SessionSidebarProps) {
  const workspace = useUi((s) => (workspaceId ? s.workspaces.find((w) => w.id === workspaceId) : undefined));
  const [portsOpen, setPortsOpen] = useState(true);
  const entries = useClosedTabs((s) => s.stack.entries);
  const hostName = workspace?.title ?? title;

  const openFiles = useMemo<OpenFile[]>(() => {
    const out: OpenFile[] = [];
    for (const pane of workspace?.panes ?? []) {
      for (const tab of pane.tabs) {
        if ((tab.kind === "files" || tab.kind === "log") && tab.path) out.push({ tabId: tab.id, path: tab.path });
      }
    }
    return out.slice(0, FILE_LIMIT);
  }, [workspace]);

  const closedFiles = useMemo(() => {
    if (!workspace) return [];
    return entries
      .filter((e) => {
        if (e.kind !== "file" || !e.path) return false;
        if (workspace.sessionId && e.sessionId === workspace.sessionId) return true;
        return Boolean(workspace.assetId) && e.assetId === workspace.assetId;
      })
      .slice(0, FILE_LIMIT);
  }, [entries, workspace]);

  const hostWorkspace = isHostWorkspace(workspace);
  // A terminal-only host (Telnet) has no command channel for the port list and no files.
  const hostTools = hostToolsSupported(workspace?.assetKind);
  // What opens elsewhere would stay hidden behind the dialog.
  const leave = () => {
    if (sheet) onClose();
  };
  const openExplorer = () => {
    leave();
    const ui = useUi.getState();
    ui.setLeftOverride(null);
    ui.setLeftOpen(true);
  };

  const referenceTerminal = () => {
    if (!kernelTabId) return;
    leave();
    const ui = useUi.getState();
    ui.queueAiRef({ id: `tab:${storeTabId}`, kind: "tab", label: title, detail: t("Terminals of {hostName}", { hostName }), refId: kernelTabId });
    ui.setRightOpen(true);
  };

  return (
    <aside
      role="complementary"
      aria-label={t("Session sidebar")}
      className={
        sheet
          ? "flex min-w-0 flex-col overflow-x-hidden pointer-coarse:[&_button]:min-h-11"
          : "flex h-full w-[280px] min-w-0 shrink-0 flex-col overflow-x-hidden border-l border-neutral-800/60 bg-neutral-950 @max-[560px]:hidden"
      }
    >
      {!sheet && (
      <div className="nx-panel-head flex h-[31px] shrink-0 items-center gap-1.5 border-b border-neutral-800/60 px-2.5">
        <span className="min-w-0 truncate text-[11.5px] font-semibold text-neutral-200" title={hostName}>
          {t("Session sidebar")}
        </span>
        <div className="nx-spacer" />
        <button type="button" className="nx-icon-btn nx-icon-btn-sm" aria-label={t("Collapse session sidebar")} title={t("Collapse session sidebar")} onClick={onClose}>
          <IconClose size={12} />
        </button>
      </div>
      )}

      {hostTools && (
      <div className={`shrink-0 border-b border-neutral-800/60 ${sheet ? "" : "max-h-[45%] overflow-y-auto"}`}>
        {portsOpen ? (
          <div className="p-2">
            <PortsSection workspace={workspace} visible={visible} hostName={hostName} />
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs mt-1" onClick={() => setPortsOpen(false)}>
              {t("Collapse ports")}
            </button>
          </div>
        ) : (
          <button
            type="button"
            className="flex w-full items-center gap-1 px-2.5 py-1.5 text-left text-[11.5px] font-semibold text-neutral-200 hover:bg-neutral-900"
            aria-expanded={false}
            onClick={() => setPortsOpen(true)}
          >
            <IconChevronRight size={12} />
            {t("Ports")}
          </button>
        )}

        <Collapsible label={t("Host monitor")}>
          <HostMonitorSection workspace={workspace} visible={visible} />
        </Collapsible>

        <Collapsible label={t("Recent files")}>
          <div className="flex flex-col gap-1.5">
            {openFiles.length > 0 && (
              <div>
                <div className="text-[10.5px] text-neutral-500">{t("Opened")}</div>
                {openFiles.map((f) => (
                  <FileRow key={f.tabId} path={f.path} onClick={() => { leave(); useUi.getState().setActiveTab(f.tabId); }} />
                ))}
              </div>
            )}
            {closedFiles.length > 0 && (
              <div>
                <div className="text-[10.5px] text-neutral-500">{t("Recently closed")}</div>
                {closedFiles.map((e) => (
                  <FileRow key={e.key} path={e.path ?? ""} onClick={() => { leave(); void restoreClosedTab(e.key); }} />
                ))}
              </div>
            )}
            {openFiles.length === 0 && closedFiles.length === 0 && <p className="nx-hint m-0 text-[12px]">{t("No recent files")}</p>}
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-xs self-start"
              disabled={!hostWorkspace}
              title={hostWorkspace ? t("Open file browser in the left sidebar") : t("Available in host workspaces only")}
              onClick={openExplorer}
            >
              <IconFolder size={11} />
              {t("Open file browser")}
            </button>
            {!hostWorkspace && <p className="nx-hint m-0 text-[11px]">{t("The file browser is only available in host workspaces.")}</p>}
          </div>
        </Collapsible>
      </div>
      )}

      <div className="flex min-h-0 flex-1 flex-col">
        {commandBlocks ?? <p className="nx-hint m-0 p-3 text-[12px]">{t("This terminal does not support command records.")}</p>}
      </div>

      <div className="shrink-0 border-t border-neutral-800/60 p-2">
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-sm w-full justify-center"
          aria-label={t("Reference this terminal in AI")}
          disabled={!kernelTabId}
          onClick={referenceTerminal}
        >
          <IconSparkles size={12} />
          {t("Reference this terminal in AI")}
        </button>
      </div>
    </aside>
  );
}
