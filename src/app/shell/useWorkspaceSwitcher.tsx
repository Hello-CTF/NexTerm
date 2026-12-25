import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import {
  useUi,
  useWorkspaceList,
  restoreClosedTab,
  sessionStatusText,
  sessionReconnectStatusText,
  type Workspace,
} from "../store";
import { useClosedTabs } from "../closedTabs";
import { formatBinding, useKeybindings } from "../keybindings";
import { useShowWorkspaceTabBar } from "../preferences";
import { type ContextMenuState, type MenuItem } from "../../ui/ContextMenu";
import { IconArrowDown, IconArrowUp, IconClose, IconHistory } from "../../ui/icons";
import { workspaceIcon } from "./AppHeader";
import { hideMobileHome } from "./mobileHome";
import { helperComponentMenuItem } from "../../features/terminal/helperMenu";
import { t } from "../../i18n";

// useWorkspaceSwitcher builds the header's workspace switcher menu.
export function useWorkspaceSwitcher(visibleWorkspaces: Workspace[], closeAllWorkspaces: () => Promise<void>) {
  const workspaces = useWorkspaceList();
  const setActiveWorkspace = useUi((s) => s.setActiveWorkspace);
  const closeWorkspace = useUi((s) => s.closeWorkspace);
  const closedTabEntries = useClosedTabs((s) => s.stack.entries);
  const restoreBinding = useKeybindings().restoreClosedTab;
  const tabBarShown = useShowWorkspaceTabBar();
  const [wsMenu, setWsMenu] = useState<ContextMenuState | null>(null);

  const buildWorkspaceMenuItems = useCallback(
    (): MenuItem[] => {
      // Session status is read when the menu is built, so status changes do not re-render the app shell.
      const sessions = useUi.getState().sessions;
      const items: MenuItem[] = visibleWorkspaces.map((w) => {
        const Icon = workspaceIcon(w);
        const session = sessions.find((s) => s.id === w.sessionId);
        const tabCount = w.panes.flatMap((p) => p.tabs).length;
        return {
          kind: "item",
          label: w.title,
          icon: <Icon size={12} />,
          hint: [
            w.kind === "tools" ? t("Tools") : null,
            w.kind === "ai" ? t("AI assistant") : null,
            w.panes.length > 1 ? t("Split") : null,
            sessionReconnectStatusText(session) || (session ? sessionStatusText(session.status, session.liveness) : null),
            w.kind === "ai" ? null : t("{tabCount} tabs", { tabCount }),
          ]
            .filter(Boolean)
            .join(" · "),
          onSelect: () => {
            hideMobileHome();
            setActiveWorkspace(w.id);
          },
          trailingAction: {
            label: t("Close workspace {title}", { title: w.title }),
            icon: <IconClose size={12} />,
            disabled: !w.closable,
            keepOpen: true,
            onSelect: () => void closeWorkspace(w.id),
          },
        };
      });
      if (workspaces.length > 0) items.push({ kind: "separator" });
      // The active workspace's host component, reachable without a terminal open; the project strip's tab menu offers
      // the same entry for each workspace.
      const active = visibleWorkspaces.find((w) => w.id === useUi.getState().activeWorkspaceId);
      const helperItem = active ? helperComponentMenuItem(active, sessions) : null;
      if (helperItem) items.push({ ...helperItem, hint: active?.title }, { kind: "separator" });
      // The workspace tab bar moves workspaces; without it this list is the only place that shows their order.
      if (active && !tabBarShown && visibleWorkspaces.length > 1) {
        const index = visibleWorkspaces.indexOf(active);
        const move = (label: string, icon: ReactNode, neighbor: Workspace | undefined): MenuItem => ({
          kind: "item", label, icon, hint: active.title, disabled: !neighbor,
          onSelect: () => {
            const { workspaces: all, moveWorkspace } = useUi.getState();
            moveWorkspace(all.findIndex((w) => w.id === active.id), all.findIndex((w) => w.id === neighbor?.id));
          },
        });
        items.push(
          move(t("Move up"), <IconArrowUp size={12} />, visibleWorkspaces[index - 1]),
          move(t("Move down"), <IconArrowDown size={12} />, visibleWorkspaces[index + 1]),
          { kind: "separator" },
        );
      }
      if (workspaces.length > 0) {
        items.push({
          kind: "item",
          label: t("Close all workspaces"),
          icon: <IconClose size={12} />,
          hint: t("{length} can be closed", { length: workspaces.filter((workspace) => workspace.closable).length }),
          danger: true,
          disabled: !workspaces.some((workspace) => workspace.closable),
          onSelect: () => void closeAllWorkspaces(),
        });
      }
      items.push({ kind: "separator" });
      const latestClosed = closedTabEntries[0];
      items.push({
        kind: "item",
        label: t("Reopen closed tab"),
        icon: <IconHistory size={12} />,
        hint: latestClosed?.title,
        accel: restoreBinding === null ? undefined : formatBinding(restoreBinding),
        disabled: !latestClosed,
        onSelect: () => void restoreClosedTab(),
      });
      return items;
    },
    [visibleWorkspaces, workspaces, setActiveWorkspace, closeWorkspace, closeAllWorkspaces, closedTabEntries, restoreBinding, tabBarShown],
  );
  const buildWorkspaceMenuItemsRef = useRef(buildWorkspaceMenuItems);
  buildWorkspaceMenuItemsRef.current = buildWorkspaceMenuItems;
  const openWorkspaceSwitcher = useCallback(
    (anchor: HTMLElement) => {
      const rect = anchor.getBoundingClientRect();
      setWsMenu({ x: rect.left, y: rect.bottom + 4, title: t("Workspace"), items: buildWorkspaceMenuItems() });
    },
    [buildWorkspaceMenuItems],
  );
  // Closing a workspace from its row keeps the switcher open, so the open menu follows the workspace list.
  useEffect(() => {
    setWsMenu((menu) => menu && { ...menu, items: buildWorkspaceMenuItemsRef.current() });
  }, [visibleWorkspaces, workspaces]);

  const closeWorkspaceSwitcher = useCallback(() => setWsMenu(null), []);
  return { wsMenu, openWorkspaceSwitcher, closeWorkspaceSwitcher };
}
