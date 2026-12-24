/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, mount, setInputValue, type MountedView } from "../reactTestUtils";
import type { VoiceConfig, VoiceProfile, VoiceSettings } from "../../../features/voice/voiceApi";

const mocks = vi.hoisted(() => ({
  get: vi.fn(),
  saveProfile: vi.fn(),
  deleteProfile: vi.fn(),
  saveOptions: vi.fn(),
  overview: vi.fn(),
}));

vi.mock("../../../features/voice/voiceApi", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../../features/voice/voiceApi")>()),
  voiceConfigApi: { get: mocks.get, saveProfile: mocks.saveProfile, deleteProfile: mocks.deleteProfile, saveOptions: mocks.saveOptions },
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
    createElement("button", { type: "button", "data-testid": "fake-voice-test", onClick: () => onVerified("tok-1", draft) }, "模拟测试成功"),
}));

import { VoiceInputCard, voiceAudioDestination } from "../../../features/settings/VoiceInputCard";
import { emptyVoiceProfile, noVoiceProfileChosen, VOICE_MASKED_KEY } from "../../../features/voice/voiceApi";
import { useUi } from "../../../app/store";
import { SETTINGS_ITEMS } from "../../../features/settings/settingsIndex";
import type { ModelProfile } from "../../../ipc/commands";

