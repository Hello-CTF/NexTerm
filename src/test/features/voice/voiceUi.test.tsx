/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { mount, type MountedView } from "../reactTestUtils";
import { VoiceButton, PUSH_TO_TALK_MS } from "../../../features/voice/VoiceButton";
import { VoicePanel } from "../../../features/voice/VoicePanel";
import { INITIAL_VOICE_STATE, type VoiceController, type VoiceState } from "../../../features/voice/voiceSession";
import {
  cleanupNoteMessage,
  terminalBlockMessage,
  voiceErrorMessage,
  voiceErrorNeedsSettings,
} from "../../../features/voice/voiceMessages";
import { onSettingsSection } from "../../../features/settings/settingsNavigation";
import { useUi } from "../../../app/store";

function fakeController() {
  return {
    start: vi.fn(async () => undefined),
    stop: vi.fn(async () => undefined),
    cancel: vi.fn(),
    reset: vi.fn(),
  };
}
type Fake = ReturnType<typeof fakeController>;

const state = (patch: Partial<VoiceState>): VoiceState => ({ ...INITIAL_VOICE_STATE, ...patch });
let mounted: MountedView | undefined;
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.restoreAllMocks();
});

function render(node: ReturnType<typeof createElement>) {
  if (mounted) act(() => mounted!.root.render(node));
  else mounted = mount(node);
  return mounted!.container;
}

function pointer(element: Element, type: "pointerdown" | "pointerup") {
  act(() => {
    element.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, button: 0 }));
  });
}

function button(label: string): HTMLButtonElement {
  const found = [...mounted!.container.querySelectorAll("button")].find(
    (item) => item.getAttribute("aria-label") === label || item.textContent?.trim() === label,
  );
  if (!found) throw new Error(`button ${label} not found`);
  return found;
}

describe("VoiceButton", () => {
  let now = 1000;
  beforeEach(() => {
    now = 1000;
    vi.spyOn(Date, "now").mockImplementation(() => now);
  });
  const show = (controller: Fake, voice: VoiceState, shortcut?: string) =>
    render(createElement(VoiceButton, { controller: controller as unknown as VoiceController, state: voice, shortcut }));

  it("starts on a tap and keeps recording after a quick release", () => {
    const controller = fakeController();
    show(controller, state({}), "Ctrl+Shift+Space");
    const mic = button("语音输入");
    expect(mic.getAttribute("aria-keyshortcuts")).toBe("Ctrl+Shift+Space");
    expect(mic.title).toContain("Ctrl+Shift+Space");
    pointer(mic, "pointerdown");
    now += 100;
    pointer(mic, "pointerup");
    expect(controller.start).toHaveBeenCalledTimes(1);
    expect(controller.stop).not.toHaveBeenCalled();
  });

  it("stops on release after a long press (push to talk)", () => {
    const controller = fakeController();
    show(controller, state({}));
    pointer(button("语音输入"), "pointerdown");
    now += PUSH_TO_TALK_MS;
    pointer(button("语音输入"), "pointerup");
    expect(controller.start).toHaveBeenCalledTimes(1);
    expect(controller.stop).toHaveBeenCalledTimes(1);
  });

  it("cancels when a key is pressed while the button is held, and not after release", () => {
    const controller = fakeController();
    show(controller, state({}));
    pointer(button("语音输入"), "pointerdown");
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Shift" }));
    });
    expect(controller.cancel).not.toHaveBeenCalled();
    // The cancelling key does not also reach the focused terminal.
    const reached = vi.fn();
    document.body.addEventListener("keydown", reached);
    const escape = new KeyboardEvent("keydown", { key: "Escape", code: "Escape", bubbles: true, cancelable: true });
    act(() => {
      document.body.dispatchEvent(escape);
    });
    document.body.removeEventListener("keydown", reached);
    expect(controller.cancel).toHaveBeenCalledTimes(1);
    expect(escape.defaultPrevented).toBe(true);
    expect(reached).not.toHaveBeenCalled();
    pointer(button("语音输入"), "pointerup");
    expect(controller.stop).not.toHaveBeenCalled();

    pointer(button("语音输入"), "pointerdown");
    now += 100;
    pointer(button("语音输入"), "pointerup");
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "a", code: "KeyA" }));
    });
    expect(controller.cancel).toHaveBeenCalledTimes(1);
  });

  it("stops on a tap while recording and shows the level", () => {
    const controller = fakeController();
    show(controller, state({ phase: "recording", level: 0.5 }));
    const mic = button("停止语音输入");
    expect(mic.getAttribute("aria-pressed")).toBe("true");
    expect(mic.className).toContain("is-recording");
    expect(mic.style.getPropertyValue("--nx-voice-level")).toBe("0.5");
    pointer(mic, "pointerdown");
    pointer(mic, "pointerup");
    expect(controller.start).not.toHaveBeenCalled();
    expect(controller.stop).toHaveBeenCalledTimes(1);
  });

  it("toggles from the keyboard", () => {
    const controller = fakeController();
    show(controller, state({}));
    act(() => {
      button("语音输入").dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 0 }));
    });
    expect(controller.start).toHaveBeenCalledTimes(1);
    show(controller, state({ phase: "recording" }));
    act(() => {
      button("停止语音输入").dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 0 }));
    });
    expect(controller.stop).toHaveBeenCalledTimes(1);
    // A pointer click (detail 1) was already handled by the pointer events.
    act(() => {
      button("停止语音输入").dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }));
    });
    expect(controller.stop).toHaveBeenCalledTimes(1);
  });

  it("is disabled while the transcript is being produced", () => {
    const controller = fakeController();
    show(controller, state({ phase: "transcribing" }));
    const mic = button("正在识别语音");
    expect(mic.disabled).toBe(true);
    pointer(mic, "pointerdown");
    expect(controller.start).not.toHaveBeenCalled();
  });
});

