import { useUi } from "../../../app/store";
import { aiApi } from "../../../ipc/commands";
import type { AiConversationStatus } from "../../../ipc/types";
import { ask, pickSavePath, finishSave } from "../../../ui/dialogs";
import { describeError } from "../../../ui/errorText";
import { isoDate, localDayStart, sanitizeFileName, viewerTimeZone } from "../../terminal/transcriptExport";
import { aiTabBusyIds } from "../runOwnership";
import { currentAiBoardKey, runStatusOf } from "../panel/aiSidebarShared";
import { t } from "../../../i18n";

export const WORKBENCH_STATUSES: AiConversationStatus[] = ["running", "interrupted", "completed", "failed", "idle"];

export function conversationStatusLabel(status: AiConversationStatus): string {
  switch (status) {
    case "running":
      return t("Running");
    case "interrupted":
      return t("Interrupted");
    case "completed":
      return t("Completed");
    case "failed":
      return t("Failed");
    default:
      return t("Not running");
  }
}

export function conversationStatusBadge(status: AiConversationStatus): string {
  switch (status) {
    case "running":
      return "nx-badge-amber";
    case "interrupted":
      return "nx-badge-purple";
    case "failed":
      return "nx-badge-red";
    case "completed":
      return "nx-badge-green";
    default:
      return "";
  }
}

export function conversationTitle(title: string): string {
  return title.trim() || t("(unnamed conversation)");
}

// Quick time ranges shared by the workbench filter and the export dialog; "custom" uses the day inputs.
export type RangePreset = "1" | "7" | "30" | "90" | "all" | "custom";

export const RANGE_PRESETS: { value: Exclude<RangePreset, "custom">; label: () => string }[] = [
  { value: "1", label: () => t("Last 1 day") },
  { value: "7", label: () => t("Last 7 days") },
  { value: "30", label: () => t("Last 30 days") },
  { value: "90", label: () => t("Last 90 days") },
  { value: "all", label: () => t("All") },
];

// presetDates returns the inclusive local day range of a quick pick: the last N days end today.
export function presetDates(preset: Exclude<RangePreset, "custom">, now: Date): { from: string; to: string } {
  if (preset === "all") return { from: "", to: "" };
  const days = Number(preset);
  const from = new Date(now.getFullYear(), now.getMonth(), now.getDate() - (days - 1));
  return { from: isoDate(from), to: isoDate(now) };
}

// rangeBounds turns the inclusive day inputs into [updatedFrom, updatedBefore) in Unix ms; 0 is unbounded.
export function rangeBounds(from: string, to: string): { updatedFrom: number; updatedBefore: number; valid: boolean } {
  const start = from ? localDayStart(from) : null;
  const end = to ? localDayStart(to) : null;
  const updatedFrom = start ? start.getTime() : 0;
  const updatedBefore = end ? new Date(end.getFullYear(), end.getMonth(), end.getDate() + 1).getTime() : 0;
  const valid = (!from || !!start) && (!to || !!end) && (!updatedBefore || updatedBefore > updatedFrom);
  return { updatedFrom, updatedBefore, valid };
}

// The Markdown wording of exported conversations in the interface language; the backend keeps the source wording
// for any key missing here.
export function conversationExportLabels(): Record<string, string> {
  return {
    host: t("Host"),
    unlinked: t("No host"),
    status: t("Status"),
    created: t("Created"),
    updated: t("Last activity"),
    runs: t("Runs"),
    user: t("User"),
    assistant: t("AI"),
    interrupted: t("(Response interrupted)"),
    images: t("Images attached: {count}", { count: "{count}" }),
    tool: t("Tool call"),
    result: t("Result"),
    failed: t("Failed"),
    exitCode: t("Exit code"),
    fileChange: t("File changes"),
    plan: t("Submitted plan"),
    summary: t("Context summary"),
    approvals: t("Approvals"),
    pending: t("Unhandled"),
    question: t("Question"),
    "status.running": t("Running"),
    "status.interrupted": t("Interrupted"),
    "status.completed": t("Completed"),
    "status.failed": t("Failed"),
    "status.idle": t("Not running"),
    "decision.allow": t("Allowed once"),
    "decision.allow_session": t("This type is allowed for this conversation"),
    "decision.allow_persistent": t("Always allowed"),
    "decision.deny": t("Denied"),
    "decision.answered": t("Answered"),
    "decision.expired": t("Expired"),
  };
}

