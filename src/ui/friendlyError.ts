import { describeError, errorSearchText } from "./errorText";
import { t } from "../i18n";

// Maps a raw failure to a short sentence an ordinary user can act on. The raw text stays available for a details disclosure.
export function friendlyErrorMessage(e: unknown): string {
  // Patterns in English, the backend's language, and in the Chinese older backends wrote.
  const raw = errorSearchText(e);
  if (/non-JSON|非\s*JSON|HTTP\s*(404|5\d\d)|Failed to fetch|NetworkError/i.test(raw)) {
    return t("Cannot reach the service right now. It may be restarting or running a different version. Try again later; if it still fails, refresh the page.");
  }
  if (/credential vault is locked|vault_locked|凭据库已锁定/i.test(raw)) return t("The credential vault is locked. Unlock it first, then try again.");
  if (/timeout|timed out|超时/i.test(raw)) return t("Timed out waiting. Check your network and try again.");
  if (/permission denied|(?:do not|don't) have permission|no permission|forbidden|没有权限|HTTP\s*40[13]/i.test(raw)) return t("You do not have permission to perform this action. Sign in again or contact an administrator.");
  return t("Try again. If it still fails, see the details.");
}

export function friendlyErrorDetail(e: unknown): string {
  return describeError(e);
}
