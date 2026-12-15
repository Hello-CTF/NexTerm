import { useMemo } from "react";
import { IconClose } from "../../ui/icons";
import { forwardAndOpen, targetHostFor } from "./forwardAndOpen";
import { dismissDiscoveredPorts, usePortDiscovery } from "./portDiscovery";
import { t } from "../../i18n";

const MAX_SHOWN = 3;

export function PortDiscoveryBanner({ sessionId }: { sessionId: string }) {
  const { fresh, all } = usePortDiscovery(sessionId);
  const ports = useMemo(() => {
    const seen = new Set<number>();
    return fresh.filter((l) => !seen.has(l.port) && seen.add(l.port));
  }, [fresh]);
  if (ports.length === 0) return null;
  const shown = ports.slice(0, MAX_SHOWN);
  return (
    <div
      className="flex flex-wrap items-center gap-x-2 gap-y-1 border-b border-neutral-800/60 bg-neutral-900/70 px-2.5 py-1 text-[12px]"
      role="status"
      data-testid="port-discovery-banner"
    >
      <span className="text-neutral-300">{t("New port detected")}</span>
      {shown.map((l) => (
        <button
          key={l.port}
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs"
          title={t("Create a temporary forward to {value}:{port}, listening only on 127.0.0.1; it is removed automatically when the session closes", { value: targetHostFor(l, all), port: l.port })}
          onClick={() => void forwardAndOpen({ sessionId, host: targetHostFor(l, all), port: l.port })}
        >
          {t("{port}, forward and open", { port: l.port })}
        </button>
      ))}
      {ports.length > shown.length && <span className="nx-hint">{t("Another {value}", { value: ports.length - shown.length })}</span>}
      <button
        type="button"
        className="nx-icon-btn ml-auto"
        aria-label={t("Collapse port notice")}
        title={t("Collapse and stop notifying about this port")}
        onClick={() => dismissDiscoveredPorts(sessionId, ports.map((l) => l.port))}
      >
        <IconClose size={12} />
      </button>
    </div>
  );
}
