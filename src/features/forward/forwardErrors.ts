import { describeError, errorSearchText, messageText } from "../../ui/errorText";
import { t } from "../../i18n";

const ADDRESS_IN_USE = /address already in use|EADDRINUSE|only one usage of each socket address|port .*(?:in use|already used)/i;
const PERMISSION_DENIED = /permission denied|EACCES|access is denied/i;

// describeForwardError turns a failed listen into a sentence with the next step; the original text stays in
// brackets so nothing is hidden from the user.
export function describeForwardError(error: unknown, port?: number | string): string {
  const search = errorSearchText(error);
  const raw = messageText(error) || describeError(error);
  if (ADDRESS_IN_USE.test(search)) {
    return port
      ? t("Port {port} is already in use by another program. Choose a different port. ({raw})", { port, raw })
      : t("This port is already in use by another program. Choose a different port. ({raw})", { raw });
  }
  if (PERMISSION_DENIED.test(search)) {
    return port
      ? t("No permission to use port {port}. Use a port above 1024 instead. ({raw})", { port, raw })
      : t("No permission to use this port. Use a port above 1024 instead. ({raw})", { raw });
  }
  return describeError(error);
}
