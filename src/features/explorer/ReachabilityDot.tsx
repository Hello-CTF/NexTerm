import { IconLoader } from "../../ui/icons";
import type { ReachabilityEntry } from "./assetReachability";
import { t, translateMessage } from "../../i18n";

export function ReachabilityDot({ entry }: { entry: ReachabilityEntry | undefined }) {
  if (!entry) return null;
  if (entry.state === "checking") {
    return (
      <span className="flex shrink-0 items-center text-neutral-500" aria-label={t("Checking reachability")}>
        <IconLoader size={11} className="animate-spin" />
      </span>
    );
  }
  if (entry.state === "reachable") {
    return (
      <span
        className="h-1.5 w-1.5 shrink-0 rounded-full bg-emerald-400"
        role="img"
        aria-label={t("Reachable")}
        title={t("Reachable · {value}ms", { value: entry.durationMs ?? 0 })}
      />
    );
  }
  if (entry.state === "unchecked") {
    const label = t("Not checked automatically: reaching this host runs a command or signs in to a jump host.");
    return <span className="h-1.5 w-1.5 shrink-0 rounded-full border border-neutral-500" role="img" aria-label={label} title={label} />;
  }
  return (
    <span
      className="h-1.5 w-1.5 shrink-0 rounded-full bg-red-400"
      role="img"
      aria-label={t("Unreachable")}
      title={t("Unreachable: {value}", { value: entry.error ? translateMessage(entry.error) : t("Unknown reason") })}
    />
  );
}
