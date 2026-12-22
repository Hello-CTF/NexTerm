import { useCallback, useEffect, useState } from "react";
import { useUi } from "../../app/store";
import { assetApi, syncApi } from "../../ipc/commands";
import type { SyncForeignCronJob } from "../../ipc/types";
import { Select } from "../../ui/Select";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";

const NO_HOST = "console";

// cronKeepsRunningNote warns before scheduled jobs stop syncing here: this side then no longer learns that another
// device took a job over. It is empty when no synced job runs here.
export async function cronKeepsRunningNote(): Promise<string> {
  try {
    if ((await syncApi.cronBoundJobs()).count === 0) return "";
  } catch {
    // The number of jobs is unknown, so the warning applies.
  }
  return t("Scheduled tasks that run here keep running. Other devices of your account can still take them over and would then run them as well.");
}

// confirmCronSyncOff asks only when a synced job runs here.
export async function confirmCronSyncOff(): Promise<boolean> {
  const note = await cronKeepsRunningNote();
  if (!note) return true;
  const { ask } = await import("../../ui/dialogs");
  return ask(t("Turn off sync for AI scheduled jobs? {note}", { note }), { title: t("Sync AI scheduled jobs"), kind: "warning" });
}

// ForeignCronSection lists synced scheduled jobs bound to other devices. They never run here.
// Adopting one binds it to this device, for example after replacing that device or opening a copied database; the
// other device stops only while it still syncs scheduled jobs. Removing one deletes it on every device.
export function ForeignCronSection() {
  const [jobs, setJobs] = useState<SyncForeignCronJob[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [choosing, setChoosing] = useState<string | null>(null);
  const [hosts, setHosts] = useState<{ value: string; label: string }[]>([]);
  const [target, setTarget] = useState("");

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

  // A job whose conversation is not here gets a new one, and a conversation keeps the host it is created with.
  const chooseTarget = async (job: SyncForeignCronJob) => {
    setBusy(job.id);
    try {
      const assets = await assetApi.list();
      setHosts(assets.filter((asset) => asset.kind === "ssh").map((asset) => ({ value: asset.id, label: asset.name })));
      setTarget("");
      setChoosing(job.id);
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(null);
    }
  };

  const adopt = async (job: SyncForeignCronJob, assetId?: string) => {
    const { ask } = await import("../../ui/dialogs");
    const label = job.name || job.prompt;
    if (!(await ask(t("Run the scheduled task \"{label}\" on this device instead? It starts here after the next sync. It stops on {value} when that device syncs, but only while scheduled jobs still sync there; otherwise both devices run it.", { label, value: job.deviceName || job.deviceId }), {
      title: t("Run scheduled tasks on this device instead"), kind: "warning",
    }))) return;
    setBusy(job.id);
    try {
      if (assetId === undefined) await syncApi.cronForeignAdopt(job.id);
      else await syncApi.cronForeignAdopt(job.id, assetId === NO_HOST ? { console: true } : { assetId });
      setChoosing(null);
      useUi.getState().pushToast("info", job.needsTarget
        ? t("\"{label}\" now belongs to this device, in a new AI conversation of the same name.", { label })
        : t("\"{label}\" now belongs to this device.", { label }));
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
          <li key={job.id} className="flex flex-wrap items-center gap-2 text-[12px] text-neutral-300">
            <span className="min-w-0 flex-1 truncate" title={job.prompt}>
              {job.name || job.prompt}
              <span className="nx-hint ml-2">
                {t("{schedule} · {value} · runs on {value2}", { schedule: job.schedule, value: job.enabled ? t("Enabled") : t("Disabled"), value2: job.deviceName || job.deviceId })}
              </span>
            </span>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} aria-expanded={job.needsTarget ? choosing === job.id : undefined}
              onClick={() => void (job.needsTarget ? chooseTarget(job) : adopt(job))}>
              {t("Run on this device instead")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} onClick={() => void remove(job)}>
              {t("Delete")}
            </button>
            {choosing === job.id && (
              <div className="flex w-full flex-wrap items-center gap-2">
                <Select ariaLabel={t("Host for this task")} placeholder={t("Choose the host this task works on")} value={target} onChange={setTarget}
                  className="min-w-0 flex-1" options={[{ value: NO_HOST, label: t("No fixed host") }, ...hosts]} />
                <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" disabled={busy !== null || !target} onClick={() => void adopt(job, target)}>
                  {t("Run here")}
                </button>
                <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} onClick={() => setChoosing(null)}>
                  {t("Cancel")}
                </button>
              </div>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}
