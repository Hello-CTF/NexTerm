import { sanitizeWorkspaceProblemText, useUi, type WorkspaceProblem } from "../../app/store";
import { t } from "../../i18n";
import { clipRefText, newRefId, refPreview, REF_TEXT_RUNES, singleLine } from "../ai/refText";
import { formatTimestamp } from "../../ui/format";

export function workspaceProblemCopyText(problem: WorkspaceProblem): string {
  const lines = [
    t("Time: {toLocaleString}", { toLocaleString: formatTimestamp(problem.createdAt) }),
    t("Operation: {operation}", { operation: problem.operation }),
    t("Target: {title} · {identity}", { title: problem.target.title, identity: problem.target.identity }),
  ];
  if (problem.target.schema !== undefined) lines.push(t("Schema: {schema}", { schema: problem.target.schema || t("Default") }));
  lines.push(t("Summary: {summary}", { summary: problem.summary }), t("Details: {detail}", { detail: problem.detail }));
  return sanitizeWorkspaceProblemText(lines.join("\n"));
}

const SOURCE_LABEL: Record<WorkspaceProblem["source"], string> = {
  "sql-query": t("SQL execution"),
  "sql-schemas": t("Load schema list"),
  "sql-tables": t("Load table list"),
  connect: t("Connect"),
};

// problemRefText is what the AI is shown of a problem: the copied details, where it was recorded, the statement
// involved and whether its outcome is known.
export function problemRefText(problem: WorkspaceProblem): string {
  const lines = [workspaceProblemCopyText(problem), t("Source: {source}", { source: SOURCE_LABEL[problem.source] ?? problem.source })];
  if (problem.outcome === "unknown") lines.push(t("The result is unknown. Check the database state first."));
  if (problem.detailTruncated) lines.push(t("Details truncated"));
  if (problem.sql !== undefined) lines.push(problem.sqlTruncated ? t("SQL (incomplete copy):") : t("SQL:"), problem.sql);
  return sanitizeWorkspaceProblemText(lines.join("\n"));
}

// askAiAboutProblem queues a recorded problem as a problem reference for the AI panel and opens the panel. The
// problem travels as a data reference, never as part of the user's message.
export function askAiAboutProblem(problem: WorkspaceProblem): boolean {
  const { text, clipped } = clipRefText(problemRefText(problem), "head");
  const ui = useUi.getState();
  if (clipped) ui.pushToast("info", t("The problem details are long; the AI only sees the first {limit} characters", { limit: REF_TEXT_RUNES }));
  const id = newRefId("problem");
  ui.queueAiRef({
    kind: "problem",
    id,
    label: t("Problem · {preview}", { preview: refPreview(problem.summary) }),
    detail: singleLine(`${problem.operation} · ${problem.target.title} · ${problem.target.identity}`),
    refId: id,
    text,
  });
  ui.setRightOpen(true);
  return true;
}
