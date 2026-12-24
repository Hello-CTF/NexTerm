/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  settings: { provider: "browser", language: "en", cleanup: "off", chatStyle: "prompt", terminalStyle: "prompt", terminalEnter: false } as Record<string, unknown>,
}));
vi.mock("../../../features/voice/voiceApi", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../features/voice/voiceApi")>()),
  voiceProfileNotChosen: async () => false,
  voiceApi: { settings: vi.fn(async () => ({ ...mocks.settings })), start: vi.fn(), append: vi.fn(), stop: vi.fn(), cancel: vi.fn(async () => ({})), cleanup: vi.fn() },
}));
vi.mock("../../../features/voice/browserSpeech", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../features/voice/browserSpeech")>()),
  browserSpeechAvailable: () => true,
  createBrowserRecognizer: () => ({ start: vi.fn(), stop: vi.fn(async () => "hello"), abort: vi.fn() }),
}));

import { installVoiceShortcut } from "../../../features/voice/voiceRouter";
import { voiceShortcutLabel } from "../../../features/voice/voiceShortcut";
import { floatingVoices, mountFloatingVoices, registerVoiceTarget } from "../../../features/voice/voiceTargets";
import { PUSH_TO_TALK_MS } from "../../../features/voice/VoiceButton";
import { recordingVoice, VoiceController } from "../../../features/voice/voiceSession";
import { bindingConflicts, getKeybindings, resetAllKeybindings, setKeybinding } from "../../../app/keybindings";
import { captureKeyboard, resetKeyboardCaptureForTest } from "../../../app/inputCapture";
import { lockApp, resetAppLockForTest, unlockApp } from "../../../app/appLockState";
import { isMac } from "../../../app/platform";

const primary = isMac() ? { metaKey: true } : { ctrlKey: true };
let now = 0;
let cleanups: Array<() => void> = [];
let composer: HTMLTextAreaElement;
let terminalKeys: HTMLTextAreaElement;
let composerVoice: VoiceController;
let terminalVoice: VoiceController;

const settle = () => new Promise((resolve) => setTimeout(resolve, 0));
function key(type: "keydown" | "keyup", target: Element, init: KeyboardEventInit = {}) {
  const event = new KeyboardEvent(type, { bubbles: true, cancelable: true, composed: true, code: "Space", key: " ", shiftKey: true, ...primary, ...init });
  target.dispatchEvent(event);
  return event;
}
const plain = { shiftKey: false, ctrlKey: false, metaKey: false };
function add(html: string): HTMLElement {
  const holder = document.createElement("div");
  holder.innerHTML = html;
  document.body.append(holder);
  return holder.firstElementChild as HTMLElement;
}
async function tap(target: Element) {
  const event = key("keydown", target);
  await settle();
  now += 50;
  key("keyup", target);
  await settle();
  return event;
}

beforeEach(() => {
  now = 1000;
  vi.spyOn(Date, "now").mockImplementation(() => now);
  composer = add("<textarea></textarea>") as HTMLTextAreaElement;
  const pane = add('<div><div class="xterm"><textarea class="xterm-helper-textarea"></textarea></div><input class="search"></div>');
  terminalKeys = pane.querySelector("textarea")!;
  composerVoice = new VoiceController("chat");
  terminalVoice = new VoiceController("terminal");
  cleanups = [
    mountFloatingVoices(),
    installVoiceShortcut(),
    registerVoiceTarget({ controller: composerVoice, owns: (element) => element === composer }),
    registerVoiceTarget({ controller: terminalVoice, owns: (element) => element.closest(".xterm") !== null && pane.contains(element) }),
  ];
});
afterEach(() => {
  composerVoice.cancel();
  terminalVoice.cancel();
  for (const cleanup of cleanups.reverse()) cleanup();
  document.body.innerHTML = "";
  resetAllKeybindings();
  resetKeyboardCaptureForTest();
  resetAppLockForTest();
  vi.restoreAllMocks();
});

