import type { SkillEntry } from "./skillsApi";
import { t } from "../../i18n";

// Display-only Chinese summaries of the built-in skills. The model keeps reading the English description in the
// skill file; a user-edited description is shown as written.
const BUILTIN_SUMMARY: Record<string, string> = {
  "batch-operations": t("Run the same change on multiple hosts safely: check the targets first, try on one host, then expand in batches after verifying. Use it for multi-host batch commands; it is not needed when changing a single host."),
  "incident-triage": t("Run a read-only first-pass investigation of an unhealthy Linux host: load, memory, disk, failed services and recent errors. Use it for service failures with an unknown cause; it stops and asks you before any repair or configuration change."),
  "screen-confirm": t("Before typing into an interactive terminal, read the screen first, then confirm the state after typing. Use it for editors, installers, command-line interpreters and prompts that need confirmation; it is not needed for ordinary single commands."),
};

export function skillSummary(entry: SkillEntry): string {
  if (entry.source !== "embedded" || entry.override?.description !== undefined) return entry.description;
  return BUILTIN_SUMMARY[entry.name] ?? entry.description;
}
