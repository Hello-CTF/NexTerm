import { type AiPermissionMode } from "../../../ipc/commands";
import { type ChatItem, type ConfirmItem, type StatusLine } from "../conversation";
import type { AiRunDto } from "../../../ipc/types";
import { useUi, aiSidebarBoardKey, AI_CONSOLE_BOARD_KEY } from "../../../app/store";
import { formatBytes } from "../../../ui/format";
import { errorSearchText, ownError, ownText } from "../../../ui/errorText";
import { t, translateMessage } from "../../../i18n";

export { CONFIRM_HELP, CONFIRM_RESOLUTION, confirmTitle, toolLabel } from "./aiConfirmLabels";


export interface RefChip {
  id: string;
  kind: "asset" | "tab" | "file" | "text" | "problem";
  label: string;
  detail: string;
  refId: string;
  path?: string;
  sessionId?: string;
  // Inline content for kinds "text" and "problem"; sent as a data reference, never merged into the message.
  text?: string;
  // UI only, never sent: the text is something the user selected (a terminal or editor selection, not command
  // output), and where it came from so the chip can jump back: a store tab, or a file and line range.
  selection?: boolean;
  sourceTabId?: string;
  sourceFile?: RefFileSource;
}

export interface RefFileSource {
  sessionId: string;
  path: string;
  // 1-based, inclusive; absent for a whole-file reference.
  line?: number;
  endLine?: number;
}

export { composeUserMessage, splitUserRefs } from "../userRefs";

export const MODE_OPTIONS: { value: AiPermissionMode; label: string; hint: string }[] = [
  { value: "read_only", label: t("Read-only"), hint: t("The AI can only view; any change is rejected") },
  { value: "read_write", label: t("Read-write"), hint: t("Reads run directly; changes need your confirmation. After \"Allow for this conversation\", similar actions are not asked again here.") },
  { value: "silent", label: t("Auto run"), hint: t("Ordinary changes run directly. High-risk operations and ones whose impact cannot be determined still require your confirmation.") },
  {
    value: "full_access",
    label: t("Full access"),
    hint: t("Runs everything except forbidden operations directly, including high-risk and undeterminable ones; block-rule hits and changes across hosts still ask. Production is treated as Auto-run; scheduled tasks never use this mode."),
  },
];

export const MODE_LABEL: Record<AiPermissionMode, string> = {
  read_only: t("Read-only"),
  read_write: t("Read-write"),
  silent: t("Auto run"),
  full_access: t("Full access"),
};

// Full access is the one mode that skips confirmation for high-risk commands,
// so choosing it always goes through an explicit confirmation first.
export function fullAccessConfirmText(perHost: boolean): string {
  return t(
    "Switch to Full access?\n\n{scope}, the AI will run every operation except forbidden ones directly, including high-risk and undeterminable commands (for example rebooting a host or running interpreter code), without asking first. This can cause data loss or service outages.\n\nStill asks: operations that hit an interception rule; high-risk and undeterminable operations on production; changes across hosts or on multiple hosts. Forbidden operations are always refused, and scheduled tasks never use this mode.",
    { scope: perHost ? t("On this host") : t("On every host without its own mode") },
  );
}

// appliedPermissionMode is the mode a tool call on this scope is decided with: full access never reaches a production
// target, which the backend decides as Auto run.
export function appliedPermissionMode(mode: AiPermissionMode, production: boolean): { mode: AiPermissionMode; capped: boolean } {
  if (production && mode === "full_access") return { mode: "silent", capped: true };
  return { mode, capped: false };
}

// permissionSourceText says why a mode applies: the global mode, or this host's own setting.
export function permissionSourceText(source: "global" | "host"): string {
  return source === "host" ? t("Separate setting for this host") : t("Global default");
}

export const PLAN_MODE_HINT =t("Generate a plan first and run it after approval");

export const PLAN_EXECUTE_MESSAGE = t("Run the plan above.");

export const AI_RESYNC_BACKOFF_MS = 1000;
export const AI_RESYNC_MAX_ATTEMPTS = 2;
export const AI_SYNC_NOTICE_DISMISS_MS = 2400;
export const AI_HITL_EXPIRY_GRACE_MS = 500;
// A run whose channel delivered nothing for this long is caught up from its
// persisted events by the terminal poll.
export const AI_LIVE_DELIVERY_WINDOW_MS = 10_000;

