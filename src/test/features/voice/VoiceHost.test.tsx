/** @vitest-environment jsdom */
import { act, createElement, useRef, useState } from "react";
import { EditorState } from "@codemirror/state";
import { EditorView } from "@codemirror/view";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { flush, mount, waitForRendered, type MountedView } from "../reactTestUtils";

const mocks = vi.hoisted(() => ({
  settings: { provider: "browser", language: "en", cleanup: "off", chatStyle: "prompt", terminalStyle: "prompt", terminalEnter: true } as Record<string, unknown>,
  transcript: "",
  cleanup: vi.fn(),
  copy: vi.fn(),
}));
vi.mock("../../../ui/clipboard", async (importOriginal) => ({ ...(await importOriginal<typeof import("../../../ui/clipboard")>()), copyText: mocks.copy }));
vi.mock("../../../features/voice/voiceApi", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../features/voice/voiceApi")>()),
  voiceProfileNotChosen: async () => false,
  voiceApi: { settings: vi.fn(async () => ({ ...mocks.settings })), start: vi.fn(), append: vi.fn(), stop: vi.fn(), cancel: vi.fn(async () => ({})), cleanup: mocks.cleanup },
}));
vi.mock("../../../features/voice/browserSpeech", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../features/voice/browserSpeech")>()),
  browserSpeechAvailable: () => true,
  createBrowserRecognizer: () => ({ start: vi.fn(), stop: vi.fn(async () => mocks.transcript), abort: vi.fn() }),
}));

import { useUi } from "../../../app/store";
import { isMac } from "../../../app/platform";
import { useComposerVoice } from "../../../features/voice/ComposerVoice";
import { useTerminalVoice } from "../../../features/voice/TerminalVoice";
import { VoiceHost } from "../../../features/voice/VoiceHost";
import { recordingVoice } from "../../../features/voice/voiceSession";
import { DialogHost, useOverlayFocus } from "../../../ui/DialogHost";
import { voiceApi } from "../../../features/voice/voiceApi";
import type { TerminalHandle } from "../../../features/terminal/XtermView";

const primary = isMac() ? { metaKey: true } : { ctrlKey: true };
const paste = vi.fn();
const openAi = vi.fn();
let closed = false;
let mounted: MountedView | undefined;
let setShown: (shown: { composer?: boolean; terminal?: boolean; field?: boolean; dialog?: boolean }) => void;

function Composer() {
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const [input, setInput] = useState("");
  const voice = useComposerVoice({ inputRef, setInput, touch: false, mobile: false });
  return createElement("div", null, voice.panel, createElement("textarea", { ref: inputRef, "aria-label": "composer", value: input, onChange: (event: { target: { value: string } }) => setInput(event.target.value) }));
}
function Terminal() {
  const paneRef = useRef<HTMLDivElement>(null);
  const handleRef = useRef<TerminalHandle | null>({ paste, focus: vi.fn(), bracketedPasteMode: () => true, copyModeActive: () => false } as unknown as TerminalHandle);
  const voice = useTerminalVoice({ paneRef, handleRef, kernelTabId: "k1", storeTabId: "t1", broadcastActive: () => false, inputClosed: () => closed });
  return createElement("div", { ref: paneRef }, createElement("div", { className: "xterm" }, createElement("textarea", { "aria-label": "terminal" })), voice.overlay);
}
function Field() {
  const [value, setValue] = useState("note:");
  return createElement("div", null, createElement("input", { "aria-label": "field", value, onChange: (event: { target: { value: string } }) => setValue(event.target.value) }), createElement("output", null, value));
}
function Dialog() {
  const ref = useRef<HTMLDivElement>(null);
  useOverlayFocus(true, ref);
  return createElement("div", { className: "nx-overlay" }, createElement("div", { ref, tabIndex: -1 }, createElement("input", { "aria-label": "in dialog" })));
}
function App() {
  const [shown, set] = useState<Parameters<typeof setShown>[0]>({ composer: true, terminal: true, field: true });
  setShown = (next) => set((current) => ({ ...current, ...next }));
  return createElement(
    "div",
    null,
    shown.composer && createElement(Composer),
    shown.terminal && createElement(Terminal),
    shown.field && createElement(Field),
    shown.dialog && createElement(Dialog),
    createElement(VoiceHost, { onOpenAi: openAi }),
  );
}