const STORED: VoiceProfile = {
  ...emptyVoiceProfile(),
  id: "vp-1",
  name: "Qwen",
  provider: "dashscope",
  apiKey: VOICE_MASKED_KEY,
  language: "zh",
};
const SECOND: VoiceProfile = { ...emptyVoiceProfile(), id: "vp-2", name: "Local Whisper", provider: "openai", baseUrl: "http://127.0.0.1:8000/v1" };
function config(overrides: Partial<VoiceConfig> = {}, profiles: VoiceProfile[] = [STORED]): VoiceConfig {
  return {
    profiles,
    preferences: { hotwords: [], corrections: [], cleanup: "ask", cleanupProfileId: "", chatStyle: "prompt", terminalStyle: "prompt", terminalEnter: false, useContext: false, retryAttempts: 3 },
    device: { defaultProfileId: profiles[0]?.id ?? "", chatProfileId: "", terminalProfileId: "", silenceThresholdDb: -50, silenceAutoStopSeconds: 6, maxRecordingSeconds: 0, endSilenceMs: 800, sounds: false },
    ...overrides,
  };
}
const PROFILES = [
  { id: "p-openai", name: "GPT", baseUrl: "https://api.openai.com/v1" },
  { id: "p-qwen", name: "Qwen", baseUrl: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1" },
  { id: "p-claude", name: "Claude", baseUrl: "https://api.anthropic.com", provider: "anthropic" },
] as unknown as ModelProfile[];

let mounted: MountedView | undefined;
const select = (label: string) => mounted!.container.querySelector<HTMLSelectElement>(`select[aria-label="${label}"]`)!;
const input = (label: string) => mounted!.container.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`);
const saveProfileButton = () => mounted!.container.querySelector<HTMLButtonElement>('button[data-action="save-voice-profile"]')!;
const saveOptionsButton = () => mounted!.container.querySelector<HTMLButtonElement>('button[data-action="save-voice-options"]')!;
const profileRow = (id: string) => mounted!.container.querySelector<HTMLElement>(`li[data-voice-profile="${id}"]`)!;
const rowButton = (id: string, text: string) => [...profileRow(id).querySelectorAll("button")].find((b) => b.textContent === text)!;
const fakeTest = () => mounted!.container.querySelector<HTMLButtonElement>('button[data-testid="fake-voice-test"]')!;
function choose(label: string, value: string) {
  act(() => {
    const element = select(label);
    element.value = value;
    element.dispatchEvent(new Event("change", { bubbles: true }));
  });
}
async function click(button: HTMLButtonElement) {
  await act(async () => button.click());
  await flush();
}

beforeEach(() => {
  mocks.get.mockReset().mockResolvedValue(config());
  mocks.saveProfile.mockReset().mockImplementation(async (profile: VoiceProfile, token?: string) => {
    const id = profile.id || "vp-new";
    const saved = { ...profile, id, apiKey: profile.apiKey ? VOICE_MASKED_KEY : "", verified: !!token };
    return { id, config: config({}, [saved]) };
  });
  mocks.deleteProfile.mockReset();
  mocks.saveOptions.mockReset().mockImplementation(async (preferences, device) => ({ ...config(), preferences, device }));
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

const advancedToggle = () => mounted!.container.querySelector<HTMLButtonElement>('button[data-advanced-toggle="voice-advanced"]')!;
function openAdvanced() {
  if (advancedToggle().getAttribute("aria-expanded") === "false") act(() => advancedToggle().click());
}

describe("voice input settings card", () => {
  it("counts a profile chosen for one scene only for that scene", () => {
    const none = { ...config(), device: { ...config().device, defaultProfileId: "", chatProfileId: "vp-1" } };
    expect(noVoiceProfileChosen(none, "chat")).toBe(false);
    expect(noVoiceProfileChosen(none, "terminal")).toBe(true);
    expect(noVoiceProfileChosen(config(), "terminal")).toBe(false);
    expect(noVoiceProfileChosen({ ...none, profiles: [] }, "terminal")).toBe(false);
  });

  it("says that a profile that arrived by sync has to be chosen on this device", async () => {
    await open();
    expect(mounted!.container.textContent).not.toContain("None of these profiles is used on this device yet");
    mounted!.unmount();
    mocks.get.mockResolvedValue({ ...config(), device: { ...config().device, defaultProfileId: "" } });
    await open();
    expect(mounted!.container.textContent).toContain("None of these profiles is used on this device yet");
    // Tidying up has no model either (activeId is null).
    expect(mounted!.container.textContent).toContain("No AI model is chosen on this device yet");
  });

  it("lists the profiles and edits the default one, showing where the audio goes", async () => {
    await open();
    expect(profileRow("vp-1").textContent).toContain("Qwen");
    expect(profileRow("vp-1").textContent).toContain("Default");
    expect(input("Profile name")?.value).toBe("Qwen");
    expect(select("Recognition service").value).toBe("dashscope");
    expect(select("Recognition language").value).toBe("zh");
    expect(input("API Key")?.value).toBe(VOICE_MASKED_KEY);
    expect(mounted!.container.textContent).toContain("dashscope.aliyuncs.com");
    // Only DashScope profiles can lend their key to DashScope.
    expect([...select("Key source").options].map((o) => o.value)).toEqual(["", "p-qwen"]);
    expect(saveProfileButton().disabled).toBe(true);
    expect(saveOptionsButton().disabled).toBe(true);
  });

  it("marks profiles and shared options as synced and the scene choice and levels as kept on the device", async () => {
    await open();
    const scopes = [...mounted!.container.querySelectorAll("[data-sync-scope]")].map((node) => node.getAttribute("data-sync-scope"));
    expect(scopes.filter((scope) => scope === "sync")).toHaveLength(2);
    // The desktop build of the test environment shows the device badge; browser mode keeps it per account.
    expect(scopes.every((scope) => scope === "sync" || scope === "local")).toBe(true);
  });

  it("saves a profile edit with the masked key kept", async () => {
    await open();
    setInputValue(input("Profile name")!, "Qwen intl");
    choose("Region", "intl");
    await click(saveProfileButton());
    expect(mocks.saveProfile).toHaveBeenCalledWith(expect.objectContaining({ id: "vp-1", name: "Qwen intl", region: "intl", apiKey: VOICE_MASKED_KEY }), undefined);
    expect(saveProfileButton().disabled).toBe(true);
  });

  it("adds a profile from an empty form", async () => {
    await open();
    await click([...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "Add profile")!);
    expect(input("Profile name")?.value).toBe("");
    expect(select("Recognition service").value).toBe("browser");
    choose("Recognition service", "deepgram");
    setInputValue(input("API Key")!, "dg-key");
    await click(saveProfileButton());
    expect(mocks.saveProfile).toHaveBeenCalledWith(expect.objectContaining({ id: "", provider: "deepgram", apiKey: "dg-key" }), undefined);
    expect(input("Profile name")).not.toBeNull();
    expect(select("Recognition service").value).toBe("deepgram");
  });

  it("sets another profile as default and deletes one after confirmation", async () => {
    mocks.get.mockResolvedValue(config({}, [STORED, SECOND]));
    mocks.saveOptions.mockImplementation(async (preferences, device) => ({ ...config({}, [STORED, SECOND]), preferences, device }));
    mocks.deleteProfile.mockResolvedValue(config({}, [SECOND]));
    await open();
    await click(rowButton("vp-2", "Set as default"));
    expect(mocks.saveOptions).toHaveBeenCalledWith(expect.objectContaining({ cleanup: "ask" }), expect.objectContaining({ defaultProfileId: "vp-2" }));
    expect(profileRow("vp-2").textContent).toContain("Default");
    await click(rowButton("vp-1", "Delete"));
    expect(mocks.deleteProfile).not.toHaveBeenCalled();
    await click(rowButton("vp-1", "Confirm delete"));
    expect(mocks.deleteProfile).toHaveBeenCalledWith("vp-1");
    expect(mounted!.container.querySelector('li[data-voice-profile="vp-1"]')).toBeNull();
  });

  it("picks a profile per scene, defaulting to the default profile", async () => {
    mocks.get.mockResolvedValue(config({}, [STORED, SECOND]));
    await open();
    expect(select("Profile for terminals").value).toBe("");
    expect([...select("Profile for terminals").options].map((o) => o.value)).toEqual(["", "vp-1", "vp-2"]);
    choose("Profile for terminals", "vp-2");
    await click(saveOptionsButton());
    expect(mocks.saveOptions).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ terminalProfileId: "vp-2", chatProfileId: "", defaultProfileId: "vp-1" }));
  });

  it("drops the stored key when switching to another service and restores it when switching back", async () => {
    await open();
    choose("Recognition service", "volcengine");
    expect(input("API Key")?.value).toBe("");
    expect(mounted!.container.textContent).toContain("openspeech.bytedance.com");
    expect(mounted!.container.textContent).not.toContain("Clear the saved key");
    choose("Recognition service", "dashscope");
    expect(input("API Key")?.value).toBe(VOICE_MASKED_KEY);
    choose("Recognition service", "volcengine");
    await click(saveProfileButton());
    expect(mocks.saveProfile).toHaveBeenCalledWith(expect.objectContaining({ provider: "volcengine", apiKey: "" }), undefined);
  });

  it("fills an OpenAI-compatible preset and hides the key when a profile lends its own", async () => {
    await open();
    choose("Recognition service", "openai");
    act(() => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "Groq")!.click());
    expect(input("Endpoint URL")?.value).toBe("https://api.groq.com/openai/v1");
    expect(input("Transcription model")?.value).toBe("whisper-large-v3-turbo");
    expect(mounted!.container.textContent).toContain("api.groq.com");
    expect([...select("Key source").options].map((o) => o.value)).toEqual(["", "p-openai"]);
    choose("Key source", "p-openai");
    expect(input("API Key")).toBeNull();
    expect(input("Endpoint URL")).toBeNull();
    expect(mounted!.container.textContent).toContain("api.openai.com");
  });

  it("sets up Deepgram with its own key and a model, without the old service's model", async () => {
    await open();
    choose("Recognition service", "openai");
    setInputValue(input("Transcription model")!, "whisper-1");
    choose("Recognition service", "deepgram");
    expect(mounted!.container.querySelector('select[aria-label="Key source"]')).toBeNull();
    expect(input("Recognition model")?.value).toBe("");
    setInputValue(input("API Key")!, "dg-key");
    setInputValue(input("Recognition model")!, "nova-2");
    await click(saveProfileButton());
    expect(mocks.saveProfile).toHaveBeenCalledWith(expect.objectContaining({ provider: "deepgram", apiKey: "dg-key", model: "nova-2", profileId: "" }), undefined);
  });

  it("sets up AssemblyAI with its own key and an optional model", async () => {
    await open();
    choose("Recognition service", "assemblyai");
    expect(mounted!.container.querySelector('select[aria-label="Key source"]')).toBeNull();
    expect(input("Recognition model")?.placeholder).toBe("universal-3-6-pro");
    setInputValue(input("API Key")!, "aai-key");
    await click(saveProfileButton());
    expect(mocks.saveProfile).toHaveBeenCalledWith(expect.objectContaining({ provider: "assemblyai", apiKey: "aai-key", model: "" }), undefined);
  });

  it("edits the upload attempts within its range as a shared option", async () => {
    await open();
    openAdvanced();
    expect(input("Attempts when an upload fails")?.value).toBe("3");
    setInputValue(input("Attempts when an upload fails")!, "9");
    act(() => {
      input("Attempts when an upload fails")!.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
    });
    expect(input("Attempts when an upload fails")?.value).toBe("5");
    setInputValue(input("Attempts when an upload fails")!, "1");
    await click(saveOptionsButton());
    expect(mocks.saveOptions).toHaveBeenCalledWith(expect.objectContaining({ retryAttempts: 1 }), expect.anything());
  });

  it("edits the device's recording levels and keeps 0 as auto-stop off", async () => {
    await open();
    openAdvanced();
    expect(input("Silence threshold (dBFS)")?.value).toBe("-50");
    expect(input("Auto-stop on silence (seconds)")?.value).toBe("6");
    setInputValue(input("Silence threshold (dBFS)")!, "-35");
    setInputValue(input("Auto-stop on silence (seconds)")!, "0");
    expect(input("Maximum recording length (seconds)")?.value).toBe("0");
    setInputValue(input("Maximum recording length (seconds)")!, "120");
    expect(input("Sentence pause (ms)")?.value).toBe("800");
    setInputValue(input("Sentence pause (ms)")!, "100");
    act(() => {
      input("Sentence pause (ms)")!.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
    });
    expect(input("Sentence pause (ms)")?.value).toBe("300");
    setInputValue(input("Sentence pause (ms)")!, "1500");
    act(() => input("Cue sounds")!.click());
    expect(mounted!.container.textContent).toContain("currently used only by Volcengine");
    act(() => input("Use context")!.click());
    await click(saveOptionsButton());
    expect(mocks.saveOptions).toHaveBeenCalledWith(
      expect.objectContaining({ useContext: true }),
      expect.objectContaining({ silenceThresholdDb: -35, silenceAutoStopSeconds: 0, maxRecordingSeconds: 120, endSilenceMs: 1500, sounds: true }),
    );
  });

  it("keeps unsaved option edits when a profile is saved", async () => {
    await open();
    act(() => input("Press Enter after inserting")!.click());
    choose("Region", "intl");
    await click(saveProfileButton());
    expect(input("Press Enter after inserting")!.checked).toBe(true);
    expect(saveOptionsButton().disabled).toBe(false);
  });

  it("marks a tested profile verified, saving it at once when nothing else changed", async () => {
    await open();
    const badge = () => mounted!.container.querySelector('[data-testid="voice-verified"]')!.textContent;
    expect(badge()).toBe("Not verified");
    await click(fakeTest());
    expect(mocks.saveProfile).toHaveBeenCalledWith(expect.objectContaining({ id: "vp-1", provider: "dashscope" }), "tok-1");
    expect(badge()).toBe("Verified");
    // Changing what was tested makes it untested again.
    choose("Region", "intl");
    expect(badge()).toBe("Not verified");
    choose("Region", "");
    expect(badge()).toBe("Verified");
  });

  it("tests the edited profile's stored key and keeps the token of unsaved values for the next save", async () => {
    await open();
    choose("Region", "intl");
    const tested = vi.fn();
    mocks.saveProfile.mockImplementationOnce(async (profile: VoiceProfile, token?: string) => {
      tested(profile, token);
      return { id: "vp-1", config: config({}, [{ ...profile, verified: !!token }]) };
    });
    await click(fakeTest());
    expect(mocks.saveProfile).not.toHaveBeenCalled();
    expect(mounted!.container.querySelector('[data-testid="voice-verified"]')!.textContent).toBe("Verified");
    await click(saveProfileButton());
    expect(tested).toHaveBeenCalledWith(expect.objectContaining({ region: "intl" }), "tok-1");
  });

  it("edits hotwords one per line and the correction table", async () => {
    await open();
    const area = mounted!.container.querySelector<HTMLTextAreaElement>('textarea[aria-label="Hotwords"]')!;
    setInputValue(area, "NexTerm\nkubectl\n");
    expect(area.value).toBe("NexTerm\nkubectl\n");
    const add = () => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "Add correction")!;
    act(() => add().click());
    act(() => add().click());
    setInputValue(input("Correction 1: recognized as")!, "cube cuttle");
    setInputValue(input("Correction 1: change to")!, "kubectl");
    setInputValue(input("Correction 2: recognized as")!, "drop me");
    act(() => (mounted!.container.querySelector('button[aria-label="Delete correction 2"]') as HTMLButtonElement).click());
    expect(input("Correction 2: recognized as")).toBeNull();
    await click(saveOptionsButton());
    expect(mocks.saveOptions).toHaveBeenCalledWith(
      expect.objectContaining({ hotwords: ["NexTerm", "kubectl", ""], corrections: [{ from: "cube cuttle", to: "kubectl" }] }),
      expect.anything(),
    );
  });

  it("shows a stored key like the AI model key field and clears it on request", async () => {
    await open();
    const key = input("API Key")!;
    expect(key.type).toBe("password");
    const eye = mounted!.container.querySelector<HTMLButtonElement>('button[title="A saved key cannot be viewed, only replaced"]');
    expect(eye?.disabled).toBe(true);
    act(() => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "Clear the saved key")!.click());
    expect(input("API Key")!.value).toBe("");
    expect(mounted!.container.textContent).not.toContain("Clear the saved key");
    setInputValue(input("API Key")!, "sk-new");
    await click(saveProfileButton());
    expect(mocks.saveProfile).toHaveBeenCalledWith(expect.objectContaining({ apiKey: "sk-new" }), undefined);
  });

  it("replaces the stored key with what is typed into the mask, without the mask characters", async () => {
    await open();
    setInputValue(input("API Key")!, `${VOICE_MASKED_KEY}sk-typed`);
    expect(input("API Key")!.value).toBe("sk-typed");
    await click(saveProfileButton());
    expect(mocks.saveProfile).toHaveBeenCalledWith(expect.objectContaining({ apiKey: "sk-typed" }), undefined);
  });

  it("starts with a new browser profile when none exists and explains its privacy", async () => {
    mocks.get.mockResolvedValue(config({ preferences: { ...config().preferences, cleanup: "off" } }, []));
    await open();
    expect(mounted!.container.querySelector("li[data-voice-profile]")).toBeNull();
    expect(select("Recognition service").value).toBe("browser");
    expect(input("API Key")).toBeNull();
    expect(mounted!.container.textContent).toContain("Chrome sends it to Google");
    expect(mounted!.container.textContent).not.toContain("AI cleanup sends the recognized text");
    expect(select("Model used for cleanup").disabled).toBe(true);
    expect(saveProfileButton().disabled).toBe(false);
  });

  it("keeps the search anchors of every voice setting in the card, the advanced ones once the panel opens", async () => {
    await open();
    const items = SETTINGS_ITEMS.filter((item) => item.section === "settings-voice");
    expect(items.map((item) => item.id)).toEqual(expect.arrayContaining(["voice-profiles", "voice-chat-profile", "voice-terminal-profile"]));
    for (const item of items) {
      const anchor = mounted!.container.querySelector(`[data-setting="${item.id}"]`);
      if (item.panel) expect(anchor, item.id).toBeNull();
      else expect(anchor, item.id).not.toBeNull();
    }
    openAdvanced();
    const panel = mounted!.container.querySelector('[data-advanced-panel="voice-advanced"]')!;
    for (const item of items) {
      const anchor = mounted!.container.querySelector(`[data-setting="${item.id}"]`);
      expect(anchor, item.id).not.toBeNull();
      expect(panel.contains(anchor), item.id).toBe(item.panel === "voice-advanced");
    }
  });

  it("collapses the tuning options under Advanced settings and keeps everyday options visible", async () => {
    await open();
    const toggle = advancedToggle();
    expect(toggle.textContent).toBe("Advanced settings");
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(mounted!.container.querySelector('[data-advanced-panel="voice-advanced"]')).toBeNull();
    for (const label of ["Attempts when an upload fails", "Silence threshold (dBFS)", "Maximum recording length (seconds)", "Sentence pause (ms)", "Auto-stop on silence (seconds)", "Cue sounds"]) {
      expect(input(label), label).toBeNull();
    }
    for (const label of ["Press Enter after inserting", "Use context"]) expect(input(label), label).not.toBeNull();
    expect(select("AI cleanup")).not.toBeNull();
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const panel = document.getElementById(toggle.getAttribute("aria-controls")!);
    expect(panel?.getAttribute("data-advanced-panel")).toBe("voice-advanced");
    // The upload attempts follow the account; the recording levels belong to this device.
    expect(panel!.querySelector('[data-setting="voice-retry"] [data-sync-scope="sync"]')).not.toBeNull();
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(input("Cue sounds")).toBeNull();
  });

  it("counts the stored advanced options that differ from their defaults on the collapsed toggle", async () => {
    await open();
    expect(mounted!.container.querySelector("[data-advanced-changed]")).toBeNull();
    mounted!.unmount();
    mocks.get.mockResolvedValue(
      config({
        preferences: { ...config().preferences, retryAttempts: 5 },
        device: { ...config().device, sounds: true, endSilenceMs: 1200 },
      }),
    );
    await open();
    const indicator = mounted!.container.querySelector<HTMLElement>("[data-advanced-changed]")!;
    expect(indicator.getAttribute("data-advanced-changed")).toBe("3");
    expect(indicator.textContent).toContain("Changed settings: 3");
    expect(advancedToggle().getAttribute("aria-describedby")).toBe(indicator.id);
    // An unsaved edit back to the default is counted too, so the mark follows the form.
    openAdvanced();
    act(() => input("Cue sounds")!.click());
    act(() => advancedToggle().click());
    expect(mounted!.container.querySelector("[data-advanced-changed]")?.getAttribute("data-advanced-changed")).toBe("2");
  });

  it("keeps unsaved option edits when another profile becomes the default", async () => {
    mocks.get.mockResolvedValue(config({}, [STORED, SECOND]));
    mocks.saveOptions.mockImplementation(async (preferences, device) => ({ ...config({}, [STORED, SECOND]), preferences, device }));
    await open();
    openAdvanced();
    setInputValue(input("Silence threshold (dBFS)")!, "-35");
    act(() => input("Press Enter after inserting")!.click());
    await click(rowButton("vp-2", "Set as default"));
    // Only the default was saved; the edits stay in the form, still unsaved.
    expect(mocks.saveOptions).toHaveBeenCalledWith(expect.objectContaining({ terminalEnter: false }), expect.objectContaining({ defaultProfileId: "vp-2", silenceThresholdDb: -50 }));
    expect(input("Silence threshold (dBFS)")!.value).toBe("-35");
    expect(input("Press Enter after inserting")!.checked).toBe(true);
    await click(saveOptionsButton());
    expect(mocks.saveOptions).toHaveBeenLastCalledWith(expect.objectContaining({ terminalEnter: true }), expect.objectContaining({ defaultProfileId: "vp-2", silenceThresholdDb: -35 }));
  });

  it("reports a failed load and retries", async () => {
    mocks.get.mockRejectedValueOnce(new Error("offline"));
    await open();
    expect(mounted!.container.querySelector('[role="alert"]')?.textContent).toContain("offline");
    expect(mounted!.container.querySelector("fieldset")!.disabled).toBe(true);
    await act(async () => [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent === "Retry")!.click());
    await flush();
    expect(mounted!.container.querySelector('[role="alert"]')).toBeNull();
    expect(mounted!.container.querySelector("fieldset")!.disabled).toBe(false);
  });

  it("reports a failed save", async () => {
    const pushToast = vi.spyOn(useUi.getState(), "pushToast");
    useUi.setState({ pushToast } as never);
    mocks.saveProfile.mockRejectedValueOnce(new Error("vault locked"));
    await open();
    choose("Recognition language", "en");
    await click(saveProfileButton());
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