export function approvalDecisionLabel(decision: string): string {
  if (!decision) return t("Unhandled");
  return conversationExportLabels()[`decision.${decision}`] ?? decision;
}

// openConversationInDock shows the conversation in the right AI dock of the current workspace: a dock tab already
// bound to it is focused, otherwise an unused blank tab or a new tab is bound to it. The dock restores the
// conversation from the binding, including a run that is still going.
export function openConversationInDock(conversationId: string, title: string): void {
  const state = useUi.getState();
  const key = currentAiBoardKey();
  const board = state.ensureAiBoard(key);
  const existing = board.tabs.find((tab) => tab.conversationId === conversationId);
  if (existing) {
    state.setActiveAiTab(key, existing.id);
  } else {
    const blank = board.tabs.find((tab) => !tab.conversationId && !(tab.draft ?? "").trim() && !aiTabBusyIds.has(tab.id));
    const tabId = blank?.id ?? state.addAiTab(key);
    state.updateAiTab(key, tabId, { conversationId, title: conversationTitle(title) }, state.aiAccountEpoch);
    state.setActiveAiTab(key, tabId);
  }
  state.setRightOpen(true);
}

// deleteConversationGuarded is the delete flow of the dock's history list: it refuses while one of the
// conversation's runs is going or interrupted, asks for confirmation and deletes through the backend run guard.
// canProceed runs again after the confirmation, so a caller can refuse a run that started meanwhile.
export async function deleteConversationGuarded(
  conversation: { id: string; title: string },
  canProceed: () => boolean = () => true,
): Promise<boolean> {
  const pushToast = useUi.getState().pushToast;
  try {
    const runs = await aiApi.runs(conversation.id, 20);
    const inFlight = runStatusOf(Array.isArray(runs) ? runs : []);
    if (inFlight) {
      pushToast(
        "info",
        inFlight === "running"
          ? t("The AI is working in this conversation. Stop it or wait until it finishes, then delete.")
          : t("This conversation has an interrupted AI task. Open it and resolve that first, then delete."),
      );
      return false;
    }
  } catch (e) {
    // Deleting removes the run records too, so an unchecked conversation is kept.
    pushToast("error", t("Could not check whether an AI task is running in this conversation; not deleted: {value}", { value: describeError(e) }));
    return false;
  }
  const ok = await ask(t("Delete the chat \"{value}\"? Its messages, run records and scheduled tasks will be removed too, and this cannot be undone.", { value: conversation.title || t("(unnamed conversation)") }), {
    kind: "warning",
  });
  if (!ok || !canProceed()) return false;
  try {
    await aiApi.conversationDelete(conversation.id);
  } catch (e) {
    pushToast("error", t("Failed to delete conversation: {value}", { value: describeError(e) }));
    return false;
  }
  return true;
}

// releaseDeletedConversation unbinds dock tabs from a conversation deleted outside them, so none keeps showing it.
export function releaseDeletedConversation(conversationId: string): void {
  const state = useUi.getState();
  for (const [key, board] of Object.entries(state.aiBoards)) {
    for (const tab of board.tabs) {
      if (tab.conversationId === conversationId) {
        state.updateAiTab(key, tab.id, { conversationId: undefined, title: t("New conversation") }, state.aiAccountEpoch);
      }
    }
  }
}

// exportConversationMarkdown saves one conversation as a Markdown file the user picks.
export async function exportConversationMarkdown(
  conversation: { id: string; title: string; assetId?: string },
  hostName?: string,
): Promise<void> {
  const pushToast = useUi.getState().pushToast;
  const name = `${sanitizeFileName(conversationTitle(conversation.title)).replace(/\s+/g, "-")}.md`;
  const path = await pickSavePath(name);
  if (!path) return;
  try {
    await aiApi.conversationExport({
      format: "md",
      ids: [conversation.id],
      path,
      labels: conversationExportLabels(),
      ...(conversation.assetId && hostName ? { hostNames: { [conversation.assetId]: hostName } } : {}),
      ...viewerTimeZone(),
    });
    const where = await finishSave(path, name);
    if (!where) pushToast("info", t("Save canceled"));
    else pushToast("success", t("Exported the conversation to {where}", { where }));
  } catch (error) {
    pushToast("error", t("Export failed: {value}", { value: describeError(error) }));
  }
}
