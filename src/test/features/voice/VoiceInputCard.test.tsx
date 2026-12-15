/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, mount, setInputValue, type MountedView } from "../reactTestUtils";
import type { VoiceSettings } from "../../../features/voice/voiceApi";

const mocks = vi.hoisted(() => ({
  settings: vi.fn(),
  save: vi.fn(),
  overview: vi.fn(),
}));

vi.mock("../../../features/voice/voiceApi", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../features/voice/voiceApi")>()),
  voiceApi: { settings: mocks.settings, saveSettings: mocks.save },
}));
vi.mock("../../../ipc/commands", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../ipc/commands")>()),
  modelApi: { overview: mocks.overview },
}));
// A native select stands in for the custom listbox so a test can choose an option directly.
vi.mock("../../../ui/Select", () => ({
  Select: ({ ariaLabel, value, options, onChange, disabled }: {
    ariaLabel: string;
    value: string;
    options: { value: string; label: string }[];
    onChange: (value: string) => void;
    disabled?: boolean;
  }) =>
    createElement(
      "select",
      { "aria-label": ariaLabel, value, disabled, onChange: (event: { target: { value: string } }) => onChange(event.target.value) },
      options.map((option) => createElement("option", { key: option.value, value: option.value }, option.label)),
    ),
}));

// The test control records through the microphone; here it only reports a successful test of what it was given.
vi.mock("../../../features/voice/VoiceTest", () => ({
  VoiceTestControl: ({ draft, onVerified }: { draft: VoiceSettings; onVerified: (token: string, tested: VoiceSettings) => void }) =>
    createElement("button", { type: "button", onClick: () => onVerified("tok-1", draft) }, "模拟测试成功"),
}));

import { VoiceInputCard, voiceAudioDestination } from "../../../features/settings/VoiceInputCard";
import { defaultVoiceSettings, onVoiceSettings, VOICE_MASKED_KEY } from "../../../features/voice/voiceApi";
import { useUi } from "../../../app/store";
import type { ModelProfile } from "../../../ipc/commands";

