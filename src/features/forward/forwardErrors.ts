import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";

const ADDRESS_IN_USE = /address already in use|EADDRINUSE|only one usage of each socket address|port .*(?:in use|already used)/i;
const PERMISSION_DENIED = /permission denied|EACCES|access is denied/i;

// describeForwardError turns a failed listen into a sentence with the next step; the original text stays in
// brackets so nothing is hidden from the user.
export function describeForwardError(error: unknown, port?: number | string): string {
  const raw = describeError(error);
  const label = port ? t("Port {port}", { port }) : t("This port");
  if (ADDRESS_IN_USE.test(raw)) return t("{label} is already in use by another program. Choose a different port. ({raw})", { label, raw });
  if (PERMISSION_DENIED.test(raw)) return t("No permission to use {label}. Use a port above 1024 instead. ({raw})", { label, raw });
  return raw;
}
