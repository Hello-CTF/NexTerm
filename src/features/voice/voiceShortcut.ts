import { isMac } from "../../app/platform";
import type { VoiceController } from "./voiceSession";
import { voiceActive } from "./voiceSession";
import { PUSH_TO_TALK_MS } from "./VoiceButton";
import { cancelsHold } from "./voiceKeys";

// Ctrl+Shift+Space (Cmd+Shift+Space on macOS) starts and stops voice input in the AI composer and a focused terminal.
// No app action uses it, browsers keep no default for it, and xterm sends nothing distinct for it to a program.
// Holding it is push-to-talk, as with the button.

export function isVoiceShortcut(event: Pick<KeyboardEvent, "code" | "key" | "ctrlKey" | "metaKey" | "shiftKey" | "altKey">): boolean {
  if (!event.shiftKey || event.altKey) return false;
  if (event.code !== "Space" && event.key !== " ") return false;
  return isMac() ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
}

export function voiceShortcutLabel(): string {
  return isMac() ? "⌘⇧Space" : "Ctrl+Shift+Space";
}

/**
 * Binds the shortcut to a controller on an element. A press that starts recording and is held past the push-to-talk
 * threshold stops it on release; a quick press toggles. While a recording or its transcription is under way, Escape
 * cancels it (and goes no further, so it neither reaches the terminal program nor closes a surrounding panel), and
 * another key pressed while the shortcut is still held cancels too. Returns the unbind function.
 */
export function bindVoiceShortcut(
  element: HTMLElement,
  controller: VoiceController,
  accepts: (event: KeyboardEvent) => boolean = () => true,
): () => void {
  let pressed: { at: number; started: boolean } | null = null;
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.isComposing || !accepts(event)) return;
    if (!isVoiceShortcut(event)) {
      const holding = pressed?.started === true;
      if (!voiceActive(controller.state.phase) || !(event.key === "Escape" || (holding && cancelsHold(event)))) return;
      event.preventDefault();
      event.stopPropagation();
      pressed = null;
      controller.cancel();
      return;
    }
    event.preventDefault();
    event.stopPropagation();
    if (event.repeat) return;
    if (voiceActive(controller.state.phase)) {
      pressed = { at: Date.now(), started: false };
      void controller.stop();
      return;
    }
    pressed = { at: Date.now(), started: true };
    void controller.start();
  };
  const onKeyUp = (event: KeyboardEvent) => {
    if (!pressed) return;
    if (event.code !== "Space" && event.key !== " " && event.key !== "Shift" && event.key !== "Control" && event.key !== "Meta") return;
    const press = pressed;
    pressed = null;
    if (press.started && Date.now() - press.at >= PUSH_TO_TALK_MS) void controller.stop();
  };
  // A key released while the window had no focus never reports keyup: forget the press, keep recording.
  const onBlur = () => {
    pressed = null;
  };
  element.addEventListener("keydown", onKeyDown, true);
  element.addEventListener("keyup", onKeyUp, true);
  window.addEventListener("blur", onBlur);
  return () => {
    element.removeEventListener("keydown", onKeyDown, true);
    element.removeEventListener("keyup", onKeyUp, true);
    window.removeEventListener("blur", onBlur);
  };
}
