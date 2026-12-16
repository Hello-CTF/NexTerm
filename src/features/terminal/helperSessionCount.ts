import { t } from "../../i18n";

// helperSessionCount names how many sessions a persistent terminal component runs, for a consent that ends them.
// Only a count the backend marked as known is shown as a number: a missing flag or count reads as an unknown
// number, never as 0.
export function helperSessionCount(activeSessions: number | undefined, activityKnown: boolean | undefined): string {
  return activityKnown === true && typeof activeSessions === "number"
    ? t("{count} sessions", { count: activeSessions })
    : t("Sessions of unknown number");
}