const byLabel = <T extends HTMLElement>(label: string) => document.querySelector<T>(`[aria-label="${label}"]`)!;
const host = () => document.querySelector<HTMLElement>('[data-testid="voice-host"]');
const panelButton = (label: string) =>
  [...(host()?.querySelectorAll("button") ?? [])].find((button) => button.textContent?.trim() === label || button.getAttribute("aria-label") === label);
async function click(label: string) {
  await act(async () => panelButton(label)!.click());
  await flush();
}
async function tap(target: Element) {
  await act(async () => {
    for (const type of ["keydown", "keyup"]) {
      target.dispatchEvent(new KeyboardEvent(type, { bubbles: true, cancelable: true, code: "Space", key: " ", shiftKey: true, ...primary }));
    }
  });
  await flush();
}
async function speak(target: HTMLElement, text: string, during?: () => void) {
  mocks.transcript = text;
  target.focus();
  await tap(target);
  if (during) await act(async () => during());
  await tap(document.activeElement ?? document.body);
  await flush();
}

beforeEach(() => {
  // jsdom has no text layout, which CodeMirror measures from a later animation frame.
  Object.defineProperty(Range.prototype, "getClientRects", { configurable: true, value: () => [] });
  mocks.settings.cleanup = "off";
  mocks.settings.terminalEnter = true;
  mocks.cleanup.mockReset().mockResolvedValue({ text: "Tidy text.", applied: true });
  mocks.copy.mockReset().mockResolvedValue(undefined);
  paste.mockReset();
  openAi.mockReset();
  closed = false;
  useUi.setState({ takeover: null, toasts: [], aiPendingPrompt: null, workspaces: [], activeWorkspaceId: null } as never);
  mounted = mount(createElement(App));
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  expect(recordingVoice()).toBeNull();
});

const terminalTabActive = () =>
  act(() => useUi.setState({ activeWorkspaceId: "w1", workspaces: [{ id: "w1", kind: "session", activePaneId: "p1", panes: [{ id: "p1", activeTabId: "t1", tabs: [] }] }] } as never));