const STORED: VoiceSettings = {
  ...defaultVoiceSettings(),
  provider: "dashscope",
  apiKey: VOICE_MASKED_KEY,
  language: "zh",
  cleanup: "ask",
};
const PROFILES = [
  { id: "p-openai", name: "GPT", baseUrl: "https://api.openai.com/v1" },
  { id: "p-qwen", name: "Qwen", baseUrl: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1" },
  { id: "p-claude", name: "Claude", baseUrl: "https://api.anthropic.com", provider: "anthropic" },
] as unknown as ModelProfile[];

let mounted: MountedView | undefined;
const select = (label: string) => mounted!.container.querySelector<HTMLSelectElement>(`select[aria-label="${label}"]`)!;
const input = (label: string) => mounted!.container.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`);
const saveButton = () => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "保存")!;
function choose(label: string, value: string) {
  act(() => {
    const element = select(label);
    element.value = value;
    element.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

beforeEach(() => {
  mocks.settings.mockReset().mockResolvedValue({ ...STORED });
  mocks.save.mockReset().mockImplementation(async (next: VoiceSettings) => ({ ...next, apiKey: next.apiKey ? VOICE_MASKED_KEY : "" }));
  mocks.overview.mockReset().mockResolvedValue({ profiles: PROFILES, activeId: null });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

async function open() {
  mounted = mount(createElement(VoiceInputCard));
  await flush();
}

describe("voice input settings card", () => {
  it("shows the stored settings and where the audio goes", async () => {
    await open();
    expect(select("识别服务").value).toBe("dashscope");
    expect(select("识别语言").value).toBe("zh");
    expect(input("API Key")?.value).toBe(VOICE_MASKED_KEY);
    expect(mounted!.container.textContent).toContain("dashscope.aliyuncs.com");
    expect(mounted!.container.textContent).toContain("不会保存到磁盘或日志");
    // Only DashScope profiles can lend their key to DashScope.
    expect([...select("密钥来源").options].map((o) => o.value)).toEqual(["", "p-qwen"]);
    expect(saveButton().disabled).toBe(true);
  });

  it("saves a change and tells open composers and terminals", async () => {
    const published = vi.fn();
    const off = onVoiceSettings(published);
    await open();
    choose("AI 整理", "auto");
    act(() => input("插入终端后按回车")!.click());
    expect(saveButton().disabled).toBe(false);
    await act(async () => saveButton().click());
    await flush();
    off();
    expect(mocks.save).toHaveBeenCalledWith(expect.objectContaining({ cleanup: "auto", terminalEnter: true, apiKey: VOICE_MASKED_KEY }));
    expect(published).toHaveBeenCalledWith(expect.objectContaining({ cleanup: "auto" }));
    expect(saveButton().disabled).toBe(true);
  });

  it("drops the stored key when switching to another service and restores it when switching back", async () => {
    await open();
    choose("识别服务", "volcengine");
    expect(input("API Key")?.value).toBe("");
    expect(mounted!.container.textContent).toContain("openspeech.bytedance.com");
    expect(mounted!.container.textContent).not.toContain("清除已保存的密钥");
    choose("识别服务", "dashscope");
    expect(input("API Key")?.value).toBe(VOICE_MASKED_KEY);
    choose("识别服务", "volcengine");
    await act(async () => saveButton().click());
    await flush();
    expect(mocks.save).toHaveBeenCalledWith(expect.objectContaining({ provider: "volcengine", apiKey: "" }));
  });

  it("fills an OpenAI-compatible preset and hides the key when a profile lends its own", async () => {
    await open();
    choose("识别服务", "openai");
    act(() => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "Groq")!.click());
    expect(input("接口地址")?.value).toBe("https://api.groq.com/openai/v1");
    expect(input("转写模型")?.value).toBe("whisper-large-v3-turbo");
    expect(mounted!.container.textContent).toContain("api.groq.com");
    expect([...select("密钥来源").options].map((o) => o.value)).toEqual(["", "p-openai"]);
    choose("密钥来源", "p-openai");
    expect(input("API Key")).toBeNull();
    expect(input("接口地址")).toBeNull();
    expect(mounted!.container.textContent).toContain("api.openai.com");
  });

  it("sets up Deepgram with its own key, a model and the pause, without the old service's model", async () => {
    await open();
    choose("识别服务", "openai");
    setInputValue(input("转写模型")!, "whisper-1");
    choose("识别服务", "deepgram");
    expect(mounted!.container.querySelector('select[aria-label="密钥来源"]')).toBeNull();
    expect(input("识别模型")?.value).toBe("");
    expect(input("断句停顿（毫秒）")?.value).toBe("800");
    setInputValue(input("API Key")!, "dg-key");
    setInputValue(input("识别模型")!, "nova-2");
    await act(async () => saveButton().click());
    await flush();
    expect(mocks.save).toHaveBeenCalledWith(expect.objectContaining({ provider: "deepgram", apiKey: "dg-key", model: "nova-2", profileId: "" }));
  });

  it("sets up AssemblyAI with its own key and an optional model", async () => {
    await open();
    choose("识别服务", "assemblyai");
    expect(mounted!.container.querySelector('select[aria-label="密钥来源"]')).toBeNull();
    expect(input("识别模型")?.placeholder).toBe("universal-3-6-pro");
    expect(input("断句停顿（毫秒）")?.value).toBe("800");
    setInputValue(input("API Key")!, "aai-key");
    await act(async () => saveButton().click());
    await flush();
    expect(mocks.save).toHaveBeenCalledWith(expect.objectContaining({ provider: "assemblyai", apiKey: "aai-key", model: "" }));
  });

  it("edits the upload attempts of an OpenAI-compatible service within its range", async () => {
    await open();
    expect(input("上传失败时的尝试次数")).toBeNull();
    choose("识别服务", "openai");
    // An upload has no pauses to detect.
    expect(input("断句停顿（毫秒）")).toBeNull();
    expect(input("上传失败时的尝试次数")?.value).toBe("3");
    setInputValue(input("上传失败时的尝试次数")!, "9");
    act(() => {
      input("上传失败时的尝试次数")!.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
    });
    expect(input("上传失败时的尝试次数")?.value).toBe("5");
    setInputValue(input("上传失败时的尝试次数")!, "1");
    await act(async () => saveButton().click());
    await flush();
    expect(mocks.save).toHaveBeenCalledWith(expect.objectContaining({ provider: "openai", retryAttempts: 1 }));
  });

  it("edits the silence gate and keeps 0 as auto-stop off", async () => {
    await open();
    expect(input("静音阈值（dBFS）")?.value).toBe("-50");
    expect(input("无声自动结束（秒）")?.value).toBe("6");
    setInputValue(input("静音阈值（dBFS）")!, "-35");
    setInputValue(input("无声自动结束（秒）")!, "0");
    expect(input("单次录音上限（秒）")?.value).toBe("0");
    setInputValue(input("单次录音上限（秒）")!, "120");
    expect(input("断句停顿（毫秒）")?.value).toBe("800");
    setInputValue(input("断句停顿（毫秒）")!, "100");
    act(() => {
      input("断句停顿（毫秒）")!.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
    });
    expect(input("断句停顿（毫秒）")?.value).toBe("300");
    setInputValue(input("断句停顿（毫秒）")!, "1500");
    act(() => input("提示音")!.click());
    expect(mounted!.container.textContent).toContain("仅火山引擎使用");
    act(() => input("使用上下文")!.click());
    await act(async () => saveButton().click());
    await flush();
    expect(mocks.save).toHaveBeenCalledWith(expect.objectContaining({ silenceThresholdDb: -35, silenceAutoStopSeconds: 0, maxRecordingSeconds: 120, endSilenceMs: 1500, sounds: true, useContext: true }));
  });

  it("marks a tested configuration verified, saving it at once when nothing else changed", async () => {
    await open();
    const badge = () => mounted!.container.querySelector('[data-testid="voice-verified"]')!.textContent;
    expect(badge()).toBe("未验证");
    mocks.save.mockImplementationOnce(async (next: VoiceSettings) => ({ ...next, verifyToken: undefined, verified: true }));
    await act(async () => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "模拟测试成功")!.click());
    await flush();
    expect(mocks.save).toHaveBeenCalledWith(expect.objectContaining({ verifyToken: "tok-1", provider: "dashscope" }));
    expect(badge()).toBe("已验证");
    // Changing what was tested makes it untested again.
    choose("地域", "intl");
    expect(badge()).toBe("未验证");
    choose("地域", "");
    expect(badge()).toBe("已验证");
  });

  it("keeps the token of a test of unsaved values for the next save", async () => {
    await open();
    choose("地域", "intl");
    await act(async () => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "模拟测试成功")!.click());
    await flush();
    expect(mocks.save).not.toHaveBeenCalled();
    expect(mounted!.container.querySelector('[data-testid="voice-verified"]')!.textContent).toBe("已验证");
    await act(async () => saveButton().click());
    await flush();
    expect(mocks.save).toHaveBeenCalledWith(expect.objectContaining({ region: "intl", verifyToken: "tok-1" }));
  });

  it("edits hotwords one per line and the correction table", async () => {
    await open();
    const area = mounted!.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="热词"]')!;
    setInputValue(area, "NexTerm\nkubectl\n");
    expect(area.value).toBe("NexTerm\nkubectl\n");
    const add = () => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "添加纠错")!;
    act(() => add().click());
    act(() => add().click());
    setInputValue(input("纠错 1：识别为")!, "cube cuttle");
    setInputValue(input("纠错 1：改为")!, "kubectl");
    setInputValue(input("纠错 2：识别为")!, "drop me");
    act(() => (mounted!.container.querySelector('button[aria-label="删除纠错 2"]') as HTMLButtonElement).click());
    expect(input("纠错 2：识别为")).toBeNull();
    await act(async () => saveButton().click());
    await flush();
    expect(mocks.save).toHaveBeenCalledWith(
      expect.objectContaining({ hotwords: ["NexTerm", "kubectl", ""], corrections: [{ from: "cube cuttle", to: "kubectl" }] }),
    );
  });

  it("clears a stored key on request and keeps it when the field is left empty", async () => {
    await open();
    const key = input("API Key")!;
    act(() => key.focus());
    expect(input("API Key")!.value).toBe("");
    act(() => key.blur());
    expect(input("API Key")!.value).toBe(VOICE_MASKED_KEY);
    act(() => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "清除已保存的密钥")!.click());
    expect(input("API Key")!.value).toBe("");
    setInputValue(input("API Key")!, "sk-new");
    await act(async () => saveButton().click());
    await flush();
    expect(mocks.save).toHaveBeenCalledWith(expect.objectContaining({ apiKey: "sk-new" }));
  });

  it("explains the browser engine's privacy and disables model choice when cleanup is off", async () => {
    mocks.settings.mockResolvedValue({ ...STORED, provider: "browser", apiKey: "", cleanup: "off" });
    await open();
    expect(input("API Key")).toBeNull();
    expect(mounted!.container.textContent).toContain("Chrome 会发送到 Google");
    expect(mounted!.container.textContent).not.toContain("AI 整理会把识别出的文字");
    expect(select("整理使用的模型").disabled).toBe(true);
  });

  it("reports a failed load and retries", async () => {
    mocks.settings.mockRejectedValueOnce(new Error("offline"));
    await open();
    expect(mounted!.container.querySelector('[role="alert"]')?.textContent).toContain("offline");
    expect(select("识别服务").disabled).toBe(false);
    expect(mounted!.container.querySelector("fieldset")!.disabled).toBe(true);
    await act(async () => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "重试")!.click());
    await flush();
    expect(mounted!.container.querySelector('[role="alert"]')).toBeNull();
    expect(mounted!.container.querySelector("fieldset")!.disabled).toBe(false);
  });

  it("reports a failed save", async () => {
    const pushToast = vi.spyOn(useUi.getState(), "pushToast");
    useUi.setState({ pushToast } as never);
    mocks.save.mockRejectedValueOnce(new Error("vault locked"));
    await open();
    choose("识别语言", "en");
    await act(async () => saveButton().click());
    await flush();
    expect(pushToast).toHaveBeenCalledWith("error", expect.stringContaining("vault locked"));
  });
});

describe("voiceAudioDestination", () => {
  const base = { ...STORED, apiKey: "" };
  it("names the host for each service", () => {
    expect(voiceAudioDestination({ ...base, provider: "openai" }, [])).toBe("api.openai.com");
    expect(voiceAudioDestination({ ...base, provider: "openai", baseUrl: "http://127.0.0.1:8000/v1" }, [])).toBe("127.0.0.1:8000");
    expect(voiceAudioDestination({ ...base, provider: "openai", baseUrl: "not a url" }, [])).toBe("not a url");
    expect(voiceAudioDestination({ ...base, provider: "dashscope", region: "intl" }, [])).toBe("dashscope-intl.aliyuncs.com");
    expect(voiceAudioDestination({ ...base, provider: "dashscope", profileId: "p-qwen" }, PROFILES)).toBe("dashscope-intl.aliyuncs.com");
    expect(voiceAudioDestination({ ...base, provider: "deepgram" }, [])).toBe("api.deepgram.com");
    expect(voiceAudioDestination({ ...base, provider: "assemblyai" }, [])).toBe("streaming.assemblyai.com");
    expect(voiceAudioDestination({ ...base, provider: "browser" }, [])).toBe("");
  });
});
