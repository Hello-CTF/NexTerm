/** Completes an address typed without a scheme as HTTPS; plain HTTP has to be typed out. */
export function withHttps(url: string): string {
  const trimmed = url.trim();
  if (!trimmed || trimmed.includes("://")) return trimmed;
  return `https://${trimmed.replace(/^\/+/, "")}`;
}

/** Whether two typed addresses reach the same server; what was allowed for one server must not reach another. */
export function sameServer(a: string, b: string): boolean {
  try {
    const first = new URL(withHttps(a));
    const second = new URL(withHttps(b));
    return first.protocol === second.protocol && first.host === second.host;
  } catch {
    return false;
  }
}
