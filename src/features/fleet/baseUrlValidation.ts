import { t } from "../../i18n";
// Pre-validation of base URLs, same rules as the server-side fleetserver.normalizeBaseURL:
// explicit http/https, hostname required, no user info/query/fragment;
// plain http is limited to local/private addresses, otherwise insecure must be checked.
// The client intercepts first; the server still does the final normalization (dedup/trailing slash/lowercase scheme).

export const MAX_BASE_URLS = 8;
export const MAX_BASE_URL_LENGTH = 2048;

function isLocalOrPrivate(hostname: string): boolean {
  const host = hostname.toLowerCase().replace(/\.$/, "");
  if (host === "localhost" || host.endsWith(".localhost") || host.endsWith(".local")) return true;
  const ipv4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host);
  if (ipv4) {
    const [a, b] = [Number(ipv4[1]), Number(ipv4[2])];
    if (a === 127 || a === 10) return true;
    if (a === 172 && b >= 16 && b <= 31) return true;
    if (a === 192 && b === 168) return true;
    if (a === 169 && b === 254) return true;
    return false;
  }
  const ipv6 = /^[0-9a-f:]+$/.test(host) && host.includes(":");
  if (ipv6) {
    if (host === "::1" || host === "0:0:0:0:0:0:0:1") return true;
    if (host.startsWith("fc") || host.startsWith("fd")) return true;
    if (host.startsWith("fe80")) return true;
  }
  return false;
}

export interface BaseURLValidation {
  url: string;
  error: string | null;
}

// Returns the normalized URL or an error message; on success the URL has its trailing slash removed and scheme lowercased.
export function validateBaseURL(raw: string, insecure: boolean): BaseURLValidation {
  const trimmed = raw.trim();
  if (!trimmed) return { url: "", error: t("The enrollment address cannot be empty") };
  if (trimmed.length > MAX_BASE_URL_LENGTH) {
    return { url: "", error: t("The enrollment address cannot exceed 2048 characters") };
  }
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return { url: "", error: t("Invalid enrollment address format") };
  }
  const scheme = parsed.protocol.replace(/:$/, "").toLowerCase();
  if ((scheme !== "http" && scheme !== "https") || !parsed.hostname) {
    return { url: "", error: t("The enrollment address must start with http:// or https:// and include a host name") };
  }
  if (parsed.username || parsed.password || parsed.search || parsed.hash) {
    return { url: "", error: t("The enrollment address cannot contain user info, query parameters or a fragment") };
  }
  if (scheme === "http" && !insecure && !isLocalOrPrivate(parsed.hostname)) {
    return { url: "", error: t("Public addresses must use HTTPS; device credentials cannot be sent over plaintext HTTP") };
  }
  // JS URL normalizes an empty path to "/"; here the trailing slash is manually stripped per Go semantics.
  const path = parsed.pathname.replace(/\/+$/, "");
  return { url: `${scheme}://${parsed.host}${path}`, error: null };
}
