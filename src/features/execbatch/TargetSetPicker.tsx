import { useState } from "react";
import { IconSearch } from "../../ui/icons";
import { t } from "../../i18n";
import { joinNames } from "../../ui/listText";

export interface TargetSetPickerTarget {
  id: string;
  label: string;
  sessionName: string;
  endpoint: string | null;
  tags: string[];
  workspaceNames: string[];
  envCount: number;
  /** The asset record marks the host as Windows (WinRM, or SSH with a PowerShell shell). */
  windows?: boolean;
  /** A short marker shown next to the label, such as whether the target runs the chosen shell. */
  badge?: { label: string; tone: "ok" | "warn" | "skip"; title?: string };
}

const BADGE_TONES = { ok: "nx-badge", warn: "nx-badge nx-badge-amber", skip: "nx-badge nx-badge-red" } as const;

export function filterTargetSet(
  targets: readonly TargetSetPickerTarget[],
  query: string,
): TargetSetPickerTarget[] {
  const terms = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
  if (terms.length === 0) return [...targets];
  return targets.filter((target) => {
    const searchable = [
      target.label,
      target.sessionName,
      target.endpoint ?? "",
      ...target.tags,
      ...target.workspaceNames,
    ].join("\n").toLowerCase();
    return terms.every((term) => searchable.includes(term));
  });
}

export function TargetSetPicker({
  targets,
  selectedIds,
  onChange,
  disabled = false,
  maxTargets,
  metadataError,
  legend = t("Target sessions"),
  emptyMessage = t("No connected SSH or managed device sessions. Connect to the targets manually first; batch run does not connect automatically."),
  searchAriaLabel = t("Search batch run targets"),
}: {
  targets: readonly TargetSetPickerTarget[];
  selectedIds: readonly string[];
  onChange: (selectedIds: string[]) => void;
  disabled?: boolean;
  maxTargets: number;
  metadataError?: string | null;
  legend?: string;
  emptyMessage?: string;
  searchAriaLabel?: string;
}) {
  const [query, setQuery] = useState("");
  const filtered = filterTargetSet(targets, query);
  const selected = new Set(selectedIds);

  const toggle = (id: string) => {
    onChange(selected.has(id) ? selectedIds.filter((selectedId) => selectedId !== id) : [...selectedIds, id]);
  };

  const selectFiltered = () => {
    const next = new Set(selectedIds);
    for (const target of filtered) next.add(target.id);
    onChange([...next]);
  };

  return (
    <fieldset className="min-w-0" disabled={disabled}>
      <legend className="mb-1.5 text-[11px] text-neutral-500">{t("{legend} ({length} selected)", { legend, length: selectedIds.length })}</legend>
      {targets.length === 0 ? (
        <div className="rounded border border-dashed border-neutral-800 px-3 py-3 text-[11px] text-neutral-500">
          {emptyMessage}
        </div>
      ) : (
        <>
          <div className="nx-field mb-2 max-w-md">
            <span className="nx-field-icon">
              <IconSearch size={12} />
            </span>
            <input
              className="nx-input nx-input-sm"
              value={query}
              placeholder={t("Search name / host / tag")}
              aria-label={searchAriaLabel}
              onChange={(event) => setQuery(event.target.value)}
            />
          </div>
          {metadataError && (
            <div className="mb-2 text-[11px] text-amber-300" role="status">
              {metadataError}
            </div>
          )}
          <div className="mb-1.5 flex flex-wrap items-center gap-2">
            <button type="button" className="nx-link" disabled={filtered.length === 0} onClick={selectFiltered}>
              {t("Select all filtered results")}
            </button>
            <button type="button" className="nx-link" disabled={selectedIds.length === 0} onClick={() => onChange([])}>
              {t("Clear all")}
            </button>
            <span className="nx-hint">
              {t("Showing {length} / {length2} · up to {maxTargets} per batch", { length: filtered.length, length2: targets.length, maxTargets })}
            </span>
          </div>
          <div className="grid max-h-56 grid-cols-1 gap-1 overflow-y-auto rounded border border-neutral-800/70 p-2 xl:grid-cols-2">
            {filtered.map((target) => (
              <label
                key={target.id}
                className="flex min-w-0 cursor-pointer items-start gap-2 rounded px-1.5 py-1.5 text-[11px] text-neutral-300 hover:bg-neutral-800/50"
                title={target.id}
                data-target-id={target.id}
              >
                <input
                  type="checkbox"
                  className="mt-0.5 shrink-0 accent-blue-500"
                  value={target.id}
                  aria-label={t("Select target {label}", { label: target.label })}
                  checked={selected.has(target.id)}
                  onChange={() => toggle(target.id)}
                />
                <span className="min-w-0 flex-1">
                  <span className="flex min-w-0 items-center gap-1.5">
                    <span className="truncate font-medium text-neutral-200" title={target.label}>
                      {target.label}
                    </span>
                    {target.badge && (
                      <span className={`${BADGE_TONES[target.badge.tone]} shrink-0`} title={target.badge.title} data-testid="target-shell-badge">
                        {target.badge.label}
                      </span>
                    )}
                    {target.envCount > 0 && (
                      <span className="nx-badge nx-badge-amber shrink-0" title={t("{envCount} environment variables", { envCount: target.envCount })}>
                        env {target.envCount}
                      </span>
                    )}
                  </span>
                  {target.sessionName !== target.label && (
                    <span className="mt-0.5 block truncate text-[10px] text-neutral-500">
                      {t("Session: {sessionName}", { sessionName: target.sessionName })}
                    </span>
                  )}
                  {target.endpoint && (
                    <span className="mt-0.5 block truncate font-mono text-[10px] text-neutral-400" title={target.endpoint}>
                      {target.endpoint}
                    </span>
                  )}
                  <span className="mt-0.5 block truncate text-[10px] text-neutral-500">
                    {t("Workspace: {value}", { value: target.workspaceNames.length > 0 ? joinNames(target.workspaceNames) : t("Not linked") })}
                  </span>
                  {target.tags.length > 0 && (
                    <span className="mt-0.5 block truncate text-[10px] text-neutral-500">
                      {t("Tags: {join}", { join: joinNames(target.tags) })}
                    </span>
                  )}
                </span>
              </label>
            ))}
            {filtered.length === 0 && (
              <div className="col-span-full px-2 py-3 text-[11px] text-neutral-500">
                {t("No connected sessions match the current search.")}
              </div>
            )}
          </div>
        </>
      )}
    </fieldset>
  );
}