describe("VoicePanel", () => {
  const show = (controller: Fake, voice: VoiceState, done?: string) =>
    render(
      createElement(VoicePanel, {
        controller: controller as unknown as VoiceController,
        state: voice,
        mobile: false,
        done: done ? createElement("span", null, done) : undefined,
      }),
    );

  it("renders nothing when idle, and the consumer's result when done", () => {
    const controller = fakeController();
    expect(show(controller, state({})).textContent).toBe("");
    expect(show(controller, state({ phase: "done", raw: "x" }), "result here").textContent).toBe("result here");
    expect(show(controller, state({ phase: "done", raw: "x" })).textContent).toBe("");
  });

  it("shows progress for each phase with finish and cancel", () => {
    const controller = fakeController();
    expect(show(controller, state({ phase: "starting" })).textContent).toContain("正在打开麦克风");
    expect(show(controller, state({ phase: "recording", engine: "remote", streaming: false })).textContent).toContain("录音中，结束后识别");
    expect(show(controller, state({ phase: "recording", engine: "remote", streaming: true })).textContent).toContain("正在聆听");
    const container = show(controller, state({ phase: "recording", partial: "hello wor", limited: true }));
    expect(container.querySelector(".nx-voice-meter")).not.toBeNull();
    expect(container.textContent).toContain("hello wor");
    expect(container.textContent).toContain("已达到单次录音时长上限");
    act(() => button("完成").click());
    act(() => button("取消").click());
    expect(controller.stop).toHaveBeenCalledTimes(1);
    expect(controller.cancel).toHaveBeenCalledTimes(1);
    expect(show(controller, state({ phase: "transcribing" })).textContent).toContain("正在识别");
    const cleaning = show(controller, state({ phase: "cleaning", raw: "um the raw text" }));
    expect(cleaning.textContent).toContain("um the raw text");
    expect([...cleaning.querySelectorAll("button")].map((b) => b.textContent)).toEqual(["取消"]);
  });

  it("counts down to the length limit and says when silence ended the recording", () => {
    const controller = fakeController();
    const minute = show(controller, state({ phase: "recording", remaining: 42 }));
    expect(minute.textContent).toContain("还剩 42 秒");
    expect(minute.querySelector(".text-amber-300")).not.toBeNull();
    expect(show(controller, state({ phase: "recording", remaining: 8 })).querySelector(".text-red-300")?.textContent).toContain("还剩 8 秒");
    expect(show(controller, state({ phase: "transcribing", silenceStopped: true })).textContent).toContain("长时间没有声音");
  });

  it("shows an error with a link to the voice settings", () => {
    const controller = fakeController();
    const sections: string[] = [];
    const off = onSettingsSection((id) => sections.push(id));
    const container = show(controller, state({ phase: "error", error: { kind: "not-configured" } }));
    expect(container.querySelector('[role="alert"]')?.textContent).toContain("尚未配置语音识别服务");
    act(() => button("语音设置").click());
    off();
    expect(sections).toEqual(["settings-voice"]);
    expect(useUi.getState().workspaces.some((w) => w.panes.some((p) => p.tabs.some((tab) => tab.kind === "settings")))).toBe(true);
    act(() => button("关闭").click());
    expect(controller.reset).toHaveBeenCalledTimes(1);
  });

  it("offers no settings link for a refused microphone", () => {
    const container = show(fakeController(), state({ phase: "error", error: { kind: "denied" } }));
    expect(container.textContent).toContain("麦克风权限被拒绝");
    expect(container.textContent).not.toContain("语音设置");
  });
});

