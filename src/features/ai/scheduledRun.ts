import type { AIConversationRunEvent } from "../../ipc/events";
import { formatDateTime, t } from "../../i18n";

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
  return at && at > 0 ? formatDateTime(at, { dateStyle: "medium", timeStyle: "medium" }) : "";
}

export function scheduledRunLabel(name: string | undefined, at: number | undefined): string {
  const time = timeText(at);
  if (name && time) return t("Run triggered by scheduled task \"{name}\" · {time}", { name, time });
  if (name) return t("Run triggered by scheduled task \"{name}\"", { name });
  if (time) return t("Run triggered by a scheduled task · {time}", { time });
  return t("Run triggered by a scheduled task");
}

export function scheduledRunSkippedText(name: string | undefined, at: number | undefined): string {
  const time = timeText(at);
  return t("Scheduled task \"{name}\" skipped this run: the session still has a task running or awaiting confirmation{time}", {
    name: name || t("Scheduled tasks"),
    time: time ? ` · ${time}` : "",
  });
}
