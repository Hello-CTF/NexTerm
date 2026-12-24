import { useUi, type WorkspaceProblem } from "../../app/store";
import { askAiAboutProblem, workspaceProblemCopyText } from "./problemAiRef";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";
import { formatTimestamp } from "../../ui/format";

interface WorkspaceProblemActions {
  onRetryRead?: (problem: WorkspaceProblem) => void;
  onLoadSql?: (problem: WorkspaceProblem) => void;
  onReconnect?: (problem: WorkspaceProblem) => void;
  targetAvailable?: (problem: WorkspaceProblem) => boolean;
}

export function WorkspaceProblems({
  workspaceId,
  ...actions
}: WorkspaceProblemActions & { workspaceId: string }) {
  const problems = useUi((state) => state.workspaceRuntime[workspaceId]?.problems);
  if (!problems || problems.length === 0) return null;
  return <WorkspaceProblemSection workspaceId={workspaceId} problems={problems} {...actions} />;
}

export function ConnectionProblemNotice({
  problem,
  ...actions
}: WorkspaceProblemActions & { problem: WorkspaceProblem }) {
  return <WorkspaceProblemSection problems={[problem]} {...actions} />;
}

function WorkspaceProblemSection({
  workspaceId,
  problems,
  onRetryRead,
  onLoadSql,
  onReconnect,
  targetAvailable,
}: WorkspaceProblemActions & {
  workspaceId?: string;
  problems: WorkspaceProblem[];
}) {
  const pushToast = useUi((s) => s.pushToast);

  const copy = async (problem: WorkspaceProblem) => {
    try {
      await copyText(workspaceProblemCopyText(problem));
      pushToast("success", t("Problem details copied"));
    } catch (error) {
      pushToast("error", t("Copy failed: {value}", { value: describeError(error) }));
    }
  };

  const dismiss = (problem: WorkspaceProblem) => {
    if (problem.connectionKey) {
      useUi.getState().clearConnectionProblem(problem.connectionKey);
    } else if (workspaceId) {
      useUi.getState().dismissWorkspaceProblem(workspaceId, problem.id, problem.generation);
    }
  };

  return (
    <section aria-label={t("This issue")} className="border-b border-neutral-800/60 bg-neutral-950/20">
      <header className="flex items-center gap-2 border-b border-neutral-800/60 px-3 py-2">
        <h3 className="text-xs font-medium text-neutral-300">{t("This issue")}</h3>
        <span className="nx-hint">{t("Only the latest 50 are kept")}</span>
      </header>
      <ul aria-label={t("Problem list")} className="divide-y divide-neutral-800/60">
        {problems.map((problem) => {
          const available = targetAvailable?.(problem) ?? true;
          return (
            <li key={problem.id}>
              <article className="flex flex-col gap-1.5 px-3 py-2">
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px] text-neutral-500">
                  <time dateTime={new Date(problem.createdAt).toISOString()}>
                    {formatTimestamp(problem.createdAt)}
                  </time>
                  <span>{problem.operation}</span>
                  <span>
                    {problem.target.title} · {problem.target.identity}
                    {problem.target.kind ? ` · ${problem.target.kind}` : ""}
                  </span>
                  {problem.target.schema !== undefined && <span>schema {problem.target.schema || t("Default")}</span>}
                </div>
                <div className="text-xs text-red-300">{problem.summary}</div>
                {problem.outcome === "unknown" && (
                  <div className="text-[11px] text-amber-300">{t("The result is unknown. Check the database state first.")}</div>
                )}
                {!available && <div className="text-[11px] text-neutral-500">{t("The original target is unavailable; view or copy only")}</div>}
                {problem.sqlTruncated && <div className="text-[11px] text-amber-300">{t("The SQL copy is incomplete")}</div>}
                {problem.detailTruncated && <div className="text-[11px] text-amber-300">{t("Details truncated")}</div>}
                <details className="text-[11px] text-neutral-400">
                  <summary className="cursor-pointer select-none">{t("View details")}</summary>
                  <pre className="nx-pre mt-1 max-h-48 overflow-auto whitespace-pre-wrap break-all">
                    {problem.detail}
                  </pre>
                </details>
                <div className="flex flex-wrap items-center gap-2">
                  <button type="button" className="nx-link" onClick={() => void copy(problem)}>
                    {t("Copy")}
                  </button>
                  <button
                    type="button"
                    className="nx-link"
                    aria-label={t("Ask AI: {summary}", { summary: problem.summary })}
                    onClick={() => askAiAboutProblem(problem)}
                  >
                    {t("Ask AI")}
                  </button>
                  {available && problem.canRetryRead && onRetryRead && (
                    <button type="button" className="nx-link" onClick={() => onRetryRead(problem)}>
                      {t("Retry")}
                    </button>
                  )}
                  {available && problem.sql !== undefined && onLoadSql && (
                    <button type="button" className="nx-link" onClick={() => onLoadSql(problem)}>
                      {problem.outcome === "unknown" ? t("Start again") : t("Load SQL")}
                    </button>
                  )}
                  {available && problem.connection && onReconnect && (
                    <button type="button" className="nx-link" onClick={() => onReconnect(problem)}>
                      {t("Reconnect")}
                    </button>
                  )}
                  <button
                    type="button"
                    className="nx-link ml-auto"
                    aria-label={t("Close issue: {summary}", { summary: problem.summary })}
                    onClick={() => dismiss(problem)}
                  >
                    {t("Close")}
                  </button>
                </div>
              </article>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
