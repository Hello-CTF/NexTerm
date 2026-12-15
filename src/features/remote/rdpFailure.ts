import type { EngineFailure } from "./remoteTypes";
import { isMac } from "../../app/platform";
import { t, translateMessage } from "../../i18n";
import { readableMessage } from "../../ui/errorText";

// A failure as the user reads it: a short title, one actionable next step, and the raw engine text for the details
// fold. The headline never carries engine text, CI paths or backtraces.
export interface FailureText {
  title: string;
  advice: string;
  // Raw engine text, kept for the collapsed details; empty when there is nothing beyond the headline.
  detail: string;
}

// IronErrorKind from @devolutions/iron-remote-desktop (index.d.ts).
export const IRON_GENERAL = 0;
export const IRON_WRONG_PASSWORD = 1;
export const IRON_LOGON_FAILURE = 2;
export const IRON_ACCESS_DENIED = 3;
export const IRON_RDCLEANPATH = 4;
export const IRON_PROXY_CONNECT = 5;
export const IRON_NEGOTIATION = 6;

// Winsock codes the relay sends in RDCleanPath errors (internal/remotedesktop/rdp.go).
const WSA_TIMED_OUT = 10060;
const WSA_CONN_REFUSED = 10061;
const WSA_HOST_UNREACHABLE = 10065;
const WSA_HOST_NOT_FOUND = 11001;
// The relay reports a host that offers only TLS 1.0/1.1 as the protocol_version alert.
const TLS_ALERT_PROTOCOL_VERSION = 70;

const NSTATUS_PATTERN = /NSTATUS code 0x([0-9a-f]{1,8})/i;
const MAX_DETAIL = 2000;

// Documented logon NTSTATUS values. Each message says what the code means and stops there: the same code can come
// from a wrong user name, so the advice always lists what to check.
const NSTATUS_TEXT: Record<string, { title: string; advice: string }> = {
  C000006D: { title: t("Sign-in denied: incorrect username or password"), advice: t("Check that the username, password, and domain are correct (for a local account, leave the domain empty or enter the host name).") },
  C000006A: { title: t("Sign-in denied: incorrect password"), advice: t("Check that the password is correct, paying attention to letter case and input method.") },
  C0000064: { title: t("Sign-in denied: the username does not exist"), advice: t("The remote host could not find this user. Check that the username and domain are correct.") },
  C0000071: { title: t("Sign-in denied: the password has expired"), advice: t("Change this account's password on the remote host first, then reconnect.") },
  C0000224: { title: t("Sign-in denied: the password must be changed first"), advice: t("This account requires a password change at next sign-in. Change it on the remote host, then connect.") },
  C0000072: { title: t("Sign-in denied: the account is disabled"), advice: t("Ask an administrator to enable this account, or use another account.") },
  C0000234: { title: t("Sign-in denied: the account is locked"), advice: t("Too many wrong password attempts can lock the account. Wait for the lockout to end or contact an administrator to unlock it, and do not keep retrying.") },
  C000006E: { title: t("Sign-in denied: the account is restricted"), advice: t("The account may be restricted from signing in, for example blank passwords are not allowed or it is outside permitted sign-in hours. Contact an administrator or check the account policy.") },
  C000015B: { title: t("Sign-in denied: this account does not have remote sign-in permission"), advice: t("Add this user to the \"Remote Desktop Users\" group on the remote host, or grant \"Allow log on through Remote Desktop Services\".") },
  C0000193: { title: t("Sign-in denied: the account has expired"), advice: t("Ask an administrator to extend this account's validity, or use another account.") },
};

const GENERIC_LOGIN: Pick<FailureText, "title" | "advice"> = {
  title: t("Sign-in denied"),
  advice: t("The remote host rejected the sign-in during authentication (CredSSP/NLA) without giving a reason. Check that the username, password, and domain are correct (the domain can be empty or the host name), and make sure the account is allowed to sign in with remote desktop."),
};

export function parseNstatus(text: string): string | null {
  const match = NSTATUS_PATTERN.exec(text);
  return match ? match[1].toUpperCase().padStart(8, "0") : null;
}