describe("voice shortcut routing", () => {
  it("records for the focused composer or terminal and keeps the key from them", async () => {
    const down = await tap(composer);
    expect(down.defaultPrevented).toBe(true);
    expect(recordingVoice()).toBe(composerVoice);
    await tap(composer);
    expect(composerVoice.state.phase).toBe("done");
    await tap(terminalKeys);
    expect(recordingVoice()).toBe(terminalVoice);
    expect(floatingVoices()).toHaveLength(0);
  });

  it("records for another text field, and for the clipboard elsewhere", async () => {
    const field = add('<input type="search">');
    await tap(field);
    expect(floatingVoices()[0]).toMatchObject({ field });
    expect(floatingVoices()[0].controller.styleOverride).toBe("plain");
    await tap(field);
    await tap(document.body);
    expect(floatingVoices()).toHaveLength(1);
    expect(floatingVoices()[0]).toMatchObject({ field: null });
    expect(floatingVoices()[0].controller).toBe(recordingVoice());
  });

  it.each([
    '<input type="password">',
    '<input type="text" autocomplete="one-time-code">',
    '<input type="text" autocomplete="section-a current-password">',
    '<input type="text" data-no-dictation>',
    '<textarea data-no-dictation></textarea>',
    "<input readonly>",
    "<textarea disabled></textarea>",
    '<div contenteditable="true" aria-readonly="true"></div>',
    '<input type="checkbox">',
    '<div class="xterm"><textarea></textarea></div>',
    '<textarea aria-hidden="true"></textarea>',
  ])("never targets %s nor reads its value", async (html) => {
    const root = add(html);
    const element = root.classList.contains("xterm") ? root.firstElementChild! : root;
    const read = vi.fn(() => "hunter2");
    Object.defineProperty(element, "value", { get: read, configurable: true });
    await tap(element);
    expect(floatingVoices()[0].field).toBeNull();
    expect(read).not.toHaveBeenCalled();
  });

  it("keeps the target when focus moves, and stops the one active recording from anywhere", async () => {
    await tap(composer);
    await tap(terminalKeys);
    expect(terminalVoice.state.phase).toBe("idle");
    expect(composerVoice.state).toMatchObject({ phase: "done", raw: "hello" });
    expect(recordingVoice()).toBeNull();
  });

  it("ends another recording when a microphone button starts one", async () => {
    await tap(composer);
    await terminalVoice.start();
    await settle();
    expect(composerVoice.state.phase).toBe("done");
    expect(recordingVoice()).toBe(terminalVoice);
  });

  it("stops on release after holding, even with focus elsewhere, and ignores auto-repeat", async () => {
    key("keydown", composer);
    await settle();
    key("keydown", composer, { repeat: true });
    now += PUSH_TO_TALK_MS;
    key("keyup", document.body, { key: "Shift", code: "ShiftLeft" });
    await settle();
    expect(composerVoice.state.phase).toBe("done");
  });

  it("does not leave the microphone on when a hold ends before the settings are read", async () => {
    key("keydown", composer);
    now += PUSH_TO_TALK_MS;
    key("keyup", composer);
    await settle();
    expect(composerVoice.state.phase).toBe("idle");
    expect(recordingVoice()).toBeNull();
  });

  it("keeps recording after a release lost to a window switch", async () => {
    key("keydown", composer);
    await settle();
    window.dispatchEvent(new Event("blur"));
    now += PUSH_TO_TALK_MS * 2;
    key("keyup", composer);
    await settle();
    expect(composerVoice.state.phase).toBe("recording");
    await tap(composer);
    expect(composerVoice.state.phase).toBe("done");
  });

  it("cancels with Escape from anywhere while recording, and leaves an idle Escape alone", async () => {
    const outer = vi.fn();
    document.body.addEventListener("keydown", outer);
    await tap(composer);
    expect(key("keydown", terminalKeys, { ...plain, key: "Escape", code: "Escape" }).defaultPrevented).toBe(true);
    expect(composerVoice.state.phase).toBe("idle");
    expect(outer).not.toHaveBeenCalled();
    expect(key("keydown", terminalKeys, { ...plain, key: "Escape", code: "Escape" }).defaultPrevented).toBe(false);
    expect(outer).toHaveBeenCalledTimes(1);
    document.body.removeEventListener("keydown", outer);
  });

  it("cancels when another key is pressed during a hold, not after a tap", async () => {
    key("keydown", composer);
    await settle();
    key("keydown", composer, { key: "Shift", code: "ShiftLeft" });
    expect(composerVoice.state.phase).toBe("recording");
    expect(key("keydown", composer, { key: "k", code: "KeyK" }).defaultPrevented).toBe(true);
    expect(composerVoice.state.phase).toBe("idle");
    await tap(composer);
    expect(key("keydown", composer, { ...plain, key: "k", code: "KeyK" }).defaultPrevented).toBe(false);
    expect(composerVoice.state.phase).toBe("recording");
  });

  it("ignores IME composition, a captured remote keyboard, the lock screen and the shortcut editor", async () => {
    const ignored = async (target: Element, init?: KeyboardEventInit) => {
      expect(key("keydown", target, init).defaultPrevented).toBe(false);
      await settle();
      expect(recordingVoice()).toBeNull();
    };
    await ignored(composer, { isComposing: true });
    captureKeyboard("remote");
    await ignored(document.body);
    resetKeyboardCaptureForTest();
    await ignored(add("<input readonly data-shortcut-capture>"));
    const lockRoot = add('<div id="nx-app-lock-root"><input type="password"></div>');
    lockApp();
    await ignored(lockRoot.querySelector("input")!);
  });

  it("ends the recording when the app locks and keeps its text", async () => {
    await tap(composer);
    lockApp();
    await settle();
    unlockApp();
    expect(composerVoice.state).toMatchObject({ phase: "done", raw: "hello" });
  });

  it("stops listening when uninstalled", async () => {
    cleanups.splice(1, 1)[0]();
    expect((await tap(composer)).defaultPrevented).toBe(false);
    expect(recordingVoice()).toBeNull();
  });
});

describe("voice shortcut binding", () => {
  it("follows a rebound chord, including its hold and label", async () => {
    setKeybinding("voiceInput", "Mod+Shift+F9");
    expect(voiceShortcutLabel()).toContain("F9");
    expect((await tap(composer)).defaultPrevented).toBe(false);
    const f9 = { code: "F9", key: "F9" };
    expect(key("keydown", composer, f9).defaultPrevented).toBe(true);
    await settle();
    now += PUSH_TO_TALK_MS;
    key("keyup", composer, f9);
    await settle();
    expect(composerVoice.state.phase).toBe("done");
  });

  it("does nothing while unbound", async () => {
    setKeybinding("voiceInput", null);
    expect(voiceShortcutLabel()).toBeUndefined();
    expect((await tap(composer)).defaultPrevented).toBe(false);
  });

  it("takes part in conflict detection and has no conflict by default", () => {
    const voiceConflicts = () => bindingConflicts(getKeybindings()).filter((c) => c.actions.some((a) => a.id === "voiceInput"));
    expect(voiceConflicts()).toHaveLength(0);
    setKeybinding("voiceInput", "Mod+Shift+p");
    expect(voiceConflicts()[0].actions.map((a) => a.id)).toContain("commandPalette");
  });
});
