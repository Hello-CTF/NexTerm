import { useEffect, useMemo, useState, type ReactNode } from "react";
import { aiApi, modelApi } from "../../../ipc/commands";
import type { AiConversationApprovalDto, AiConversationSummaryDto, AiRunDto, ModelProfile } from "../../../ipc/types";
import { describeError } from "../../../ui/errorText";
import type { ChatItem } from "../conversation";
import { toolLabel } from "../panel/aiSidebarShared";
import { approvalDecisionLabel, conversationStatusLabel } from "./workbenchShared";
import { formatDateTime, formatNumber, t } from "../../../i18n";

// Runs read for the details column; older runs are counted in the conversation summary only.
export const DETAIL_RUN_LIMIT = 50;

function runStatusLabel(status: string): string {
  switch (status) {
    case "running":
      return t("Running");
    case "interrupted":
      return t("Interrupted");
    case "completed":
      return t("Completed");
    case "canceled":
      return t("Stopped");
    case "failed":
      return t("Failed");
    case "expired":
      return t("Expired");
    default:
      return status;
  }
}

function formatDuration(ms: number): string {
  if (ms < 1000) return t("{value} ms", { value: Math.max(0, Math.round(ms)) });
  const seconds = Math.round(ms / 1000);
  if (seconds < 60) return t("{value} sec", { value: seconds });
  return t("{minutes} min {seconds} s", { minutes: Math.floor(seconds / 60), seconds: seconds % 60 });
}

function when(ms: number): string {
  return formatDateTime(ms, { dateStyle: "short", timeStyle: "short" });
}

// changedFiles lists each changed path once with the number of saved changes to it, in first-change order.
export function changedFiles(items: readonly ChatItem[]): { path: string; changes: number }[] {
  const counts = new Map<string, number>();
  for (const item of items) {
    if (item.role !== "diff") continue;
    counts.set(item.path, (counts.get(item.path) ?? 0) + 1);
  }
  return [...counts].map(([path, changes]) => ({ path, changes }));
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="flex flex-col gap-1.5">
      <h3 className="text-[11px] font-semibold uppercase tracking-wide text-neutral-500">{title}</h3>
      {children}
    </section>
  );
}

