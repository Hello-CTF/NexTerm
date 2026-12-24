/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement, useRef, useState } from "react";
import { flush, mount, type MountedView } from "../reactTestUtils";

const mocks = vi.hoisted(() => ({
  settings: { provider: "browser", language: "en", cleanup: "off", chatStyle: "prompt", terminalStyle: "prompt", terminalEnter: false },
  transcript: "",
  cleanup: vi.fn(),
}));

vi.mock("../../../features/voice/voiceApi", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../features/voice/voiceApi")>()),
  voiceProfileNotChosen: async () => false,
  voiceApi: {
    settings: vi.fn(async () => ({ ...mocks.settings })),
    start: vi.fn(),
    append: vi.fn(),
    stop: vi.fn(),
    cancel: vi.fn(async () => ({})),
    cleanup: mocks.cleanup,
  },
}));
vi.mock("../../../features/voice/browserSpeech", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../features/voice/browserSpeech")>()),
  browserSpeechAvailable: () => true,
  createBrowserRecognizer: () => ({ start: vi.fn(), stop: vi.fn(async () => mocks.transcript), abort: vi.fn() }),
}));

import { useComposerVoice } from "../../../features/voice/ComposerVoice";

let mounted: MountedView | undefined;

function Harness({ initial }: { initial: string }) {
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const [input, setInput] = useState(initial);
  const voice = useComposerVoice({ inputRef, setInput, touch: true, mobile: false });
  return createElement(
    "div",
    null,
    voice.panel,
    createElement("textarea", { ref: inputRef, value: input, onChange: (event: { target: { value: string } }) => setInput(event.target.value) }),
    voice.button,
  );
}

const textarea = () => mounted!.container.querySelector("textarea")!;
function button(label: string): HTMLButtonElement {
  const found = [...mounted!.container.querySelectorAll("button")].find(
    (item) => item.getAttribute("aria-label") === label || item.textContent?.trim() === label,
  );
  if (!found) throw new Error(`button ${label} not found`);
  return found;
}
async function click(label: string) {
  await act(async () => {
    button(label).dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 0 }));
  });
  await flush();
  await flush();
}
async function speak(text: string) {
  mocks.transcript = text;
  await click("Voice input");
  await click("Stop voice input");
}

beforeEach(() => {
  mocks.settings.cleanup = "off";
  mocks.cleanup.mockReset().mockResolvedValue({ text: "Fix the login bug.", applied: true });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("composer voice input", () => {
  it("puts the transcript into the message field after existing text", async () => {
    mounted = mount(createElement(Harness, { initial: "please" }));
    textarea().setSelectionRange(6, 6);
    await speak("fix the login bug");
    expect(textarea().value).toBe("please fix the login bug");
    expect(mounted.container.textContent).toContain("Put the voice text into the input box");
    await click("Close");
    expect(mounted.container.querySelector(".nx-voice-panel")).toBeNull();
  });

  it("tidies automatically and switches between the tidied and raw text in place", async () => {
    mocks.settings.cleanup = "auto";
    mounted = mount(createElement(Harness, { initial: "" }));
    await speak("um fix the the login bug");
    expect(mocks.cleanup).toHaveBeenCalledWith("um fix the the login bug", "chat", "prompt");
    expect(textarea().value).toBe("Fix the login bug.");
    await click("Original");
    expect(textarea().value).toBe("um fix the the login bug");
    await click("Cleaned up");
    expect(textarea().value).toBe("Fix the login bug.");
  });

  it("tidies on request in ask mode and replaces the inserted text", async () => {
    mocks.settings.cleanup = "ask";
    mounted = mount(createElement(Harness, { initial: "" }));
    await speak("um fix the the login bug");
    expect(mocks.cleanup).not.toHaveBeenCalled();
    expect(textarea().value).toBe("um fix the the login bug");
    await click("AI cleanup");
    expect(textarea().value).toBe("Fix the login bug.");
  });

  it("keeps the raw text and says why when the tidied answer is rejected", async () => {
    mocks.settings.cleanup = "auto";
    mocks.cleanup.mockResolvedValueOnce({ text: "", applied: false, reason: "dropped_content" });
    mounted = mount(createElement(Harness, { initial: "" }));
    await speak("a long instruction that lost words");
    expect(textarea().value).toBe("a long instruction that lost words");
    expect(mounted.container.textContent).toContain("lost a lot of content");
    expect([...mounted.container.querySelectorAll("button")].some((b) => b.textContent?.trim() === "AI cleanup")).toBe(false);
  });
});
