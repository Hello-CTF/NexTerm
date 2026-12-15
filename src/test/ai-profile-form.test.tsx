/** @vitest-environment jsdom */

import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import type { ModelProfile } from "../ipc/commands";
import { chooseSelectOption, click, clickButton, flush, mount, setInputValue, type MountedView } from "./features/reactTestUtils";

const mocks = vi.hoisted(() => ({
  overview: vi.fn(),
  save: vi.fn(),
  remove: vi.fn(),
  activate: vi.fn(),
  presets: vi.fn(),
  preset: vi.fn(),
  refresh: vi.fn(),
  test: vi.fn(),
  circuitStatus: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../ipc/commands", () => ({
  modelApi: {
    overview: mocks.overview,
    save: mocks.save,
    remove: mocks.remove,
    activate: mocks.activate,
    presets: mocks.presets,
    preset: mocks.preset,
    refresh: mocks.refresh,
    test: mocks.test,
    circuitStatus: mocks.circuitStatus,
  },
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: {},
}));
vi.mock("../ui/dialogs", () => ({ ask: mocks.ask }));

import { ModelManager } from "../features/ai/ModelPanel";
import { useUi } from "../app/store";
import { applyLocale } from "../i18n";
import enUi from "../i18n/locales/en/ui.json";

// English plural forms come from the en catalog, which the shared test setup does not load.
beforeAll(() => applyLocale("en", enUi as Parameters<typeof applyLocale>[1], {}));
afterAll(() => applyLocale("en", {}, {}));

function demoProfile(): ModelProfile {
  return {
    id: "m-deepseek",
    name: "DeepSeek 主力",
    baseUrl: "https://api.deepseek.com/v1",
    apiKey: "sk-demo-0000000000000000000000000000",
    model: "deepseek-chat",
    temperature: 0.3,
    contextWindow: 64000,
    proxy: null,
    stream: true,
  };
}

let view: MountedView | null = null;

function inputFor(label: string): HTMLInputElement {
  const l = [...view!.container.querySelectorAll("label")].find((x) =>
    x.textContent?.trim().startsWith(label),
  );
  const id = l?.htmlFor;
  const input = id ? view!.container.querySelector(`input[id="${id}"]`) : null;
  if (!input) throw new Error(`input not found for label: ${label}`);
  return input as HTMLInputElement;
}

async function mountManager(profile: ModelProfile): Promise<void> {
  mocks.overview.mockResolvedValue({ profiles: [profile], activeId: profile.id });
  view = mount(createElement(ModelManager));
  await flush();
  clickButton(view!.container, "Advanced parameters");
  await flush();
}

function savedPayload(): ModelProfile {
  expect(mocks.save).toHaveBeenCalledOnce();
  return mocks.save.mock.calls[0][0] as ModelProfile;
}

async function advance(ms: number): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

