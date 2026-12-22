import { t } from "../../i18n";
import { isPhoneApp } from "../../app/phoneApp";
import { isAndroidShell } from "../../ui/mobileDownload";

// Settings the phone and tablet apps cannot use. The browser is not limited: the server makes the connection there.
// Stored values stay visible and are saved unchanged, because the same host also syncs to computers that use them.
export interface HostAppLimits {
  agent: boolean;
  proxyCommand: boolean;
  localTools: boolean;
}

export function hostAppLimits(): HostAppLimits {
  const mobile = isPhoneApp();
  return { agent: mobile, proxyCommand: mobile && !isAndroidShell(), localTools: mobile };
}

export const HOST_APP_LIMIT_TEXT = {
  agentOption: t("SSH Agent (not available on phones and tablets)"),
  agentAuth: t("Phones and tablets have no SSH agent, so this host cannot sign in from here. The setting is kept for your computers."),
  forwardAgent: t("Phones and tablets have no SSH agent to forward. This device connects without it, and the setting is kept for your computers."),
  proxyCommand: t("iOS and iPadOS cannot run a ProxyCommand. Use a jump host or a proxy to connect from this device; the setting is kept for your computers."),
  localTools: t("Docker contexts and Kubernetes need the docker and kubectl programs, which phones and tablets cannot run. Use the desktop app for these sources."),
};
