import type { AIConversationRunEvent } from "../../ipc/events";
import { t } from "../../i18n";

export type ScheduledRunAction = "reload" | "skipped" | "ignore";

// scheduledRunAction decides what a panel does with an unattended run's event.
// A panel that is busy with a run of its own leaves its history alone: that run
// is adopted by the normal restore path once it settles, and reloading mid-run
// would replace the live stream.
export function scheduledRunAction(
  event: Pick<AIConversationRunEvent, "conversationId" | "phase">,
  currentConversationId: string | undefined,
  busy: boolean,
): ScheduledRunAction {
  if (!currentConversationId || event.conversationId !== currentConversationId) return "ignore";
  if (event.phase === "skipped") return "skipped";
  if (event.phase === "started" || event.phase === "finished") return busy ? "ignore" : "reload";
  return "ignore";
}

// reloadWindowStart picks where a reload of the same conversation starts its message window: the older pages the
// reader already loaded stay loaded, so new scheduled output does not move what they are reading.
export function reloadWindowStart(defaultStart: number, loadedStart: number, keepWindow: boolean): number {
  return keepWindow ? Math.min(defaultStart, loadedStart) : defaultStart;
}

function timeText(at: number | undefined): string {
  return at && at > 0 ? new Date(at).toLocaleString() : "";
}

export function scheduledRunLabel(name: string | undefined, at: number | undefined): string {
  const time = timeText(at);
  if (name && time) return t("定时任务「{name}」触发的运行 · {time}", { name, time });
  if (name) return t("定时任务「{name}」触发的运行", { name });
  if (time) return t("定时任务触发的运行 · {time}", { time });
  return t("定时任务触发的运行");
}

export function scheduledRunSkippedText(name: string | undefined, at: number | undefined): string {
  const time = timeText(at);
  return t("定时任务「{name}」本次运行已跳过：会话仍有任务在运行或等待确认{time}", {
    name: name || t("定时任务"),
    time: time ? ` · ${time}` : "",
  });
}
