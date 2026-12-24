import { useCallback, useEffect, useId, useRef, useState } from "react";
import { aiApi, modelApi, type ModelProfilesView } from "../../ipc/commands";
import { cronApi, cronTimeoutMs, type CronJob } from "../../ipc/cron";
import { useUi } from "../../app/store";
import { useSyncedRefresh } from "../../app/syncedRefresh";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { ChooseModel, needsModelChoice, ReceivedModel } from "./ChooseModel";
import { profileKeyUnavailable as profileKeyMasked } from "./modelLifecycle";
import { clipText } from "../../ui/textClip";
import {
  IconChevronDown,
  IconChevronRight,
  IconClock,
  IconClose,
  IconEdit,
  IconPlus,
  IconRefresh,
  IconTrash,
  IconXCircle,
} from "../../ui/icons";
import { formatDateTime, t, translateMessage } from "../../i18n";
import { withNote } from "../../ui/listText";

type RegisterDraft = {
  name: string;
  prompt: string;
  schedule: string;
  timezone: string;
  timeoutSec: string;
  modelProfileId: string;
};

type ReplaceConflict = {
  label: string;
  oldKey: string;
  newKey: string;
  gen: number;
  error: string;
};

function jobStatus(job: CronJob): { label: string; cls: string } {
  if (!job.enabled) return { label: t("Disabled"), cls: "" };
  if (job.run.id) return { label: t("Running"), cls: "nx-badge-blue" };
  if (job.closedReason) return { label: t("Not running on the server"), cls: "nx-badge-amber" };
  if (job.waitingForSync) return { label: t("Waiting for sync"), cls: "nx-badge-amber" };
  if (job.circuitOpenUntil && Date.parse(job.circuitOpenUntil) > Date.now()) {
    return { label: t("Paused"), cls: "nx-badge-amber" };
  }
  if (job.lastError) return { label: t("Last failure"), cls: "nx-badge-red" };
  return { label: t("Pending"), cls: "nx-badge-green" };
}

function formatTime(rfc3339: string | undefined): string | null {
  if (!rfc3339) return null;
  const ms = Date.parse(rfc3339);
  if (Number.isNaN(ms)) return null;
  return formatDateTime(ms, { dateStyle: "medium", timeStyle: "medium" });
}

function nextRunText(job: CronJob): string | null {
  if (!job.enabled) return null;
  let latest: number | null = null;
  for (const value of [job.nextRunAt, job.retryAt, job.circuitOpenUntil]) {
    if (!value) continue;
    const ms = Date.parse(value);
    if (!Number.isFinite(ms)) continue;
    if (latest === null || ms > latest) latest = ms;
  }
  return latest === null ? null : formatDateTime(latest, { dateStyle: "medium", timeStyle: "medium" });
}

