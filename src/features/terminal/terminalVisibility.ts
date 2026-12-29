import { terminalApi } from "../../ipc/commands";

const lastVisibleSync = new Map<string, { visible: boolean; promise: Promise<void> }>();

// Deduplicates back-to-back terminal_set_visible IPCs (e.g. XtermView and TerminalPane both syncing visibility on tab reveal).
export function syncTerminalVisible(tabId: string, visible: boolean): Promise<void> {
  const prev = lastVisibleSync.get(tabId);
  if (prev && prev.visible === visible) return prev.promise;
  const promise = typeof terminalApi.setVisible === "function"
    ? Promise.resolve(terminalApi.setVisible(tabId, visible)).catch(() => undefined)
    : Promise.resolve();
  lastVisibleSync.set(tabId, { visible, promise });
  return promise;
}

export function clearTerminalVisible(tabId: string): void {
  lastVisibleSync.delete(tabId);
}
