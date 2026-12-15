import { useEffect, useId, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ask } from "../../ui/dialogs";
import { assetApi } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { insertSnippet, executeSnippet, isMultiStep, terminalBlockActionText, terminalBlockText, terminalTarget, type Snippet } from "./snippetInsert";
import type { SnippetStep } from "../../ipc/types";
import { LoadError } from "../../ui/LoadError";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { useSnippetVariablePrompt } from "./SnippetVariablePrompt";
import { MultiHostRunPanel } from "./MultiHostRunPanel";
import {
  DEFAULT_WAIT_TIMEOUT_MS,
  MAX_WAIT_FOR_BYTES,
  MAX_WAIT_TIMEOUT_MS,
  MIN_WAIT_TIMEOUT_MS,
  loadRegexEngine,
  loadedRegexEngine,
  regexPatternError,
  waitPatternBytes,
  type RegexEngine,
} from "./snippetWaitFor";
import {
  analyzeSnippetSteps,
  renderSnippetTemplate,
  type SnippetAsset,
} from "./snippetVariables";
import {
  IconCommand,
  IconEdit,
  IconInsert,
  IconLoader,
  IconArrowDown,
  IconArrowUp,
  IconPlay,
  IconPlus,
  IconServer,
  IconTrash,
  IconXCircle,
} from "../../ui/icons";
import { t } from "../../i18n";
import { joinNames, quoted } from "../../ui/listText";
import { rich } from "../../ui/richText";

// terminalAssetId is the asset of the terminal tab with this kernel id, wherever it is open.
function terminalAssetId(tabId: string): string | undefined {
  for (const workspace of useUi.getState().workspaces) {
    for (const pane of workspace.panes) {
      const tab = pane.tabs.find((candidate) => candidate.kind === "terminal" && candidate.tabId === tabId);
      if (tab) return tab.assetId ?? workspace.assetId;
    }
  }
  return undefined;
}