describe("ModelManager AI-1 profile fields", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.presets.mockResolvedValue([]);
    mocks.save.mockImplementation(async (p: ModelProfile) => ({ ...p, id: p.id || "new-id" }));
    mocks.ask.mockResolvedValue(true);
    mocks.circuitStatus.mockResolvedValue({ consecutiveFailures: 0, openUntil: null });
    useUi.setState({ pushToast: mocks.toast });
  });

  afterEach(() => {
    view?.unmount();
    view = null;
    vi.useRealTimers();
  });

  it("legacy profiles (demo shape without maxTokens/circuit-breaker fields) display unlimited output and preserve it on save", async () => {
    await mountManager(demoProfile());

    expect(inputFor("Max output").value).toBe("");

    const baseUrl = view!.container.querySelector(
      'input[placeholder="https://api.deepseek.com/v1"]',
    ) as HTMLInputElement;
    setInputValue(baseUrl, "https://new.example/v1");
    expect(view!.container.textContent).toContain("· unsaved changes");
    clickButton(view!.container, "Save");
    await flush();

    const payload = savedPayload();
    expect(payload).toMatchObject({ id: "m-deepseek", baseUrl: "https://new.example/v1" });
    expect(payload.maxTokens ?? null).toBeNull();
    expect(payload.circuitFailureThreshold ?? null).toBeNull();
    expect(payload.circuitCooldownSeconds ?? null).toBeNull();
  });

  it("setting maximum output marks the form dirty and saves the numeric value", async () => {
    await mountManager(demoProfile());

    setInputValue(inputFor("Max output"), "4096");
    expect(view!.container.textContent).toContain("· unsaved changes");
    clickButton(view!.container, "Save");
    await flush();

    expect(savedPayload()).toMatchObject({ id: "m-deepseek", maxTokens: 4096 });
  });

  it("clearing maximum output explicitly restores unlimited output", async () => {
    await mountManager({ ...demoProfile(), maxTokens: 4096 });
    expect(inputFor("Max output").value).toBe("4096");

    setInputValue(inputFor("Max output"), "");
    clickButton(view!.container, "Save");
    await flush();

    expect(savedPayload()).toMatchObject({ id: "m-deepseek", maxTokens: null });
  });

  it("invalid maximum-output input falls back to unlimited instead of writing garbage into the profile", async () => {
    await mountManager(demoProfile());

    const input = inputFor("Max output");
    setInputValue(input, "abc");
    expect(input.value).toBe("");
    setInputValue(input, "0");
    expect(input.value).toBe("");

    clickButton(view!.container, "Save");
    await flush();
    expect(savedPayload().maxTokens ?? null).toBeNull();
  });

  it("displays circuit-breaker settings from the profile (custom 3 failures / 60 seconds)", async () => {
    await mountManager({ ...demoProfile(), circuitFailureThreshold: 3, circuitCooldownSeconds: 60 });

    expect(inputFor("Auto-pause threshold").value).toBe("3");
    expect(inputFor("Auto-pause duration").value).toBe("60");
  });

  it("leaves circuit-breaker inputs empty when unconfigured and shows backend defaults as placeholders", async () => {
    await mountManager(demoProfile());

    expect(inputFor("Auto-pause threshold").value).toBe("");
    expect(inputFor("Auto-pause threshold").placeholder).toBe("Default 5");
    expect(inputFor("Auto-pause duration").value).toBe("");
    expect(inputFor("Auto-pause duration").placeholder).toBe("Default 300");
  });

  it("editing the circuit-breaker threshold marks the form dirty and saves the value", async () => {
    await mountManager(demoProfile());

    setInputValue(inputFor("Auto-pause threshold"), "7");
    expect(view!.container.textContent).toContain("· unsaved changes");
    clickButton(view!.container, "Save");
    await flush();

    expect(savedPayload()).toMatchObject({ id: "m-deepseek", circuitFailureThreshold: 7 });
  });

  it("saves the profile's redaction override and leaves it out while following the global switch", async () => {
    await mountManager({ ...demoProfile(), privacy: "off" });

    chooseSelectOption(view!.container, "AI data masking", "Always on");
    await flush();
    expect(view!.container.textContent).toContain("· unsaved changes");
    clickButton(view!.container, "Save");
    await flush();
    expect(savedPayload()).toMatchObject({ id: "m-deepseek", privacy: "on" });

    mocks.save.mockClear();
    chooseSelectOption(view!.container, "AI data masking", "Follow global setting");
    await flush();
    clickButton(view!.container, "Save");
    await flush();
    expect(savedPayload()).not.toHaveProperty("privacy");
  });

  it("switching to Anthropic shows its fields and saves the kind, thinking budget and no temperature", async () => {
    await mountManager({ ...demoProfile(), baseUrl: "" });
    expect(view!.container.querySelector('button[aria-label="Extended thinking"]')).toBeNull();

    chooseSelectOption(view!.container, "API type", "Anthropic");
    await flush();
    expect(inputFor("Base URL").value).toBe("https://api.anthropic.com");
    expect(view!.container.querySelector(`input[id="${inputFor("Model name").id}"]`)?.getAttribute("role")).toBe("combobox");
    expect(view!.container.textContent).not.toContain("Temperature");

    chooseSelectOption(view!.container, "Extended thinking", "Fixed budget (older models)");
    await flush();
    setInputValue(view!.container.querySelector('input[aria-label="Thinking budget (tokens)"]') as HTMLInputElement, "4096");
    clickButton(view!.container, "Save");
    await flush();

    const payload = savedPayload();
    expect(payload).toMatchObject({ provider: "anthropic", thinking: "budget", thinkingBudget: 4096, baseUrl: "https://api.anthropic.com" });
    expect(payload).not.toHaveProperty("temperature");
  });

  it("an OpenAI-compatible profile saves no Anthropic fields", async () => {
    await mountManager({ ...demoProfile(), provider: "anthropic", thinking: "off" });
    chooseSelectOption(view!.container, "API type", "OpenAI-compatible");
    await flush();
    expect(view!.container.querySelector('button[aria-label="Extended thinking"]')).toBeNull();
    clickButton(view!.container, "Save");
    await flush();

    const payload = savedPayload();
    expect(payload).not.toHaveProperty("provider");
    expect(payload).not.toHaveProperty("thinking");
    expect(payload).toMatchObject({ temperature: 0.3 });
  });

  it("new profiles start with unlimited output and empty circuit-breaker settings; circuit status is queried only after save", async () => {
    await mountManager(demoProfile());
    const callsBefore = mocks.circuitStatus.mock.calls.length;

    click(view!.container.querySelector('button[title="Add profile"]')!);
    await flush();

    // New profile params all default: advanced params collapsed, fields only visible after expanding
    expect(() => inputFor("Max output")).toThrow();
    clickButton(view!.container, "Advanced parameters");
    await flush();

    expect(inputFor("Max output").value).toBe("");
    expect(inputFor("Auto-pause threshold").value).toBe("");
    expect(inputFor("Auto-pause duration").value).toBe("");
    expect(view!.container.textContent).toContain("Pause status can be viewed after saving");
    expect(mocks.circuitStatus.mock.calls.length).toBe(callsBefore);
    for (const [id] of mocks.circuitStatus.mock.calls) expect(id).not.toBe("");

    clickButton(view!.container, "Save");
    await flush();

    const payload = savedPayload();
    expect(payload.maxTokens).toBeNull();
    expect(payload.circuitFailureThreshold).toBeNull();
    expect(payload.circuitCooldownSeconds).toBeNull();
  });

  it("reloads circuit-breaker status after save", async () => {
    await mountManager(demoProfile());
    expect(mocks.circuitStatus).toHaveBeenCalledTimes(1);

    const baseUrl = view!.container.querySelector(
      'input[placeholder="https://api.deepseek.com/v1"]',
    ) as HTMLInputElement;
    setInputValue(baseUrl, "https://new.example/v1");
    clickButton(view!.container, "Save");
    await flush();

    expect(mocks.circuitStatus).toHaveBeenCalledTimes(2);
    expect(mocks.circuitStatus).toHaveBeenLastCalledWith("m-deepseek");
  });
});

