import { useCallback, useEffect, useId, useRef, useState, type RefObject } from "react";
import { EditorView, placeholder } from "@codemirror/view";
import { basicSetup } from "codemirror";
import { EditorState } from "@codemirror/state";
import { sql as sqlLang } from "@codemirror/lang-sql";
import { ask, promptText } from "../../ui/dialogs";
import { isImeKeyEvent } from "../../ui/DialogHost";
import { nxHighlight } from "../../ui/editorTheme";
import { dbApi, type QueryResult, type TableDescribe } from "../../ipc/commands";
import {
  DB_KIND_LABEL,
  getWorkspaceProblemResetGeneration,
  sanitizeWorkspaceProblemText,
  useUi,
  type DbKind,
  type SqlExecutionOutcome,
  type SqlExecutionRecord,
  type WorkspaceProblem,
  type WorkspaceProblemInput,
} from "../../app/store";
import { WorkspaceProblems } from "../problems/WorkspaceProblems";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { copyText } from "../../ui/clipboard";
import { tableSelectSql } from "./tableSelectSql";
import { statementAtCursor } from "./sqlStatements";
import { parseRedisArgs } from "./redisArgs";
import { CommandHistory } from "./commandHistory";
import { modHint } from "../../app/platform";
import { useCoarsePointer } from "../../app/shell";
import { PLAIN_ROWS, ResultGrid } from "./ResultGrid";
import { csvField, csvQuoted } from "../../ui/csv";
import {
  IconChevronUp,
  IconDatabase,
  IconHistory,
  IconLayers,
  IconList,
  IconLoader,
  IconPlay,
  IconRefresh,
  IconSearch,
  IconSettings,
  IconTable,
  IconTerminal,
  IconXCircle,
} from "../../ui/icons";
import { t as tr } from "../../i18n";
import { labeled } from "../../ui/listText";
import { formatTimestamp } from "../../ui/format";

export function DbPanel({
  connId,
  kind,
  workspaceId,
}: {
  connId: string;
  kind: DbKind;
  workspaceId?: string;
}) {
  return kind === "redis" ? (
    <RedisView connId={connId} />
  ) : (
    <SqlView connId={connId} dialect={kind} workspaceId={workspaceId} />
  );
}

const SQL_SYSTEM_SCHEMAS: Record<string, string[]> = {
  mysql: ["information_schema", "mysql", "performance_schema", "sys"],
  postgres: ["information_schema", "pg_catalog", "pg_toast"],
};

const UNKNOWN_SQL_RESULT = tr("The result is unknown. Check the database state first.");

function isUnknownSqlExecutionError(error: unknown): boolean {
  if (typeof error !== "object" || error === null || !("code" in error) || !("message" in error)) {
    return false;
  }
  return (
    typeof error.message === "string" &&
    (error.code === "timeout" || error.code === "disconnected")
  );
}

function unknownSqlResultText(error: unknown): string {
  const detail = describeError(error);
  return detail.includes(UNKNOWN_SQL_RESULT) ? detail : labeled(UNKNOWN_SQL_RESULT, detail);
}

