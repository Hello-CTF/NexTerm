import { useUi, workspaceConnectionState, type SessionRuntimeInfo, type Workspace } from "../../app/store";
import { WEB } from "../../ipc/env";
import type { MenuItem } from "../../ui/ContextMenu";
import { t } from "../../i18n";
import { showSettingsSection } from "../settings/settingsNavigation";
import { openHelperPanel } from "./helperPanel";

// openLocalHelperSettings shows this computer's persistent terminal component, which is managed in the settings.
export function openLocalHelperSettings() {
  useUi.getState().addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true });
  showSettingsSection("settings-terminal");
}

// helperComponentMenuItem opens the persistent terminal component of a connected workspace's host: the shared status
// window for an SSH host or managed device, the settings for this computer. It needs no open terminal. Null when the
// workspace has no connected session whose component the app manages.
export function helperComponentMenuItem(workspace: Workspace, sessions: SessionRuntimeInfo[]): Extract<MenuItem, { kind: "item" }> | null {
  if (workspaceConnectionState(workspace, sessions) !== "connected" || !workspace.sessionId) return null;
  const sessionId = workspace.sessionId;
  const kind = sessions.find((session) => session.id === sessionId)?.kind;
  let onSelect: (() => void) | undefined;
  if (kind === "ssh" || kind === "device") onSelect = () => void openHelperPanel(sessionId, { deviceAgent: kind === "device" });
  else if (kind === "local" && !WEB) onSelect = openLocalHelperSettings;
  if (!onSelect) return null;
  return { kind: "item", label: t("Persistent terminal component…"), onSelect };
}