// Whether the engine text says the failure came from the CredSSP (NLA) exchange.
export function isCredsspText(text: string): boolean {
  return /credssp/i.test(text);
}

// Removes absolute build paths and source locations so engine text can never become a headline by accident.
export function stripBuildPaths(text: string): string {
  return text
    .replace(/\s*@\s*(?:[A-Za-z]:)?[^\s\]:]*[\\/][^\s\]]*(?::\d+)*/g, "")
    .replace(/(?:[A-Za-z]:)?(?:[\\/][\w.@+-]+){2,}(?::\d+){0,2}/g, "")
    .replace(/\s{2,}/g, " ")
    .trim();
}

function clip(text: string): string {
  return text.length > MAX_DETAIL ? `${text.slice(0, MAX_DETAIL)}…` : text;
}

function rawOf(failure: EngineFailure): string {
  const parts = [failure.detail ?? failure.message];
  const extra: string[] = [];
  if (failure.rdpKind !== undefined) extra.push(`kind=${failure.rdpKind}`);
  if (failure.httpStatus !== undefined) extra.push(`http=${failure.httpStatus}`);
  if (failure.tlsAlert !== undefined) extra.push(`tlsAlert=${failure.tlsAlert}`);
  if (failure.wsaError !== undefined) extra.push(`wsa=${failure.wsaError}`);
  if (extra.length > 0) parts.push(`[${extra.join(" ")}]`);
  return clip(parts.filter(Boolean).join("\n"));
}

function withDetail(text: Omit<FailureText, "detail">, failure: EngineFailure): FailureText {
  return { ...text, detail: rawOf(failure) };
}

function relayFailure(failure: EngineFailure): Omit<FailureText, "detail"> | null {
  switch (failure.wsaError) {
    case WSA_CONN_REFUSED:
      return { title: t("The remote host refused the connection"), advice: t("The host is online, but no RDP service is listening on this port. Make sure remote desktop is enabled, and check the port number and firewall.") };
    case WSA_TIMED_OUT:
      return { title: t("Connecting to the remote host timed out"), advice: t("No response from the host. Make sure the host is powered on, reachable over the network, the port number is correct, and the firewall allows RDP.") };
    case WSA_HOST_UNREACHABLE:
      return {
        title: t("Remote host unreachable"),
        advice: isMac()
          ? t("There is no network route to the host. Check the host address and that the network is reachable; on macOS also allow NexTerm under System Settings > Privacy & Security > Local Network.")
          : t("There is no network route to the host. Check that the host address is correct and the network is reachable."),
      };
    case WSA_HOST_NOT_FOUND:
      return { title: t("Remote host not found"), advice: t("Cannot resolve the host address. Check that the host name or IP in the asset is correct.") };
    default:
      return failure.wsaError !== undefined
        ? { title: t("Cannot connect to the remote host"), advice: t("Network connection failed. Make sure the host is powered on, the address and port are correct, and the network is reachable.") }
        : null;
  }
}

