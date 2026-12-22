import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
  type MutableRefObject,
  type ReactNode,
  type RefObject,
} from "react";
import { createPortal, flushSync } from "react-dom";
import {
  TERMINAL_KEY_CATALOG,
  formatKeySequence,
  resetTerminalKeyConfig,
  resolveTerminalKeys,
  saveTerminalKeyConfig,
  terminalKeySequence,
  useTerminalKeyConfig,
  type TerminalKeySpec,
} from "./terminalKeys";
import { IconArrowDown, IconArrowUp, IconClose, IconEdit, IconKeyboard, IconKeyboardHide, IconSettings } from "../../ui/icons";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { isImeEnter } from "../../ui/imeEnter";
import { dismissSoftKeyboard, isSoftKeyboardOpen } from "../../ui/softKeyboard";
import { describeError } from "../../ui/errorText";
import { useUi } from "../../app/store";
import {
  clearStickyModifiers,
  getStickyModifiers,
  releaseStickyModifiers,
  tapStickyModifier,
  useLockedStickyModifiers,
  useStickyModifiers,
} from "./terminalInput/stickyModifiers";
import type { KeyModifiers } from "./terminalInput/keyEncoding";
import { useKeyAutoRepeat } from "./useKeyAutoRepeat";
import { setTerminalInputMode, useTerminalInputMode } from "./terminalInputMode";
import { confirmQuickCommand, useQuickCommands, type QuickCommand } from "./quickCommands";
import { QuickCommandsEditor } from "./QuickCommandsEditor";
import { t } from "../../i18n";

export interface TerminalKeysBarProps {
  onSend: (data: string) => void;
  onFocus: () => void;
  /**
   * Sends a line from buffered input or a quick command's text, followed by Enter when submit is set. The terminal
   * sends it as a paste (bracketed when enabled); without this prop the text and Enter are sent as plain bytes.
   */
  onSendText?: (text: string, submit: boolean) => void;
  /** Receives the buffered input field so a tap on the terminal can focus it. */
  composerRef?: MutableRefObject<HTMLInputElement | null>;
  broadcastCount?: number;
  /** The voice input button, shown with the keyboard controls. */
  voiceButton?: ReactNode;
}

type ConfigFocusRequest = { id: string; control: "toggle" | "up" | "down" };

// Bar buttons must not take focus from the terminal or the buffered input, or the soft keyboard closes.
const keepFocus = (event: { preventDefault: () => void }) => event.preventDefault();

// How long a send waits for a forced composition commit to report compositionend before sending the field as it is.
const COMPOSITION_COMMIT_FALLBACK_MS = 300;

// Keys that a held press repeats, like a hardware keyboard: cursor movement and paging.
const REPEATABLE_KEY_IDS = new Set(["up", "down", "left", "right", "pageup", "pagedown"]);

function BarDialog({
  label,
  onClose,
  skipReturnFocus = false,
  initialFocus,
  footer,
  children,
}: {
  label: string;
  onClose: () => void;
  /** Set when the caller moves focus itself on close, so the dialog does not return it to the bar button. */
  skipReturnFocus?: boolean;
  initialFocus?: RefObject<HTMLElement | null>;
  footer?: ReactNode;
  children: ReactNode;
}) {
  const modalRef = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(true, modalRef, {
    initialFocus: initialFocus ? () => initialFocus.current : undefined,
  });

  useLayoutEffect(() => {
    if (skipReturnFocus) layer.setReturnFocus(null);
  }, [layer, skipReturnFocus]);

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.repeat || isImeKeyEvent(event) || !layer.isTopmost()) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      onClose();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [layer, onClose]);

  const onModalKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    event.stopPropagation();
    if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
      event.preventDefault();
      onClose();
      return;
    }
    if (layer.isTopmost()) trapOverlayTab(event, modalRef.current);
  };

  return createPortal(
    <div className="nx-overlay" onClick={onClose}>
      <div
        ref={modalRef}
        className="nx-modal nx-modal-sm"
        role="dialog"
        aria-modal="true"
        aria-label={label}
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={onModalKeyDown}
      >
        <div className="nx-modal-header">
          <span className="truncate">{label}</span>
          <div className="nx-spacer" />
          <button type="button" className="nx-icon-btn nx-icon-btn-sm" aria-label={t("Close {label}", { label })} onClick={onClose}>
            <IconClose size={12} />
          </button>
        </div>
        <div className="nx-modal-body">{children}</div>
        {footer && <div className="nx-modal-footer">{footer}</div>}
      </div>
    </div>,
    document.body,
  );
}

