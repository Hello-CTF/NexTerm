import { sessionApi, terminalApi, type LiveTabInfo } from "../../ipc/commands";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { useUi } from "../../app/store";
import { t as tr } from "../../i18n";

function localRunningTabs(sessionId: string): string[] {
  return useUi
    .getState()
    .workspaces.flatMap((w) => w.panes.flatMap((p) => p.tabs))
    .filter(
      (t) =>
        t.kind === "terminal" &&
        t.sessionId === sessionId &&
        t.tabId &&
        !t.dead &&
        !t.exited,
    )
    .map((t) => t.tabId as string);
}

export async function runningTerminalCount(sessionId: string): Promise<number> {
  const local = localRunningTabs(sessionId);
  let listed: LiveTabInfo[];
  try {
    listed = await terminalApi.listLive();
  } catch {
    return local.length;
  }
  const sessionTabs = listed.filter((t) => t.sessionId === sessionId);
  const listedIds = new Set(sessionTabs.map((t) => t.tabId));
  const live = sessionTabs.filter((t) => !t.exited);
  return live.length + local.filter((tabId) => !listedIds.has(tabId)).length;
}

export async function disconnectSessionWithConfirm(
  sessionId: string,
  sessionName: string,
): Promise<void> {
  const n = await runningTerminalCount(sessionId);
  const ok = await ask(
    n > 0
      ? tr("Disconnect \"{sessionName}\"?\n\n{n} terminals are running. After disconnecting, processes in temporary terminals will be terminated and cannot be recovered. Persistent terminals will stay in \"Background sessions\" and can be taken over later.", { sessionName, n })
      : tr("Disconnect \"{sessionName}\"?", { sessionName }),
    { title: tr("Disconnect"), kind: "warning" },
  );
  if (!ok) return;
  const { pushToast } = useUi.getState();
  try {
    await sessionApi.disconnect(sessionId);
    pushToast("info", tr("Disconnected"));
  } catch (e) {
    pushToast("error", tr("Failed to disconnect: {value}", { value: describeError(e) }));
  }
}