export function SnippetsPanel({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const { promptForValues, promptElement, prompting } = useSnippetVariablePrompt();
  const [editing, setEditing] = useState<Snippet | "new" | null>(null);
  const [multiHostSnippet, setMultiHostSnippet] = useState<Snippet | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [query, setQuery] = useState("");
  const modalRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const layer = useOverlayFocus(true, modalRef);
  // Insert/execute act on the active terminal; without one they are disabled with the reason instead of failing on click.
  const blockedReason = useUi((s) => {
    void s.workspaces; void s.activeWorkspaceId; void s.activeProject; void s.projectInventory;
    const target = terminalTarget();
    return "blocked" in target ? target.blocked : null;
  });

  const snippets = useQuery({
    queryKey: ["snippets"],
    queryFn: () => assetApi.snippetList(),
    refetchOnWindowFocus: false,
  });

  const refresh = () => void qc.invalidateQueries({ queryKey: ["snippets"] });

  // Variables are asked for once; every step of a multi-step snippet renders with the same values.
  const prepareSnippet = async (s: Snippet, assetId: string | undefined): Promise<Snippet | null> => {
    try {
      const multi = isMultiStep(s);
      const commands = multi ? (s.steps ?? []).map((step) => step.command) : [s.body];
      const analysis = analyzeSnippetSteps(commands);
      if (!analysis.hasVariables) return s;
      if (analysis.unknownVariables.length > 0) {
        pushToast("error", t("The snippet contains unrecognized variables: {join}", { join: joinNames(analysis.unknownVariables.map((name) => quoted(name))) }));
        return null;
      }
      let asset: SnippetAsset | undefined;
      if (analysis.usesAsset && assetId) {
        try {
          asset = await assetApi.get(assetId);
        } catch (cause) {
          pushToast("error", t("Cannot read asset information: {value}", { value: describeError(cause) }));
          return null;
        }
      }
      const values = await promptForValues(t("Fill in snippet variables · {name}", { name: s.name }), analysis.variables);
      if (values === null) return null;
      if (!multi) return { ...s, body: renderSnippetTemplate(s.body, values, asset) };
      const steps = (s.steps ?? []).map((step) => ({ ...step, command: renderSnippetTemplate(step.command, values, asset) }));
      return { ...s, steps, body: steps.map((step) => step.command).join("\n") };
    } catch (cause) {
      pushToast("error", t("Cannot parse snippet variables: {value}", { value: describeError(cause) }));
      return null;
    }
  };

  const run = async (s: Snippet, action: "insert" | "execute") => {
    if (prompting) return;
    const epoch = useUi.getState().accountEpoch;
    // The terminal is chosen now: variables are resolved for its host, so the snippet must run there even if
    // focus moves while the asset loads or the variable dialog is open.
    const target = terminalTarget();
    if ("blocked" in target) {
      pushToast("info", terminalBlockActionText(target.blocked, action));
      return;
    }
    const rendered = await prepareSnippet(s, terminalAssetId(target.tabId));
    if (rendered === null || useUi.getState().accountEpoch !== epoch) return;
    // A run that waits for output closes the panel when its first wait starts, so the terminal stays visible.
    const options = { tabId: target.tabId };
    if (await (action === "insert" ? insertSnippet(rendered, options) : executeSnippet(rendered, { ...options, onWaiting: onClose }))) onClose();
  };

  const insert = async (s: Snippet) => run(s, "insert");

  const execute = async (s: Snippet) => run(s, "execute");

  const remove = async (s: Snippet) => {
    if (deletingId) return;
    // The confirmation is account-scoped: a late resolve after an account switch must not
    // delete the snippet under the new account.
    const epoch = useUi.getState().accountEpoch;
    const ok = await ask(t("Delete snippet \"{name}\"? This cannot be undone.", { name: s.name }), { kind: "warning" });
    if (!ok || useUi.getState().accountEpoch !== epoch) return;
    setDeletingId(s.id);
    try {
      await assetApi.snippetDelete(s.id);
      pushToast("info", t("Deleted snippet \"{name}\"", { name: s.name }));
      refresh();
    } catch (e) {
      pushToast("error", t("Cannot delete snippet: {value}", { value: describeError(e) }));
    } finally {
      setDeletingId(null);
    }
  };

  const onModalKeyDown = (event: ReactKeyboardEvent) => {
    event.stopPropagation();
    if (!layer.isTopmost()) return;
    if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
      event.preventDefault();
      onClose();
      return;
    }
    trapOverlayTab(event, modalRef.current);
  };

  if (multiHostSnippet) {
    return (
      <MultiHostRunPanel
        snippet={multiHostSnippet}
        onBack={() => setMultiHostSnippet(null)}
        onClose={onClose}
      />
    );
  }

  const needle = query.trim().toLowerCase();
  const visible = (snippets.data ?? []).filter(
    (s) =>
      !needle ||
      s.name.toLowerCase().includes(needle) ||
      s.body.toLowerCase().includes(needle) ||
      (s.description ?? "").toLowerCase().includes(needle),
  );

  return (
    <div className="nx-overlay" onClick={onClose}>
      <div
        ref={modalRef}
        className="nx-modal flex nx-modal-md max-h-[min(80vh,100%)] flex-col"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={onModalKeyDown}
      >
        <div className="nx-modal-header shrink-0">
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">{t("Command snippets")}</span>
          <div className="nx-spacer" />
          <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" title={t("New snippet")} onClick={() => setEditing("new")}>
            <IconPlus size={12} />
            {t("New snippet")}
          </button>
        </div>
        <div className="nx-modal-body flex min-h-[320px] flex-1 flex-col overflow-y-auto">
          <p className="nx-hint mb-2.5">{t("Insert: writes without pressing Enter. Run: writes and presses Enter. Snippets with line breaks or control characters ask for confirmation first.")}</p>
          {blockedReason && (snippets.data?.length ?? 0) > 0 && (
            <p className="nx-hint mb-2.5" role="status">{blockedReason === "no_terminal"
              ? t("Open a terminal first to insert or run snippets. You can still create, edit, or delete snippets.")
              : t("The current terminal is disconnected or has ended; open a connected terminal to insert or run snippets. You can still create, edit, or delete snippets.")}</p>
          )}
          {(snippets.data?.length ?? 0) > 6 && (
            <input
              className="nx-input mb-2"
              placeholder={t("Search snippet names or commands")}
              aria-label={t("Search snippets")}
              value={query}
              onChange={(event) => setQuery(event.target.value)}
            />
          )}
          {snippets.isPending && (
            <div className="flex items-center gap-2 px-1 py-6 text-[12px] text-neutral-500">
              <IconLoader size={13} className="animate-spin" /> {t("Loading snippets…")}
            </div>
          )}
          {snippets.isError && (
            <LoadError title={t("Failed to load snippets")} error={snippets.error} onRetry={() => void snippets.refetch()} />
          )}
          {snippets.data && snippets.data.length === 0 && (
            <div className="flex flex-1 flex-col items-center justify-center gap-3 py-8 text-center">
              <span className="nx-empty-icon">
                <IconCommand size={18} />
              </span>
              <div className="nx-hint">{t("No command snippets yet. Save frequently used commands as snippets to insert or run them directly later.")}</div>
              <button type="button" className="nx-btn nx-btn-sm" onClick={() => setEditing("new")}>
                <IconPlus size={12} />
                {t("Create your first snippet")}
              </button>
            </div>
          )}
          {snippets.data && snippets.data.length > 0 && visible.length === 0 && (
            <div className="nx-hint py-6 text-center">{t("No matching snippets.")}</div>
          )}
          <div className="flex flex-col gap-1">
            {visible.map((s) => {
              const insertLabel = t("Insert snippet \"{name}\"", { name: s.name });
              const executeLabel = t("Run snippet \"{name}\"", { name: s.name });
              const multi = isMultiStep(s);
              const multiHostLabel = t("Run snippet \"{name}\" on multiple hosts", { name: s.name });
              const preview = (multi ? s.steps?.[0]?.command ?? s.body : s.body).split("\n")[0];
              return (
                <div key={s.id} data-snippet-row className="flex items-center gap-2 rounded-md border border-neutral-800/70 px-2.5 py-1.5">
                  <IconCommand size={13} className="shrink-0 text-neutral-500" />
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span className="truncate text-[12.5px] text-neutral-200">{s.name}</span>
                      {multi && <span className="nx-badge shrink-0">{t("{count} steps", { count: s.steps?.length ?? 0 })}</span>}
                    </div>
                    {s.description && <div className="truncate text-[11px] text-neutral-400" title={s.description}>{s.description}</div>}
                    <div className="truncate font-mono text-[11px] text-neutral-500" title={s.body}>
                      {preview}
                      {multi || s.body.includes("\n") ? " …" : ""}
                    </div>
                  </div>
                  <button
                    className="nx-btn nx-btn-outline nx-btn-xs shrink-0"
                    title={multi ? t("Multi-step snippets can only be run") : (blockedReason ? terminalBlockText(blockedReason) : t("Insert into the current terminal"))}
                    aria-label={insertLabel}
                    disabled={deletingId === s.id || blockedReason !== null || multi}
                    onClick={() => void insert(s)}
                  >
                    <IconInsert size={11} />
                    {t("Insert")}
                  </button>
                  <button
                    className="nx-btn nx-btn-outline nx-btn-xs shrink-0"
                    title={blockedReason ? terminalBlockText(blockedReason) : t("Run in the current terminal")}
                    aria-label={executeLabel}
                    disabled={deletingId === s.id || blockedReason !== null}
                    onClick={() => void execute(s)}
                  >
                    <IconPlay size={11} />
                    {t("Run")}
                  </button>
                  <button
                    className="nx-btn nx-btn-outline nx-btn-xs shrink-0"
                    title={t("Run on multiple hosts…")}
                    aria-label={multiHostLabel}
                    disabled={deletingId === s.id}
                    onClick={() => setMultiHostSnippet(s)}
                  >
                    <IconServer size={11} />
                    {t("Multiple hosts…")}
                  </button>
                  <button
                    className="nx-icon-btn nx-icon-btn-sm shrink-0"
                    title={t("Edit snippet")}
                    aria-label={t("Edit snippet \"{name}\"", { name: s.name })}
                    disabled={deletingId === s.id}
                    onClick={() => setEditing(s)}
                  >
                    <IconEdit size={12} />
                  </button>
                  <button
                    className="nx-icon-btn nx-icon-btn-sm is-danger shrink-0"
                    title={t("Delete snippet")}
                    aria-label={t("Delete snippet \"{name}\"", { name: s.name })}
                    disabled={deletingId === s.id}
                    onClick={() => void remove(s)}
                  >
                    {deletingId === s.id ? <IconLoader size={12} className="animate-spin" /> : <IconTrash size={12} />}
                  </button>
                </div>
              );
            })}
          </div>
        </div>
        <div className="nx-modal-footer shrink-0">
          <div className="nx-spacer" />
          <button className="nx-btn nx-btn-ghost" onClick={onClose}>
            {t("Close")}
          </button>
        </div>
      </div>
      {editing && (
        <SnippetEditor
          initial={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            refresh();
          }}
        />
      )}
      {promptElement}
    </div>
  );
}

