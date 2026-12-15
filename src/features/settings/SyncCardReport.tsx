import type { ImportReport, SkippedNewerEntry } from "../../ipc/types";
import { t } from "../../i18n";

const KIND_LABELS: Record<string, string> = {
  asset: t("Assets"),
  credential: t("Credentials"),
  snippet: t("Snippets"),
};

function revisionLabels(dir?: "push" | "pull"): { local: string; remote: string } {
  if (dir === "push") return { local: t("Remote"), remote: t("This computer") };
  if (dir === "pull") return { local: t("This computer"), remote: t("Remote") };
  return { local: t("This computer"), remote: t("In bundle") };
}

function SkippedNewerLine({ entry, labels }: { entry: SkippedNewerEntry; labels: { local: string; remote: string } }) {
  return (
    <li>
      {entry.name || entry.id}
      <span className="nx-hint">（{KIND_LABELS[entry.kind] ?? entry.kind}）</span>
      {entry.equalRevision
        ? t(" — {local} and {remote} have the same revision ({localRevision}); decided by device identifier order", { local: labels.local, remote: labels.remote, localRevision: entry.localRevision })
        : t(" — {local} revision {localRevision} is newer than {remote} revision {remoteRevision}; not overwritten", { local: labels.local, localRevision: entry.localRevision, remote: labels.remote, remoteRevision: entry.remoteRevision })}
    </li>
  );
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
  const labels = revisionLabels(dir);
  return (
    <div className={`mt-3 nx-alert ${touched > 0 ? "" : "nx-alert-danger"}`}>
      <div className="mb-1 font-semibold">{title}</div>
      <div className="font-mono text-[11px]">
        {t("Assets: {assetsCreated} created / {assetsUpdated} updated; credentials: {credsCreated} created / {value}{credsUpdated}{value2} updated; groups: {groupsCreated} created / {value3}{groupsUpdated}{value4} updated; skipped ({value5}) {skippedNewer}; refused {refused}", { assetsCreated: data.assetsCreated, assetsUpdated: data.assetsUpdated, credsCreated: data.credsCreated, value: " ", credsUpdated: data.credsUpdated, value2: data.credsDeleted > 0 ? t(" / deleted {credsDeleted}", { credsDeleted: data.credsDeleted }) : "", groupsCreated: data.groupsCreated, value3: " ", groupsUpdated: data.groupsUpdated, value4: data.snippetsCreated + data.snippetsUpdated > 0
          ? t("; snippets: created {snippetsCreated} / updated {snippetsUpdated}", { snippetsCreated: data.snippetsCreated, snippetsUpdated: data.snippetsUpdated })
          : "", value5: dir === "push" ? t("Remote is newer") : t("Device is newer"), skippedNewer: data.skippedNewer, refused: data.refused })}
      </div>
      {details.length > 0 && (
        <ul className="mt-2 list-disc pl-4 text-[11.5px] text-neutral-300">
          {details.map((entry, i) => (
            <SkippedNewerLine key={`${entry.kind}:${entry.id}:${i}`} entry={entry} labels={labels} />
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
            <li key={i}>{w}</li>
          ))}
        </ul>
      )}
    </div>
  );
}