export function ConversationDetails({
  summary,
  hostLabel,
  items,
}: {
  summary: AiConversationSummaryDto;
  hostLabel: string;
  items: readonly ChatItem[];
}) {
  const [runs, setRuns] = useState<AiRunDto[] | null>(null);
  const [approvals, setApprovals] = useState<AiConversationApprovalDto[] | null>(null);
  const [profiles, setProfiles] = useState<ModelProfile[]>([]);
  const [error, setError] = useState<string | null>(null);
  const { id, updatedAt, status } = summary;

  useEffect(() => {
    let current = true;
    setError(null);
    Promise.all([aiApi.runs(id, DETAIL_RUN_LIMIT), aiApi.conversationApprovals(id)]).then(
      ([runRows, approvalRows]) => {
        if (!current) return;
        setRuns(Array.isArray(runRows) ? runRows : []);
        setApprovals(approvalRows);
      },
      (e: unknown) => {
        if (current) setError(describeError(e));
      },
    );
    return () => {
      current = false;
    };
    // A conversation's runs change with its activity, so the details follow its last update and status.
  }, [id, updatedAt, status]);

  useEffect(() => {
    let current = true;
    Promise.resolve(modelApi.overview()).then(
      (view) => {
        if (current) setProfiles(view?.profiles ?? []);
      },
      () => {},
    );
    return () => {
      current = false;
    };
  }, []);

  const files = useMemo(() => changedFiles(items), [items]);
  const modelOf = (profileId?: string) => {
    if (!profileId) return t("Default model");
    const profile = profiles.find((candidate) => candidate.id === profileId);
    return profile ? `${profile.name} · ${profile.model}` : t("Deleted model profile");
  };
  const latestModel = runs && runs.length > 0 ? modelOf(runs[0].profileId) : "-";

  return (
    <div className="flex flex-col gap-4 p-3 text-[12px]" data-testid="ai-workbench-details">
      <Section title={t("Overview")}>
        <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1">
          <dt className="text-neutral-500">{t("Host")}</dt>
          <dd className="truncate" title={hostLabel}>{hostLabel}</dd>
          <dt className="text-neutral-500">{t("Model")}</dt>
          <dd className="truncate" title={latestModel}>{latestModel}</dd>
          <dt className="text-neutral-500">{t("Status")}</dt>
          <dd>{conversationStatusLabel(summary.status)}</dd>
          <dt className="text-neutral-500">{t("Created")}</dt>
          <dd>{when(summary.createdAt)}</dd>
          <dt className="text-neutral-500">{t("Last activity")}</dt>
          <dd>{when(summary.updatedAt)}</dd>
        </dl>
      </Section>
      {error ? <div className="text-red-300" role="alert">{t("Failed to read run records: {value}", { value: error })}</div> : null}

      <Section title={t("Run records ({count})", { count: summary.runCount })}>
        {runs === null ? (
          <div className="nx-hint">{t("Reading…")}</div>
        ) : runs.length === 0 ? (
          <div className="nx-hint">{t("No run records yet")}</div>
        ) : (
          <ul className="flex flex-col gap-1.5" aria-label={t("Run records")}>
            {runs.map((run) => (
              <li key={run.id} className="rounded-md border border-neutral-800 px-2 py-1.5">
                <div className="flex items-center gap-1.5">
                  <span className="font-medium">{runStatusLabel(run.status)}</span>
                  <span className="nx-hint ml-auto">{when(run.createdAt)}</span>
                </div>
                <div className="nx-hint mt-0.5 flex flex-wrap gap-x-2">
                  {run.finishedAt ? <span>{t("Took {value}", { value: formatDuration(run.finishedAt - run.createdAt) })}</span> : null}
                  <span>{modelOf(run.profileId)}</span>
                  {run.tokensIn || run.tokensOut ? (
                    <span>{t("Input {input} / output {output} tokens", { input: formatNumber(run.tokensIn), output: formatNumber(run.tokensOut) })}</span>
                  ) : null}
                  {run.retries > 0 ? <span>{t("{count} retries", { count: run.retries })}</span> : null}
                  {run.failures > 0 ? <span className="text-red-300">{t("{count} failures", { count: run.failures })}</span> : null}
                </div>
                {run.error ? <div className="mt-0.5 break-words text-[11px] text-red-300">{run.error}</div> : null}
              </li>
            ))}
          </ul>
        )}
      </Section>

      <Section title={t("File changes ({count})", { count: files.length })}>
        {files.length === 0 ? (
          <div className="nx-hint">{t("No file changes")}</div>
        ) : (
          <ul className="flex flex-col gap-0.5" aria-label={t("File changes")}>
            {files.map((file) => (
              <li key={file.path} className="flex items-center gap-1.5">
                <span className="min-w-0 flex-1 truncate font-mono text-[11px]" title={file.path}>{file.path}</span>
                {file.changes > 1 ? <span className="nx-hint shrink-0">×{file.changes}</span> : null}
              </li>
            ))}
          </ul>
        )}
      </Section>

      <Section title={t("Approvals ({count})", { count: approvals?.length ?? 0 })}>
        {approvals === null ? (
          <div className="nx-hint">{t("Reading…")}</div>
        ) : approvals.length === 0 ? (
          <div className="nx-hint">{t("No actions needed approval")}</div>
        ) : (
          <ul className="flex flex-col gap-1" aria-label={t("Approvals")}>
            {approvals.map((approval) => (
              <li key={`${approval.runId}:${approval.callId}`} className="rounded-md border border-neutral-800 px-2 py-1">
                <div className="flex items-center gap-1.5">
                  <span className="font-medium">
                    {approval.kind === "question" ? t("Question") : toolLabel(approval.tool ?? "")}
                  </span>
                  <span className={`ml-auto shrink-0 ${approval.decision === "deny" ? "text-red-300" : approval.decision ? "text-neutral-400" : "text-[var(--nx-fg-warning)]"}`}>
                    {approvalDecisionLabel(approval.decision)}
                  </span>
                </div>
                <div className="mt-0.5 truncate font-mono text-[11px] text-neutral-400" title={approval.question ?? approval.rendered}>
                  {approval.question ?? approval.rendered}
                </div>
              </li>
            ))}
          </ul>
        )}
      </Section>
    </div>
  );
}
