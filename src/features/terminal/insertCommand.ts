import { terminalApi } from "../../ipc/commands";
import { useUi, type AppTab } from "../../app/store";
import { visibleActiveWorkspace, type WorkspaceVisibilityState } from "../../app/projectFocus";
import { ask } from "../../ui/dialogs";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { insertRisk } from "../explorer/snippetInsert";
import { classifyAssetProduction } from "../production/productionSettings";
import { t } from "../../i18n";

export interface CommandInsertTarget {
  // Kernel terminal tab the text is written to.
  tabId: string;
  // Host name shown in the production confirmation.
  hostLabel: string;
  // Set when the terminal's host is classified as a production environment.
  productionEnvironment: string | null;
}

// Each mounted terminal reports which buffer is in front, keyed by its kernel tab id.
const bufferProbes = new Map<string, () => "normal" | "alternate" | undefined>();

export function registerTerminalBufferProbe(tabId: string, probe: () => "normal" | "alternate" | undefined): () => void {
  bufferProbes.set(tabId, probe);
  return () => {
    if (bufferProbes.get(tabId) === probe) bufferProbes.delete(tabId);
  };
}

// terminalBufferInFront reports which buffer a mounted terminal shows; undefined when it is not mounted.
export function terminalBufferInFront(tabId: string): "normal" | "alternate" | undefined {
  return bufferProbes.get(tabId)?.();
}

function copyAction(command: string) {
  return {
    label: t("Copy command"),
    onSelect: () => {
      void copyText(command).catch((cause: unknown) => {
        useUi.getState().pushToast("error", t("Copy failed: {value}", { value: describeError(cause) }));
      });
    },
  };
}

type WorkspaceSelection = WorkspaceVisibilityState;

// activeTerminalTab is the terminal tab of the active pane in the active workspace, as terminalTarget() picks it.
function activeTerminalTab(state: WorkspaceSelection): AppTab | null {
  const ws = visibleActiveWorkspace(state);
  const pane = ws?.panes.find((p) => p.id === ws.activePaneId) ?? ws?.panes[0] ?? null;
  const tab = pane?.tabs.find((candidate) => candidate.id === pane.activeTabId) ?? null;
  if (!tab || tab.kind !== "terminal" || !tab.tabId || tab.dead || tab.exited) return null;
  return tab;
}

// selectHasActiveTerminal is a store selector: whether text can be inserted into the active terminal right now.
export function selectHasActiveTerminal(state: WorkspaceSelection): boolean {
  return activeTerminalTab(state) !== null;
}

export function activeTerminalInsertTarget(): CommandInsertTarget | null {
  const state = useUi.getState();
  const tab = activeTerminalTab(state);
  if (!tab?.tabId) return null;
  const session = state.sessions.find((item) => item.id === tab.sessionId);
  const production = classifyAssetProduction(session?.assetId ?? tab.assetId);
  return {
    tabId: tab.tabId,
    hostLabel: session?.name ?? tab.title,
    productionEnvironment: production?.production ? production.environment : null,
  };
}

// insertCommandAtPrompt types a command at the terminal prompt without a newline, so the user reviews it before
// running it. Like the command history search, text with line breaks or control characters is never typed (it
// would run or change terminal state); the user can copy it instead. A production host always asks first.
export async function insertCommandAtPrompt(target: CommandInsertTarget, rawCommand: string): Promise<boolean> {
  const pushToast = useUi.getState().pushToast;
  const command = rawCommand.replace(/[\r\n]+$/, "");
  if (!command.trim()) {
    pushToast("info", t("No command to insert"));
    return false;
  }
  if (insertRisk(command) !== "none") {
    pushToast("info", t("The command contains line breaks or control characters and was not inserted into the terminal"), copyAction(command));
    return false;
  }
  // A full-screen program (vim, less, a pager or REPL) would take the text as keystrokes, not as a shell command.
  if (bufferProbes.get(target.tabId)?.() === "alternate") {
    pushToast("info", t("A full-screen program is running in the terminal, so the command was not typed; exit it and try again"), copyAction(command));
    return false;
  }
  if (target.productionEnvironment !== null) {
    const ok = await ask(
      t("\"{host}\" belongs to the production environment \"{environment}\". Type this command into its terminal? (It will not run automatically.)\n{command}", {
        host: target.hostLabel,
        environment: target.productionEnvironment,
        command,
      }),
      { kind: "warning" },
    );
    if (!ok) return false;
  }
  try {
    await terminalApi.write(target.tabId, new TextEncoder().encode(command));
    return true;
  } catch (cause) {
    pushToast("error", t("Failed to insert into terminal: {value}", { value: describeError(cause) }));
    return false;
  }
}