describe("generic text field", () => {
  it("inserts at the caret so React sees the change, also after focus moved, without moving focus back", async () => {
    const field = byLabel<HTMLInputElement>("field");
    field.setSelectionRange(5, 5);
    await speak(field, "buy milk\ntoday", () => byLabel("composer").focus());
    expect(field.value).toBe("note: buy milk today");
    expect(document.querySelector("output")!.textContent).toBe("note: buy milk today");
    expect(document.activeElement).toBe(byLabel("composer"));
    expect(byLabel<HTMLTextAreaElement>("composer").value).toBe("");
    expect(mocks.copy).not.toHaveBeenCalled();
    expect(host()).toBeNull();
  });

  it("uses the light cleanup, and the original text with a note when cleanup fails", async () => {
    mocks.settings.cleanup = "auto";
    await speak(byLabel("field"), "um one");
    expect(mocks.cleanup).toHaveBeenCalledWith("um one", "chat", "plain");
    expect(byLabel<HTMLInputElement>("field").value).toContain("Tidy text.");
    mocks.cleanup.mockRejectedValueOnce(new Error("timed out"));
    await speak(byLabel("field"), "um two");
    expect(byLabel<HTMLInputElement>("field").value).toContain("um two");
    expect(useUi.getState().toasts.some((toast) => toast.text.includes("the original text was kept"))).toBe(true);
  });

  it("offers cleanup in ask mode and replaces the inserted text", async () => {
    mocks.settings.cleanup = "ask";
    await speak(byLabel("field"), "um one");
    expect(mocks.cleanup).not.toHaveBeenCalled();
    expect(byLabel<HTMLInputElement>("field").value).toBe("note: um one");
    await click("AI cleanup");
    expect(byLabel<HTMLInputElement>("field").value).toBe("note: Tidy text.");
    expect(host()).toBeNull();
  });

  it("falls back to the panel and clipboard when the field is gone or became secret", async () => {
    await speak(byLabel("field"), "keep me", () => setShown({ field: false }));
    expect(mocks.copy).toHaveBeenCalledWith("keep me");
    expect(host()!.textContent).toContain("so the text was not inserted there");
    await act(async () => setShown({ field: true }));
    const field = byLabel<HTMLInputElement>("field");
    await speak(field, "not here", () => { field.type = "password"; });
    expect(field.value).toBe("note:");
    expect(mocks.copy).toHaveBeenLastCalledWith("not here");
  });

  it("writes to a CodeMirror editor through its state, unless it is read-only", async () => {
    const parent = document.createElement("div");
    document.body.append(parent);
    const view = new EditorView({ parent, state: EditorState.create({ doc: "SELECT\n1", selection: { anchor: 6 } }) });
    await speak(view.contentDOM, "name");
    await waitForRendered(() => expect(view.state.doc.toString()).toBe("SELECT name\n1"));
    expect(view.state.selection.main.head).toBe(11);
    view.setState(EditorState.create({ doc: "locked", extensions: EditorState.readOnly.of(true) }));
    await speak(view.contentDOM, "no");
    expect(view.state.doc.toString()).toBe("locked");
    expect(mocks.copy).toHaveBeenLastCalledWith("no");
    view.destroy();
    parent.remove();
  });

  it("keeps the panel usable over a modal dialog", async () => {
    mocks.settings.cleanup = "ask";
    await act(async () => setShown({ dialog: true }));
    await speak(byLabel("in dialog"), "um one");
    expect(host()!.closest("[inert]")).toBeNull();
    await click("AI cleanup");
    expect(byLabel<HTMLInputElement>("in dialog").value).toBe("Tidy text.");
  });
});

describe("clipboard target", () => {
  it("tidies in ask mode, copies with a toast, and has the original one click away", async () => {
    mocks.settings.cleanup = "ask";
    await speak(document.body, "um one");
    expect(mocks.copy).toHaveBeenLastCalledWith("Tidy text.");
    expect(useUi.getState().toasts.some((toast) => toast.kind === "success")).toBe(true);
    await click("Original");
    expect(mocks.copy).toHaveBeenLastCalledWith("um one");
    await click("Close");
    expect(host()).toBeNull();
  });

  it("copies the original text and says why when cleanup fails", async () => {
    mocks.settings.cleanup = "auto";
    mocks.cleanup.mockRejectedValueOnce(new Error("timed out"));
    await speak(document.body, "um one");
    expect(mocks.copy).toHaveBeenLastCalledWith("um one");
    expect(host()!.textContent).toContain("the original text was kept");
  });

  it("keeps the text in the panel when the clipboard refuses it, also through the next recording", async () => {
    mocks.copy.mockRejectedValueOnce(new Error("denied"));
    await speak(document.body, "only copy");
    expect(host()!.textContent).toContain("only copy");
    expect(host()!.textContent).toContain("Could not copy to the clipboard: denied");
    await speak(document.body, "second");
    expect(host()!.textContent).toContain("only copy");
    expect(host()!.textContent).toContain("second");
  });

  it("types into the current terminal only when one is active, never with Enter", async () => {
    await speak(document.body, "make test");
    expect(panelButton("Insert into the current terminal")).toBeUndefined();
    terminalTabActive();
    closed = true;
    await click("Insert into the current terminal");
    expect(paste).not.toHaveBeenCalled();
    expect(host()!.textContent).toContain("The terminal cannot take input right now");
    closed = false;
    await click("Insert into the current terminal");
    expect(paste).toHaveBeenCalledWith("make test", false);
    expect(host()).toBeNull();
  });

  it("hands text to the AI input box without sending it", async () => {
    await speak(document.body, "explain this");
    await click("Send to AI");
    expect(useUi.getState().aiPendingPrompt).toBe("explain this");
    expect(openAi).toHaveBeenCalledTimes(1);
  });
});

