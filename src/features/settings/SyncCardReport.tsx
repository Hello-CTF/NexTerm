import type { ImportReport, SkippedNewerEntry } from "../../ipc/types";
import { t, translateMessage } from "../../i18n";
import { joinClauses } from "../../ui/listText";

const KIND_LABELS: Record<string, string> = {
  asset: t("Assets"),
  credential: t("Credentials"),
  snippet: t("Snippets"),
};

// skippedNewerText says why an entry was not overwritten: the side the data comes from (dir) decides which copy is
// newer and what the other copy is (the remote device, or the bundle being imported).
function skippedNewerText(entry: SkippedNewerEntry, dir?: "push" | "pull"): string {
  const name = entry.name || entry.id;
  const kind = KIND_LABELS[entry.kind] ?? entry.kind;
  const { localRevision, remoteRevision } = entry;
  if (entry.equalRevision) {
    return dir
      ? t("{name} ({kind}): this computer and the remote have the same revision ({localRevision}); decided by device identifier order", { name, kind, localRevision })
      : t("{name} ({kind}): this computer and the bundle have the same revision ({localRevision}); decided by device identifier order", { name, kind, localRevision });
  }
  if (dir === "push") return t("{name} ({kind}): the remote revision {localRevision} is newer than this computer's revision {remoteRevision}; not overwritten", { name, kind, localRevision, remoteRevision });
  if (dir === "pull") return t("{name} ({kind}): this computer's revision {localRevision} is newer than the remote revision {remoteRevision}; not overwritten", { name, kind, localRevision, remoteRevision });
  return t("{name} ({kind}): this computer's revision {localRevision} is newer than the bundle's revision {remoteRevision}; not overwritten", { name, kind, localRevision, remoteRevision });
}

// importSummary lists what an import or sync changed, one clause per kind of content.
function importSummary(data: ImportReport, dir?: "push" | "pull"): string {
  const clauses = [
    t("Assets: {created} created, {updated} updated", { created: data.assetsCreated, updated: data.assetsUpdated }),
    data.credsDeleted > 0
      ? t("Credentials: {created} created, {updated} updated, {deleted} deleted", { created: data.credsCreated, updated: data.credsUpdated, deleted: data.credsDeleted })
      : t("Credentials: {created} created, {updated} updated", { created: data.credsCreated, updated: data.credsUpdated }),
    t("Groups: {created} created, {updated} updated", { created: data.groupsCreated, updated: data.groupsUpdated }),
  ];
  if (data.snippetsCreated + data.snippetsUpdated > 0) {
    clauses.push(t("Snippets: {created} created, {updated} updated", { created: data.snippetsCreated, updated: data.snippetsUpdated }));
  }
  clauses.push(
    dir === "push"
      ? t("Skipped because the remote copy is newer: {count}", { count: data.skippedNewer })
      : t("Skipped because this computer's copy is newer: {count}", { count: data.skippedNewer }),
    t("Refused: {count}", { count: data.refused }),
  );
  return joinClauses(clauses);
}

export function ImportReportView({
  title,
  dir,
  data,
}: {
  title: string;
  dir?: "push" | "pull";
  data: ImportReport;
}) {
  const touched =
    data.assetsCreated +
    data.assetsUpdated +
    data.groupsCreated +
    data.groupsUpdated +
    data.credsCreated +
    data.credsUpdated +
    data.snippetsCreated +
    data.snippetsUpdated;
  const details = data.skippedNewerDetails ?? [];
  return (
    <div className={`mt-3 nx-alert ${touched > 0 ? "" : "nx-alert-danger"}`}>
      <div className="mb-1 font-semibold">{title}</div>
      <div className="font-mono text-[11px]">
        {importSummary(data, dir)}
      </div>
      {details.length > 0 && (
        <ul className="mt-2 list-disc pl-4 text-[11.5px] text-neutral-300">
          {details.map((entry, i) => (
            <li key={`${entry.kind}:${entry.id}:${i}`}>{skippedNewerText(entry, dir)}</li>
          ))}
        </ul>
      )}
      {data.skippedNewer > 0 && (
        <p className="nx-hint mt-2 text-[11px]">
          {t("Conflicts are decided by last-modified time, so keep device clocks accurate. To overwrite newer versions, tick \"Overwrite newer local entries\" when importing.")}
        </p>
      )}
      {data.warnings.length > 0 && (
        <ul className="mt-2 list-disc pl-4 text-[11.5px]">
          {data.warnings.map((w, i) => (
            <li key={i}>{translateMessage(w)}</li>
          ))}
        </ul>
      )}
    </div>
  );
}
