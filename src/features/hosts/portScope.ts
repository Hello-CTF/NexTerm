import { t } from "../../i18n";
// The scope filter of the listening-ports list. Free of imports so the website demo can mirror it.

export type PortScope = "all" | "exposed" | "loopback";

export const PORT_SCOPES: readonly PortScope[] = ["all", "exposed", "loopback"];

export const SCOPE_LABELS: Record<PortScope, string> = { all: t("All"), exposed: t("External"), loopback: t("This machine only") };

export const SCOPE_TITLES: Record<PortScope, string> = {
  all: t("All listening ports"),
  exposed: t("Bound to a wildcard address or a specific network interface address, so other machines may be able to reach it"),
  loopback: t("Bound only to 127.0.0.1 or ::1, so only this machine can access it"),
};

// isLoopback reports a listener only this host can reach.
export function isLoopback(address: string): boolean {
  const bare = address.replace(/^\[|\]$/g, "").replace(/%.*$/, "").toLowerCase();
  return bare === "localhost" || bare === "::1" || bare.startsWith("127.") || bare === "::ffff:127.0.0.1";
}