type EditorStep = SnippetStep;

function newStepId(): string {
  return globalThis.crypto.randomUUID();
}

function blankStep(command = ""): EditorStep {
  return { id: newStepId(), name: "", command };
}

// The editor keeps a wait being edited as typed; saving drops a blank pattern together with its options.
function cleanWait(step: EditorStep): EditorStep {
  const { waitFor, waitForRegex, timeoutMs, ...rest } = step;
  if (!waitFor || waitFor.trim() === "") return rest;
  return {
    ...rest,
    waitFor,
    ...(waitForRegex ? { waitForRegex: true } : {}),
    ...(timeoutMs && timeoutMs !== DEFAULT_WAIT_TIMEOUT_MS ? { timeoutMs } : {}),
  };
}

// The regex engine loads on first use; until then a regex wait cannot be checked or saved.
function useRegexEngine(needed: boolean): { engine: RegexEngine | null; loadError: string | null } {
  const [engine, setEngine] = useState<RegexEngine | null>(loadedRegexEngine);
  const [loadError, setLoadError] = useState<string | null>(null);
  useEffect(() => {
    if (!needed || engine) return;
    let current = true;
    loadRegexEngine().then(
      (loaded) => {
        if (current) setEngine(() => loaded);
      },
      (cause: unknown) => {
        if (current) setLoadError(describeError(cause));
      },
    );
    return () => {
      current = false;
    };
  }, [needed, engine]);
  return { engine, loadError };
}

