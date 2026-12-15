import { useSyncExternalStore } from "react";
import { createSyncedPreference } from "../../app/syncedPreference";
import { ask } from "../../ui/dialogs";
import { multilinePasteLines } from "./terminalPaste";
import { t } from "../../i18n";
import { labeled, quoted } from "../../ui/listText";
import { ownError } from "../../ui/errorText";

export { quickCommandBytes } from "./terminalPaste";

export interface QuickCommand {
  label: string;
  text: string;
  /** Send Enter after the text. */
  appendEnter: boolean;
}

// The same limits internal/account/preferences.go enforces for terminal.quickCommands.
export const QUICK_COMMAND_LIMITS = {
  count: 50,
  labelChars: 32,
  textBytes: 4 * 1024,
  totalBytes: 48 * 1024,
} as const;

export const QUICK_COMMANDS_PREFERENCE_KEY = "terminal.quickCommands";
const STORAGE_KEY = "nexterm.quickCommands.v1";

const encoder = new TextEncoder();
const CONTROL_CHARS = /[\u0000-\u001f\u007f-\u009f]/;

/** Returns why a command cannot be saved, or null when it is valid. */
export function quickCommandError(command: QuickCommand): string | null {
  if (!command.label.trim()) return t("Enter a name");
  if ([...command.label].length > QUICK_COMMAND_LIMITS.labelChars) {
    return t("Name can be at most {labelChars} characters", { labelChars: QUICK_COMMAND_LIMITS.labelChars });
  }
  if (CONTROL_CHARS.test(command.label)) return t("Name cannot contain line breaks or control characters");
  if (!command.text) return t("Enter the content to send");
  if (command.text.includes("\0")) return t("Content cannot contain NUL characters");
  if (encoder.encode(command.text).length > QUICK_COMMAND_LIMITS.textBytes) return t("Content cannot exceed 4 KiB");
  return null;
}

/** Returns why the whole list cannot be saved, or null when it is valid. */
export function quickCommandListError(commands: readonly QuickCommand[]): string | null {
  if (commands.length > QUICK_COMMAND_LIMITS.count) return t("Up to {count} quick commands can be saved", { count: QUICK_COMMAND_LIMITS.count });
  for (const command of commands) {
    const error = quickCommandError(command);
    if (error) return labeled(quoted(command.label), error);
  }
  if (encoder.encode(JSON.stringify(commands)).length > QUICK_COMMAND_LIMITS.totalBytes) {
    return t("The total size of quick commands exceeds 48 KiB. Remove some content");
  }
  return null;
}

/** Keeps the valid commands of a stored list; null when the value is not a list. */
export function parseQuickCommands(value: unknown): QuickCommand[] | null {
  if (!Array.isArray(value)) return null;
  const commands: QuickCommand[] = [];
  for (const entry of value) {
    if (!entry || typeof entry !== "object") continue;
    const { label, text, appendEnter } = entry as Record<string, unknown>;
    if (typeof label !== "string" || typeof text !== "string" || typeof appendEnter !== "boolean") continue;
    const command = { label, text, appendEnter };
    if (quickCommandError(command) === null) commands.push(command);
    if (commands.length === QUICK_COMMAND_LIMITS.count) break;
  }
  return commands;
}

const quickCommands = createSyncedPreference<QuickCommand[]>({
  key: QUICK_COMMANDS_PREFERENCE_KEY,
  localKey: STORAGE_KEY,
  parse: parseQuickCommands,
  fallback: () => [],
});

export function getQuickCommands(): QuickCommand[] {
  return quickCommands.get();
}

/** Saves the list to the account (or the device without one); rejects an invalid list or a failed account write. */
export async function saveQuickCommands(commands: QuickCommand[]): Promise<void> {
  const error = quickCommandListError(commands);
  if (error) throw ownError(error);
  await quickCommands.set(commands.map(({ label, text, appendEnter }) => ({ label, text, appendEnter })));
}

export function useQuickCommands(): QuickCommand[] {
  return useSyncExternalStore(quickCommands.subscribe, quickCommands.get);
}

/** A command with line breaks can run several commands at once, so it is confirmed like a multi-line paste. */
export async function confirmQuickCommand(command: QuickCommand): Promise<boolean> {
  const lines = multilinePasteLines(command.text);
  if (!lines) return true;
  const preview = lines
    .slice(0, 5)
    .map((line) => (line.length > 120 ? `${line.slice(0, 120)}…` : line));
  const suffix = lines.length > preview.length ? t("\n... ({length} lines in total)", { length: lines.length }) : "";
  return ask(
    t("Quick command \"{label}\" contains {length} lines of text. Multiline content may contain several commands, and some programs run them line by line immediately. Check the content.\n\n{join}{suffix}", { label: command.label, length: lines.length, join: preview.join("\n"), suffix }),
    { title: t("Send multi-line quick command"), kind: "warning" },
  );
}