function SqlView({
  connId,
  dialect,
  workspaceId,
}: {
  connId: string;
  dialect: "mysql" | "postgres";
  workspaceId?: string;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const executionHistory = useUi((state) =>
    workspaceId ? state.workspaceRuntime[workspaceId]?.sqlExecutionHistory : undefined,
  );
  const workspaceProblems = useUi((state) =>
    workspaceId ? state.workspaceRuntime[workspaceId]?.problems : undefined,
  );
  const [schema, setSchema] = useState("");
  const [schemas, setSchemas] = useState<string[]>([]);
  const [schemasStatus, setSchemasStatus] = useState<"loading" | "error" | "ready">("loading");
  const [schemasError, setSchemasError] = useState<string | null>(null);
  const [tables, setTables] = useState<string[]>([]);
  const [tablesStatus, setTablesStatus] = useState<"loading" | "error" | "ready">("loading");
  const [tablesError, setTablesError] = useState<string | null>(null);
  const [tableFilter, setTableFilter] = useState("");
  const [tablesExpanded, setTablesExpanded] = useState(false);
  const [result, setResult] = useState<QueryResult | null>(null);
  const [resultRun, setResultRun] = useState(0);
  const resultBoxRef = useRef<HTMLDivElement>(null);
  const [unknownResult, setUnknownResult] = useState<string | null>(null);
  const [transportError, setTransportError] = useState<string | null>(null);
  const [historyOpen, setHistoryOpen] = useState(false);
  const [problemsOpen, setProblemsOpen] = useState(false);
  const [structure, setStructure] = useState<(TableDescribe & { table: string }) | null>(null);
  const [runningToken, setRunningToken] = useState<{ connId: string; seq: number } | null>(null);
  const [browse, setBrowse] = useState<"tables" | "columns">("tables");
  const [activeTable, setActiveTable] = useState<string | null>(null);
  const historyPanelId = useId();
  const problemPanelId = useId();
  const viewRef = useRef<EditorView | null>(null);
  const hostRef = useRef<HTMLDivElement>(null);
  const schemaRef = useRef("");
  const schemasRequestRef = useRef(0);
  const tablesRequestRef = useRef(0);
  const contentRequestRef = useRef(0);
  const runSeqRef = useRef(0);
  const activeRunsRef = useRef(new Map<string, number>());
  const aliveRef = useRef(false);
  const draftGenerationRef = useRef<number | undefined>(undefined);
  const generatedQueryRef = useRef<string | null>(null);
  const restoredSchemaRef = useRef<string | null>(null);
  const connIdRef = useRef(connId);
  const dialectRef = useRef(dialect);
  connIdRef.current = connId;
  dialectRef.current = dialect;
  const running = runningToken?.connId === connId;

  const captureTarget = () => {
    const targetWorkspace = workspaceId
      ? useUi.getState().workspaces.find((workspace) => workspace.id === workspaceId)
      : undefined;
    return {
      connId,
      dbKind: dialect,
      title: targetWorkspace?.title ?? connId,
      ...(targetWorkspace?.assetId !== undefined ? { assetId: targetWorkspace.assetId } : {}),
    };
  };

  const problemGeneration = () => {
    const runtime = workspaceId
      ? useUi.getState().ensureWorkspaceRuntime(workspaceId)
      : undefined;
    return runtime
      ? { generation: runtime.generation, resetGeneration: getWorkspaceProblemResetGeneration() }
      : undefined;
  };

  const recordProblem = (
    generation: { generation: number; resetGeneration: number } | undefined,
    problem: Omit<WorkspaceProblemInput, "generation" | "resetGeneration">,
  ) => {
    if (!workspaceId || generation === undefined) return;
    useUi.getState().recordWorkspaceProblem(workspaceId, { ...problem, ...generation });
  };

  const copyProblemDetail = async (detail: string) => {
    try {
      await copyText(sanitizeWorkspaceProblemText(detail));
      pushToast("success", tr("Problem details copied"));
    } catch (error) {
      pushToast("error", tr("Copy failed: {value}", { value: describeError(error) }));
    }
  };

  const problemTargetAvailable = (problem: WorkspaceProblem): boolean => {
    if (problem.target.connId !== undefined && problem.target.connId !== connId) return false;
    if (problem.source === "sql-tables" && problem.target.schema !== schemaRef.current) return false;
    return true;
  };

  const retryProblemRead = (problem: WorkspaceProblem) => {
    if (problem.source === "sql-schemas") void loadSchemas();
    if (problem.source === "sql-tables") void loadTables(problem.target.schema ?? "");
  };

  const persistDraft = useCallback((state: EditorState, targetWorkspaceId = workspaceId) => {
    const generation = draftGenerationRef.current;
    if (!targetWorkspaceId || generation === undefined) return;
    const selection = state.selection.main;
    const draft = {
      text: state.doc.toString(),
      selection: { from: selection.from, to: selection.to },
      schema: schemaRef.current,
      connId: connIdRef.current,
      dbKind: dialectRef.current,
    };
    queueMicrotask(() => {
      useUi.getState().updateSqlDraft(targetWorkspaceId, draft, generation);
    });
  }, [workspaceId]);

  const SYSTEM_SCHEMAS = SQL_SYSTEM_SCHEMAS[dialect];

  const loadTables = async (next: string) => {
    const request = ++tablesRequestRef.current;
    const generation = problemGeneration();
    const target = captureTarget();
    const changed = schemaRef.current !== next;
    schemaRef.current = next;
    setSchema(next);
    const view = viewRef.current;
    if (view) persistDraft(view.state);
    if (changed) {
      setActiveTable(null);
      setStructure(null);
      setTableFilter("");
      setTablesExpanded(false);
    }
    setTablesStatus("loading");
    setTablesError(null);
    try {
      const list = await dbApi.tables(connId, next);
      if (request !== tablesRequestRef.current) return;
      setTables(list);
      setTablesStatus("ready");
    } catch (e) {
      if (request !== tablesRequestRef.current) return;
      recordProblem(generation, {
        createdAt: Date.now(),
        source: "sql-tables",
        operation: tr("Load table list"),
        target: {
          ...target,
          identity: `${target.title} · ${target.connId}`,
          kind: target.dbKind,
          schema: next,
        },
        summary: describeError(e),
        detail: describeError(e),
        canRetryRead: true,
      });
      setTablesStatus("error");
      setTablesError(describeError(e));
    }
  };

  const loadSchemas = async () => {
    const request = ++schemasRequestRef.current;
    const generation = problemGeneration();
    const target = captureTarget();
    const tableRequest = tablesRequestRef.current;
    setSchemasStatus("loading");
    setSchemasError(null);
    try {
      const list = await dbApi.schemas(connId);
      if (request !== schemasRequestRef.current) return;
      setSchemas(list);
      setSchemasStatus("ready");
      if (tableRequest !== tablesRequestRef.current) return;
      const preferred = restoredSchemaRef.current ?? schemaRef.current;
      const pick = list.includes(preferred)
        ? preferred
        : (list.find((s) => !SYSTEM_SCHEMAS.includes(s)) ?? list[0] ?? "");
      restoredSchemaRef.current = null;
      if (pick) {
        await loadTables(pick);
      } else {
        schemaRef.current = "";
        setSchema("");
        const view = viewRef.current;
        if (view) persistDraft(view.state);
        setTables([]);
        setTablesStatus("ready");
      }
    } catch (e) {
      if (request !== schemasRequestRef.current) return;
      recordProblem(generation, {
        createdAt: Date.now(),
        source: "sql-schemas",
        operation: tr("Load schema list"),
        target: {
          ...target,
          identity: `${target.title} · ${target.connId}`,
          kind: target.dbKind,
          schema: "",
        },
        summary: describeError(e),
        detail: describeError(e),
        canRetryRead: true,
      });
      setSchemasStatus("error");
      setSchemasError(describeError(e));
    }
  };

  const loadSchemasRef = useRef(loadSchemas);
  useEffect(() => {
    loadSchemasRef.current = loadSchemas;
  });

  useEffect(() => {
    aliveRef.current = true;
    const activeRun = activeRunsRef.current.get(connId);
    setRunningToken(activeRun === undefined ? null : { connId, seq: activeRun });
    void loadSchemasRef.current();
    return () => {
      aliveRef.current = false;
      schemasRequestRef.current += 1;
      tablesRequestRef.current += 1;
      contentRequestRef.current += 1;
    };
  }, [connId, workspaceId]);

  useEffect(() => {
    if (!hostRef.current || viewRef.current) return;
    const runtime = workspaceId
      ? useUi.getState().getWorkspaceRuntime(workspaceId)
      : undefined;
    const draft = runtime?.sqlDraft;
    if (workspaceId && !runtime) {
      useUi.getState().updateSqlDraft(workspaceId, {
        text: "",
        selection: { from: 0, to: 0 },
        schema: "",
        connId: connIdRef.current,
        dbKind: dialectRef.current,
      });
    }
    draftGenerationRef.current = workspaceId
      ? useUi.getState().getWorkspaceRuntime(workspaceId)?.generation
      : undefined;
    generatedQueryRef.current = null;
    restoredSchemaRef.current = draft?.schema ?? null;
    schemaRef.current = draft?.schema ?? "";
    setSchema(schemaRef.current);
    const view = new EditorView({
      state: EditorState.create({
        doc: draft?.text ?? "",
        selection: draft
          ? { anchor: draft.selection.from, head: draft.selection.to }
          : undefined,
        extensions: [
          basicSetup,
          sqlLang(),
          nxHighlight,
          EditorView.contentAttributes.of({ "aria-label": tr("SQL editor") }),
          placeholder(tr("Enter SQL. The draft is kept only until the current workspace closes or the app quits.")),
          EditorView.updateListener.of((update) => {
            if (!update.docChanged && !update.selectionSet) return;
            if (
              update.docChanged &&
              update.state.doc.toString() !== generatedQueryRef.current
            ) {
              generatedQueryRef.current = null;
            }
            persistDraft(update.state);
          }),
        ],
      }),
      parent: hostRef.current,
    });
    viewRef.current = view;
    return () => {
      view.destroy();
      if (viewRef.current === view) viewRef.current = null;
    };
  }, [workspaceId, persistDraft]);

  useEffect(() => {
    const view = viewRef.current;
    if (view) persistDraft(view.state);
  }, [connId, dialect, workspaceId, persistDraft]);

  const run = async () => {
    const view = viewRef.current;
    if (!view || activeRunsRef.current.has(connId)) return;
    const selection = view.state.selection.main;
    const text =
      view.state.sliceDoc(selection.from, selection.to).trim() ||
      statementAtCursor(view.state.doc.toString(), selection.head, dialect);
    if (!text) {
      pushToast("info", tr("No SQL statement to run"));
      return;
    }
    const runSeq = ++runSeqRef.current;
    activeRunsRef.current.set(connId, runSeq);
    const targetWorkspaceId = workspaceId;
    const generation = draftGenerationRef.current;
    const problemContext = problemGeneration();
    const targetSchema = schemaRef.current;
    const target = captureTarget();
    const startedAt = Date.now();
    const request = ++contentRequestRef.current;
    const finish = (
      outcome: SqlExecutionOutcome,
      endedAt: number,
      durationMs: number,
      rowsAffected: number | null,
      error: string | null,
    ) => {
      if (!targetWorkspaceId || generation === undefined) return;
      useUi.getState().recordSqlExecution(targetWorkspaceId, {
        generation,
        target,
        sql: text,
        schema: targetSchema,
        startedAt,
        endedAt,
        durationMs,
        rowsAffected,
        error,
        outcome,
      });
      if (outcome !== "success" && error !== null) {
        recordProblem(problemContext, {
          createdAt: endedAt,
          source: "sql-query",
          operation: tr("Run SQL"),
          target: {
            ...target,
            identity: `${target.title} · ${target.connId}`,
            kind: target.dbKind,
            schema: targetSchema,
          },
          summary: error,
          detail: error,
          canRetryRead: false,
          sql: text,
          outcome,
        });
      }
    };
    setRunningToken({ connId, seq: runSeq });
    setStructure(null);
    setUnknownResult(null);
    setTransportError(null);
    try {
      const nextResult = await dbApi.query(connId, text);
      const endedAt = Date.now();
      const resultError = nextResult.error || null;
      const unknown = resultError !== null && isUnknownSqlExecutionError(resultError);
      const outcome: SqlExecutionOutcome =
        resultError === null ? "success" : unknown ? "unknown" : "error";
      finish(
        outcome,
        endedAt,
        nextResult.durationMs,
        unknown ? null : nextResult.rowsAffected,
        resultError === null ? null : unknown ? unknownSqlResultText(resultError) : resultError,
      );
      if (contentRequestRef.current !== request) return;
      if (unknown) {
        setResult(null);
        setUnknownResult(unknownSqlResultText(resultError));
      } else {
        setResult(nextResult);
        setResultRun(runSeq);
        if (resultError === null && schemaRef.current) await loadTables(schemaRef.current);
      }
    } catch (e) {
      const endedAt = Date.now();
      const unknown = isUnknownSqlExecutionError(e);
      const message = unknown ? unknownSqlResultText(e) : describeError(e);
      finish(
        unknown ? "unknown" : "error",
        endedAt,
        Math.max(0, endedAt - startedAt),
        null,
        message,
      );
      if (contentRequestRef.current === request) {
        if (unknown) {
          setResult(null);
          setTransportError(null);
          setUnknownResult(message);
        } else {
          setTransportError(message);
        }
        pushToast("error", message);
      }
    } finally {
      if (activeRunsRef.current.get(connId) === runSeq) {
        activeRunsRef.current.delete(connId);
        if (aliveRef.current) {
          setRunningToken((current) =>
            current?.connId === connId && current.seq === runSeq ? null : current,
          );
        }
      }
    }
  };

  const replaceDraft = async (sql: string, generated: boolean, incomplete = false): Promise<boolean> => {
    const view = viewRef.current;
    if (!view) return false;
    const current = view.state.doc.toString();
    const replacing = current.trim() !== "" && current !== generatedQueryRef.current;
    if (incomplete || replacing) {
      const replace = await ask(
        incomplete
          ? replacing
            ? tr("This historical SQL was truncated. What gets loaded is an incomplete copy, not the original full SQL.\n\nThe current SQL draft will also be overwritten.\n\nCancel: keep the current draft\nOK: load the incomplete copy")
            : tr("This historical SQL was truncated. What gets loaded is an incomplete copy, not the original full SQL.\n\nCancel: keep the current draft\nOK: load the incomplete copy")
          : tr("The current SQL draft will be overwritten.\n\nCancel: keep the draft and cancel\nOK: replace the query"),
        { title: incomplete ? tr("Load an incomplete copy of the SQL?") : tr("Replace the SQL draft?"), kind: "warning" },
      );
      if (
        !replace ||
        viewRef.current !== view ||
        view.state.doc.toString() !== current ||
        connIdRef.current !== connId ||
        dialectRef.current !== dialect ||
        schemaRef.current !== schema
      ) {
        return false;
      }
    }
    generatedQueryRef.current = generated ? sql : null;
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: sql } });
    view.focus();
    return true;
  };

  const fillQuery = async (t: string) => {
    await replaceDraft(tableSelectSql(dialect, schema, t), true);
  };

  const loadProblemSql = async (problem: WorkspaceProblem) => {
    if (problem.sql === undefined) return;
    if (await replaceDraft(problem.sql, false, problem.sqlTruncated)) setProblemsOpen(false);
  };

  const showColumns = async (t: string) => {
    const request = ++contentRequestRef.current;
    setActiveTable(t);
    setUnknownResult(null);
    setTransportError(null);
    try {
      const description = await dbApi.columns(connId, t, schema);
      if (contentRequestRef.current !== request) return;
      setResult(null);
      setStructure({ table: t, ...description });
    } catch (e) {
      if (contentRequestRef.current === request) pushToast("error", describeError(e));
    }
  };

  const normalizedFilter = tableFilter.toLowerCase();
  const filteredTables = normalizedFilter
    ? tables.filter((t) => t.toLowerCase().includes(normalizedFilter))
    : tables;
  const visibleTables =
    tablesExpanded || normalizedFilter ? filteredTables : filteredTables.slice(0, 60);
  const showingProblems = problemsOpen && (workspaceProblems?.length ?? 0) > 0;
  const scrollingRows =
    !showingProblems && !historyOpen && !structure && !unknownResult && !transportError && !!result && !result.error && result.rows.length > PLAIN_ROWS;

  return (
    <div className="nx-pane pointer-coarse:overflow-y-auto">
      <div className="nx-toolbar nx-db-toolbar">
        <IconDatabase size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{dialect === "postgres" ? "PostgreSQL" : "MySQL / MariaDB"}</span>
        <Select
          className="w-[168px]"
          ariaLabel={dialect === "postgres" ? tr("Select schema") : tr("Choose database")}
          value={schema}
          onChange={(value) => void loadTables(value)}
          options={schemas.map((s) => ({ value: s, label: s }))}
        />
        <span className="nx-count">{tablesStatus === "ready" ? tables.length : "—"}</span>
        <span className="nx-hint hidden min-[560px]:inline">
          {dialect === "postgres" ? tr("tables and views") : tr("tables")}
        </span>
        <div className="nx-spacer" />
        {(workspaceProblems?.length ?? 0) > 0 && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm"
            aria-label={tr("Open issue list")}
            aria-expanded={showingProblems}
            aria-controls={problemPanelId}
            onClick={() => {
              setHistoryOpen(false);
              setProblemsOpen((open) => !open);
            }}
          >
            {tr("Problems")}
          </button>
        )}
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-sm"
          aria-expanded={historyOpen}
          aria-controls={historyPanelId}
          onClick={() => {
            setProblemsOpen(false);
            setHistoryOpen((open) => !open);
          }}
          title={tr("View execution history. Selecting a record only loads it as an SQL draft.")}
        >
          <IconHistory size={12} />
          {tr("History")}
        </button>
        <button
          className="nx-btn nx-btn-primary nx-btn-sm sticky right-0"
          disabled={running}
          onClick={() => void run()}
          title={tr("Run the statement under the cursor, or only the selection (one statement at a time)")}
        >
          {running ? <IconRefresh size={13} className="animate-spin" /> : <IconPlay size={12} />}
          {running ? tr("Running…") : tr("Run")}
          <span className="nx-kbd border-white/30 text-white/75 pointer-coarse:hidden">{modHint()} ↵</span>
        </button>
      </div>

      <div
        ref={hostRef}
        className="h-[188px] max-h-[45%] pointer-coarse:min-h-24 shrink overflow-auto border-b border-neutral-800/60 bg-term"
        onKeyDown={(e) => {
          if (isImeKeyEvent(e)) return;
          if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
            e.preventDefault();
            void run();
          }
        }}
      />

      <div
        ref={resultBoxRef}
        id={showingProblems ? problemPanelId : historyPanelId}
        className="min-h-[48px] flex-1 overflow-auto"
        role={showingProblems || historyOpen ? "region" : scrollingRows ? undefined : "status"}
        aria-label={showingProblems ? tr("This issue") : historyOpen ? tr("SQL history") : undefined}
      >
        {showingProblems && workspaceId ? (
          <WorkspaceProblems
            workspaceId={workspaceId}
            onRetryRead={retryProblemRead}
            onLoadSql={(problem) => void loadProblemSql(problem)}
            targetAvailable={problemTargetAvailable}
          />
        ) : historyOpen ? (
          <SqlExecutionHistory
            records={executionHistory ?? []}
            onLoad={(record) => void replaceDraft(record.sql, false, record.sqlTruncated)}
          />
        ) : structure ? (
          <StructureView structure={structure} />
        ) : unknownResult ? (
          <SqlErrorView
            label={tr("Result unknown")}
            error={unknownResult}
            onCopy={() => void copyProblemDetail(unknownResult)}
            onShowProblems={() => setProblemsOpen(true)}
          />
        ) : transportError ? (
          <SqlErrorView
            label={tr("Connection error")}
            error={transportError}
            onCopy={() => void copyProblemDetail(transportError)}
            onShowProblems={() => setProblemsOpen(true)}
          />
        ) : result ? (
          <ResultTable
            key={resultRun}
            result={result}
            scrollRef={resultBoxRef}
            onCopyError={(error) => void copyProblemDetail(error)}
            onShowProblems={() => setProblemsOpen(true)}
          />
        ) : (
          <div className="nx-empty">{tr("Press {value}+Enter to run the statement under the cursor", { value: modHint() })}</div>
        )}
      </div>
      {/* The rows of a long result change while they scroll, so they are no live region; this line is read out instead. */}
      <div className="nx-sr-only" role="status">
        {scrollingRows && tr("{length} rows, took {durationMs}ms", { length: result.rows.length, durationMs: result.durationMs })}
        {scrollingRows && result.truncated && ` ${tr("The result has more than 5000 rows; only the first 5000 are shown. Add a LIMIT to narrow it down.")}`}
      </div>

      <div className="flex shrink-0 items-center gap-2 border-t border-neutral-800/60 bg-neutral-950/40 px-2.5 py-1.5 max-[560px]:flex-wrap">
        <div className="nx-segment">
          <button
            className={`nx-segment-item ${browse === "tables" ? "is-active" : ""}`}
            onClick={() => setBrowse("tables")}
            title={tr("Choose a table name to fill a SELECT query into the editor")}
          >
            <IconTable size={12} />
            {tr("Table")}
          </button>
          <button
            className={`nx-segment-item ${browse === "columns" ? "is-active" : ""}`}
            onClick={() => setBrowse("columns")}
            title={tr("Choose a table name to see its column structure")}
          >
            <IconList size={12} />
            {tr("Structure")}
          </button>
        </div>
        <input
          className="nx-input nx-input-sm w-[120px] shrink-0 max-[560px]:min-w-0 max-[560px]:flex-1"
          value={tableFilter}
          onChange={(e) => setTableFilter(e.target.value)}
          placeholder={tr("Search all tables")}
          aria-label={tr("Search all tables")}
        />
        <button
          className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
          disabled={!schema || tablesStatus === "loading"}
          onClick={() => void loadTables(schema)}
          title={tr("Refresh table list")}
        >
          <IconRefresh size={11} />
          {tr("Refresh")}
        </button>
        <div
          className={`flex min-w-0 flex-1 items-center gap-1 max-[560px]:basis-full ${
            tablesExpanded || normalizedFilter
              ? "max-h-48 flex-wrap overflow-y-auto"
              : "overflow-x-auto"
          }`}
        >
          {schemasStatus === "error" ? (
            <>
              <span className="nx-hint shrink-0 text-red-300">
                {labeled(dialect === "postgres" ? tr("Failed to load schema list") : tr("Failed to load database list"), schemasError ?? "")}
              </span>
              <button
                className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
                onClick={() => void loadSchemas()}
              >
                <IconRefresh size={11} />
                {tr("Retry")}
              </button>
            </>
          ) : schemasStatus === "loading" || tablesStatus === "loading" ? (
            <span className="nx-hint shrink-0">{tr("Loading table list…")}</span>
          ) : tablesStatus === "error" ? (
            <>
              <span className="nx-hint shrink-0 text-red-300">{labeled(tr("Failed to load table list"), tablesError)}</span>
              <button
                className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
                onClick={() => void loadTables(schema)}
              >
                <IconRefresh size={11} />
                {tr("Retry")}
              </button>
            </>
          ) : tables.length === 0 ? (
            <span className="nx-hint">
              {dialect === "postgres" ? tr("This schema has no tables or views") : tr("This database has no tables")}
            </span>
          ) : (
            <>
              {visibleTables.map((t) => (
                <button
                  key={t}
                  className={`nx-chip shrink-0 font-mono pointer-coarse:min-h-10 pointer-coarse:px-3 ${
                    activeTable === t && browse === "columns" ? "nx-chip-accent" : ""
                  }`}
                  onClick={() => (browse === "tables" ? void fillQuery(t) : void showColumns(t))}
                  title={browse === "tables" ? tr("Insert SELECT * FROM {t}", { t }) : tr("View fields of {t}", { t })}
                >
                  {t}
                </button>
              ))}
              {filteredTables.length === 0 && <span className="nx-hint">{tr("No matching tables")}</span>}
              {!normalizedFilter && tables.length > 60 && (
                <button
                  className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
                  onClick={() => setTablesExpanded((expanded) => !expanded)}
                >
                  {tablesExpanded ? tr("Collapse") : tr("Expand all")}
                </button>
              )}
            </>
          )}
        </div>
      </div>
    </div>
  );
}

