import { useCallback, useEffect, useState } from "react";
import { syncApi } from "../../ipc/commands";
import type { SyncForeignCronJob } from "../../ipc/types";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";

// ForeignCronSection lists synced scheduled jobs bound to other devices. They never run here.
// Adopting one binds it to this device (it then runs here only, for example after replacing that device
// or opening a copied database); removing one deletes it on every device.
export function ForeignCronSection() {
  const [jobs, setJobs] = useState<SyncForeignCronJob[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setJobs(await syncApi.cronForeignList());
      setError(null);
    } catch (e) {
      setError(describeError(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const remove = async (job: SyncForeignCronJob) => {
    const { ask } = await import("../../ui/dialogs");
    const label = job.name || job.prompt;
    if (!(await ask(t("Delete the scheduled task \"{label}\"? It is removed from all devices, including {value}, which runs it.", { label, value: job.deviceName || job.deviceId }), {
      title: t("Delete scheduled jobs of other devices"), kind: "warning",
    }))) return;
    setBusy(job.id);
    try {
      await syncApi.cronForeignRemove(job.id);
      await load();
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(null);
    }
  };

  const adopt = async (job: SyncForeignCronJob) => {
    const { ask } = await import("../../ui/dialogs");
    const label = job.name || job.prompt;
    if (!(await ask(t("Run the scheduled task \"{label}\" on this machine instead? After sync it no longer runs on {value}.", { label, value: job.deviceName || job.deviceId }), {
      title: t("Run scheduled tasks on this device instead"), kind: "warning",
    }))) return;
    setBusy(job.id);
    try {
      await syncApi.cronForeignAdopt(job.id);
      await load();
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(null);
    }
  };

  if (error) return <p className="nx-hint mb-3 text-[12px]">{t("Could not read scheduled jobs from other devices: {error}", { error })}</p>;
  if (!jobs || jobs.length === 0) return null;
  return (
    <div className="mb-3">
      <div className="text-[12px] text-neutral-400">{t("Scheduled jobs on other devices (they run only on the device they belong to)")}</div>
      <ul className="mt-1 flex flex-col gap-1">
        {jobs.map((job) => (
          <li key={job.id} className="flex items-center gap-2 text-[12px] text-neutral-300">
            <span className="min-w-0 flex-1 truncate" title={job.prompt}>
              {job.name || job.prompt}
              <span className="nx-hint ml-2">
                {t("{schedule} · {value} · runs on {value2}", { schedule: job.schedule, value: job.enabled ? t("Enabled") : t("Disabled"), value2: job.deviceName || job.deviceId })}
              </span>
            </span>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} onClick={() => void adopt(job)}>
              {t("Run on this device instead")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} onClick={() => void remove(job)}>
              {t("Delete")}
            </button>
          </li>
        ))}
      </ul>
    </div>
  );
}
