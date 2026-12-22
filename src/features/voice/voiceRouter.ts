import { isAppLocked, subscribeAppLock } from "../../app/appLockState";
import { isKeyboardCaptured } from "../../app/inputCapture";
import { matchAppKeybinding } from "../../app/keybindings";
import { PUSH_TO_TALK_MS } from "./VoiceButton";
import { dictationField } from "./voiceField";
import { cancelsHold, isModifierKey } from "./voiceKeys";
import { recordingVoice, VoiceController, voiceActive } from "./voiceSession";
import { floatingVoices, floatVoice, voiceTargetAt } from "./voiceTargets";

// The voice input shortcut, for the whole app window. The target is what has focus when the shortcut is pressed and
// stays that target for the recording, because each target has its own controller:
//   a terminal or an AI composer  its registered controller, with its own checks and overlay
//   another text field            the floating panel shows the recording; the text goes in at the caret
//   anything else                 the floating panel; the text goes to the clipboard

function focusedElement(event: KeyboardEvent): Element {
  const target = event.composedPath()[0];
  return target instanceof Element ? target : document.body;
}

/** The controller whose recording or transcription belongs to the focused element. */
function controllerAt(element: Element): VoiceController | null {
  const target = voiceTargetAt(element);
  if (target) return target.controller;
  return floatingVoices().find((voice) => voice.origin === element && voiceActive(voice.controller.state.phase))?.controller ?? null;
}

function startVoiceAt(element: Element): VoiceController | null {
  let controller = controllerAt(element);
  if (!controller) {
    controller = new VoiceController("chat");
    // Text for an unknown place is plain dictation, not a prompt for an assistant.
    controller.styleOverride = "plain";
    const field = dictationField(element);
    controller.cleanupWithoutAsking = field === null;
    if (!floatVoice(controller, { field, origin: element })) return null;
  } else if (voiceActive(controller.state.phase)) {
    // The last recording here is still being recognized.
    return null;
  }
  void controller.start();
  return controller;
}

/**
 * Listens for the shortcut on the window. A press that starts recording and is held past the push-to-talk threshold
 * stops it on release; a quick press toggles. Escape cancels a recording from anywhere, and a transcription from
 * where it was started; another key pressed while the shortcut is held cancels too. Returns the uninstall function.
 */
export function installVoiceShortcut(): () => void {
  let pressed: { at: number; code: string; started: VoiceController | null } | null = null;

  // The key of the last press until it is released: once a modifier is up, its repeats no longer match the shortcut.
  let heldCode: string | null = null;

  // Dialogs and menus listen on the window too, so Escape must not reach them after it cancelled a recording.
  const consume = (event: KeyboardEvent) => {
    event.preventDefault();
    event.stopImmediatePropagation();
  };
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.repeat && event.code === heldCode) {
      consume(event);
      return;
    }
    if (event.isComposing || isAppLocked() || isKeyboardCaptured()) return;
    const element = focusedElement(event);
    // The shortcut settings are reading a chord.
    if (element.closest("[data-shortcut-capture]")) return;
    if (matchAppKeybinding(event)?.action !== "voiceInput") {
      let controller: VoiceController | null = null;
      if (event.key === "Escape") controller = recordingVoice() ?? controllerAt(element);
      else if (pressed?.started && cancelsHold(event, pressed.code)) controller = pressed.started;
      if (!controller || (controller !== recordingVoice() && !voiceActive(controller.state.phase))) return;
      consume(event);
      pressed = null;
      controller.cancel();
      return;
    }
    consume(event);
    if (event.repeat) return;
    heldCode = event.code;
    const recording = recordingVoice();
    if (recording) void recording.stop();
    pressed = { at: Date.now(), code: event.code, started: recording ? null : startVoiceAt(element) };
  };
  const onKeyUp = (event: KeyboardEvent) => {
    if (event.code === heldCode) heldCode = null;
    if (!pressed || (event.code !== pressed.code && !isModifierKey(event.key))) return;
    const press = pressed;
    pressed = null;
    if (press.started && Date.now() - press.at >= PUSH_TO_TALK_MS) void press.started.stop();
  };
  // A key released while the window had no focus never reports keyup: forget the press, keep recording.
  const onBlur = () => {
    pressed = null;
    heldCode = null;
  };
  // Behind the lock screen nobody can end the recording: finish it, so the microphone is off and the text is kept.
  const onLock = () => {
    if (!isAppLocked()) return;
    pressed = null;
    void recordingVoice()?.stop();
  };
  window.addEventListener("keydown", onKeyDown, true);
  window.addEventListener("keyup", onKeyUp, true);
  window.addEventListener("blur", onBlur);
  const offLock = subscribeAppLock(onLock);
  return () => {
    window.removeEventListener("keydown", onKeyDown, true);
    window.removeEventListener("keyup", onKeyUp, true);
    window.removeEventListener("blur", onBlur);
    offLock();
  };
}
