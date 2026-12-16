import { useContext, useEffect, useId, useState, type ReactNode } from "react";
import { IconChevronDown, IconChevronRight } from "../../ui/icons";
import { t } from "../../i18n";
import type { SettingsPanelId } from "./settingsIndex";
import { SettingsRevealContext } from "./settingsReveal";

// AdvancedSettings is the collapsed "Advanced settings" disclosure of a settings card. It starts collapsed on every
// mount and opens when search or a settings link targets an item declared with this panel in settingsIndex.ts.
// While collapsed, changed counts the options inside that differ from their defaults, so a changed hidden setting
// stays visible; leave it undefined where the card cannot tell.
export function AdvancedSettings({
  panel,
  changed,
  className,
  children,
}: {
  panel: SettingsPanelId;
  changed?: number;
  className?: string;
  children: ReactNode;
}) {
  const reveal = useContext(SettingsRevealContext);
  const panelId = useId();
  const indicatorId = useId();
  const [open, setOpen] = useState(false);
  useEffect(() => {
    if (reveal?.panel === panel) setOpen(true);
  }, [reveal, panel]);
  const showChanged = !open && changed !== undefined && changed > 0;
  const changedLabel = t("Changed settings: {count}", { count: changed ?? 0 });
  return (
    <div className={className}>
      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
          aria-expanded={open}
          aria-controls={panelId}
          aria-describedby={showChanged ? indicatorId : undefined}
          data-advanced-toggle={panel}
          onClick={() => setOpen((value) => !value)}
        >
          {open ? <IconChevronDown size={12} className="shrink-0" /> : <IconChevronRight size={12} className="shrink-0" />}
          {t("Advanced settings")}
        </button>
        {showChanged && (
          <span id={indicatorId} className="nx-badge nx-badge-blue" title={changedLabel} data-advanced-changed={changed}>
            <span aria-hidden="true">{changed}</span>
            <span className="nx-sr-only">{changedLabel}</span>
          </span>
        )}
      </div>
      {open && (
        <div id={panelId} data-advanced-panel={panel}>
          {children}
        </div>
      )}
    </div>
  );
}