export function TerminalKeysBar({ onSend, onFocus, onSendText, composerRef, broadcastCount, voiceButton }: TerminalKeysBarProps) {
  // Ctrl/Alt latch for the next key: a key on this bar or a character typed on the system keyboard.
  const { ctrl: ctrlActive, alt: altActive } = useStickyModifiers();
  const { ctrl: ctrlLocked, alt: altLocked } = useLockedStickyModifiers();
  const autoRepeat = useKeyAutoRepeat();
  const heldModifiers = useRef<KeyModifiers>({ ctrl: false, alt: false });
  // Whether the soft keyboard was open when a bar dialog opened; the bar button takes focus then, closing it.
  const [keyboardOpenAtDialog, setKeyboardOpenAtDialog] = useState(false);
  const pushToast = useUi((s) => s.pushToast);
  const inputMode = useTerminalInputMode();
  const buffered = inputMode === "buffered";
  const quickCommands = useQuickCommands();
  const enabledIds = useTerminalKeyConfig();
  const [configOpen, setConfigOpen] = useState(false);
  const [quickOpen, setQuickOpen] = useState<"send" | "manage" | null>(null);
  const [draft, setDraft] = useState("");
  const [focusRequest, setFocusRequest] = useState<ConfigFocusRequest | null>(null);
  const configBodyRef = useRef<HTMLDivElement>(null);
  const doneButtonRef = useRef<HTMLButtonElement>(null);
  const composer = useRef<HTMLInputElement | null>(null);
  // An input method composition in the buffered field, and a send that waits for it to finish.
  const composing = useRef(false);
  const pendingSubmit = useRef<{ submit: boolean; timer: ReturnType<typeof setTimeout> } | null>(null);

  const keys = resolveTerminalKeys(enabledIds);
  const enabledSet = new Set(enabledIds);
  const disabledKeys = TERMINAL_KEY_CATALOG.filter((key) => !enabledSet.has(key.id));

  // Bar actions other than keys drop a one-shot latch; a locked modifier stays until its key is tapped again.
  const clearModifiers = releaseStickyModifiers;

  const sendText = (text: string, submit: boolean) => {
    if (onSendText) onSendText(text, submit);
    else onSend(`${text}${submit ? "\r" : ""}`);
  };

  const sendKey = (key: TerminalKeySpec) => {
    const modifiers = getStickyModifiers();
    releaseStickyModifiers();
    onSend(terminalKeySequence(key, modifiers));
  };

  // A held key keeps the modifiers latched at its first send for every repeat.
  const repeatKey = (key: TerminalKeySpec) => (first: boolean) => {
    if (first) {
      heldModifiers.current = getStickyModifiers();
      releaseStickyModifiers();
    }
    onSend(terminalKeySequence(key, heldModifiers.current));
  };

  // A latch left behind by an unmounted bar must not alter later typing.
  useEffect(() => clearStickyModifiers, []);

  const saveLayout = (next: string[]) => {
    saveTerminalKeyConfig(next).catch((error: unknown) => {
      pushToast("error", t("Key layout sync failed: {value}", { value: describeError(error) }));
    });
  };

  const toggleKey = (id: string) => {
    setFocusRequest({ id, control: "toggle" });
    saveLayout(enabledIds.includes(id) ? enabledIds.filter((x) => x !== id) : [...enabledIds, id]);
  };

  const moveKey = (id: string, delta: -1 | 1) => {
    setFocusRequest({ id, control: delta === -1 ? "up" : "down" });
    const index = enabledIds.indexOf(id);
    const target = index + delta;
    if (index < 0 || target < 0 || target >= enabledIds.length) return;
    const next = [...enabledIds];
    [next[index], next[target]] = [next[target], next[index]];
    saveLayout(next);
  };

  const resetKeys = () => {
    resetTerminalKeyConfig().catch((error: unknown) => {
      pushToast("error", t("Key layout sync failed: {value}", { value: describeError(error) }));
    });
  };

  useEffect(() => {
    if (!focusRequest || !configOpen) return;
    const row = configBodyRef.current?.querySelector<HTMLElement>(`[data-key-row="${focusRequest.id}"]`);
    if (!row) {
      setFocusRequest(null);
      return;
    }
    let target: HTMLElement | null = null;
    if (focusRequest.control === "toggle") {
      target = row.querySelector<HTMLElement>("input[type=checkbox]");
    } else {
      const move = row.querySelectorAll<HTMLButtonElement>("button")[
        focusRequest.control === "up" ? 0 : 1
      ];
      target =
        move && !move.disabled
          ? move
          : row.querySelector<HTMLElement>("input[type=checkbox]");
    }
    target?.focus({ preventScroll: true });
    setFocusRequest(null);
  }, [focusRequest, configOpen, enabledIds]);

  // Focus moves synchronously inside the tap, which is what lets iOS and Android open the soft keyboard.
  const focusComposer = () => composer.current?.focus({ preventScroll: true });

  const restoreInput = () => {
    if (buffered) focusComposer();
    else onFocus();
  };

  const rememberKeyboard = () => setKeyboardOpenAtDialog(isSoftKeyboardOpen());

  // With the soft keyboard open before the dialog, closing it focuses the terminal input again inside the closing
  // tap, so the keyboard comes back; the dialog must be gone first, or its focus trap pulls focus back.
  const closeBarDialog = (close: () => void) => {
    if (!keyboardOpenAtDialog) {
      close();
      return;
    }
    flushSync(close);
    restoreInput();
  };
  const closeConfig = () => closeBarDialog(() => setConfigOpen(false));

  const toggleInputMode = () => {
    clearModifiers();
    if (buffered) {
      setTerminalInputMode("direct");
      onFocus();
      return;
    }
    flushSync(() => setTerminalInputMode("buffered"));
    focusComposer();
  };

  const sendLine = (text: string, submit: boolean) => {
    if (!text && !submit) return;
    setDraft("");
    sendText(text, submit);
  };

  // Sends the field's text once a forced composition end has landed, or when the fallback timer runs out.
  const flushPendingSubmit = () => {
    const pending = pendingSubmit.current;
    if (!pending) return;
    pendingSubmit.current = null;
    clearTimeout(pending.timer);
    composing.current = false;
    sendLine(composer.current?.value ?? "", pending.submit);
  };

  // A field removed mid-composition (switching back to direct input) leaves no composition behind.
  useEffect(() => {
    if (!buffered) composing.current = false;
  }, [buffered]);

  useEffect(
    () => () => {
      if (pendingSubmit.current) clearTimeout(pendingSubmit.current.timer);
      pendingSubmit.current = null;
    },
    [],
  );

  const submitLine = (submit: boolean) => {
    const input = composer.current;
    if (input && composing.current) {
      // A send button pressed mid-composition: the field holds marked text the input method has not finished. Moving
      // focus away ends the composition; focusing again inside the same tap keeps the soft keyboard open. The send
      // waits for compositionend so it carries the final text and the field is not cleared under the input method.
      if (pendingSubmit.current) clearTimeout(pendingSubmit.current.timer);
      pendingSubmit.current = { submit, timer: setTimeout(flushPendingSubmit, COMPOSITION_COMMIT_FALLBACK_MS) };
      input.blur();
      input.focus({ preventScroll: true });
      return;
    }
    sendLine(input?.value ?? draft, submit);
  };

  const runQuickCommand = async (command: QuickCommand) => {
    closeBarDialog(() => setQuickOpen(null));
    if (!(await confirmQuickCommand(command))) return;
    sendText(command.text, command.appendEnter);
  };

  const renderConfigRow = (key: TerminalKeySpec, index: number | null) => (
    <div
      key={key.id}
      data-key-row={key.id}
      className="flex items-center gap-2 rounded-md border border-neutral-800/60 bg-neutral-900/50 px-2 py-1.5"
    >
      {index !== null && (
        <span className="flex shrink-0 items-center gap-0.5">
          <button
            type="button"
            className="nx-icon-btn nx-icon-btn-sm"
            aria-label={t("Move {title} up", { title: key.title })}
            disabled={index === 0}
            onClick={() => moveKey(key.id, -1)}
          >
            <IconArrowUp size={11} />
          </button>
          <button
            type="button"
            className="nx-icon-btn nx-icon-btn-sm"
            aria-label={t("Move {title} down", { title: key.title })}
            disabled={index === enabledIds.length - 1}
            onClick={() => moveKey(key.id, 1)}
          >
            <IconArrowDown size={11} />
          </button>
        </span>
      )}
      <span className="min-w-0 flex-1 truncate text-[12px] text-neutral-200">{key.title}</span>
      <span className="shrink-0 font-mono text-[10.5px] text-neutral-500">
        {formatKeySequence(key.data)}
      </span>
      <input
        type="checkbox"
        className="h-4 w-4 shrink-0"
        aria-label={t("Show \"{title}\" in the key bar", { title: key.title })}
        checked={enabledSet.has(key.id)}
        onChange={() => toggleKey(key.id)}
      />
    </div>
  );

  const configDialog = configOpen ? (
    <BarDialog
      label={t("Terminal key settings")}
      onClose={closeConfig}
      skipReturnFocus={keyboardOpenAtDialog}
      initialFocus={doneButtonRef}
      footer={
        <>
          <button
            type="button"
            className="nx-btn nx-btn-ghost"
            onClick={resetKeys}
          >
            {t("Restore defaults")}
          </button>
          <button
            ref={doneButtonRef}
            type="button"
            className="nx-btn nx-btn-primary"
            onClick={closeConfig}
          >
            {t("Done")}
          </button>
        </>
      }
    >
      <div ref={configBodyRef}>
        <p className="nx-hint mb-3">
          {t("Check the keys to show; use the arrows to reorder them. Synced with your account after sign-in.")}
        </p>
        <div role="group" aria-label={t("Key enabled")} className="mb-1 text-[11px] text-neutral-400">
          {t("Enabled")}
        </div>
        <div className="mb-3 flex max-h-[180px] flex-col gap-1 overflow-y-auto">
          {keys.map((key, index) => renderConfigRow(key, index))}
          {keys.length === 0 && (
            <div className="nx-hint px-1 py-2">{t("No keys enabled yet. Select keys below to add them.")}</div>
          )}
        </div>
        <div role="group" aria-label={t("No keys enabled")} className="mb-1 text-[11px] text-neutral-400">
          {t("Not enabled")}
        </div>
        <div className="flex max-h-[180px] flex-col gap-1 overflow-y-auto">
          {disabledKeys.map((key) => renderConfigRow(key, null))}
        </div>
      </div>
    </BarDialog>
  ) : null;

  const quickDialog = quickOpen ? (
    <BarDialog
      label={t("Quick commands")}
      onClose={() => closeBarDialog(() => setQuickOpen(null))}
      skipReturnFocus={keyboardOpenAtDialog}
      footer={
        <button
          type="button"
          className="nx-btn nx-btn-ghost"
          onClick={() => setQuickOpen(quickOpen === "send" ? "manage" : "send")}
        >
          {quickOpen === "send" ? t("Manage quick commands") : t("Back to sending")}
        </button>
      }
    >
      {quickOpen === "manage" ? (
        <QuickCommandsEditor />
      ) : quickCommands.length === 0 ? (
        <p className="nx-hint">{t("No quick commands yet. Choose \"Manage quick commands\" to add some. They are shared between the desktop and mobile apps signed in to the same account.")}</p>
      ) : (
        <div className="flex flex-col gap-1" role="list" aria-label={t("Send quick command")}>
          {quickCommands.map((command, index) => (
            <button
              key={`${index}:${command.label}`}
              type="button"
              role="listitem"
              className="flex min-h-[40px] items-center gap-2 rounded-md border border-neutral-800/60 bg-neutral-900/50 px-2 py-1.5 text-left"
              aria-label={t("Send quick command {label}", { label: command.label })}
              onClick={() => void runQuickCommand(command)}
            >
              <span className="flex min-w-0 flex-1 flex-col">
                <span className="truncate text-[12.5px] text-neutral-200">{command.label}</span>
                <span className="truncate font-mono text-[11px] text-neutral-500">{command.text}</span>
              </span>
              {command.appendEnter && <span className="nx-badge shrink-0">{t("Enter")}</span>}
            </button>
          ))}
        </div>
      )}
    </BarDialog>
  ) : null;

  return (
    <>
      {buffered && (
        <div className="nx-terminal-composer" role="group" aria-label={t("Buffered input")}>
          <input
            ref={(element) => {
              composer.current = element;
              if (composerRef) composerRef.current = element;
            }}
            className="nx-input min-w-0 flex-1"
            type="text"
            value={draft}
            enterKeyHint="send"
            autoCapitalize="none"
            aria-label={t("Buffered input content")}
            placeholder={t("Edit the whole line, then send; dictation supported")}
            onChange={(event) => setDraft(event.target.value)}
            onCompositionStart={() => {
              composing.current = true;
            }}
            onCompositionEnd={() => {
              composing.current = false;
              // The final text reaches the field with this event or with the input event right after it.
              if (pendingSubmit.current) setTimeout(flushPendingSubmit, 0);
            }}
            onKeyDown={(event) => {
              if (event.key !== "Enter" || isImeEnter(event)) return;
              event.preventDefault();
              submitLine(true);
            }}
          />
          <button
            type="button"
            className="nx-terminal-key"
            title={t("Send this line without pressing Enter")}
            aria-label={t("Send without Enter")}
            onPointerDown={keepFocus}
            onClick={() => submitLine(false)}
          >
            {t("No Enter")}
          </button>
          <button
            type="button"
            className="nx-terminal-key is-active"
            title={t("Send this line and press Enter")}
            aria-label={t("Send and press Enter")}
            onPointerDown={keepFocus}
            onClick={() => submitLine(true)}
          >
            {t("Send")}
          </button>
        </div>
      )}
      <div className="nx-terminal-keys" aria-label={t("Terminal helper keys")}>
        {broadcastCount != null && broadcastCount > 0 && (
          <span
            className="nx-badge nx-badge-red shrink-0"
            title={t("Command broadcast is on: keystrokes here are sent to multiple terminals at once")}
          >
            {t("Broadcast {broadcastCount}", { broadcastCount })}
          </span>
        )}
        <button
          type="button"
          className={`nx-terminal-key ${ctrlActive ? "is-active" : ""} ${ctrlLocked ? "is-locked" : ""}`}
          title={ctrlLocked ? t("Ctrl locked: tap to release") : t("Apply Ctrl to the next key; double-tap to lock")}
          aria-label={ctrlLocked ? t("Ctrl modifier (locked)") : t("Ctrl modifier")}
          aria-pressed={ctrlActive}
          onPointerDown={keepFocus}
          onClick={() => tapStickyModifier("ctrl")}
        >
          Ctrl
        </button>
        <button
          type="button"
          className={`nx-terminal-key ${altActive ? "is-active" : ""} ${altLocked ? "is-locked" : ""}`}
          title={altLocked ? t("Alt locked: tap to release") : t("Apply Alt to the next key; double-tap to lock")}
          aria-label={altLocked ? t("Alt modifier (locked)") : t("Alt modifier")}
          aria-pressed={altActive}
          onPointerDown={keepFocus}
          onClick={() => tapStickyModifier("alt")}
        >
          Alt
        </button>
        {keys.map((key) => {
          const repeat = REPEATABLE_KEY_IDS.has(key.id) ? autoRepeat.bind(repeatKey(key)) : null;
          return (
            <button
              type="button"
              key={key.id}
              className="nx-terminal-key"
              title={key.title}
              aria-label={key.title}
              {...repeat}
              onPointerDown={(event) => {
                keepFocus(event);
                repeat?.onPointerDown(event);
              }}
              onClick={() => {
                if (repeat && autoRepeat.consumeClick()) return;
                sendKey(key);
              }}
            >
              {key.label}
            </button>
          );
        })}
        <button
          type="button"
          className="nx-terminal-key"
          title={t("Quick commands")}
          aria-label={t("Quick commands")}
          aria-haspopup="dialog"
          aria-expanded={quickOpen !== null}
          onPointerDown={keepFocus}
          onClick={(event) => {
            rememberKeyboard();
            event.currentTarget.focus({ preventScroll: true });
            clearModifiers();
            setQuickOpen((open) => (open ? null : "send"));
          }}
        >
          {t("Commands")}
        </button>
        <button
          type="button"
          className="nx-terminal-key"
          title={t("Configure terminal keys")}
          aria-label={t("Configure terminal keys")}
          aria-haspopup="dialog"
          aria-expanded={configOpen}
          onPointerDown={keepFocus}
          onClick={(event) => {
            rememberKeyboard();
            event.currentTarget.focus({ preventScroll: true });
            clearModifiers();
            setConfigOpen((open) => !open);
          }}
        >
          <IconSettings size={13} />
        </button>
        <div className="nx-terminal-keys-pin">
          {voiceButton}
          <button
            type="button"
            className={`nx-terminal-key nx-terminal-keyboard ${buffered ? "is-active" : ""}`}
            title={buffered ? t("Buffered input is on: click to switch back to direct input") : t("Buffered input: edit the whole line before sending; useful for dictation and autocorrect")}
            aria-label={t("Buffered input")}
            aria-pressed={buffered}
            onPointerDown={keepFocus}
            onClick={toggleInputMode}
          >
            <span className="nx-terminal-keyboard-label">{t("Entire line")}</span>
            <IconEdit size={15} className="nx-terminal-keyboard-icon" />
          </button>
          <button
            type="button"
            className="nx-terminal-key nx-terminal-keyboard nx-terminal-key-ime-show"
            title={buffered ? t("Focus the input and open the system keyboard") : t("Focus the terminal and open the system keyboard")}
            aria-label={t("Focus the terminal and open the system keyboard")}
            onPointerDown={keepFocus}
            onClick={() => {
              clearModifiers();
              if (buffered) focusComposer();
              else onFocus();
            }}
          >
            <span className="nx-terminal-keyboard-label">{t("Keyboard")}</span>
            <IconKeyboard size={15} className="nx-terminal-keyboard-icon" />
          </button>
          <button
            type="button"
            className="nx-terminal-key nx-terminal-keyboard nx-terminal-key-ime-hide"
            title={t("Hide the system keyboard")}
            aria-label={t("Hide the system keyboard")}
            onPointerDown={keepFocus}
            onClick={() => {
              clearModifiers();
              dismissSoftKeyboard();
            }}
          >
            <IconKeyboardHide size={15} />
          </button>
        </div>
        {configDialog}
        {quickDialog}
      </div>
    </>
  );
}
