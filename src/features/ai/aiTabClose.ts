import { useUi, type AiDockTab } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { aiTabBusyIds, aiTabRunControls } from "./runOwnership";
import { t as tr } from "../../i18n";

const requests = new Map<string, Promise<boolean>>();

// closeAiTabGuarded closes an AI tab, first stopping a run that is still going once the user confirms. A second
// request for the same tab while one is pending shares its outcome, so a double click asks once.
export function closeAiTabGuarded(boardKey: string, tab: AiDockTab): Promise<boolean> {
  const existing = requests.get(tab.id);
  if (existing) return existing;
  const epoch = useUi.getState().aiAccountEpoch;
  const request = (async () => {
    if (aiTabBusyIds.has(tab.id)) {
      const ok = await ask(tr("The AI is replying. Closing the tab will stop this reply. Close it anyway?"), {
        title: tr("Close AI tab"),
        kind: "warning",
      });
      if (!ok) return false;
      if (aiTabBusyIds.has(tab.id)) {
        const cancelAndConfirm = aiTabRunControls.get(tab.id);
        if (!cancelAndConfirm) {
          useUi.getState().pushToast("error", tr("Could not confirm the AI stopped; the tab was kept"));
          return false;
        }
        if (!(await cancelAndConfirm())) return false;
      }
    }
    useUi.getState().closeAiTab(boardKey, tab.id, epoch);
    return true;
  })();
  const tracked = request.finally(() => {
    if (requests.get(tab.id) === tracked) requests.delete(tab.id);
  });
  requests.set(tab.id, tracked);
  return tracked;
}