describe("terminal and composer targets", () => {
  it("types into the terminal that had focus although focus moved to the composer", async () => {
    await speak(byLabel("terminal"), "run it", () => byLabel("composer").focus());
    expect(paste).toHaveBeenCalledWith("run it", true);
    expect(byLabel<HTMLTextAreaElement>("composer").value).toBe("");
    expect(document.activeElement).toBe(byLabel("composer"));
  });

  it.each(["terminal", "composer"] as const)("keeps the text when the %s closes during the recording", async (target) => {
    await speak(byLabel(target), "keep me", () => setShown({ [target]: false }));
    expect(paste).not.toHaveBeenCalled();
    expect(mocks.copy).toHaveBeenCalledWith("keep me");
    expect(host()!.textContent).toContain("so the text was not inserted there");
  });

  it("moves the text to the panel when the terminal has ended, and the terminal records again", async () => {
    closed = true;
    await speak(byLabel("terminal"), "too late");
    expect(paste).not.toHaveBeenCalled();
    expect(mocks.copy).toHaveBeenCalledWith("too late");
    closed = false;
    await speak(byLabel("terminal"), "again");
    expect(paste).toHaveBeenCalledWith("again", true);
  });
});

describe("shortcut edge cases", () => {
  function key(target: Element, type: "keydown" | "keyup", init: KeyboardEventInit): boolean {
    return !target.dispatchEvent(new KeyboardEvent(type, { bubbles: true, cancelable: true, ...init }));
  }

  it("swallows the repeats of the held key after a modifier is released, and only those", async () => {
    const field = byLabel<HTMLInputElement>("field");
    field.focus();
    const seen: boolean[] = [];
    await act(async () => {
      key(field, "keydown", { code: "Space", key: " ", shiftKey: true, ...primary });
      key(field, "keyup", { code: "ControlLeft", key: "Control", shiftKey: true });
      seen.push(key(field, "keydown", { code: "Space", key: " ", repeat: true, shiftKey: true }));
      key(field, "keyup", { code: "Space", key: " " });
      seen.push(key(field, "keydown", { code: "Space", key: " ", repeat: true }));
    });
    await act(async () => recordingVoice()?.cancel());
    await flush();
    expect(seen).toEqual([true, false]);
  });

  it("cancels only the recording when Escape is pressed over a dialog", async () => {
    const dialogs = mount(createElement(DialogHost));
    await act(async () => useUi.setState({ appDialog: { kind: "ask", title: "t", message: "m", resolve: () => {} } } as never));
    await tap(document.activeElement!);
    expect(recordingVoice()).not.toBeNull();
    await act(async () => void key(document.activeElement!, "keydown", { code: "Escape", key: "Escape" }));
    const open = useUi.getState().appDialog;
    await act(async () => useUi.setState({ appDialog: null } as never));
    dialogs.unmount();
    expect(recordingVoice()).toBeNull();
    expect(open).not.toBeNull();
  });

  it("leaves nothing recording when the settings fail to load after a cancel", async () => {
    let reject!: (cause: Error) => void;
    vi.mocked(voiceApi.settings).mockImplementationOnce(() => new Promise((_resolve, fail) => { reject = fail; }));
    const terminal = byLabel("terminal");
    terminal.focus();
    await tap(terminal);
    await tap(terminal);
    await act(async () => reject(new Error("offline")));
    await flush();
    expect(recordingVoice()).toBeNull();
  });

  it("keeps the text while the clipboard has not answered, also when a second recording starts", async () => {
    let reject!: (cause: Error) => void;
    mocks.copy.mockImplementationOnce(() => new Promise((_resolve, fail) => { reject = fail; }));
    await speak(document.body, "first text");
    await speak(document.body, "second");
    await act(async () => reject(new Error("denied")));
    await flush();
    expect(host()!.textContent).toContain("first text");
  });
});
