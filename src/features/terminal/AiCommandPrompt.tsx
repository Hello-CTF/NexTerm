import { useEffect, useRef, useState } from "react";
import { aiCommandApi, type AiCommandGenerateRequest } from "../../ipc/aiCommandApi";
import { modelApi, type ModelProfilesView } from "../../ipc/commands";
import { ChooseModel, needsModelChoice } from "../ai/ChooseModel";
import { useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { copyText } from "../../ui/clipboard";
import { insertRisk } from "../explorer/snippetInsert";
import { IconClose, IconLoader, IconSparkles } from "../../ui/icons";
import type { CommandInsertTarget } from "./insertCommand";
import { t } from "../../i18n";
import { isImeEnter } from "../../ui/imeEnter";

export type AiCommandContext = Omit<AiCommandGenerateRequest, "prompt">;

type Phase =
  | { kind: "idle" }
  | { kind: "loading" }
  | { kind: "result"; command: string }
  | { kind: "error"; text: string; unavailable: boolean };

function errorCode(cause: unknown): string {
  return cause && typeof cause === "object" && typeof (cause as { code?: unknown }).code === "string"
    ? (cause as { code: string }).code
    : "";
}

// AiCommandPrompt is the Warp-style "generate a command" popover: the user describes a task in plain words, the
// active AI model proposes one command for this terminal, and inserting it types it at the prompt without Enter.
export function AiCommandPrompt({
  context,
  target,
  onInsert,
  onClose,
}: {
  context: AiCommandContext;
  // The terminal the command would go to; null while it cannot take input.
  target: CommandInsertTarget | null;
  onInsert: (command: string) => Promise<boolean>;
  onClose: () => void;
}) {
  const [prompt, setPrompt] = useState("");
  const [phase, setPhase] = useState<Phase>({ kind: "idle" });
  const [models, setModels] = useState<ModelProfilesView | null>(null);
  const modelRevision = useUi((s) => s.modelProfilesRevision);
  const choose = needsModelChoice(models);
  const noModel = choose || models?.profiles.length === 0;
  const [inserting, setInserting] = useState(false);
  const requestRef = useRef(0);

  useEffect(() => {
    let alive = true;
    Promise.resolve(modelApi.overview()).then(
      (view) => {
        if (alive) setModels(view?.profiles ? view : null);
      },
      () => undefined,
    );
    return () => {
      alive = false;
    };
  }, [modelRevision]);
  useEffect(() => () => {
    // A reply that arrives after the popover closed is dropped.
    requestRef.current += 1;
  }, []);

  const generate = () => {
    const text = prompt.trim();
    if (!text || phase.kind === "loading") return;
    const request = ++requestRef.current;
    setPhase({ kind: "loading" });
    aiCommandApi.generate({ ...context, prompt: text }).then(
      (result) => {
        if (request === requestRef.current) setPhase({ kind: "result", command: result.command });
      },
      (cause: unknown) => {
        if (request !== requestRef.current) return;
        const unavailable = errorCode(cause) === "unsupported";
        setPhase({
          kind: "error",
          unavailable,
          text: unavailable
            ? t("AI is unavailable: add and select a model in the AI sidebar first.")
            : t("Failed to generate command: {value}", { value: describeError(cause) }),
        });
      },
    );
  };

  const insert = async () => {
    if (phase.kind !== "result" || !target || inserting) return;
    setInserting(true);
    try {
      if (await onInsert(phase.command)) onClose();
    } finally {
      setInserting(false);
    }
  };

  // A multi-line or control-character command is never typed into the terminal (it would run), only copied.
  const insertable = phase.kind === "result" && insertRisk(phase.command) === "none";
  const copyResult = () => {
    if (phase.kind !== "result") return;
    const pushToast = useUi.getState().pushToast;
    void copyText(phase.command).then(
      () => pushToast("success", t("Copied to clipboard")),
      (cause: unknown) => pushToast("error", t("Copy failed: {value}", { value: describeError(cause) })),
    );
  };

  const openAiSidebar = () => {
    useUi.getState().setRightOpen(true);
    onClose();
  };

  return (
    <div
      role="dialog"
      aria-label={t("Generate command with AI")}
      data-testid="ai-command-prompt"
      className="absolute inset-x-2 bottom-2 z-20 mx-auto flex max-w-[560px] flex-col gap-1.5 rounded-lg border border-neutral-700/80 bg-neutral-900/95 p-2 shadow-[0_8px_24px_rgba(0,0,0,0.5)]"
      onKeyDown={(e) => {
        if (e.key === "Escape") {
          e.preventDefault();
          e.stopPropagation();
          onClose();
        }
      }}
    >
      <div className="flex items-center gap-1.5">
        <IconSparkles size={13} className="shrink-0 text-blue-300" />
        <input
          autoFocus
          className="nx-input nx-input-sm min-w-0 flex-1"
          aria-label={t("Describe what to do")}
          placeholder={t("Describe the task, e.g. find files over 100 MB modified in the last 7 days")}
          value={prompt}
          disabled={noModel}
          onChange={(e) => {
            setPrompt(e.target.value);
            if (phase.kind !== "loading") setPhase({ kind: "idle" });
          }}
          onKeyDown={(e) => {
            if (e.key !== "Enter" || isImeEnter(e)) return;
            e.preventDefault();
            if (phase.kind !== "result") generate();
            else if (insertable) void insert();
            else copyResult();
          }}
        />
        <button className="nx-icon-btn nx-icon-btn-sm" aria-label={t("Close")} title={t("Close (Esc)")} onClick={onClose}>
          <IconClose size={11} />
        </button>
      </div>

      {choose ? (
        <div className="max-h-60 overflow-y-auto px-0.5"><ChooseModel profiles={models?.profiles ?? []} /></div>
      ) : noModel ? (
        <div className="flex items-center gap-2 px-0.5 text-[11.5px] text-amber-300">
          {t("No model is configured, so AI cannot generate commands yet.")}
          <button className="nx-btn nx-btn-primary nx-btn-xs" onClick={openAiSidebar}>
            {t("Open AI sidebar")}
          </button>
        </div>
      ) : phase.kind === "loading" ? (
        <div role="status" className="flex items-center gap-1.5 px-0.5 text-[11.5px] text-neutral-400">
          <IconLoader size={12} className="animate-spin" />
          {t("Generating command…")}
        </div>
      ) : phase.kind === "error" ? (
        <div role="alert" className="flex items-center gap-2 px-0.5 text-[11.5px] text-red-300">
          <span className="min-w-0 flex-1">{phase.text}</span>
          {phase.unavailable && (
            <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={openAiSidebar}>
              {t("Open AI sidebar")}
            </button>
          )}
        </div>
      ) : phase.kind === "result" ? (
        <div className="flex flex-col gap-1.5">
          <pre
            data-testid="ai-command-result"
            className="max-h-40 overflow-auto rounded-md border border-neutral-800 bg-term px-2 py-1.5 font-mono text-[11.5px] whitespace-pre-wrap text-neutral-100"
          >
            {phase.command}
          </pre>
          {target?.productionEnvironment && (
            <div className="px-0.5 text-[11px] text-amber-300">
              {t("This terminal belongs to the production environment \"{environment}\"; you will be asked again before it is typed.", { environment: target.productionEnvironment })}
            </div>
          )}
          <div className="flex items-center gap-1.5">
            <span className="min-w-0 flex-1 px-0.5 text-[10.5px] text-neutral-500">
              {!insertable
                ? t("The command has several lines or control characters and would run as soon as it is typed, so it can only be copied and pasted by hand.")
                : target
                  ? t("It will not run after it is typed; check it, then press Enter.")
                  : t("The current terminal is disconnected or has ended")}
            </span>
            <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={generate}>
              {t("Regenerate")}
            </button>
            {insertable ? (
              <button className="nx-btn nx-btn-primary nx-btn-xs" disabled={!target || inserting} onClick={() => void insert()}>
                {t("Insert into terminal")}
              </button>
            ) : (
              <button className="nx-btn nx-btn-primary nx-btn-xs" onClick={copyResult}>
                {t("Copy command")}
              </button>
            )}
          </div>
        </div>
      ) : (
        <div className="px-0.5 text-[10.5px] text-neutral-500">
          {t("Press Enter to generate. AI only sees the description, current directory, host name and shell type.")}
        </div>
      )}
    </div>
  );
}