// isStaleInteractionError recognizes the backend's refusal of a confirmation or
// answer that no longer matches a pending request: another client handled it,
// it expired, or its run ended.
export function isStaleInteractionError(e: unknown): boolean {
  const source = errorSearchText(e);
  return source.includes("The confirmation has expired, is a duplicate, or does not belong to the current tool call") || source.includes("AI task does not exist or has ended");
}

export function latestPlanApproved(items: ChatItem[]): boolean {
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i];
    if (item.role === "plan") return false;
    if (item.role === "user" && item.text.trim() === PLAN_EXECUTE_MESSAGE) return true;
  }
  return false;
}

export interface AiCreatedTerminal {
  tabId: string;
  sessionId: string;
  title?: string;
}

// aiCreatedTerminalOf extracts the structured terminal_create foreground
// payload the backend puts on a successful tool result event.
export function aiCreatedTerminalOf(ev: Record<string, unknown>): AiCreatedTerminal | null {
  if (ev.type !== "toolResult" && ev.type !== "subagentToolResult") return null;
  if (ev.ok !== true) return null;
  const raw = ev.terminal;
  if (!raw || typeof raw !== "object") return null;
  const terminal = raw as Record<string, unknown>;
  if (typeof terminal.tabId !== "string" || terminal.tabId === "") return null;
  if (typeof terminal.sessionId !== "string" || terminal.sessionId === "") return null;
  return {
    tabId: terminal.tabId,
    sessionId: terminal.sessionId,
    title: typeof terminal.title === "string" && terminal.title !== "" ? terminal.title : undefined,
  };
}

export type SlashItem = { key: string; label: string; hint: string; run: () => void };

export function permanentScopeText(card: ConfirmItem): string {
  return t("Always allow {value}", { value: translateMessage(card.permanentScope ?? "") });
}

