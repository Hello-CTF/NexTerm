import { t, translateMessage } from "../../../i18n";
// Wording of the AI approval card and tool results. It imports only i18n so the website demo can mirror the same
// labels; keep it free of app state.

export type ConfirmDecision = "allow" | "allow_session" | "allow_persistent" | "deny";

export const CONFIRM_ACTION_LABELS: Record<ConfirmDecision, string> = {
  allow: t("Allow once"),
  allow_session: t("Allow for this conversation"),
  allow_persistent: t("Always allow"),
  deny: t("Deny"),
};

export const CONFIRM_ALWAYS_BLOCK_LABEL = t("Always block");

// The resolution is stored with the interaction, so it stays in the source language; resolutionLabel shows it in the
// interface language. Interactions stored before English became the source language hold the Chinese text.
export const CONFIRM_RESOLUTION: Record<ConfirmDecision, string> = {
  allow: "Allowed once",
  allow_session: "This type is allowed for this conversation",
  allow_persistent: "Always allowed (you can revoke it anytime in authorization management)",
  deny: "Denied",
};

const RESOLUTION_LABELS: Record<string, string> = {
  "Allowed once": t("Allowed once"),
  "This type is allowed for this conversation": t("This type is allowed for this conversation"),
  "Always allowed (you can revoke it anytime in authorization management)": t("Always allowed (you can revoke it anytime in authorization management)"),
  Denied: t("Denied"),
  已允许一次: t("Allowed once"),
  本会话已允许此类: t("This type is allowed for this conversation"),
  "已永久允许（可随时在授权管理中撤销）": t("Always allowed (you can revoke it anytime in authorization management)"),
  已拒绝: t("Denied"),
};

export function resolutionLabel(resolution: string): string {
  return RESOLUTION_LABELS[resolution] ?? translateMessage(resolution);
}

export const CONFIRM_HELP =
  t("Allow once: this time only. Allow for this conversation: no more asking here. Allow permanently: saved in grant management, revocable. The last two do not cover high-risk, undeterminable or production operations.");

// A tool call the user refused: the badge, the screen reader status and the result body.
export const TOOL_USER_DENIED = {
  badge: t("Denied"),
  status: t("You declined"),
  body: t("This action was denied and not run."),
} as const;

export function confirmTitle(risk: string | undefined): string {
  if (risk === "danger") return t("High-risk action; needs your confirmation");
  if (risk === "unknowable") return t("The impact cannot be determined. Your confirmation is required.");
  return t("Needs your confirmation");
}

// confirmCommandText is what the approval card shows as the action: the rendered call without the tool name the card
// already names in its badge, so "send_keys brew update && brew outdated <enter>" reads as the keys themselves.
export function confirmCommandText(tool: string, rendered: string): string {
  const prefix = `${tool} `;
  return tool && rendered.startsWith(prefix) ? rendered.slice(prefix.length) : rendered;
}

export function toolLabel(tool: string): string {
  switch (tool) {
    case "exec_commands":
      return t("Run commands");
    case "write_file":
      return t("Write files");
    case "edit_file":
      return t("Modify files");
    case "send_keys":
      return t("Send keys");
    case "read_screen":
      return t("Read screen");
    case "terminal_create":
      return t("New terminal");
    case "docker_exec":
      return t("Run in container");
    case "docker_control":
      return t("Container actions");
    case "db_query":
      return t("Database query");
    case "redis_command":
      return t("Redis command");
    case "send_reminder":
      return t("Scheduled reminders");
    case "terminal_subscribe":
      return t("Subscribe to terminal events");
    case "schedule_job":
      return t("Create scheduled job");
    case "list_scheduled_jobs":
      return t("View scheduled jobs");
    case "cancel_scheduled_job":
      return t("Delete scheduled job");
    case "shell_history":
      return t("Read shell history");
    case "find_files":
      return t("Find files");
    case "grep_files":
      return t("Search file contents");
    default:
      return tool;
  }
}

// The backend's refusal text exactly as internal/ai/tools/eino.go and internal/ai/takeover/run.go write it, in the
// English source, then as older backends stored it in Chinese. Tool output is not translated, so these are compared
// untranslated; they are not display copy.
const POLICY_DENIED_PREFIXES = ["Denied by permission policy: ", "权限策略已拒绝: "];
const USER_DENIED_TEXTS = new Set(["The user rejected this operation", "用户拒绝了此操作"]);

// blockedOutcome recognizes the two refusals the backend reports as tool
// failures, so the card shows them as interceptions rather than errors.
export function blockedOutcome(text: string): { by: "policy" | "user"; reason: string } | null {
  const trimmed = text.trim();
  const prefix = POLICY_DENIED_PREFIXES.find((candidate) => trimmed.startsWith(candidate));
  if (prefix) return { by: "policy", reason: translateMessage(trimmed.slice(prefix.length)) };
  if (USER_DENIED_TEXTS.has(trimmed)) return { by: "user", reason: "" };
  return null;
}
