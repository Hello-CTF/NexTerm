import { isTouchShell } from "./shell/shellMode";
import { t } from "../i18n";

// What to do when an action needs a connected host, in the words of the input the user has.
export function connectHostFirstText(): string {
  return isTouchShell()
    ? t("Connect a host first (double-tap an asset, or choose Connect in its menu)")
    : t("Connect a host first (double-click an asset on the left)");
}