describe("voice messages", () => {
  it("explains every error kind, pointing mobile users to keyboard dictation", () => {
    const kinds = ["denied", "insecure", "unsupported", "no-device", "busy", "not-configured", "network", "empty", "no-speech", "provider"] as const;
    for (const kind of kinds) {
      expect(voiceErrorMessage({ kind }, false)).not.toBe("");
    }
    expect(voiceErrorMessage({ kind: "insecure" }, false)).toContain("HTTPS");
    expect(voiceErrorMessage({ kind: "unsupported" }, true)).toContain("听写");
    expect(voiceErrorMessage({ kind: "unsupported" }, false)).not.toContain("听写");
    expect(voiceErrorMessage({ kind: "not-configured" }, true)).toContain("听写");
    expect(voiceErrorMessage({ kind: "not-configured", detail: "后端说明" }, true)).toBe("后端说明");
    expect(voiceErrorMessage({ kind: "provider", detail: "HTTP 401" }, false)).toContain("HTTP 401");
    expect(voiceErrorMessage({ kind: "provider" }, false)).toBe("语音识别失败。");
    expect(voiceErrorMessage({ kind: "no-speech" }, false)).not.toBe(voiceErrorMessage({ kind: "empty" }, false));
  });

  it("links to settings only for errors fixed there", () => {
    expect(voiceErrorNeedsSettings({ kind: "not-configured" })).toBe(true);
    expect(voiceErrorNeedsSettings({ kind: "provider" })).toBe(true);
    expect(voiceErrorNeedsSettings({ kind: "network" })).toBe(true);
    expect(voiceErrorNeedsSettings({ kind: "denied" })).toBe(false);
    expect(voiceErrorNeedsSettings({ kind: "empty" })).toBe(false);
  });

  it("says why a transcript was not typed", () => {
    expect(terminalBlockMessage("detached")).toContain("无法输入");
    expect(terminalBlockMessage("takeover")).toContain("AI 正在接管");
    expect(terminalBlockMessage("copy-mode")).toContain("复制模式");
    expect(terminalBlockMessage("broadcast")).toContain("广播");
  });

  it("says why a tidied answer was not used", () => {
    expect(cleanupNoteMessage("rules")).toContain("规则");
    expect(cleanupNoteMessage("added_content")).toContain("添加了原话没有的内容");
    expect(cleanupNoteMessage("dropped_content")).toContain("丢失了较多内容");
    for (const reason of ["empty", "markup", "too_long", "not_a_command", "rejected"]) {
      expect(cleanupNoteMessage(reason)).toBe("AI 整理结果不可用，已保留原文。");
    }
    expect(cleanupNoteMessage("AI 整理超时")).toContain("AI 整理超时");
  });
});