function SqlExecutionHistory({
  records,
  onLoad,
}: {
  records: SqlExecutionRecord[];
  onLoad: (record: SqlExecutionRecord) => void;
}) {
  return (
    <div>
      <div className="border-b border-neutral-800/60 px-3 py-2 text-[11px] text-neutral-500">
        {tr("Only the latest 50 are kept; cleared when the workspace closes or the app quits")}
      </div>
      {records.length === 0 ? (
        <div className="nx-empty">{tr("No execution records")}</div>
      ) : (
        <ul aria-label={tr("Run records")} className="divide-y divide-neutral-800/60">
          {records.map((record) => {
            const startedAt = new Date(record.startedAt);
            const outcomeLabel =
              record.outcome === "success" ? tr("Success") : record.outcome === "unknown" ? tr("Result unknown") : tr("SQL error");
            const outcomeClass =
              record.outcome === "success"
                ? "text-green-300"
                : record.outcome === "unknown"
                  ? "text-amber-300"
                  : "text-red-300";
            return (
              <li key={record.id}>
                <button
                  type="button"
                  className="flex w-full min-w-0 flex-col gap-1 px-3 py-2 text-left hover:bg-neutral-800/40"
                  onClick={() => onLoad(record)}
                  title={
                    record.sqlTruncated
                      ? tr("Loads an incomplete SQL copy only; it is not run automatically")
                      : tr("Loads the SQL draft only; it is not run automatically")
                  }
                >
                  <span className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px] text-neutral-400">
                    <time dateTime={startedAt.toISOString()}>{formatTimestamp(record.startedAt)}</time>
                    <span>
                      {record.target.title} · {record.target.connId} · {DB_KIND_LABEL[record.target.dbKind]}
                      {record.target.assetId !== undefined ? ` · ${record.target.assetId}` : ""}
                    </span>
                    <span className={outcomeClass}>{outcomeLabel}</span>
                  </span>
                  <span className="text-[11px] text-neutral-500">
                    {tr("schema {value} · took {durationMs}ms ·{value2}{value3}", { value: record.schema || tr("Default"), durationMs: record.durationMs, value2: " ", value3: record.rowsAffected === null ? tr("Affected row count unknown") : tr("{rowsAffected} rows affected", { rowsAffected: record.rowsAffected }) })}
                  </span>
                  <span className="w-full truncate font-mono text-xs text-neutral-300" title={record.sql}>
                    {record.sql}
                  </span>
                  {record.sqlTruncated && (
                    <span className="text-[11px] text-amber-300">{tr("The SQL was truncated; only an incomplete copy was loaded")}</span>
                  )}
                  {record.errorTruncated && (
                    <span className="text-[11px] text-amber-300">{tr("Error truncated")}</span>
                  )}
                  {record.error && (
                    <span className={`max-h-10 overflow-hidden break-all text-xs ${outcomeClass}`}>
                      {record.error}
                    </span>
                  )}
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}

function StructureView({ structure }: { structure: TableDescribe & { table: string } }) {
  return (
    <div className="min-w-max p-2">
      <div className="nx-hint px-1 py-1 font-mono">{structure.table}</div>
      <section aria-label={tr("Fields")}>
        <h3 className="nx-hint px-1 py-1">{tr("Fields")}</h3>
        <table className="nx-table" aria-label={tr("Field list")}>
          <thead>
            <tr>
              {[tr("Fields"), tr("Type"), tr("Nullable"), tr("Key"), tr("Default value"), tr("Extra")].map((name) => (
                <th key={name}>{name}</th>
              ))}
            </tr>
          </thead>
          <tbody>
            {structure.columns.map((column) => (
              <tr key={column.name}>
                <td className="nx-mono">{column.name}</td>
                <td className="nx-mono">{column.type}</td>
                <td>{column.nullable ? "YES" : "NO"}</td>
                <td>{column.key || "—"}</td>
                <td className="nx-mono">{column.default ?? "NULL"}</td>
                <td>{column.extra || "—"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>
      <section aria-label={tr("Indexes")}>
        <h3 className="nx-hint px-1 pb-1 pt-3">{tr("Indexes")}</h3>
        {structure.indexes.length ? (
          <table className="nx-table" aria-label={tr("Index list")}>
            <thead>
              <tr>
                {[tr("Indexes"), tr("Type"), tr("Fields"), tr("Order")].map((name) => (
                  <th key={name}>{name}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {structure.indexes.map((index) => (
                <tr key={`${index.name}:${index.column}:${index.seq}`}>
                  <td className="nx-mono">{index.name}</td>
                  <td>{index.unique ? "UNIQUE" : "INDEX"}</td>
                  <td className="nx-mono">{index.column}</td>
                  <td>{index.seq}</td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : (
          <div className="nx-hint px-1">{tr("No indexes")}</div>
        )}
      </section>
    </div>
  );
}

function SqlErrorView({
  label,
  error,
  onCopy,
  onShowProblems,
}: {
  label: string;
  error: string;
  onCopy: () => void;
  onShowProblems: () => void;
}) {
  const unknown = label === tr("Result unknown");
  const summary = unknown
    ? tr("Cannot confirm whether this SQL took effect. Check the result in the database first to avoid running it twice.")
    : label === tr("Connection error")
      ? tr("Cannot connect to the database, so the SQL was not run. Check the connection and run it again.")
      : tr("This SQL failed to run. Fix it based on the details and run it again.");
  return (
    <div className={`p-3 text-xs leading-relaxed ${unknown ? "text-amber-300" : "text-red-300"}`}>
      <div>
        <span className={`nx-badge ${unknown ? "" : "nx-badge-red"} mr-2`}>{label}</span>
        {summary}
      </div>
      <details className="mt-1.5 font-mono">
        <summary className="cursor-pointer font-sans text-neutral-400">{tr("View detailed information")}</summary>
        <div className="mt-1 whitespace-pre-wrap break-words">{error}</div>
      </details>
      <div className="mt-2 flex items-center gap-2 font-sans">
        <button type="button" className="nx-link" onClick={onCopy}>
          {tr("Copy")}
        </button>
        <button type="button" className="nx-link" onClick={onShowProblems}>
          {tr("View issue")}
        </button>
      </div>
    </div>
  );
}

function ResultTable({
  result,
  scrollRef,
  onCopyError,
  onShowProblems,
}: {
  result: QueryResult;
  scrollRef: RefObject<HTMLElement | null>;
  onCopyError: (error: string) => void;
  onShowProblems: () => void;
}) {
  const pushToast = useUi((s) => s.pushToast);
  if (result.error) {
    return (
      <SqlErrorView
        label={tr("SQL error")}
        error={result.error}
        onCopy={() => onCopyError(result.error as string)}
        onShowProblems={onShowProblems}
      />
    );
  }
  if (!result.columns.length) {
    return (
      <div className="p-3 text-xs text-neutral-400">
        <span className="nx-badge nx-badge-green mr-2">{tr("Run succeeded")}</span>
        {tr("{rowsAffected} rows affected, took {durationMs}ms", { rowsAffected: result.rowsAffected, durationMs: result.durationMs })}</div>
    );
  }
  if (result.rows.length === 0) {
    return (
      <div className="p-3 text-xs text-neutral-400">
        <span className="nx-badge nx-badge-green mr-2">{tr("Run succeeded")}</span>
        {tr("The query returned no data ({length} columns, 0 rows), took {durationMs}ms", { length: result.columns.length, durationMs: result.durationMs })}</div>
    );
  }
  const copyCsv = async () => {
    try {
      await copyAsCsv(result);
      pushToast("success", tr("CSV copied"));
    } catch (e) {
      pushToast("error", tr("Copy failed: {value}", { value: describeError(e) }));
    }
  };
  return (
    <div>
      <ResultGrid result={result} scrollRef={scrollRef} />
      <div className="flex items-center gap-3 px-3 py-2 text-[11px] text-neutral-500">
        <span>
          {tr("{length} rows, took {durationMs}ms", { length: result.rows.length, durationMs: result.durationMs })}</span>
        {result.truncated && <span className="text-amber-300">{tr("The result has more than 5000 rows; only the first 5000 are shown. Add a LIMIT to narrow it down.")}</span>}
        <span className="nx-spacer" />
        <button className="nx-link" onClick={() => void copyCsv()}>
          {tr("Copy CSV")}
        </button>
      </div>
    </div>
  );
}

// The copied values are exact: the data may go into another database, so nothing guards them against spreadsheet formulas.
async function copyAsCsv(result: QueryResult) {
  const lines = [
    result.columns.map(csvField).join(","),
    ...result.rows.map((r) => r.map((c) => (c === null ? "" : csvQuoted(String(c)))).join(",")),
  ];
  await copyText(lines.join("\n"));
}

const DESTRUCTIVE_REDIS_WARNINGS: Record<string, string> = {
  FLUSHALL: tr("Delete all keys in Redis; this cannot be undone"),
  FLUSHDB: tr("Delete all keys in the current database; this cannot be undone"),
  SHUTDOWN: tr("Stop the Redis service and disconnect all clients"),
  DEL: tr("Delete the specified keys; this cannot be undone"),
  UNLINK: tr("Deletes the specified keys asynchronously and cannot be undone"),
  CONFIG: tr("CONFIG SET changes the server configuration and may cause service problems; CONFIG REWRITE writes the changes to the configuration file"),
  DEBUG: tr("DEBUG is for server troubleshooting, and DEBUG SEGFAULT crashes the Redis process"),
  EVAL: tr("EVAL runs arbitrary Lua scripts and can read, modify, or delete any data"),
  EVALSHA: tr("EVALSHA runs cached Lua scripts and can read, modify, or delete any data"),
  FCALL: tr("FCALL calls loaded functions and can read, modify, or delete any data"),
};

function RedisView({ connId }: { connId: string }) {
  const pushToast = useUi((s) => s.pushToast);
  const [pattern, setPattern] = useState("*");
  const [committedPattern, setCommittedPattern] = useState("*");
  const [keys, setKeys] = useState<string[]>([]);
  const [cursor, setCursor] = useState(0);
  const [scanStatus, setScanStatus] = useState<"loading" | "error" | "ready">("loading");
  const [scanError, setScanError] = useState<string | null>(null);
  const [pageError, setPageError] = useState<string | null>(null);
  const [selected, setSelected] = useState<string | null>(null);
  const [view, setView] = useState<import("../../ipc/types").RedisKeyViewDto | null>(null);
  const [viewPending, setViewPending] = useState(false);
  const [viewError, setViewError] = useState<string | null>(null);
  const [cmdText, setCmdText] = useState("INFO memory");
  const [cmdOut, setCmdOut] = useState("");
  const [consoleOpen, setConsoleOpen] = useState(false);
  const historyRef = useRef(new CommandHistory());
  const coarse = useCoarsePointer();
  const consoleScrollRef = useRef<HTMLDivElement>(null);
  const consolePanelId = useId();
  const scanRequestRef = useRef(0);
  const activeScanRef = useRef<{ id: number; cursor: number; pattern: string } | null>(null);
  const inspectRequestRef = useRef(0);

  useEffect(() => {
    const el = consoleScrollRef.current;
    if (el && cmdOut) el.scrollTop = el.scrollHeight;
  }, [cmdOut]);

  const doScan = async (c: number) => {
    const requestedPattern = c === 0 ? pattern : committedPattern;
    const active = activeScanRef.current;
    if (active && (c !== 0 || (active.cursor === 0 && active.pattern === requestedPattern))) {
      return;
    }
    const request = { id: ++scanRequestRef.current, cursor: c, pattern: requestedPattern };
    activeScanRef.current = request;
    setPageError(null);
    if (c === 0) {
      setScanStatus("loading");
      setScanError(null);
      setCommittedPattern(pattern);
    }
    try {
      const [next, ks] = await dbApi.redisScan(connId, c, requestedPattern, 200);
      if (activeScanRef.current?.id !== request.id) return;
      setCursor(next);
      setKeys((prev) => [...new Set(c === 0 ? ks : [...prev, ...ks])]);
      setScanStatus("ready");
    } catch (e) {
      if (activeScanRef.current?.id !== request.id) return;
      if (c === 0) {
        setScanStatus("error");
        setScanError(describeError(e));
      } else {
        setPageError(describeError(e));
      }
    } finally {
      if (activeScanRef.current?.id === request.id) activeScanRef.current = null;
    }
  };

  const doScanRef = useRef(doScan);
  useEffect(() => {
    doScanRef.current = doScan;
  });

  useEffect(() => {
    void doScanRef.current(0);
    return () => {
      scanRequestRef.current += 1;
      activeScanRef.current = null;
      inspectRequestRef.current += 1;
    };
  }, [connId]);

  const inspect = async (key: string) => {
    const request = ++inspectRequestRef.current;
    setSelected(key);
    setView(null);
    setViewError(null);
    setViewPending(true);
    try {
      const next = await dbApi.redisInspect(connId, key);
      if (request !== inspectRequestRef.current) return;
      setView(next);
    } catch (e) {
      if (request !== inspectRequestRef.current) return;
      setViewError(describeError(e));
    } finally {
      if (request === inspectRequestRef.current) setViewPending(false);
    }
  };

  const runCmd = async () => {
    const text = cmdText.trim();
    if (!text) return;
    historyRef.current.push(text);
    const parsed = parseRedisArgs(text);
    if (!parsed.ok) {
      setCmdOut(
        `(error) ${parsed.error === "unbalanced-quotes" ? tr("Unbalanced quotes; check the arguments") : tr("The bytes from \\x escapes are not valid UTF-8")}`,
      );
      return;
    }
    const args = parsed.args;
    if (args.length === 0) return;
    const command = args[0].toUpperCase();
    const warning = DESTRUCTIVE_REDIS_WARNINGS[command];
    if (warning) {
      const go = await ask(tr("Run Redis {command}?\n\n{warning}", { command, warning }), { kind: "warning" });
      if (!go) return;
    }
    try {
      setCmdOut(await dbApi.redisCommand(connId, args));
    } catch (e) {
      setCmdOut(`(error) ${describeError(e)}`);
    }
  };

  const editTtl = async () => {
    if (!view) return;
    const current = String(view.ttl) === "-1" ? tr("Never expires") : tr("{value} sec", { value: String(view.ttl) });
    const input = await promptText(
      tr("Set the expiration time (seconds; -1 means never expires, 0 deletes the key immediately). Current: {current}", { current }),
      String(view.ttl),
    );
    if (input === null) return;
    const seconds = Number(input.trim());
    if (!/^(?:-1|\d+)$/.test(input.trim()) || !Number.isSafeInteger(seconds)) {
      pushToast("error", tr("The expiration time must be a whole number of seconds (-1 means never expires)"));
      return;
    }
    try {
      await dbApi.redisSetTtl(connId, String(view.key), seconds);
    } catch (e) {
      pushToast("error", describeError(e));
      return;
    }
    pushToast("success", tr("Expiration time updated"));
    void inspect(String(view.key));
  };

  return (
    <div className="nx-pane nx-redis-pane flex-col min-[560px]:flex-row">
      <div className="flex w-full min-h-0 max-h-[45%] flex-col border-b border-neutral-800/60 min-[560px]:w-[272px] min-[560px]:max-h-none min-[560px]:shrink-0 min-[560px]:border-b-0 min-[560px]:border-r">
        <div className="flex h-[38px] shrink-0 items-center gap-1.5 px-2.5">
          <IconSearch size={13} className="shrink-0 text-neutral-500" />
          <input
            className="nx-input nx-input-sm font-mono"
            value={pattern}
            onChange={(e) => setPattern(e.target.value)}
            onKeyDown={(e) => {
              if (isImeKeyEvent(e)) return;
              if (e.key === "Enter") void doScan(0);
            }}
            placeholder={tr("Match pattern, such as products:*")}
            aria-label={tr("Key match pattern")}
          />
          <button className="nx-btn nx-btn-sm px-3" title={tr("Rescan using the current mode")} onClick={() => void doScan(0)}>
            SCAN
          </button>
        </div>
        <div className="min-h-0 flex-1 overflow-auto px-1.5 pb-2">
          {scanStatus === "loading" ? (
            <div className="nx-hint p-3">{tr("Loading key list…")}</div>
          ) : scanStatus === "error" ? (
            <div className="p-3">
              <div className="nx-hint text-red-300">{labeled(tr("Failed to load key list"), scanError)}</div>
              <button
                className="nx-btn nx-btn-ghost nx-btn-xs mt-1.5"
                onClick={() => void doScan(0)}
              >
                <IconRefresh size={11} />
                {tr("Retry")}
              </button>
            </div>
          ) : keys.length === 0 && cursor === 0 ? (
            <div className="nx-hint p-3">{tr("No matching keys")}</div>
          ) : keys.length === 0 ? (
            <div className="nx-hint p-3">{tr("No matching keys on this page. Continuing to the next page…")}</div>
          ) : (
            keys.map((k) => (
              <div
                key={k}
                className={`nx-row min-h-[32px] font-mono text-[11.5px] ${selected === k ? "is-selected" : ""}`}
                onClick={() => void inspect(k)}
              >
                <span className="min-w-0 flex-1 truncate">{k}</span>
              </div>
            ))
          )}
        </div>
        {pageError && (
          <div className="flex shrink-0 items-center gap-1.5 border-t border-neutral-800/60 px-2.5 py-1.5">
            <span className="nx-hint min-w-0 flex-1 truncate text-red-300">
              {tr("Could not load the next page: {pageError}", { pageError })}
            </span>
            <button
              className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
              onClick={() => void doScan(cursor)}
            >
              <IconRefresh size={11} />
              {tr("Retry")}
            </button>
          </div>
        )}
        {cursor > 0 && (
          <button
            className="shrink-0 border-t border-neutral-800/60 px-2.5 py-1.5 text-left text-[11.5px] text-blue-300 hover:bg-neutral-800/50"
            onClick={() => void doScan(cursor)}
          >
            {tr("Next page")}
          </button>
        )}
      </div>

      <div className="flex min-w-0 flex-1 flex-col">
        <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
          {view ? (
            <>
              <div className="nx-toolbar">
                <span className="nx-badge nx-badge-blue">{String(view.keyType)}</span>
                <span className="nx-toolbar-title min-w-0 flex-1 truncate font-mono">{String(view.key)}</span>
                <span className="nx-hint">
                  {String(view.ttl) === "-1" ? tr("Never expires") : tr("Expires in {value} sec", { value: String(view.ttl) })}
                </span>
                <div className="nx-spacer" />
                <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void editTtl()}>
                  <IconSettings size={13} />
                  {tr("Change expiration")}
                </button>
              </div>
              <pre className="nx-pre min-h-0 flex-1 overflow-auto rounded-none bg-term">
                {JSON.stringify(view.value, null, 2)}
              </pre>
            </>
          ) : viewError && selected ? (
            <div className="nx-empty">
              <span className="nx-empty-icon">
                <IconXCircle size={18} />
              </span>
              <div className="text-[12.5px] text-red-300">{tr("Could not load key contents: {viewError}", { viewError })}</div>
              <button
                className="nx-btn nx-btn-ghost nx-btn-sm"
                onClick={() => void inspect(selected)}
              >
                <IconRefresh size={12} />
                {tr("Retry")}
              </button>
            </div>
          ) : viewPending && selected ? (
            <div className="nx-empty">
              <span className="nx-empty-icon">
                <IconLoader size={18} className="animate-spin" />
              </span>
              {tr("Loading key contents…")}
            </div>
          ) : (
            <div className="nx-empty">
              <span className="nx-empty-icon">
                <IconLayers size={18} />
              </span>
              {tr("Choose a key on the left to view its content")}
            </div>
          )}
        </div>

        {consoleOpen ? (
          <div id={consolePanelId} className="nx-redis-console flex min-h-[74px] flex-col border-t border-neutral-800/60 bg-neutral-950/40 p-2.5">
            <div ref={consoleScrollRef} className="min-h-0 flex-1 overflow-auto">
              <div className="mb-1.5 text-[11px] text-neutral-500">
                <div>{tr("Console · uses the Redis command protocol; SQL is not supported")}</div>
                <div>{tr("Dangerous commands require confirmation before running; other commands run directly")}</div>
                <div>{tr("Arguments can be quoted; press ↑/↓ to browse command history")}</div>
              </div>
              {cmdOut && (
                <pre className="nx-pre text-[11px]" role="status">
                  {cmdOut}
                </pre>
              )}
            </div>
            <div className="flex shrink-0 items-center gap-1.5">
              <input
                className="nx-input nx-input-sm font-mono"
                value={cmdText}
                onChange={(e) => setCmdText(e.target.value)}
                onKeyDown={(e) => {
                  if (isImeKeyEvent(e)) return;
                  if (e.key === "Enter") {
                    void runCmd();
                    return;
                  }
                  if ((e.key !== "ArrowUp" && e.key !== "ArrowDown") || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
                  const entry =
                    e.key === "ArrowUp" ? historyRef.current.older(cmdText) : historyRef.current.newer();
                  if (entry === null) return;
                  e.preventDefault();
                  setCmdText(entry);
                }}
                aria-label={tr("Redis command")}
              />
              {/* The arrow keys recall earlier commands; a soft keyboard has none. */}
              {coarse && (
                <button
                  type="button"
                  className="nx-icon-btn min-h-11 min-w-11 shrink-0"
                  aria-label={tr("Previous command")}
                  onPointerDown={(event) => event.preventDefault()}
                  onClick={() => {
                    const entry = historyRef.current.older(cmdText);
                    if (entry !== null) setCmdText(entry);
                  }}
                >
                  <IconChevronUp size={13} />
                </button>
              )}
              <button className="nx-btn nx-btn-sm" onClick={() => void runCmd()}>
                {tr("Run")}
              </button>
              <button
                className="nx-btn nx-btn-ghost nx-btn-sm shrink-0"
                aria-expanded={consoleOpen}
                aria-controls={consolePanelId}
                onClick={() => setConsoleOpen(false)}
              >
                {tr("Collapse")}
              </button>
            </div>
          </div>
        ) : (
          <button
            type="button"
            className="flex shrink-0 items-center gap-2 border-t border-neutral-800/60 bg-neutral-950/40 px-2.5 py-1.5 text-left pointer-coarse:min-h-10"
            aria-expanded={consoleOpen}
            aria-controls={consolePanelId}
            onClick={() => setConsoleOpen(true)}
          >
            <IconTerminal size={12} className="shrink-0 text-neutral-500" />
            <span className="shrink-0 text-[11.5px] text-neutral-300">{tr("Console")}</span>
            <span className="min-w-0 flex-1 truncate text-[11px] text-neutral-500">
              {cmdOut.trim()
                ? cmdOut.trim().split("\n").slice(-1)[0]
                : tr("Run any Redis command; dangerous commands such as FLUSHALL / DEL ask for confirmation first")}
            </span>
            <IconChevronUp size={11} className="shrink-0 rotate-180 text-neutral-500" />
          </button>
        )}
      </div>
    </div>
  );
}