export function extractUrls(text: string): string[] {
  const found = text.match(/https?:\/\/[^\s"'<>）)\]]+/g) ?? [];
  return [...new Set(found)];
}

export const DRAG_AI_TAB = "application/x-nexterm-ai-tab";

export type AiWorkspaceScope = {
  kind: string;
  title: string;
  assetId?: string;
  connId?: string;
  dbKind?: string;
  assetKind?: string;
};

export const AI_DB_KIND_LABEL: Record<string, string> = {
  mysql: "MySQL",
  postgres: "PostgreSQL",
  redis: "Redis",
};

export function aiScopeForWorkspace(
  workspace: AiWorkspaceScope | null,
  sessionId?: string,
  tabId?: string,
  boardKey?: string,
): Record<string, unknown> {
  // An assistant of the AI workspace has no host, terminal or connection of its own; every target is explicit.
  if (boardKey === AI_CONSOLE_BOARD_KEY) return { kind: "console" };
  const scope: Record<string, unknown> = { sessionId, tabId };
  if (workspace?.kind === "session" && workspace.assetId) scope.assetId = workspace.assetId;
  if (workspace?.kind !== "db" || !workspace.connId) return scope;
  scope.connId = workspace.connId;
  if (workspace.assetId) scope.assetId = workspace.assetId;
  return scope;
}

// runScopeForRefs picks the scope a run is sent with. Without an active terminal (its tab closed, or a non-terminal
// view in front) a message that @-references exactly one terminal targets that terminal, as if it were active;
// otherwise the run would have no terminal to act on and could only report the closed one.
export function runScopeForRefs(scope: Record<string, unknown>, refs: readonly RefChip[]): Record<string, unknown> {
  // A console chat has no implicit target; an @-referenced terminal stays a reference, not the scope.
  if (scope.kind === "console" || scope.tabId || scope.connId) return scope;
  const tabs = refs.filter((ref) => ref.kind === "tab" && ref.refId && ref.sessionId);
  if (tabs.length !== 1) return scope;
  return { sessionId: tabs[0].sessionId, tabId: tabs[0].refId };
}

export function aiDatabaseScopeLabel(
  workspace: AiWorkspaceScope,
  asset: { name: string; kind: string } | null,
): string {
  const kind = workspace.dbKind || asset?.kind || workspace.assetKind;
  const kindLabel = kind ? AI_DB_KIND_LABEL[kind] ?? kind : t("Unknown type");
  const target = asset?.name?.trim() || workspace.connId || workspace.title || t("Unnamed connection");
  return t("Database: {target} · {kindLabel}", { target, kindLabel });
}

export function runStatusOf(runs: AiRunDto[]): "running" | "interrupted" | null {
  if (runs.some((run) => run.status === "running")) return "running";
  if (runs.some((run) => run.status === "interrupted" && run.finishedAt == null)) return "interrupted";
  return null;
}

export function currentAiBoardKey(): string {
  const state = useUi.getState();
  const active =
    state.workspaces.find((workspace) => workspace.id === state.activeWorkspaceId) ??
    state.workspaces[state.workspaces.length - 1] ??
    null;
  return aiSidebarBoardKey(active);
}

export function terminalEventOf(run: AiRunDto): Record<string, unknown> | null {
  if (run.status === "canceled") return { type: "canceled", message: ownText(t("Stopped")) };
  if (run.status === "completed") {
    return {
      type: "done",
      answer: run.answer,
      turns: run.turns,
      tokensIn: run.tokensIn,
      tokensOut: run.tokensOut,
      cacheCreationTokens: run.cacheCreationTokens,
      latencyMs: run.latencyMs,
    };
  }
  if (run.status === "failed") return { type: "error", message: run.error || ownText(t("The AI task failed. Try again.")) };
  if (run.status === "expired") return { type: "error", message: run.error || ownText(t("The AI task has expired. Send it again.")) };
  if (run.status === "interrupted" && run.finishedAt != null) {
    return { type: "error", message: run.error || ownText(t("The AI task was interrupted. Try again.")) };
  }
  return null;
}

export interface AiChatTabProps {
  sessionId?: string;
  tabId?: string;
  boardKey: string;
  // "dock" is the right-hand sidebar, shown while the sidebar is open; "console" is a full-size assistant of the AI
  // workspace, whose visibility is `active` alone.
  surface?: "dock" | "console";
  conversationId?: string;
  active: boolean;
  tabKey: string;
  draft?: string;
  onDraftChange: (v: string) => void;
  onConversationChange: (conversationId: string | undefined, title?: string) => void;
  onTitleChange: (title: string) => void;
}

export function readAsDataUrl(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const fr = new FileReader();
    fr.onload = () => resolve(String(fr.result));
    fr.onerror = () => reject(ownError(t("Failed to read the image")));
    fr.readAsDataURL(file);
  });
}

export function statusText(s: StatusLine): string {
  if (s.phase === "paused") return t("Takeover paused: {value}", { value: s.detail ? translateMessage(s.detail) : t("Paused by user") });
  if (s.phase === "compacting") return (s.detail ? translateMessage(s.detail) : undefined) ?? t("Context is near the limit; compressing earlier command output...");
  if (s.phase === "thinking") return s.turn ? t("Step {turn} · Thinking…", { turn: s.turn }) : t("Thinking…");
  if (s.phase === "tool_args") {
    return t("{value} · generated arguments {value2}", { value: preparingLabel(s.tool), value2: formatBytes(s.chars ?? 0) });
  }
  return s.detail ?? s.phase;
}

export function preparingLabel(tool?: string): string {
  switch (tool) {
    case "write_file":
      return t("Preparing content to write");
    case "edit_file":
      return t("Preparing changes");
    case "exec_commands":
      return t("Preparing command");
    case "send_keys":
      return t("Preparing keys");
    default:
      return t("Preparing tool parameters");
  }
}

export function interceptionRuleFromCard(card: ConfirmItem): string | null {
  if (card.tool === "write_file" || card.tool === "edit_file") {
    const path = card.preview?.path.trim();
    return path ? path.slice(0, 120) : null;
  }
  if (card.tool === "exec_commands") {
    const commands = (card.commands ?? []).map((command) => command.trim()).filter(Boolean);
    return commands.length > 0 ? commands.join("\n").slice(0, 120) : null;
  }
  return null;
}
export type AiChatBase = Omit<AiChatTabProps, "conversationId"> & { boundConversationId: string | undefined };
