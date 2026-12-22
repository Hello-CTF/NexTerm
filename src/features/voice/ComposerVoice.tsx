import { useEffect, useRef, type Dispatch, type ReactNode, type RefObject, type SetStateAction } from "react";
import { IconClose, IconSparkles } from "../../ui/icons";
import { t } from "../../i18n";
import { VoiceButton } from "./VoiceButton";
import { VoicePanel } from "./VoicePanel";
import { useVoiceInput, useVoiceResult } from "./useVoiceInput";
import { voiceText, type VoiceState } from "./voiceSession";
import { cleanupNoteMessage } from "./voiceMessages";
import { mayTakeFocus } from "./voiceField";
import { useVoiceShortcutLabel } from "./voiceShortcut";
import { registerVoiceTarget } from "./voiceTargets";
import { insertAtCaret, replaceInserted } from "./voiceText";

/** The last few turns of a conversation as context: who spoke and what, newest last, each turn shortened. */
export function conversationVoiceContext(items: readonly { role: string; text?: string }[], turns = 6, perTurn = 600): string {
  const picked: string[] = [];
  for (let i = items.length - 1; i >= 0 && picked.length < turns; i -= 1) {
    const item = items[i];
    if ((item.role !== "user" && item.role !== "assistant") || !item.text?.trim()) continue;
    const text = item.text.trim();
    const clipped = text.length > perTurn ? `${text.slice(0, perTurn)}…` : text;
    picked.push(clipped.split("\n").map((line) => `${item.role === "user" ? "User" : "Assistant"}: ${line}`).join("\n"));
  }
  return picked.reverse().join("\n");
}

/**
 * Voice input for the AI chat composer. A finished transcript goes straight into the message field, where it is
 * read and edited before sending; the raw and tidied versions switch in place.
 */
export function useComposerVoice({
  inputRef,
  setInput,
  touch,
  mobile,
  context,
}: {
  inputRef: RefObject<HTMLTextAreaElement | null>;
  setInput: Dispatch<SetStateAction<string>>;
  touch: boolean;
  mobile: boolean;
  /** Recent conversation, read only when the settings turn context on. */
  context?: () => string;
}): { button: ReactNode; panel: ReactNode } {
  const { controller, state, handOff } = useVoiceInput("chat", { outlivesOwner: true });
  const shortcut = useVoiceShortcutLabel();
  const contextRef = useRef(context);
  contextRef.current = context;
  controller.contextSource = () => contextRef.current?.() ?? "";
  // The text this recording put into the field, so switching versions replaces it.
  const inserted = useRef<string | null>(null);
  const replaceNext = useRef(false);

  useEffect(() => {
    return registerVoiceTarget({ controller, owns: (element) => element === inputRef.current });
  }, [controller, inputRef]);

  useEffect(() => {
    if (state.phase === "starting") {
      inserted.current = null;
      replaceNext.current = false;
    }
  }, [state.phase]);

  const put = (text: string) => {
    const element = inputRef.current;
    const previous = inserted.current;
    inserted.current = text;
    if (previous !== null) {
      setInput((value) => replaceInserted(value, previous, text) ?? value);
      return;
    }
    let caret = -1;
    setInput((value) => {
      const result = insertAtCaret(value, element?.selectionStart ?? value.length, text);
      caret = result.caret;
      return result.value;
    });
    if (element && !touch && mayTakeFocus(element)) {
      // Keep typing where the transcript ends; a touch screen keeps the soft keyboard closed.
      requestAnimationFrame(() => {
        element.focus();
        if (caret >= 0) element.setSelectionRange(caret, caret);
      });
    }
  };

  useVoiceResult(state, (finished: VoiceState) => {
    if (!inputRef.current?.isConnected && handOff()) return;
    if (!replaceNext.current) inserted.current = null;
    replaceNext.current = false;
    put(voiceText(finished));
  });

  const choose = (version: "raw" | "cleaned") => {
    const text = version === "cleaned" ? state.cleaned : state.raw;
    if (text === null || version === state.showing) return;
    put(text);
    controller.show(version);
  };

  const done = (
    <>
      <span className="min-w-0 flex-1 text-[var(--nx-fg-tertiary)]">
        {state.cleaned !== null
          ? t("Put the AI-cleaned voice text into the input box")
          : t("Put the voice text into the input box")}
        {state.cleanupNote && <span className="block text-amber-300">{cleanupNoteMessage(state.cleanupNote)}</span>}
      </span>
      {state.cleaned !== null ? (
        <span className="nx-voice-choice" role="group" aria-label={t("Voice text version")}>
          <button type="button" aria-pressed={state.showing === "cleaned"} onClick={() => choose("cleaned")}>
            {t("Cleaned up")}
          </button>
          <button type="button" aria-pressed={state.showing === "raw"} onClick={() => choose("raw")}>
            {t("Original")}
          </button>
        </span>
      ) : (
        !state.cleanupNote && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
            title={t("Use AI to remove filler words and repetitions, add punctuation, and keep the meaning")}
            onClick={() => {
              replaceNext.current = true;
              void controller.cleanupNow();
            }}
          >
            <IconSparkles size={11} />
            {t("AI cleanup")}
          </button>
        )
      )}
      <button type="button" className="nx-icon-btn nx-icon-btn-sm shrink-0" aria-label={t("Close")} onClick={() => controller.reset()}>
        <IconClose size={11} />
      </button>
    </>
  );

  return {
    button: <VoiceButton controller={controller} state={state} shortcut={touch ? undefined : shortcut} />,
    panel: <VoicePanel controller={controller} state={state} mobile={mobile} done={done} className="mb-1.5" />,
  };
}