// describeRdpFailure turns an IronRDP failure into Chinese text. Anything it does not recognise gets a generic
// message; the engine text goes to `detail`.
export function describeRdpFailure(failure: EngineFailure): FailureText {
  const raw = failure.detail ?? failure.message ?? "";
  const clean = stripBuildPaths(failure.message ?? "");

  // CredSSP runs after the TLS upgrade and only fails when the server rejects the login, whatever the error kind.
  if (isCredsspText(raw)) {
    const code = parseNstatus(raw);
    const known = code ? NSTATUS_TEXT[code] : undefined;
    return withDetail(known ?? GENERIC_LOGIN, failure);
  }

  switch (failure.rdpKind) {
    case IRON_WRONG_PASSWORD:
    case IRON_LOGON_FAILURE:
      return withDetail({ title: t("Sign-in denied: incorrect username or password"), advice: t("Check that the username, password, and domain are correct.") }, failure);
    case IRON_ACCESS_DENIED:
      return withDetail({ title: t("The remote host denied access"), advice: t("The account may not have remote desktop sign-in permission. Add the user to the \"Remote Desktop Users\" group, or contact an administrator.") }, failure);
    case IRON_NEGOTIATION:
      return withDetail(
        {
          title: t("Unable to negotiate a security protocol with the remote host"),
          advice: t("NexTerm requires TLS or NLA, but the host does not accept it (for example, it only allows the legacy RDP security layer or requires different security settings). Enable Network Level Authentication (NLA) in the host's remote desktop settings."),
        },
        failure,
      );
    case IRON_PROXY_CONNECT:
      return withDetail({ title: t("Cannot connect to the NexTerm relay"), advice: t("The connection from this device to the relay failed. Check your network and reconnect later.") }, failure);
    case IRON_RDCLEANPATH: {
      if (failure.httpStatus === 403) return withDetail({ title: t("The server certificate needs to be confirmed"), advice: t("Trust this host's certificate and reconnect.") }, failure);
      if (failure.httpStatus === 401) return withDetail({ title: t("The connection ticket is no longer valid"), advice: t("Please reconnect.") }, failure);
      const relay = relayFailure(failure);
      if (relay) return withDetail(relay, failure);
      if (failure.tlsAlert === TLS_ALERT_PROTOCOL_VERSION) {
        return withDetail(
          {
            title: t("The remote host supports only legacy TLS (1.0/1.1)"),
            advice: t("Install updates on the host to enable TLS 1.2 first. For an old system that cannot be upgraded (such as unpatched Windows 7 or Server 2008 R2), turn on \"Allow legacy TLS (1.0/1.1)\" in the asset settings and connect again."),
          },
          failure,
        );
      }
      if (failure.tlsAlert !== undefined || /tls/i.test(raw)) {
        return withDetail({ title: t("TLS handshake with the remote host failed"), advice: t("The host may not have TLS enabled, or its certificate or protocol version is not accepted. Check the host's remote desktop security settings and try again.") }, failure);
      }
      return withDetail(
        { title: t("The remote host dropped the connection during the handshake"), advice: t("This may be a failed TLS handshake, the host not returning a valid response, or the connection closing before it was established. Make sure remote desktop is available on the host, then reconnect.") },
        failure,
      );
    }
    default:
      break;
  }

  if (/invalid state|this is a bug/i.test(raw)) {
    return withDetail(
      { title: t("The RDP connection failed during the handshake"), advice: t("The client and host were out of sync during connection setup; the cause could not be determined. Reconnect once; if it keeps happening, copy the details and report it.") },
      failure,
    );
  }

  // A message the app or the relay wrote for the user is safe to show once paths are gone.
  if (clean && readableMessage(clean) && failure.rdpKind === undefined) {
    return { title: failure.wasConnected ? t("Connection interrupted") : t("Cannot connect to the remote desktop"), advice: translateMessage(clean), detail: clean === (failure.detail ?? failure.message) ? "" : rawOf(failure) };
  }
  return withDetail(
    {
      title: failure.wasConnected ? t("The remote desktop connection was interrupted") : t("RDP connection failed"),
      advice: t("The remote desktop returned an unrecognized error. Reconnect; if it keeps happening, expand the details and copy them for feedback."),
    },
    failure,
  );
}

// describeVncFailure keeps the app's own messages and replaces the reasons noVNC reports with a generic one.
export function describeVncFailure(failure: EngineFailure): FailureText {
  const clean = stripBuildPaths(failure.message ?? "");
  if (clean && readableMessage(clean)) {
    return { title: failure.wasConnected ? t("Connection interrupted") : t("Cannot connect to the remote desktop"), advice: translateMessage(clean), detail: clean === failure.message ? "" : clip(failure.message) };
  }
  return {
    title: failure.stage === "security" ? t("VNC security negotiation failed") : t("VNC connection failed"),
    advice: t("The VNC server returned information that could not be recognized. Check the server address, port, and password, and then reconnect."),
    detail: clip(failure.message ?? ""),
  };
}
