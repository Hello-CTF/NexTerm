import { useEffect, useRef, useState, type ReactNode, type RefObject } from "react";
import { useUi } from "../../app/store";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { IconClose, IconCopy, IconSparkles } from "../../ui/icons";
import { t } from "../../i18n";
import type { TerminalHandle } from "../terminal/XtermView";
import { confirmMultilinePaste } from "../terminal/terminalPaste";
import { VoiceButton } from "./VoiceButton";
import { VoicePanel } from "./VoicePanel";
import { useVoiceInput, useVoiceResult } from "./useVoiceInput";
import { voiceText, type VoiceState } from "./voiceSession";
import { cleanupNoteMessage, terminalBlockMessage } from "./voiceMessages";
import { planTerminalInsert, terminalVoiceBlock, type TerminalVoiceBlock } from "./terminalInsert";
import type { VoiceStyle } from "./voiceApi";
import { mayTakeFocus } from "./voiceField";
import { useVoiceShortcutLabel } from "./voiceShortcut";
import { registerVoiceTarget } from "./voiceTargets";

function coarsePointer(): boolean {
  return typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia("(pointer: coarse)").matches;
}

/** Rows of terminal output read for context; the backend keeps the last 20 lines with words. */
const TERMINAL_CONTEXT_ROWS = 60;

export interface TerminalVoiceOptions {
  /** The terminal pane; the shortcut acts while focus is in its xterm. */
  paneRef: RefObject<HTMLElement | null>;
  handleRef: RefObject<TerminalHandle | null>;
  /** Kernel tab id; empty while the terminal is not attached. */
  kernelTabId: string;
  /** Workspace tab id, for the multi-line paste prompt. */
  storeTabId: string;
  /** Whether typing here is broadcast to other terminals right now. */
  broadcastActive: () => boolean;
  /** Whether the terminal takes no input now (ended, detached, its session disconnected). */
  inputClosed?: () => boolean;
  /** Whether the pane is on screen; shown when absent. */
  visible?: () => boolean;
}

type TypeOutcome =
  | { kind: "typed" | "empty" | "declined" }
  | { kind: "blocked"; block: TerminalVoiceBlock }
  | { kind: "failed"; error: string };

/**
 * Voice input for a terminal, for talking to coding agents (Claude Code, Codex, Gemini CLI, aider) or the shell. The
 * transcript is shown in an overlay while it forms and is typed only once final, through the pane's paste path:
 * bracketed when the program enabled it, never followed by Enter unless the user turned that on, and never into a
 * terminal the user could not type into right now.
 */