describe("ModelManager circuit runtime status", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.presets.mockResolvedValue([]);
    mocks.save.mockImplementation(async (p: ModelProfile) => ({ ...p, id: p.id || "new-id" }));
    mocks.ask.mockResolvedValue(true);
    useUi.setState({ pushToast: mocks.toast });
  });

  afterEach(() => {
    view?.unmount();
    view = null;
    vi.useRealTimers();
  });

  it("shows normal operation for a zero-valued runtime DTO", async () => {
    mocks.circuitStatus.mockResolvedValue({ consecutiveFailures: 0, openUntil: null });
    await mountManager(demoProfile());

    expect(mocks.circuitStatus).toHaveBeenCalledWith("m-deepseek");
    expect(view!.container.textContent).toContain("Running normally: no consecutive failures");
    expect(view!.container.textContent).not.toContain("retry");
  });

  it("shows consecutive failures and remaining cooldown while the circuit is open", async () => {
    mocks.circuitStatus.mockResolvedValue({
      consecutiveFailures: 5,
      openUntil: Date.now() + 240_000,
    });
    await mountManager(demoProfile());

    expect(view!.container.textContent).toContain("Paused: 5 consecutive failures; resumes automatically in 240 seconds");
  });

  it("decrements the cooldown countdown over time", async () => {
    vi.useFakeTimers();
    mocks.circuitStatus.mockResolvedValue({
      consecutiveFailures: 5,
      openUntil: Date.now() + 5000,
    });
    await mountManager(demoProfile());
    expect(view!.container.textContent).toContain("resumes automatically in 5 seconds");

    await advance(2000);
    expect(view!.container.textContent).toContain("resumes automatically in 3 seconds");

    await advance(3000);
    expect(view!.container.textContent).toContain("Pause ended after 5 consecutive failures; it will resume on the next request");
  });

  it("shows the closed state when there are consecutive failures but the circuit is not open", async () => {
    mocks.circuitStatus.mockResolvedValue({ consecutiveFailures: 2, openUntil: null });
    await mountManager(demoProfile());

    expect(view!.container.textContent).toContain("Running: 2 consecutive failures recently");
  });

  it("degrades accurately when status loading fails and recovers via refresh", async () => {
    mocks.circuitStatus.mockRejectedValue(new Error("boom"));
    await mountManager(demoProfile());

    expect(view!.container.textContent).toContain("Could not read the paused state: ");
    expect(view!.container.textContent).toContain("boom");

    mocks.circuitStatus.mockResolvedValue({ consecutiveFailures: 1, openUntil: null });
    click(view!.container.querySelector('button[title="Reload pause status"]')!);
    await flush();

    expect(mocks.circuitStatus).toHaveBeenCalledTimes(2);
    expect(view!.container.textContent).toContain("Running: 1 consecutive failure recently");
    expect(view!.container.textContent).not.toContain("Could not read the paused state: ");
  });

  it("reloads runtime status for the newly selected profile (demo open/closed semantics)", async () => {
    const glm: ModelProfile = {
      ...demoProfile(),
      id: "m-glm",
      name: "GLM backup",
      model: "glm-4-plus",
    };
    mocks.overview.mockResolvedValue({
      profiles: [demoProfile(), glm],
      activeId: "m-deepseek",
    });
    mocks.circuitStatus.mockImplementation(async (id: string) => {
      if (id === "m-deepseek") return { consecutiveFailures: 5, openUntil: Date.now() + 300_000 };
      if (id === "m-glm") return { consecutiveFailures: 1, openUntil: null };
      return { consecutiveFailures: 0, openUntil: null };
    });
    view = mount(createElement(ModelManager));
    await flush();
    clickButton(view!.container, "Advanced parameters");
    await flush();

    expect(view!.container.textContent).toContain("Paused: 5 consecutive failures; resumes automatically in 300 seconds");

    click(view!.container.querySelector('[data-profile-option="m-glm"]')!);
    await flush();
    clickButton(view!.container, "Advanced parameters");
    await flush();

    expect(mocks.circuitStatus).toHaveBeenLastCalledWith("m-glm");
    expect(view!.container.textContent).toContain("Running: 1 consecutive failure recently");
    expect(view!.container.textContent).not.toContain("Paused");
  });
});

