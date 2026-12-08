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
      const ok = await ask(tr("AI 正在回答，关闭标签页将停止本次回答。确定要关闭吗？"), {
        title: tr("关闭 AI 标签页"),
        kind: "warning",
      });
      if (!ok) return false;
      if (aiTabBusyIds.has(tab.id)) {
        const cancelAndConfirm = aiTabRunControls.get(tab.id);
        if (!cancelAndConfirm) {
          useUi.getState().pushToast("error", tr("未能确认 AI 已停止，标签页已保留。请稍后重试"));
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
