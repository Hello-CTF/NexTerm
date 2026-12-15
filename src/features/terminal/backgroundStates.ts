import { t } from "../../i18n";
// Labels for the attention state a background session reports. Free of imports so the website demo can mirror them.

export type BackgroundAttentionState = "running" | "needs_me" | "just_finished" | "idle" | "exited";

export const STATE_LABELS: Record<BackgroundAttentionState, string> = {
  running: t("Running"),
  needs_me: t("Needs attention"),
  just_finished: t("Just finished"),
  idle: t("Idle"),
  exited: t("Exited"),
};

export const STATE_HINTS: Record<BackgroundAttentionState, string> = {
  running: t("The terminal has been producing output recently"),
  needs_me: t("The program is waiting for a response: it rang the bell, sent a notification, or showed a prompt"),
  just_finished: t("A command just finished"),
  idle: t("No new output, and not waiting for a response"),
  exited: t("The program in the terminal has exited"),
};
