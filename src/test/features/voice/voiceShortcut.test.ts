/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { bindVoiceShortcut, isVoiceShortcut, voiceShortcutLabel } from "../../../features/voice/voiceShortcut";
import { PUSH_TO_TALK_MS } from "../../../features/voice/VoiceButton";
import { INITIAL_VOICE_STATE, type VoiceController, type VoicePhase } from "../../../features/voice/voiceSession";
import { isMac } from "../../../app/platform";

let now = 0;
let phase: VoicePhase = "idle";
const controller = {
  get state() {
    return { ...INITIAL_VOICE_STATE, phase };
  },
  start: vi.fn(async () => {
    phase = "recording";
  }),
  stop: vi.fn(async () => {
    phase = "done";
  }),
  cancel: vi.fn(() => {
    phase = "idle";
  }),
};
const primary = isMac() ? { metaKey: true } : { ctrlKey: true };

let element: HTMLElement;
let unbind: () => void;
function key(type: "keydown" | "keyup", init: KeyboardEventInit = {}, target: Element = element) {
  const event = new KeyboardEvent(type, { bubbles: true, cancelable: true, code: "Space", key: " ", shiftKey: true, ...primary, ...init });
  target.dispatchEvent(event);
  return event;
}

beforeEach(() => {
  now = 1000;
  phase = "idle";
  controller.start.mockClear();
  controller.stop.mockClear();
  controller.cancel.mockClear();
  vi.spyOn(Date, "now").mockImplementation(() => now);
  element = document.createElement("div");
  element.append(document.createElement("textarea"));
  document.body.append(element);
  unbind = bindVoiceShortcut(element, controller as unknown as VoiceController, (event) => (event.target as Element).tagName !== "SPAN");
});
afterEach(() => {
  unbind();
  element.remove();
  vi.restoreAllMocks();
});

describe("voice shortcut binding", () => {
  it("toggles with a quick press and keeps the key away from the terminal", () => {
    const down = key("keydown");
    expect(down.defaultPrevented).toBe(true);
    now += 100;
    key("keyup");
    expect(controller.start).toHaveBeenCalledTimes(1);
    expect(controller.stop).not.toHaveBeenCalled();
    key("keydown");
    key("keyup");
    expect(controller.stop).toHaveBeenCalledTimes(1);
  });

  it("stops on release after holding (push to talk) and ignores auto-repeat", () => {
    key("keydown");
    key("keydown", { repeat: true });
    now += PUSH_TO_TALK_MS;
    key("keyup", { key: "Shift", code: "ShiftLeft" });
    expect(controller.start).toHaveBeenCalledTimes(1);
    expect(controller.stop).toHaveBeenCalledTimes(1);
  });

  it("ignores other keys, IME composition and targets the consumer rejects", () => {
    key("keydown", { shiftKey: false });
    key("keydown", { isComposing: true });
    const span = document.createElement("span");
    element.append(span);
    expect(key("keydown", {}, span).defaultPrevented).toBe(false);
    expect(controller.start).not.toHaveBeenCalled();
    key("keyup", { key: "a", code: "KeyA" });
    expect(controller.stop).not.toHaveBeenCalled();
  });

  it("keeps working after a key release lost to a window switch", () => {
    key("keydown");
    window.dispatchEvent(new Event("blur"));
    now += PUSH_TO_TALK_MS * 2;
    key("keydown");
    expect(controller.stop).toHaveBeenCalledTimes(1);
  });

  it("stops listening when unbound", () => {
    unbind();
    key("keydown");
    expect(controller.start).not.toHaveBeenCalled();
  });

  it("names the platform chord", () => {
    expect(voiceShortcutLabel()).toBe(isMac() ? "⌘⇧Space" : "Ctrl+Shift+Space");
    expect(isVoiceShortcut({ code: "KeyA", key: "a", ctrlKey: true, metaKey: true, shiftKey: true, altKey: false })).toBe(false);
  });

  it("cancels an active recording with Escape and keeps the key from the terminal and outer handlers", () => {
    const outer = vi.fn();
    document.body.addEventListener("keydown", outer);
    phase = "transcribing";
    const escape = key("keydown", { key: "Escape", code: "Escape", shiftKey: false, ctrlKey: false, metaKey: false }, element.querySelector("textarea")!);
    expect(escape.defaultPrevented).toBe(true);
    expect(controller.cancel).toHaveBeenCalledTimes(1);
    expect(outer).not.toHaveBeenCalled();
    // Idle: Escape belongs to the program or the page.
    const idle = key("keydown", { key: "Escape", code: "Escape", shiftKey: false, ctrlKey: false, metaKey: false }, element.querySelector("textarea")!);
    expect(idle.defaultPrevented).toBe(false);
    expect(outer).toHaveBeenCalledTimes(1);
    expect(controller.cancel).toHaveBeenCalledTimes(1);
    document.body.removeEventListener("keydown", outer);
  });

  it("cancels when another key is pressed while the shortcut is held", () => {
    key("keydown");
    expect(controller.start).toHaveBeenCalledTimes(1);
    // The shortcut's own keys and its auto-repeat do not cancel.
    key("keydown", { key: "Shift", code: "ShiftLeft" });
    key("keydown", { repeat: true });
    expect(controller.cancel).not.toHaveBeenCalled();
    const other = key("keydown", { key: "k", code: "KeyK" });
    expect(other.defaultPrevented).toBe(true);
    expect(controller.cancel).toHaveBeenCalledTimes(1);
  });

  it("lets other keys through once the shortcut was released", () => {
    key("keydown");
    now += 100;
    key("keyup");
    const typed = key("keydown", { key: "k", code: "KeyK", shiftKey: false, ctrlKey: false, metaKey: false });
    expect(typed.defaultPrevented).toBe(false);
    expect(controller.cancel).not.toHaveBeenCalled();
  });
});