function stepWaitProblem(step: EditorStep, index: number, regex: { engine: RegexEngine | null; loadError: string | null }): string | null {
  const pattern = step.waitFor ?? "";
  if (pattern.trim() === "") return null;
  if (waitPatternBytes(pattern) > MAX_WAIT_FOR_BYTES) {
    return t("Step {value} wait condition cannot exceed {max} bytes", { value: index + 1, max: MAX_WAIT_FOR_BYTES });
  }
  if (step.timeoutMs !== undefined && (!Number.isFinite(step.timeoutMs) || step.timeoutMs < MIN_WAIT_TIMEOUT_MS || step.timeoutMs > MAX_WAIT_TIMEOUT_MS)) {
    return t("Step {value} timeout must be between {min} and {max} seconds", { value: index + 1, min: MIN_WAIT_TIMEOUT_MS / 1000, max: MAX_WAIT_TIMEOUT_MS / 1000 });
  }
  if (step.waitForRegex !== true) return null;
  if (regex.loadError !== null) return t("Could not load the regular expression engine: {value}", { value: regex.loadError });
  if (!regex.engine) return null;
  const regexError = regexPatternError(regex.engine, pattern);
  return regexError === null ? null : t("Step {value} has an invalid regular expression: {error}", { value: index + 1, error: regexError });
}

function StepWaitFields({
  step,
  index,
  problem,
  onChange,
}: {
  step: EditorStep;
  index: number;
  problem: string | null;
  onChange: (patch: Partial<EditorStep>) => void;
}) {
  const hasWait = (step.waitFor ?? "") !== "";
  const seconds = (step.timeoutMs ?? DEFAULT_WAIT_TIMEOUT_MS) / 1000;
  return (
    <div className="mt-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <input
          className="nx-input min-w-40 flex-1 font-mono text-[11.5px]"
          aria-label={t("Step {value} wait for output", { value: index + 1 })}
          placeholder={index === 0 ? t("Wait for output before running (optional), e.g. $ ") : t("Wait for output of the previous step (optional), e.g. password:")}
          value={step.waitFor ?? ""}
          onChange={(e) => onChange({ waitFor: e.target.value })}
        />
        <label className="flex items-center gap-1.5 text-[11px] text-neutral-400">
          <input
            type="checkbox"
            className="accent-blue-500"
            aria-label={t("Step {value} wait condition is a regular expression", { value: index + 1 })}
            checked={step.waitForRegex === true}
            disabled={!hasWait}
            onChange={(e) => onChange({ waitForRegex: e.target.checked || undefined })}
          />
          {t("Regex")}
        </label>
        <label className="flex items-center gap-1.5 text-[11px] text-neutral-400">
          {t("Timed out")}
          <input
            type="number"
            className="nx-input w-16"
            aria-label={t("Step {value} wait timeout (seconds)", { value: index + 1 })}
            min={MIN_WAIT_TIMEOUT_MS / 1000}
            max={MAX_WAIT_TIMEOUT_MS / 1000}
            step={1}
            disabled={!hasWait}
            value={Number.isFinite(seconds) ? seconds : ""}
            onChange={(e) => {
              const value = e.target.valueAsNumber;
              onChange({ timeoutMs: Number.isFinite(value) ? Math.round(value * 1000) : Number.NaN });
            }}
          />
          {t("s")}
        </label>
      </div>
      {problem && <div role="alert" className="mt-1 text-[11px] text-red-400">{problem}</div>}
    </div>
  );
}

