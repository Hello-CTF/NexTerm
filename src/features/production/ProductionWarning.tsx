import { IconAlert } from "../../ui/icons";
import { t } from "../../i18n";
import { rich } from "../../ui/richText";

// Reusable production visual warning for workspace, terminal, and AI scopes.
// The warning is purely presentational and never infers authorization from
// session memory. Production classification is consumed from the backend's
// canonical result (the `production` prop computed server-side), so the
// badge and notice stay consistent with the backend's Unicode-aware
// matching instead of re-implementing it locally.

export function ProductionEnvironmentBadge({ environment, production }: { environment: string; production: boolean }) {
  return (
    <span className={production ? "nx-badge nx-badge-amber" : "nx-badge"} title={production ? t("Production environment") : undefined}>
      {production ? t("Production · ") : ""}
      {environment}
    </span>
  );
}

export function ProductionWriteRiskNotice({
  environment,
  production,
  operation,
}: {
  environment: string;
  production: boolean;
  operation?: string;
}) {
  if (!production) {
    return null;
  }
  return (
    <div
      className="rounded border border-amber-900/50 bg-amber-950/10 px-2.5 py-2 text-[12px] leading-relaxed text-amber-300"
      role="note"
    >
      <span className="flex items-center gap-1.5">
        <IconAlert size={14} />
        {t("Production write risk")}
      </span>
      <span className="mt-1 block text-neutral-200">
        {rich(
          operation
            ? t("The current target environment is {environment}; {operation} writes will require typing the actual environment name each time, and the authorization is not remembered for this session.", { operation })
            : t("The current target environment is {environment}; writes will require typing the actual environment name each time, and the authorization is not remembered for this session."),
          { environment: <code className="text-amber-300">{environment}</code> },
        )}
      </span>
    </div>
  );
}