describe("ModelManager quick-fill presets and optional parameters", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.save.mockImplementation(async (p: ModelProfile) => ({ ...p, id: p.id || "new-id" }));
    mocks.ask.mockResolvedValue(true);
    mocks.circuitStatus.mockResolvedValue({ consecutiveFailures: 0, openUntil: null });
    mocks.preset.mockImplementation(async (id: string) => ({
      ...demoProfile(),
      id: "",
      name: id,
      baseUrl:
        id === "zhipu"
          ? "https://open.bigmodel.cn/api/paas/v4"
          : id === "ollama"
            ? "http://127.0.0.1:11434/v1"
            : id === "moonshot"
              ? "https://api.moonshot.cn/v1"
              : "https://api.deepseek.com/v1",
      model:
        id === "zhipu"
          ? "glm-4.7-flash"
          : id === "ollama"
            ? "qwen2.5:7b"
            : id === "moonshot"
              ? "kimi-k3"
              : "deepseek-flash",
      contextWindow: id === "zhipu" ? 200_000 : id === "ollama" ? 32_000 : 1_000_000,
    }));
    useUi.setState({ pushToast: mocks.toast });
  });

  afterEach(() => {
    view?.unmount();
    view = null;
    vi.useRealTimers();
  });

  it("renders only 4 presets with Moonshot first and no longer fetches backend presets", async () => {
    await mountManager(demoProfile());

    const chips = [...view!.container.querySelectorAll("button")]
      .filter((b) => b.title?.startsWith("Fill in the default address and model of "))
      .map((b) => b.textContent?.trim());
    expect(chips).toEqual(["Moonshot", "DeepSeek", "Zhipu", "Ollama", "Anthropic"]);
    expect(mocks.presets).not.toHaveBeenCalled();
  });

  it("applying a preset to a new profile reuses the backend URL, model, and context window while leaving temperature unset", async () => {
    await mountManager(demoProfile());

    click(view!.container.querySelector('button[title="Add profile"]')!);
    await flush();
    clickButton(view!.container, "Zhipu");
    await flush();

    expect(mocks.preset).toHaveBeenCalledWith("zhipu");
    expect(inputFor("Display name").value).toBe("zhipu");
    expect(inputFor("Base URL").value).toBe("https://open.bigmodel.cn/api/paas/v4");
    expect(inputFor("Model name").value).toBe("glm-4.7-flash");

    clickButton(view!.container, "Advanced parameters");
    await flush();
    expect(inputFor("Temperature").value).toBe("");
    expect(inputFor("Temperature").placeholder).toBe("API default (0–2)");
    expect(inputFor("Context window").value).toBe("200000");
    expect(inputFor("Context window").placeholder).toBe("Default (256K tokens)");

    clickButton(view!.container, "Save");
    await flush();

    const payload = savedPayload();
    expect(payload.baseUrl).toBe("https://open.bigmodel.cn/api/paas/v4");
    expect(payload.model).toBe("glm-4.7-flash");
    expect((payload as Record<string, unknown>).temperature).toBeUndefined();
    expect(payload.contextWindow).toBe(200_000);
  });

  it("presets do not overwrite fields already filled in for existing profiles", async () => {
    await mountManager({ ...demoProfile(), temperature: 0.7, contextWindow: 64000 });

    clickButton(view!.container, "Moonshot");
    await flush();

    expect(inputFor("Display name").value).toBe("DeepSeek 主力");
    expect(inputFor("Base URL").value).toBe("https://api.moonshot.cn/v1");
    expect(inputFor("Model name").value).toBe("kimi-k3");
    expect(inputFor("Temperature").value).toBe("0.7");
    expect(inputFor("Context window").value).toBe("64000");
  });

  it("omits temperature and context window on save after clearing them", async () => {
    await mountManager({ ...demoProfile(), temperature: 0.7 });

    setInputValue(inputFor("Temperature"), "");
    setInputValue(inputFor("Context window"), "");
    clickButton(view!.container, "Save");
    await flush();

    const payload = savedPayload();
    expect((payload as Record<string, unknown>).temperature).toBeUndefined();
    expect((payload as Record<string, unknown>).contextWindow).toBeUndefined();
    expect(payload.model).toBe("deepseek-chat");
  });

  it("profile revision refreshes do not overwrite unsaved drafts and apply new data once clean", async () => {
    const profile = demoProfile();
    await mountManager(profile);
    const baseUrl = view!.container.querySelector<HTMLInputElement>(
      'input[placeholder="https://api.deepseek.com/v1"]',
    )!;
    setInputValue(baseUrl, "https://draft.example/v1");

    mocks.overview.mockResolvedValue({
      profiles: [{ ...profile, baseUrl: "https://external.example/v1" }],
      activeId: profile.id,
    });
    act(() => useUi.getState().bumpModelProfilesRevision());
    await flush();
    expect(mocks.overview).toHaveBeenCalledTimes(2);
    expect(baseUrl.value).toBe("https://draft.example/v1");

  });

  it("clean drafts update with profile revisions", async () => {
    const profile = demoProfile();
    await mountManager(profile);
    const baseUrl = view!.container.querySelector<HTMLInputElement>(
      'input[placeholder="https://api.deepseek.com/v1"]',
    )!;
    mocks.overview.mockResolvedValue({
      profiles: [{ ...profile, baseUrl: "https://clean.example/v1" }],
      activeId: profile.id,
    });
    act(() => useUi.getState().bumpModelProfilesRevision());
    await flush();
    expect(mocks.overview).toHaveBeenCalledTimes(2);
    expect(baseUrl.value).toBe("https://clean.example/v1");
  });
});