function SnippetEditor({
  initial,
  onClose,
  onSaved,
}: {
  initial: Snippet | null;
  onClose: () => void;
  onSaved: () => void;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const initialSteps = initial?.steps ?? [];
  const [name, setName] = useState(initial?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [body, setBody] = useState(initial?.body ?? "");
  const [multi, setMulti] = useState(initialSteps.length > 0);
  // Existing steps keep their ids and any fields the editor does not show (such as a step description).
  const [steps, setSteps] = useState<EditorStep[]>(() => initialSteps.map((step) => ({ ...step })));
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const modalRef = useRef<HTMLDivElement>(null);
  const nameInputRef = useRef<HTMLInputElement>(null);
  const titleId = useId();
  const hintId = useId();
  const layer = useOverlayFocus(true, modalRef, {
    initialFocus: () => nameInputRef.current,
  });

  const dirty =
    name !== (initial?.name ?? "") ||
    (multi && description !== (initial?.description ?? "")) ||
    multi !== (initialSteps.length > 0) ||
    (multi ? JSON.stringify(steps) !== JSON.stringify(initialSteps) : body !== (initial?.body ?? ""));

  const updateStep = (id: string, patch: Partial<EditorStep>) =>
    setSteps((current) => current.map((step) => (step.id === id ? { ...step, ...patch } : step)));
  const moveStep = (index: number, offset: -1 | 1) =>
    setSteps((current) => {
      const destination = index + offset;
      if (destination < 0 || destination >= current.length) return current;
      const next = [...current];
      [next[index], next[destination]] = [next[destination], next[index]];
      return next;
    });

  const toMulti = () => {
    setSteps((current) => (current.length > 0 ? current : [blankStep(body)]));
    setMulti(true);
  };
  const toSingle = () => {
    if (steps.length > 0) setBody(steps.map((step) => step.command).join("\n"));
    setMulti(false);
  };

  const regexWaits = multi && steps.some((step) => step.waitForRegex === true && (step.waitFor ?? "").trim() !== "");
  const regex = useRegexEngine(regexWaits);
  const waitProblems = multi ? steps.map((step, index) => stepWaitProblem(step, index, regex)) : [];
  const valid =
    name.trim() !== "" &&
    (multi ? steps.length > 0 && steps.every((step) => step.command.trim() !== "") && waitProblems.every((problem) => problem === null) && (!regexWaits || regex.engine !== null) : body.trim() !== "");

  const requestClose = async () => {
    if (saving) return;
    if (
      dirty &&
      !(await ask(t("The current changes are not saved, and closing the editor will discard them. Continue?"), {
        title: t("Discard unsaved changes"),
        kind: "warning",
      }))
    ) {
      return;
    }
    onClose();
  };

  const save = async () => {
    if (saving) return;
    const n = name.trim();
    if (!valid) {
      setError(
        multi
          ? (waitProblems.find((problem) => problem !== null) ?? t("Name cannot be empty, and every step needs a command"))
          : t("Name and content cannot be empty"),
      );
      return;
    }
    setSaving(true);
    setError(null);
    try {
      // An omitted description is stored as empty, so it is only sent when there is one.
      // Single-step snippets cannot edit the description (it only syncs with multi-step snippets);
      // an existing one is sent back unchanged.
      const cleanDescription = (multi ? description : initial?.description ?? "").trim();
      const descriptionPatch = cleanDescription ? { description: cleanDescription } : {};
      if (multi) {
        const cleanSteps = steps.map((step) => cleanWait({ ...step, name: step.name.trim() }));
        const joined = cleanSteps.map((step) => step.command).join("\n");
        if (initial) {
          await assetApi.snippetUpdate(initial.id, n, joined, { ...descriptionPatch, steps: cleanSteps });
        } else {
          await assetApi.snippetCreate(n, joined, undefined, undefined, { ...descriptionPatch, steps: cleanSteps });
        }
      } else if (initial) {
        await (cleanDescription
          ? assetApi.snippetUpdate(initial.id, n, body, descriptionPatch)
          : assetApi.snippetUpdate(initial.id, n, body));
      } else {
        await (cleanDescription
          ? assetApi.snippetCreate(n, body, undefined, undefined, descriptionPatch)
          : assetApi.snippetCreate(n, body));
      }
      pushToast("success", initial ? t("Snippet saved") : t("Snippet created"));
      onSaved();
    } catch (e) {
      setError(describeError(e));
    } finally {
      setSaving(false);
    }
  };

  const onModalKeyDown = (event: ReactKeyboardEvent) => {
    event.stopPropagation();
    if (!layer.isTopmost()) return;
    if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
      event.preventDefault();
      void requestClose();
      return;
    }
    trapOverlayTab(event, modalRef.current);
  };

  return (
    <div
      className="nx-overlay"
      onClick={(e) => {
        e.stopPropagation();
        void requestClose();
      }}
    >
      <div
        ref={modalRef}
        className="nx-modal flex nx-modal-md max-h-[min(88dvh,100%)] flex-col"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(e) => e.stopPropagation()}
        onKeyDown={onModalKeyDown}
      >
        <div className="nx-modal-header shrink-0">
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">
            {initial ? t("Edit snippet") : t("New snippet")}
          </span>
        </div>
        <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
          <div className="nx-form-row">
            <label className="nx-label" htmlFor="snippet-name">{t("Name")}</label>
            <input
              id="snippet-name"
              ref={nameInputRef}
              className="nx-input"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={t("Check container status")}
            />
          </div>
          {multi ? (
            <div className="nx-form-row">
              <label className="nx-label" htmlFor="snippet-description">{t("Description (optional)")}</label>
              <input
                id="snippet-description"
                className="nx-input"
                value={description}
                onChange={(e) => setDescription(e.target.value)}
              />
            </div>
          ) : initial?.description ? (
            <div className="nx-form-row">
              <span className="nx-label">{t("Description")}</span>
              <div data-testid="snippet-description-readonly" className="text-[12px] text-neutral-400">{initial.description}</div>
            </div>
          ) : null}
          <div className="nx-form-row">
            <div className="flex items-center gap-2">
              <span className="nx-label">{multi ? t("Steps") : t("Content")}</span>
              <div className="nx-spacer" />
              <button type="button" className="nx-btn nx-btn-sm" onClick={multi ? toSingle : toMulti}>
                {multi ? t("Switch to single command") : t("Switch to multi-step")}
              </button>
            </div>
            {!multi ? (
              <textarea
                id="snippet-body"
                className="nx-textarea font-mono text-[11.5px]"
                rows={8}
                value={body}
                onChange={(e) => setBody(e.target.value)}
                placeholder="docker ps --format '{{.Names}}'"
                aria-label={t("Content")}
                aria-describedby={hintId}
              />
            ) : (
              <div className="mt-1.5 flex flex-col gap-2">
                {steps.map((step, index) => (
                  <div key={step.id} className="rounded border border-neutral-800 p-2.5">
                    <div className="mb-2 flex flex-wrap items-center gap-2">
                      <span className="nx-badge">{index + 1}</span>
                      <input
                        className="nx-input min-w-40 flex-1"
                        aria-label={t("Step {value} name", { value: index + 1 })}
                        placeholder={t("Step name (optional)")}
                        value={step.name}
                        onChange={(e) => updateStep(step.id, { name: e.target.value })}
                      />
                      <button type="button" className="nx-icon-btn nx-icon-btn-sm" disabled={index === 0} aria-label={t("Move step {value} up", { value: index + 1 })} title={t("Move up")} onClick={() => moveStep(index, -1)}><IconArrowUp size={12} /></button>
                      <button type="button" className="nx-icon-btn nx-icon-btn-sm" disabled={index === steps.length - 1} aria-label={t("Move step {value} down", { value: index + 1 })} title={t("Move down")} onClick={() => moveStep(index, 1)}><IconArrowDown size={12} /></button>
                      <button type="button" className="nx-icon-btn nx-icon-btn-sm is-danger" aria-label={t("Delete step {value}", { value: index + 1 })} title={t("Delete step")} onClick={() => setSteps((current) => current.filter((candidate) => candidate.id !== step.id))}><IconTrash size={12} /></button>
                    </div>
                    <textarea
                      className="nx-textarea font-mono text-[11.5px]"
                      rows={2}
                      aria-label={t("Step {value} command", { value: index + 1 })}
                      aria-describedby={hintId}
                      value={step.command}
                      onChange={(e) => updateStep(step.id, { command: e.target.value })}
                    />
                    <label className="mt-1.5 flex items-center gap-1.5 text-[11px] text-neutral-400">
                      <input type="checkbox" className="accent-blue-500" aria-label={t("Confirm before running step {value}", { value: index + 1 })} checked={step.confirm === true} onChange={(e) => updateStep(step.id, { confirm: e.target.checked || undefined })} />
                      {t("Confirm before running")}
                    </label>
                    <label className="mt-1 flex items-center gap-1.5 text-[11px] text-neutral-400">
                      <input type="checkbox" className="accent-blue-500" aria-label={t("Enable script interaction directives for step {value}", { value: index + 1 })} checked={step.interactive === true} onChange={(e) => updateStep(step.id, { interactive: e.target.checked || undefined })} />
                      {t("Enable script interaction directives (multi-host runs only; when on, @NEXTERM: lines in this step's output are interpreted and standard input stays open)")}
                    </label>
                    <StepWaitFields step={step} index={index} problem={waitProblems[index] ?? null} onChange={(patch) => updateStep(step.id, patch)} />
                  </div>
                ))}
                <div>
                  <button type="button" className="nx-btn nx-btn-sm" onClick={() => setSteps((current) => [...current, blankStep()])}>
                    <IconPlus size={12} />{t("Add step")}
                  </button>
                </div>
              </div>
            )}
            <div id={hintId} className="nx-hint mt-1.5 leading-relaxed">
              <div>
                {rich(t("Variables are supported and must be filled in when run: {required} required, {withDefault} or {withDefaultAlt} with a default, {multiline} multiline input."), {
                  required: <code>{"{{service}}"}</code>,
                  withDefault: <code>{"{{service=nginx}}"}</code>,
                  withDefaultAlt: <code>{"{{service:nginx}}"}</code>,
                  multiline: <code>{"{{service|multiline}}"}</code>,
                })}
                {multi && <> {t("All steps of a multi-step snippet share the same variables; fill them in once.")}</>}
              </div>
              {multi && (
                <div className="mt-1">
                  {t("When run in the current terminal, a step with a wait condition is sent only after that text appears in the terminal: the first step matches from the current screen, later steps match the output after the previous step was sent (including the terminal's echo of that command); a timeout or cancel stops the run with a notice. Regexes use RE2 syntax in multiline mode and do not support lookaround or backreferences. Multi-host runs wait for each command to finish and do not use wait conditions.")}
                </div>
              )}
              <div className="mt-1">
                {rich(t("Fills in the current host information automatically: {name} name, {host} address, {tags} tags."), {
                  name: <code>{"{{asset.name}}"}</code>,
                  host: <code>{"{{asset.host}}"}</code>,
                  tags: <code>{"{{asset.tags}}"}</code>,
                })}
              </div>
            </div>
          </div>
          {error && (
            <div className="mb-2 flex items-center gap-1.5 text-[12px] text-red-400">
              <IconXCircle size={13} /> {error}
            </div>
          )}
        </div>
        <div className="nx-modal-footer shrink-0">
          <button className="nx-btn nx-btn-ghost" onClick={() => void requestClose()} disabled={saving}>
            {t("Cancel")}
          </button>
          <button
            className="nx-btn nx-btn-primary"
            disabled={saving || !valid}
            onClick={() => void save()}
          >
            {saving ? t("Saving…") : t("Save")}
          </button>
        </div>
      </div>
    </div>
  );
}
