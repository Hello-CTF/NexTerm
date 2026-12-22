import { useEffect, useState, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import { isAppLocked, subscribeAppLock } from "../../app/appLockState";
import { isMobileShell } from "../../app/shell/shellMode";
import { useUi } from "../../app/store";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { IconClose, IconCopy, IconSparkles } from "../../ui/icons";
import { t } from "../../i18n";
import { VoicePanel } from "./VoicePanel";
import { useVoiceResult, useVoiceState } from "./useVoiceInput";
import { insertIntoField, replaceInField } from "./voiceField";
import { cleanupNoteMessage } from "./voiceMessages";
import { installVoiceShortcut } from "./voiceRouter";
import { voiceText, type VoiceState } from "./voiceSession";
import { floatingVoices, mountFloatingVoices, subscribeVoiceTargets, terminalVoiceTarget, type FloatingVoice } from "./voiceTargets";

function unlocked(): Promise<void> {
  if (!isAppLocked()) return Promise.resolve();
  return new Promise((resolve) => {
    const stop = subscribeAppLock(() => {
      if (isAppLocked()) return;
      stop();
      resolve();
    });
  });
}

function activeTabId(state: ReturnType<typeof useUi.getState>): string | null {
  const workspace = state.workspaces.find((item) => item.id === state.activeWorkspaceId);
  return (workspace?.panes.find((pane) => pane.id === workspace.activePaneId) ?? workspace?.panes[0])?.activeTabId ?? null;
}

type Outcome = { kind: "inserted" } | { kind: "copied" } | { kind: "copy-failed"; error: string };

/** The app's one voice shortcut listener and the floating panels of recordings that have no target of their own. */
export function VoiceHost({ onOpenAi }: { onOpenAi: () => void }) {
  const voices = useSyncExternalStore(subscribeVoiceTargets, floatingVoices);
  useEffect(() => {
    const unmount = mountFloatingVoices();
    const uninstall = installVoiceShortcut();
    return () => {
      uninstall();
      unmount();
    };
  }, []);
  if (voices.length === 0) return null;
  // On the body, outside the app root, which a modal dialog makes inert as a whole.
  return createPortal(
    <div className="nx-voice-host" data-overlay-exempt="" data-testid="voice-host">
      {voices.map((voice) => (
        <FloatingVoicePanel key={voice.id} voice={voice} onOpenAi={onOpenAi} />
      ))}
    </div>,
    document.body,
  );
}

function FloatingVoicePanel({ voice, onOpenAi }: { voice: FloatingVoice; onOpenAi: () => void }) {
  const { controller } = voice;
  const state = useVoiceState(controller);
  const [field, setField] = useState(voice.field);
  // The place the user was dictating into no longer took the text.
  const [missed, setMissed] = useState(voice.orphaned);
  const [outcome, setOutcome] = useState<Outcome | null>(null);
  const [terminalError, setTerminalError] = useState<string | null>(null);
  const tabId = useUi(activeTabId);
  const terminal = useSyncExternalStore(subscribeVoiceTargets, () => terminalVoiceTarget(tabId));

  const copy = async (text: string) => {
    // Until the clipboard has it: a new recording must not replace this panel while a permission prompt is open.
    voice.unsaved = true;
    // Nothing leaves for the clipboard while the app is locked.
    await unlocked();
    if (controller.state.phase !== "done") return;
    try {
      await copyText(text);
      voice.unsaved = false;
      setOutcome({ kind: "copied" });
      useUi.getState().pushToast("success", t("Voice text copied to the clipboard"));
    } catch (cause) {
      setOutcome({ kind: "copy-failed", error: describeError(cause) });
    }
  };

  const deliver = async (finished: VoiceState) => {
    const text = voiceText(finished);
    if (field) {
      const tidied = outcome?.kind === "inserted";
      // Cleanup on request failed: the original stays in the field and the panel says why.
      if (tidied && finished.cleaned === null) return;
      if (tidied ? await replaceInField(field, finished.raw, text) : await insertIntoField(field, text)) {
        if (!tidied && finished.cleaned === null && !finished.cleanupNote && controller.lastSettings?.cleanup === "ask") {
          setOutcome({ kind: "inserted" });
          return;
        }
        if (finished.cleanupNote) useUi.getState().pushToast("warning", cleanupNoteMessage(finished.cleanupNote));
        controller.reset();
        return;
      }
      setField(null);
      if (!tidied) setMissed(true);
    }
    await copy(text);
  };
  useVoiceResult(state, (finished) => void deliver(finished), true);

  const text = voiceText(state);
  const choose = (version: "raw" | "cleaned") => {
    controller.show(version);
    void copy(voiceText(controller.state));
  };
  const typeIntoTerminal = async () => {
    if (!terminal) return;
    const result = await terminal.type(text, state.style);
    if (result.ok) controller.reset();
    else setTerminalError(result.message);
  };
  const sendToAi = () => {
    // Only fills in the composer; the user reviews and sends it.
    useUi.getState().queueAiPrompt(text);
    onOpenAi();
    controller.reset();
  };
  const keepFocus = { onPointerDown: (event: { preventDefault: () => void }) => event.preventDefault() };

  // Shown before the clipboard answers too: a browser may ask for permission first.
  const done = (outcome || !field) && (
    <span className="flex min-w-0 flex-1 flex-col gap-1">
      <span className="nx-voice-review-text">{text}</span>
      {missed && <span className="text-amber-300">{t("The input you were dictating into is gone or can no longer be edited, so the text was not inserted there.")}</span>}
      {outcome?.kind === "inserted" && <span className="text-[var(--nx-fg-tertiary)]">{t("Put the voice text into the input box")}</span>}
      {outcome?.kind === "copied" && <span className="text-[var(--nx-fg-tertiary)]">{t("Copied to the clipboard")}</span>}
      {outcome?.kind === "copy-failed" && (
        <span className="text-red-300" role="alert">
          {t("Could not copy to the clipboard: {value}. The text stays here until you close this panel.", { value: outcome.error })}
        </span>
      )}
      {terminalError && <span className="text-amber-300">{terminalError}</span>}
      {state.cleanupNote && <span className="text-amber-300">{cleanupNoteMessage(state.cleanupNote)}</span>}
      <span className="flex flex-wrap items-center gap-1">
        {state.cleaned !== null && (
          <span className="nx-voice-choice" role="group" aria-label={t("Voice text version")}>
            <button type="button" aria-pressed={state.showing === "cleaned"} title={t("Copy the cleaned-up text")} {...keepFocus} onClick={() => choose("cleaned")}>
              {t("Cleaned up")}
            </button>
            <button type="button" aria-pressed={state.showing === "raw"} title={t("Copy the original text")} {...keepFocus} onClick={() => choose("raw")}>
              {t("Original")}
            </button>
          </span>
        )}
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" {...keepFocus} onClick={() => void copy(text)}>
          <IconCopy size={11} />
          {t("Copy")}
        </button>
        {state.cleaned === null && !state.cleanupNote && (
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-xs"
            title={t("Use AI to remove filler words and repetitions, add punctuation, and keep the meaning")}
            {...keepFocus}
            onClick={() => void controller.cleanupNow()}
          >
            <IconSparkles size={11} />
            {t("AI cleanup")}
          </button>
        )}
        {outcome?.kind !== "inserted" && (
          <>
            {terminal && (
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" {...keepFocus} onClick={() => void typeIntoTerminal()}>
                {t("Insert into the current terminal")}
              </button>
            )}
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" title={t("Put the text into the AI input box without sending it")} {...keepFocus} onClick={sendToAi}>
              {t("Send to AI")}
            </button>
          </>
        )}
        <button type="button" className="nx-icon-btn nx-icon-btn-sm ml-auto" aria-label={t("Close")} {...keepFocus} onClick={() => controller.reset()}>
          <IconClose size={11} />
        </button>
      </span>
    </span>
  );

  return <VoicePanel controller={controller} state={state} mobile={isMobileShell()} done={done || undefined} />;
}