export function useTerminalVoice(options: TerminalVoiceOptions): {
  button: ReactNode;
  overlay: ReactNode;
  start: () => void;
} {
  const { controller, state, handOff } = useVoiceInput("terminal", { outlivesOwner: true });
  const shortcut = useVoiceShortcutLabel();
  // A touch screen: the soft keyboard stays closed after inserting, and errors point to keyboard dictation. Read
  // directly rather than through app/platform so the pane does not depend on more of the platform module.
  const [touch] = useState(coarsePointer);
  const mobile = touch;
  const optionsRef = useRef(options);
  optionsRef.current = options;
  // Recent output of this terminal, read only when the settings turn context on.
  controller.contextSource = () => optionsRef.current.handleRef.current?.recentLines?.(TERMINAL_CONTEXT_ROWS).join("\n") ?? "";
  // Set when the result was not typed: it waits for review, or typing was refused.
  const [review, setReview] = useState<{ blocked: TerminalVoiceBlock | null; error: string | null } | null>(null);
  const reviewOpen = useRef(false);
  reviewOpen.current = review !== null;

  useEffect(() => {
    // Cleaning on request keeps the review open for its result.
    if (state.phase !== "done" && state.phase !== "cleaning") setReview(null);
  }, [state.phase]);

  // The one way text reaches this terminal, whoever asks: every check runs right before typing.
  const typeText = async (transcript: string, style: VoiceStyle, enterAfter: boolean): Promise<TypeOutcome> => {
    const current = optionsRef.current;
    const handle = current.handleRef.current;
    const takeover = useUi.getState().takeover;
    const block = terminalVoiceBlock({
      attached: !!handle && current.kernelTabId !== "" && !(current.inputClosed?.() ?? false),
      copyMode: handle?.copyModeActive?.() ?? false,
      broadcast: current.broadcastActive(),
      takeover: !!takeover && takeover.tabId === current.kernelTabId && !takeover.paused,
    });
    if (block || !handle) return { kind: "blocked", block: block ?? "detached" };
    const bracketedPaste = handle.bracketedPasteMode();
    const plan = planTerminalInsert(transcript, { bracketedPaste, enterAfter, style });
    if (!plan) return { kind: "empty" };
    if (!(await confirmMultilinePaste(plan.text, current.storeTabId, bracketedPaste))) return { kind: "declined" };
    try {
      handle.paste(plan.text, plan.submit);
    } catch (cause) {
      return { kind: "failed", error: describeError(cause) };
    }
    return { kind: "typed" };
  };
  const typeTextRef = useRef(typeText);
  typeTextRef.current = typeText;

  useEffect(() => {
    return registerVoiceTarget({
      controller,
      owns: (element) => element.closest(".xterm") !== null && (optionsRef.current.paneRef.current?.contains(element) ?? false),
      terminal: {
        tabId: () => optionsRef.current.storeTabId,
        type: async (text, style) => {
          const outcome = await typeTextRef.current(text, style, false);
          if (outcome.kind === "blocked") return { ok: false, message: terminalBlockMessage(outcome.block) };
          if (outcome.kind === "failed") return { ok: false, message: t("Failed to insert into terminal: {value}", { value: outcome.error }) };
          if (outcome.kind === "declined") return { ok: false, message: null };
          optionsRef.current.handleRef.current?.focus();
          return { ok: true };
        },
      },
    });
  }, [controller]);

  const insert = async (finished: VoiceState, requested: boolean): Promise<void> => {
    const outcome = await typeText(voiceText(finished), finished.style, controller.lastSettings?.terminalEnter === true);
    if (outcome.kind === "blocked") {
      // A terminal that is closed or off screen cannot show the text: the floating panel does.
      const unseen = outcome.block === "detached" || !(optionsRef.current.visible?.() ?? true);
      if (!requested && unseen && handOff()) return;
      setReview({ blocked: outcome.block, error: null });
      return;
    }
    if (outcome.kind === "declined" || outcome.kind === "failed") {
      setReview({ blocked: null, error: outcome.kind === "failed" ? outcome.error : null });
      return;
    }
    controller.reset();
    const current = optionsRef.current;
    if (outcome.kind === "typed" && !touch && (requested || mayTakeFocus(current.paneRef.current))) current.handleRef.current?.focus();
  };

  useVoiceResult(state, (finished) => {
    const settings = controller.lastSettings;
    // A generated command, a transcript that may still be tidied on request, and the tidied result of such a request
    // wait for the user.
    const needsReview =
      reviewOpen.current ||
      finished.style === "command" ||
      (settings?.cleanup === "ask" && finished.cleaned === null && !finished.cleanupNote);
    if (needsReview) {
      setReview({ blocked: null, error: null });
      return;
    }
    void insert(finished, false);
  });

  const text = voiceText(state);
  const copy = () => {
    void copyText(text).catch((cause: unknown) => {
      useUi.getState().pushToast("error", t("Copy failed: {value}", { value: describeError(cause) }));
    });
  };
  const done = review && (
    <span className="flex min-w-0 flex-1 flex-col gap-1">
      <span className="nx-voice-review-text">{text}</span>
      {review.blocked && <span className="text-amber-300">{terminalBlockMessage(review.blocked)}</span>}
      {review.error && <span className="text-red-300">{t("Failed to insert into terminal: {value}", { value: review.error })}</span>}
      {state.cleanupNote && <span className="text-amber-300">{cleanupNoteMessage(state.cleanupNote)}</span>}
      {state.style === "command" && state.cleaned !== null && (
        <span className="text-[var(--nx-fg-tertiary)]">{t("A command generated by AI from your speech is not run automatically after insertion. Check it before pressing Enter.")}</span>
      )}
      <span className="flex flex-wrap items-center gap-1">
        {state.cleaned !== null && (
          <span className="nx-voice-choice" role="group" aria-label={t("Voice text version")}>
            <button type="button" aria-pressed={state.showing === "cleaned"} onClick={() => controller.show("cleaned")}>
              {state.style === "command" ? t("Commands") : t("Cleaned up")}
            </button>
            <button type="button" aria-pressed={state.showing === "raw"} onClick={() => controller.show("raw")}>
              {t("Original")}
            </button>
          </span>
        )}
        <button
          type="button"
          className="nx-btn nx-btn-primary nx-btn-xs"
          onPointerDown={(event) => event.preventDefault()}
          onClick={() => void insert(state, true)}
        >
          {review.blocked ? t("Retry insert") : t("Insert into terminal")}
        </button>
        {state.cleaned === null && !state.cleanupNote && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-xs"
            title={
              state.style === "command"
                ? t("Use AI to turn this into a command (it is not run)")
                : t("Use AI to remove filler words and repetitions, add punctuation, and keep paths, commands and identifiers as they are")
            }
            onPointerDown={(event) => event.preventDefault()}
            onClick={() => void controller.cleanupNow()}
          >
            <IconSparkles size={11} />
            {state.style === "command" ? t("Generate command") : t("AI cleanup")}
          </button>
        )}
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" onPointerDown={(event) => event.preventDefault()} onClick={copy}>
          <IconCopy size={11} />
          {t("Copy")}
        </button>
        <button
          type="button"
          className="nx-icon-btn nx-icon-btn-sm ml-auto"
          aria-label={t("Close")}
          onPointerDown={(event) => event.preventDefault()}
          onClick={() => controller.reset()}
        >
          <IconClose size={11} />
        </button>
      </span>
    </span>
  );

  const overlay =
    state.phase === "idle" || (state.phase === "done" && !review) ? null : (
      <div className="nx-voice-terminal-overlay">
        <VoicePanel controller={controller} state={state} mobile={mobile} done={done || undefined} />
      </div>
    );

  return {
    button: (
      <VoiceButton
        controller={controller}
        state={state}
        className="nx-terminal-key nx-terminal-keyboard"
        shortcut={touch ? undefined : shortcut}
        size={15}
      />
    ),
    overlay,
    start: () => void controller.start(),
  };
}
