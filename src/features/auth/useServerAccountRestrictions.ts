import { WEB } from "../../ipc/env";
import { useAuth } from "./store";
import { t } from "../../i18n";

const ALTERNATIVES = t("Use a jump host or a SOCKS/HTTP proxy instead. For private keys, upload the key content or use a key from the credential vault.");

// Texts mirror the multi-user server rejections in internal/store/server_ssh_restrict.go and the import-source rejections in
// internal/app/production (ssh_import_ipc.go, inventory_ipc.go).
export const SERVER_RESTRICTION_TEXT = {
  proxyCommand: t("The multi-user server does not support the SSH option \"Proxy command proxyCommand\": it would run commands on the server. {ALTERNATIVES}", { ALTERNATIVES }),
  agentSocket: t("The multi-user server does not support the SSH option \"Agent socket agentSocket\": it would make the server process read the SSH agent on the server. {ALTERNATIVES}", { ALTERNATIVES }),
  forwardAgent: t("The multi-user server does not support the SSH option \"Forward agent forwardAgent\": it would use the SSH agent on the server. {ALTERNATIVES}", { ALTERNATIVES }),
  agentAuth: t("The multi-user server does not support the SSH option \"Authentication method agent\": it would use the SSH agent of the server process. {ALTERNATIVES}", { ALTERNATIVES }),
  keyPath: t("The multi-user server does not support the SSH option \"Private key path keyPath\": it would read files on the server. {ALTERNATIVES}", { ALTERNATIVES }),
  certPath: t("The multi-user server does not support the SSH option \"Certificate path certPath\": it would read files on the server. {ALTERNATIVES}", { ALTERNATIVES }),
  fileCredential: t("The multi-user server does not support private key credentials that reference server files (it would read files on the server). {ALTERNATIVES}", { ALTERNATIVES }),
  importSshServerPath: t("The multi-user server does not support importing from a server path: it would read SSH config and private keys on the server"),
  importTermius: t("The multi-user server does not support importing from a server path: it would read Termius data on the server"),
  importDockerContext: t("The multi-user server does not support importing from a server path: it would read Docker contexts on the server"),
  importKubeconfig: t("The multi-user server does not support importing from kubeconfig: it would read the kubeconfig on the server, which shares credentials across accounts"),
  local: t("The multi-user server does not support local terminal assets (they would start a shell on the server). Use an SSH asset or a device instead"),
} as const;

export interface ServerAccountRestrictions {
  restricted: boolean;
  text: typeof SERVER_RESTRICTION_TEXT;
}

// The server restricts only requests that carry an account owner. The frontend knows that exactly when
// it runs in browser mode with a signed-in account; --auth=off and anonymous loopback sessions have no
// user, so nothing is restricted there, matching the backend.
export function useServerAccountRestrictions(): ServerAccountRestrictions {
  const signedIn = useAuth((s) => s.user !== null);
  return { restricted: WEB && signedIn, text: SERVER_RESTRICTION_TEXT };
}
