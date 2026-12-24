/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement, useRef } from "react";
import { act } from "react";
import { flush, mount, type MountedView } from "../reactTestUtils";

const mocks = vi.hoisted(() => ({
  settings: {
    provider: "browser",
    profileId: "",
    baseUrl: "",
    apiKey: "",
    appId: "",
    model: "",
    region: "",
    resourceId: "",
    language: "en",
    cleanup: "off",
    cleanupProfileId: "",
    chatStyle: "prompt",
    terminalStyle: "prompt",
    terminalEnter: false,
  },
  transcript: "",
}));

vi.mock("../../../features/voice/voiceApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../features/voice/voiceApi")>();
  return {
    ...actual,
    voiceProfileNotChosen: async () => false,
    voiceApi: {
      settings: vi.fn(async () => ({ ...mocks.settings })),
      start: vi.fn(),
      append: vi.fn(),
      stop: vi.fn(),
      cancel: vi.fn(async () => ({})),
      cleanup: vi.fn(),
    },
  };
});
vi.mock("../../../features/voice/browserSpeech", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../features/voice/browserSpeech")>();
  return {
    ...actual,
    browserSpeechAvailable: () => true,
    createBrowserRecognizer: () => ({ start: vi.fn(), stop: vi.fn(async () => mocks.transcript), abort: vi.fn() }),
  };
});

import { useTerminalVoice } from "../../../features/voice/TerminalVoice";
import type { TerminalHandle } from "../../../features/terminal/XtermView";
import { useUi } from "../../../app/store";

interface FakeHandle {
  paste: ReturnType<typeof vi.fn>;
  focus: ReturnType<typeof vi.fn>;
  bracketedPasteMode: () => boolean;
  copyModeActive: () => boolean;
}

let mounted: MountedView | undefined;
let start: (() => void) | null = null;
let broadcast = false;
let closed = false;

function Harness({ handle }: { handle: FakeHandle }) {
  const paneRef = useRef<HTMLDivElement>(null);
  const handleRef = useRef<TerminalHandle | null>(handle as unknown as TerminalHandle);
  const voice = useTerminalVoice({ paneRef, handleRef, kernelTabId: "k1", storeTabId: "t1", broadcastActive: () => broadcast, inputClosed: () => closed });
  start = voice.start;
  return createElement("div", { ref: paneRef }, voice.button, voice.overlay);
}

function fakeHandle(bracketed: boolean): FakeHandle {
  return { paste: vi.fn(), focus: vi.fn(), bracketedPasteMode: () => bracketed, copyModeActive: () => false };
}

async function speak(text: string) {
  mocks.transcript = text;
  await act(async () => {
    start!();
  });
  await flush();
  const button = mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Stop voice input"]');
  expect(button).not.toBeNull();
  // Keyboard activation toggles, like a click without a pointer.
  await act(async () => {
    button!.dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 0 }));
  });
  await flush();
  await flush();
}

beforeEach(() => {
  broadcast = false;
  closed = false;
  mocks.settings.terminalEnter = false;
  mocks.settings.terminalStyle = "prompt";
  useUi.setState({ takeover: null } as never);
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("terminal voice input", () => {
  it("types the final transcript through the paste path without pressing Enter", async () => {
    const handle = fakeHandle(true);
    mounted = mount(createElement(Harness, { handle }));
    await speak("run the failing test\x1b[2J");
    expect(handle.paste).toHaveBeenCalledTimes(1);
    expect(handle.paste).toHaveBeenCalledWith("run the failing test", false);
  });

  it("presses Enter only when the setting is on", async () => {
    mocks.settings.terminalEnter = true;
    const handle = fakeHandle(false);
    mounted = mount(createElement(Harness, { handle }));
    await speak("continue");
    expect(handle.paste).toHaveBeenCalledWith("continue", true);
  });

  it("does not type into a broadcast and keeps the text for copying", async () => {
    broadcast = true;
    const handle = fakeHandle(true);
    mounted = mount(createElement(Harness, { handle }));
    await speak("deploy it");
    expect(handle.paste).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("deploy it");
    expect(mounted.container.textContent).toContain("Command broadcast is on, and voice input is not written to several terminals at once");
  });

  it("does not type into a terminal that takes no input and keeps the text", async () => {
    closed = true;
    const handle = fakeHandle(true);
    mounted = mount(createElement(Harness, { handle }));
    await speak("still here");
    expect(handle.paste).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("still here");
    expect(mounted.container.textContent).toContain("The terminal cannot take input right now");
  });

  it("does not type while an AI takeover holds the terminal", async () => {
    useUi.setState({ takeover: { tabId: "k1", paused: false } } as never);
    const handle = fakeHandle(true);
    mounted = mount(createElement(Harness, { handle }));
    await speak("hello");
    expect(handle.paste).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("AI is taking over this terminal");
  });

  it("holds a generated command for review instead of typing it", async () => {
    mocks.settings.terminalStyle = "command";
    const handle = fakeHandle(true);
    mounted = mount(createElement(Harness, { handle }));
    await speak("list files");
    expect(handle.paste).not.toHaveBeenCalled();
    const insert = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent === "Insert into terminal");
    expect(insert).toBeDefined();
    await act(async () => {
      insert!.click();
    });
    await flush();
    expect(handle.paste).toHaveBeenCalledWith("list files", false);
  });
});

