/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { flush, mount } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  overview: vi.fn(),
  usageSummary: vi.fn(),
  presets: vi.fn(),
}));

vi.mock("../../ipc/commands", () => ({
  modelApi: {
    overview: mocks.overview,
    usageSummary: mocks.usageSummary,
    presets: mocks.presets,
    save: vi.fn(),
    remove: vi.fn(),
    activate: vi.fn(),
    refresh: vi.fn(),
    preset: vi.fn(),
  },
}));
vi.mock("../../app/store", () => ({
  useUi: Object.assign(vi.fn(), {
    getState: () => ({ pushToast: vi.fn(), bumpModelProfilesRevision: vi.fn() }),
  }),
}));
vi.mock("../../ui/dialogs", () => ({ ask: vi.fn() }));

import { UsageSummarySection } from "../../features/ai/ModelPanel";

describe("Model usage summary", () => {
  beforeEach(() => {
    mocks.overview.mockResolvedValue({
      profiles: [{ id: "profile-1", name: "公司 DeepSeek" }],
      activeId: "profile-1",
    });
    mocks.usageSummary.mockResolvedValue([
      { source: "chat", profileId: "profile-1", runs: 3, tokensIn: 1200, tokensOut: 300, cacheCreationTokens: 128, averageLatencyMs: 1500 },
      { source: "cron", profileId: "", runs: 1, tokensIn: 800, tokensOut: 0, cacheCreationTokens: 0, averageLatencyMs: 240 },
      { source: "subagent", profileId: "profile-1", runs: 2, tokensIn: 400, tokensOut: 90, cacheCreationTokens: 12, averageLatencyMs: 620 },
    ]);
    mocks.presets.mockResolvedValue([]);
  });

  afterEach(() => {
    vi.clearAllMocks();
    document.body.innerHTML = "";
  });

  it("renders tokens, cache writes, and latency by scenario and profile", async () => {
    const view = mount(createElement(UsageSummarySection));
    await flush();
    const text = view.container.textContent ?? "";
    expect(text).toContain("Conversation");
    expect(text).toContain("Scheduled tasks");
    expect(text).toContain("Subtask");
    expect(text).toContain("公司 DeepSeek");
    expect(text).toContain("Not recorded");
    expect(text).toContain("1.2k");
    expect(text).toContain("128");
    expect(text).toContain("1.5s");
    expect(text).toContain("240ms");
    view.unmount();
  });

  it("shows the error instead of a blank view when the usage request fails", async () => {
    mocks.usageSummary.mockRejectedValue(new Error("boom"));
    const view = mount(createElement(UsageSummarySection));
    await flush();
    expect(view.container.textContent).toContain("Could not load usage");
    view.unmount();
  });

  it("shows placeholder text when usage data is empty", async () => {
    mocks.usageSummary.mockResolvedValue([]);
    const view = mount(createElement(UsageSummarySection));
    await flush();
    expect(view.container.textContent).toContain("No completed AI tasks");
    view.unmount();
  });
});