export function CronPanel({
  conversationId,
  hostName,
  onClose,
  onJobsChanged,
}: {
  conversationId: string;
  hostName?: string;
  onClose: () => void;
  // Called after each successful list load so the caller can refresh counts.
  onJobsChanged?: () => void;
}) {
  const onJobsChangedRef = useRef(onJobsChanged);
  onJobsChangedRef.current = onJobsChanged;
  const pushToast = useUi((s) => s.pushToast);
  const profilesRevision = useUi((s) => s.modelProfilesRevision);

  const [jobs, setJobs] = useState<CronJob[] | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [profilesView, setProfilesView] = useState<ModelProfilesView | null>(null);
  const [profilesError, setProfilesError] = useState<string | null>(null);
  // The profile the conversation's latest run used: what a job without its own model runs with.
  const [conversationProfileId, setConversationProfileId] = useState("");

  const [registerOpen, setRegisterOpen] = useState(false);
  const [draft, setDraft] = useState<RegisterDraft | null>(null);
  const [draftBaseline, setDraftBaseline] = useState<RegisterDraft | null>(null);
  const [editingJob, setEditingJob] = useState<CronJob | null>(null);
  const [registering, setRegistering] = useState(false);
  const [registerError, setRegisterError] = useState<string | null>(null);
  const advancedPanelId = useId();
  const [advancedOpen, setAdvancedOpen] = useState(false);

  const replaceConflictRef = useRef<ReplaceConflict | null>(null);
  const [replaceConflict, setReplaceConflictState] = useState<ReplaceConflict | null>(null);
  const applyReplaceConflict = useCallback((conflict: ReplaceConflict | null) => {
    replaceConflictRef.current = conflict;
    setReplaceConflictState(conflict);
  }, []);

  const [jobsGen, setJobsGen] = useState(0);

  const [actionBusy, setActionBusy] = useState<string | null>(null);

  const aliveRef = useRef(true);
  const loadGenRef = useRef(0);
  const invalidatePendingLoads = useCallback(() => {
    aliveRef.current = false;
    loadGenRef.current++;
  }, []);
  useEffect(() => {
    aliveRef.current = true;
    return invalidatePendingLoads;
  }, [invalidatePendingLoads]);

  const loadProfiles = useCallback(async () => {
    try {
      const view = await modelApi.overview();
      let lastProfileId = "";
      try {
        // Subagent runs share the conversation but use their own profile; the latest other run is the turn.
        lastProfileId = (await aiApi.runs(conversationId, 20)).find((run) => run.source !== "subagent")?.profileId ?? "";
      } catch {
        // Without the run history the label falls back to the active profile, as the backend does.
      }
      if (!aliveRef.current) return;
      setConversationProfileId(lastProfileId);
      setProfilesView(view);
      setProfilesError(null);
    } catch (e) {
      if (!aliveRef.current) return;
      setProfilesView(null);
      setProfilesError(describeError(e));
    }
  }, [conversationId]);

  useEffect(() => {
    void loadProfiles();
  }, [loadProfiles, profilesRevision]);

  const reload = useCallback(async () => {
    const gen = ++loadGenRef.current;
    setLoading(true);
    setError(null);
    try {
      const sessionJobs = await cronApi.list(conversationId);
      if (!aliveRef.current || gen !== loadGenRef.current) return;
      setJobs(sessionJobs ?? []);
      setJobsGen(gen);
      onJobsChangedRef.current?.();
    } catch (e) {
      if (!aliveRef.current || gen !== loadGenRef.current) return;
      setJobs(null);
      setError(describeError(e));
    } finally {
      if (aliveRef.current && gen === loadGenRef.current) setLoading(false);
    }
  }, [conversationId]);

  useEffect(() => {
    void reload();
  }, [reload]);
  useSyncedRefresh(() => void reload());

  useEffect(() => {
    if (!replaceConflict || !jobs) return;
    if (jobsGen <= replaceConflict.gen) return;
    const present = (key: string) => jobs.some((j) => `${j.sessionId}/${j.id}` === key);
    if (!present(replaceConflict.oldKey) || !present(replaceConflict.newKey)) {
      applyReplaceConflict(null);
    }
  }, [jobs, jobsGen, replaceConflict, applyReplaceConflict]);

  const profileById = (id: string) => profilesView?.profiles.find((p) => p.id === id);
  const activeProfile = profilesView?.activeId ? profileById(profilesView.activeId) : undefined;
  // A job without its own model follows the conversation's latest run profile when it still exists, else the active one.
  const followedProfile = (conversationProfileId ? profileById(conversationProfileId) : undefined) ?? activeProfile;
  const editActionPending =
    !!editingJob && actionBusy === `${editingJob.sessionId}/${editingJob.id}`;
  const profilesState = profilesError ? "error" : profilesView ? "ready" : "loading";
  const followActiveLabel = () => {
    if (profilesState === "error") return t("Follow conversation (could not be read)");
    if (profilesState === "loading") return t("Follow conversation (reading…)");
    if (!followedProfile && needsModelChoice(profilesView)) return t("Follow conversation (no model chosen on this device)");
    return followedProfile
      ? t("Follow conversation (current: {name})", { name: followedProfile.name })
      : t("Follow conversation (currently not set)");
  };
  const unresolvedProfileLabel = (id: string) => {
    if (profilesState === "error") return t("Saved profile (could not be read) · {id}", { id });
    if (profilesState === "loading") return t("Saved profile (reading…) · {id}", { id });
    return t("Unknown profile (may have been deleted) · {id}", { id });
  };

  const draftDirty =
    !!draft &&
    !!draftBaseline &&
    (draft.name !== draftBaseline.name ||
      draft.prompt !== draftBaseline.prompt ||
      draft.schedule !== draftBaseline.schedule ||
      draft.timezone !== draftBaseline.timezone ||
      draft.timeoutSec !== draftBaseline.timeoutSec ||
      draft.modelProfileId !== draftBaseline.modelProfileId);

  const guardDraft = async (action: string): Promise<boolean> => {
    if (!draftDirty) return true;
    return ask(t("You have unsaved changes; {action} will discard them. Continue?", { action }), {
      title: t("Discard unsaved changes"),
      kind: "warning",
    });
  };

  const openRegister = () => {
    const open = () => {
      setRegisterError(null);
      setEditingJob(null);
      setAdvancedOpen(false);
      const nextDraft = {
        name: "",
        prompt: "",
        schedule: "",
        timezone: "UTC",
        timeoutSec: "",
        modelProfileId: "",
      };
      setDraft(nextDraft);
      setDraftBaseline({ ...nextDraft });
      setRegisterOpen(true);
    };
    if (!draftDirty) {
      open();
      return;
    }
    void guardDraft(t("New task")).then((ok) => {
      if (ok) open();
    });
  };

  const openEdit = (job: CronJob) => {
    const open = () => {
      setRegisterError(null);
      setEditingJob(job);
      setAdvancedOpen(false);
      const nextDraft = {
        name: job.name ?? "",
        prompt: job.prompt,
        schedule: job.schedule,
        timezone: job.timezone,
        timeoutSec: job.timeout > 0 ? String(Math.round(cronTimeoutMs(job) / 1000)) : "",
        modelProfileId: job.modelProfileId ?? "",
      };
      setDraft(nextDraft);
      setDraftBaseline({ ...nextDraft });
      setRegisterOpen(true);
    };
    if (!draftDirty) {
      open();
      return;
    }
    void guardDraft(t("Edit another task")).then((ok) => {
      if (ok) open();
    });
  };

  const closeRegister = () => {
    const close = () => {
      setRegisterOpen(false);
      setDraft(null);
      setDraftBaseline(null);
      setEditingJob(null);
      setRegisterError(null);
    };
    if (!draftDirty) {
      close();
      return;
    }
    void guardDraft(t("Close editing")).then((ok) => {
      if (ok) close();
    });
  };

  const requestClose = () => {
    if (!draftDirty) {
      onClose();
      return;
    }
    void guardDraft(t("Close scheduled jobs panel")).then((ok) => {
      if (ok) onClose();
    });
  };

  const submitRegister = async () => {
    if (!draft || registering) return;
    if (editingJob && actionBusy === `${editingJob.sessionId}/${editingJob.id}`) return;
    if (!draft.prompt.trim()) {
      setRegisterError(t("Enter the task content"));
      return;
    }
    if (!draft.schedule.trim()) {
      setRegisterError(t("Enter the run time (cron expression)"));
      return;
    }
    const timeoutSec = draft.timeoutSec.trim() === "" ? null : Number(draft.timeoutSec);
    if (timeoutSec !== null && (!Number.isFinite(timeoutSec) || timeoutSec <= 0)) {
      setRegisterError(t("The timeout must be greater than 0 seconds"));
      return;
    }
    const modelProfileId = draft.modelProfileId.trim();
    if (
      modelProfileId &&
      profilesView &&
      !profilesView.profiles.some((p) => p.id === modelProfileId)
    ) {
      setRegisterError(t("The selected model was deleted. Choose another"));
      return;
    }
    setRegistering(true);
    setRegisterError(null);
    try {
      if (!editingJob) {
        await cronApi.register({
          sessionId: conversationId,
          ...(draft.name.trim() ? { name: draft.name.trim() } : {}),
          prompt: draft.prompt.trim(),
          schedule: draft.schedule.trim(),
          timezone: draft.timezone.trim() || "UTC",
          ...(timeoutSec !== null ? { timeoutMs: Math.round(timeoutSec * 1000) } : {}),
          ...(modelProfileId ? { modelProfileId } : {}),
        });
        pushToast("success", t("Scheduled task created"));
        setRegisterOpen(false);
        setDraft(null);
        await reload();
        return;
      }
      const created = await cronApi.register({
        sessionId: conversationId,
        ...(draft.name.trim() ? { name: draft.name.trim() } : {}),
        prompt: draft.prompt.trim(),
        schedule: draft.schedule.trim(),
        timezone: draft.timezone.trim() || "UTC",
        ...(timeoutSec !== null ? { timeoutMs: Math.round(timeoutSec * 1000) } : {}),
        ...(modelProfileId ? { modelProfileId } : {}),
        disabled: true,
      });
      try {
        await cronApi.unregister(editingJob.sessionId, editingJob.id);
      } catch (e) {
        try {
          await cronApi.unregister(created.sessionId, created.id);
          setRegisterError(
            t("Failed to save: could not delete the original task ({value}). The original is unchanged.", { value: describeError(e) }),
          );
        } catch (rollbackError) {
          applyReplaceConflict({
            label: draft.name.trim() || clipText(draft.prompt.trim(), 40),
            oldKey: `${editingJob.sessionId}/${editingJob.id}`,
            newKey: `${created.sessionId}/${created.id}`,
            gen: loadGenRef.current,
            error: describeError(rollbackError),
          });
          setRegisterOpen(false);
          setDraft(null);
          setEditingJob(null);
          await reload();
        }
        return;
      }
      if (editingJob.enabled) {
        try {
          await cronApi.setEnabled(created.sessionId, created.id, true);
        } catch (e) {
          pushToast("error", t("Task saved but could not be enabled: {value}. Enable it manually.", { value: describeError(e) }));
          setRegisterOpen(false);
          setDraft(null);
          setEditingJob(null);
          await reload();
          return;
        }
      }
      pushToast("success", t("Scheduled task updated"));
      setRegisterOpen(false);
      setDraft(null);
      setEditingJob(null);
      await reload();
    } catch (e) {
      setRegisterError(describeError(e));
    } finally {
      if (aliveRef.current) setRegistering(false);
    }
  };

  const toggleEnabled = async (job: CronJob) => {
    if (actionBusy) return;
    const key = `${job.sessionId}/${job.id}`;
    setActionBusy(key);
    try {
      const updated = await cronApi.setEnabled(job.sessionId, job.id, !job.enabled);
      if (!aliveRef.current) return;
      setJobs((prev) =>
        prev?.map((j) => (j.sessionId === job.sessionId && j.id === job.id ? updated : j)) ?? prev,
      );
      setEditingJob((prev) =>
        prev && prev.sessionId === updated.sessionId && prev.id === updated.id ? updated : prev,
      );
      pushToast("success", updated.enabled ? t("Job enabled") : t("Job disabled"));
    } catch (e) {
      pushToast("error", job.enabled ? t("Failed to disable the task: {error}", { error: describeError(e) }) : t("Failed to enable the task: {error}", { error: describeError(e) }));
      if (aliveRef.current) await reload();
    } finally {
      if (aliveRef.current) setActionBusy(null);
    }
  };

  const unregister = async (job: CronJob) => {
    const display = job.name?.trim() || clipText(job.prompt, 40);
    const ok = await ask(
      t("Delete the scheduled task \"{display}\"?\nExpression: {schedule} ({timezone})\n\nIt will stop running and cannot be restored.", { display, schedule: job.schedule, timezone: job.timezone }),
      { title: t("Delete scheduled job"), kind: "warning" },
    );
    if (!ok) return;
    const key = `${job.sessionId}/${job.id}`;
    setActionBusy(key);
    try {
      await cronApi.unregister(job.sessionId, job.id);
      pushToast("success", t("Scheduled task deleted"));
      await reload();
    } catch (e) {
      pushToast("error", t("Failed to delete task: {value}", { value: describeError(e) }));
    } finally {
      if (aliveRef.current) setActionBusy(null);
    }
  };

  return (
    <div className="min-w-0 overflow-x-hidden p-2.5">
      <div className="mb-1.5 flex items-center gap-1.5 text-[11.5px] font-medium text-neutral-200">
        <IconClock size={12} />
        {t("Scheduled tasks")}
        {jobs && <span className="nx-badge">{t("{length} items", { length: jobs.length })}</span>}
        <span className="nx-spacer" />
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={t("Refresh")}
          aria-label={t("Refresh scheduled jobs")}
          aria-busy={loading}
          onClick={() => {
            void reload();
            void loadProfiles();
          }}
        >
          <IconRefresh size={11} className={loading ? "animate-spin" : undefined} />
        </button>
        <button className="nx-icon-btn nx-icon-btn-sm" title={t("Close")} onClick={() => void requestClose()}>
          <IconClose size={11} />
        </button>
      </div>
      {hostName && (
        <div className="nx-hint mb-1.5 truncate text-[11px]" title={hostName}>
          {t("Host: {hostName}", { hostName })}
        </div>
      )}
      <p className="nx-hint mb-2 text-[11px]">{t("Runs automatically at the scheduled time. Operations needing confirmation are rejected and no terminal is created, so have the AI run commands directly.")}</p>
      {needsModelChoice(profilesView) && !followedProfile && (
        <div className="mb-2 flex flex-col gap-1">
          <p className="nx-hint text-[11px] text-amber-300">{t("Tasks without a model of their own cannot run on this device until you choose one.")}</p>
          <ChooseModel profiles={profilesView?.profiles ?? []} />
        </div>
      )}

      {registerOpen && draft ? (
        <div className="mb-2 flex flex-col gap-2 border-b border-neutral-800/60 pb-2">
          <div className="text-[12px] font-semibold text-neutral-200">
            {editingJob ? t("Edit scheduled task") : t("New scheduled task")}
          </div>
          <input
            className="nx-input nx-input-sm"
            placeholder={t("Name (optional), for example Disk check")}
            aria-label={t("Job name")}
            value={draft.name}
            onChange={(e) => setDraft({ ...draft, name: e.target.value })}
          />
          <textarea
            className="nx-input min-h-[60px] font-mono text-[12px]"
            placeholder={t("Job content (prompt)")}
            aria-label={t("Job prompt")}
            value={draft.prompt}
            onChange={(e) => setDraft({ ...draft, prompt: e.target.value })}
          />
          <div className="flex flex-wrap items-center gap-2">
            <label className="nx-hint text-[11px]" htmlFor="cron-register-model-profile">
              {t("Model profile")}
            </label>
            <Select
              id="cron-register-model-profile"
              className="min-w-0 flex-1"
              triggerClassName="nx-input nx-input-sm nx-select-trigger"
              ariaLabel={t("Model profile")}
              value={draft.modelProfileId}
              onChange={(value) => setDraft({ ...draft, modelProfileId: value })}
              options={[
                { value: "", label: followActiveLabel() },
                ...(draft.modelProfileId && !profileById(draft.modelProfileId)
                  ? [{ value: draft.modelProfileId, label: unresolvedProfileLabel(draft.modelProfileId) }]
                  : []),
                ...(profilesView?.profiles ?? []).map((p) => ({
                  value: p.id,
                  label: profileKeyMasked(p) ? withNote(`${p.name} · ${p.model}`, t("key saved")) : `${p.name} · ${p.model}`,
                })),
              ]}
            />
          </div>
          <ReceivedModel profile={draft.modelProfileId ? profileById(draft.modelProfileId) : followedProfile} activeId={profilesView?.activeId} />
          {profilesError && (
            <div className="nx-hint text-[11px] text-red-300" role="alert">
              {t("Could not read the model list: {profilesError}. The list may be incomplete; \"Follow conversation\" is not affected.", { profilesError })}
            </div>
          )}
          {editingJob &&
            editingJob.modelProfileId &&
            !profileById(editingJob.modelProfileId) &&
            profilesState !== "loading" && (
              <div className="nx-hint text-[11px] text-amber-300">
                {profilesState === "error"
                  ? t("Cannot confirm the task's model. Refresh or choose another model.")
                  : t("The task's model was deleted. Choose another model or \"Follow conversation\".")}
              </div>
            )}
          <div className="flex flex-wrap items-center gap-2">
            <input
              className="nx-input nx-input-sm w-[130px] font-mono"
              placeholder="0 2 * * *"
              aria-label={t("Cron expression")}
              value={draft.schedule}
              onChange={(e) => setDraft({ ...draft, schedule: e.target.value })}
            />
          </div>
          <div>
            <button
              type="button"
              className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
              aria-expanded={advancedOpen}
              aria-controls={advancedPanelId}
              onClick={() => setAdvancedOpen((v) => !v)}
            >
              {advancedOpen ? (
                <IconChevronDown size={12} className="shrink-0" />
              ) : (
                <IconChevronRight size={12} className="shrink-0" />
              )}
              {t("Advanced settings")}
            </button>
            {advancedOpen && (
              <div id={advancedPanelId} className="mt-2 flex flex-wrap items-center gap-2">
                <input
                  className="nx-input nx-input-sm w-[110px]"
                  placeholder={t("Time zone UTC")}
                  aria-label={t("Time zone")}
                  value={draft.timezone}
                  onChange={(e) => setDraft({ ...draft, timezone: e.target.value })}
                />
                <input
                  className="nx-input nx-input-sm w-[110px]"
                  placeholder={t("Timeout (seconds)")}
                  aria-label={t("Timeout per run (sec)")}
                  value={draft.timeoutSec}
                  onChange={(e) => setDraft({ ...draft, timeoutSec: e.target.value })}
                />
              </div>
            )}
          </div>
          <div className="flex items-center gap-2">
            <div className="nx-spacer" />
            <button
              className="nx-btn nx-btn-primary nx-btn-sm"
              disabled={registering || editActionPending}
              title={editActionPending ? t("This task is being enabled or disabled. Save after it finishes.") : undefined}
              onClick={() => void submitRegister()}
            >
              {registering
                ? editingJob
                  ? t("Saving...")
                  : t("Creating...")
                : editingJob
                  ? t("Save")
                  : t("Create")}
            </button>
            <button
              className="nx-btn nx-btn-ghost nx-btn-sm"
              disabled={registering}
              onClick={() => void closeRegister()}
            >
              {t("Cancel")}
            </button>
          </div>
          <p className="nx-hint text-[11px]">
            {editingJob
              ? t("cron has 5 fields (minute hour day month weekday); default UTC, 60 s timeout. Runs missed while disabled are skipped. Saving recreates the task; past run records are not kept.")
              : t("cron has 5 fields (minute hour day month weekday); default UTC, 60 s timeout. Runs missed while disabled are skipped.")}
          </p>
          {registerError && (
            <div className="nx-alert nx-alert-danger flex items-start gap-2 text-[12px]" role="alert">
              <IconXCircle size={13} className="mt-0.5 shrink-0" />
              <span className="min-w-0 break-words">{registerError}</span>
            </div>
          )}
        </div>
      ) : (
        <div className="mb-2">
          <button className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void openRegister()}>
            <IconPlus size={11} />
            {t("New scheduled task")}
          </button>
        </div>
      )}

      {replaceConflict && (
        <div
          className="nx-alert nx-alert-danger mb-2 flex items-start gap-2 text-[12px]"
          role="alert"
        >
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <div className="min-w-0 flex-1">
            <div className="break-words">
              {t("\"{label}\" was not saved: the original task remains, and the new disabled copy could not be deleted ({error}). They will not run together; delete one manually.", { label: replaceConflict.label, error: replaceConflict.error })}
            </div>
            <div className="mt-1 break-words font-mono text-[11px]">
              {t("Old {oldKey} · new {newKey}", { oldKey: replaceConflict.oldKey, newKey: replaceConflict.newKey })}
            </div>
            <button
              className="nx-btn nx-btn-outline nx-btn-sm mt-2"
              onClick={() => void reload()}
            >
              <IconRefresh size={11} />
              {t("Refresh")}
            </button>
          </div>
        </div>
      )}

      {jobs === null ? (
        error ? (
          <div className="nx-alert nx-alert-danger flex items-start gap-2" role="alert">
            <IconXCircle size={13} className="mt-0.5 shrink-0" />
            <div className="min-w-0 flex-1">
              <div className="break-words">{t("Could not read scheduled jobs: {error}", { error })}</div>
              <button className="nx-btn nx-btn-outline nx-btn-sm mt-2" onClick={() => void reload()}>
                <IconRefresh size={11} />
                {t("Retry")}
              </button>
            </div>
          </div>
        ) : (
          <div className="nx-hint py-2 text-[12px]" aria-busy="true">
            {t("Reading…")}
          </div>
        )
      ) : (
        <div className="flex flex-col gap-1.5">
          {jobs.length === 0 ? (
            <div className="nx-hint py-2 text-[12px]">{t("This chat has no scheduled tasks yet.")}</div>
          ) : (
            jobs.map((job) => {
              const status = jobStatus(job);
              const key = `${job.sessionId}/${job.id}`;
              const busy = actionBusy === key;
              const nextRun = nextRunText(job);
              const lastRun = formatTime(job.lastRunAt);
              const jobProfileId = job.modelProfileId ?? "";
              const jobProfile = jobProfileId ? profileById(jobProfileId) : undefined;
              const profileUnknown = !!jobProfileId && !!profilesView && !jobProfile;
              const profileKeySaved = !!jobProfile && profileKeyMasked(jobProfile);
              const editingThis =
                !!editingJob && editingJob.sessionId === job.sessionId && editingJob.id === job.id;
              const conflicted =
                !!replaceConflict &&
                (replaceConflict.oldKey === key || replaceConflict.newKey === key);
              return (
                <div key={key} className="flex items-start gap-2">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="min-w-0 break-words text-[12.5px] text-neutral-200">
                        {job.name?.trim() || clipText(job.prompt, 40)}
                      </span>
                      <span className={`nx-badge ${status.cls}`}>{status.label}</span>
                      {job.consecutiveFailures ? (
                        <span className="nx-badge nx-badge-red">
                          {t("{consecutiveFailures} consecutive failures", { consecutiveFailures: job.consecutiveFailures })}
                        </span>
                      ) : null}
                      {profileUnknown && <span className="nx-badge nx-badge-red">{t("Profile deleted")}</span>}
                      {(jobProfile ?? followedProfile)?.received && <span className="nx-badge nx-badge-amber">{t("Model not allowed on this device")}</span>}
                      {profileKeySaved && <span className="nx-badge">{t("Profile key saved")}</span>}
                    </div>
                    <div className="nx-hint mt-0.5 text-[11px]">
                      <span className="font-mono">
                        {withNote(job.schedule, job.timezone)}
                      </span>
                      {" · "}
                      {t("Timeout {round}s", { round: Math.round(cronTimeoutMs(job) / 1000) })}
                      {" · "}
                      {jobProfile ? (
                        <>{t("Profile \"{name}\"", { name: jobProfile.name })}</>
                      ) : jobProfileId ? (
                        <span className="break-words font-mono" title={jobProfileId}>
                          {t("Profile {jobProfileId}", { jobProfileId })}
                        </span>
                      ) : (
                        <>{followedProfile ? t("Follow conversation (current: {name})", { name: followedProfile.name }) : needsModelChoice(profilesView) ? t("Follow conversation (no model chosen on this device)") : t("Follow conversation")}</>
                      )}
                    </div>
                    <div className="nx-hint text-[11px]">
                      {nextRun ? t("Next run {nextRun}", { nextRun }) : t("No upcoming run time")}
                      {lastRun ? t(" · Last run {lastRun}", { lastRun }) : ""}
                    </div>
                    {job.closedReason && <div className="nx-hint text-[11px]">{translateMessage(job.closedReason)}</div>}
                    {!job.closedReason && job.waitingForSync && (
                      <div className="nx-hint text-[11px]">{t("This task runs once sync has confirmed that it still belongs to this device. Check your connection and sync sign-in, and unlock the credential vault if it is locked.")}</div>
                    )}
                    {job.lastError && (
                      <div
                        className="mt-0.5 break-words font-mono text-[11px] text-red-300"
                        title={job.lastError}
                      >
                        {t("Last error: {lastError}", { lastError: translateMessage(job.lastError) })}
                      </div>
                    )}
                  </div>
                  <div className="flex shrink-0 flex-col gap-1">
                    <button
                      className="nx-btn nx-btn-outline nx-btn-sm"
                      disabled={
                        actionBusy !== null ||
                        !!job.run.id ||
                        conflicted ||
                        (editingThis && registerOpen)
                      }
                      title={
                        job.run.id
                          ? t("The job is running and cannot be edited right now")
                          : conflicted
                            ? t("Some tasks failed to save. Resolve them using the notice above first")
                            : editingThis && registerOpen
                              ? t("Editing")
                              : t("Edit scheduled task")
                      }
                      onClick={() => void openEdit(job)}
                    >
                      <IconEdit size={11} />
                      {t("Edit")}
                    </button>
                    <button
                      className="nx-btn nx-btn-outline nx-btn-sm"
                      disabled={actionBusy !== null || (editingThis && registering)}
                      onClick={() => void toggleEnabled(job)}
                    >
                      {busy ? (
                        <IconRefresh size={11} className="animate-spin" />
                      ) : (
                        <IconClock size={11} />
                      )}
                      {job.enabled ? t("Disable") : t("Enable")}
                    </button>
                    <button
                      className="nx-btn nx-btn-danger nx-btn-sm"
                      disabled={actionBusy !== null || (editingThis && registerOpen)}
                      title={
                        editingThis && registerOpen
                          ? t("Editing. Save or cancel first.")
                          : t("Delete scheduled job {value}", { value: job.name?.trim() || job.id })
                      }
                      onClick={() => void unregister(job)}
                    >
                      <IconTrash size={11} />
                      {t("Delete")}
                    </button>
                  </div>
                </div>
              );
            })
          )}
        </div>
      )}

      <p className="nx-hint mt-2 border-t border-neutral-800/60 pt-2 text-[11px]">
        {t("Enabling, disabling and deleting affect only the selected task. Deleting a conversation also deletes its scheduled tasks.")}
      </p>
    </div>
  );
}
