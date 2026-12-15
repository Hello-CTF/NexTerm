/** @vitest-environment jsdom */

import { describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import type { AiRunDto, AiUsageSummaryRow } from "../ipc/types";
import { aggregateUsageRows, runErrorStats, UsageRing } from "../features/ai/UsageRing";
import { click, clickButton, flush, mount } from "./features/reactTestUtils";

const summaryRows: AiUsageSummaryRow[] = [
  { source: "chat", profileId: "p-a", runs: 2, tokensIn: 100, tokensOut: 50, cacheCreationTokens: 10, averageLatencyMs: 1000 },
  { source: "chat", profileId: "p-b", runs: 2, tokensIn: 300, tokensOut: 150, cacheCreationTokens: 0, averageLatencyMs: 3000 },
  { source: "title", profileId: "p-a", runs: 8, tokensIn: 80, tokensOut: 8, cacheCreationTokens: 0, averageLatencyMs: 500 },
];

function run(overrides: Partial<AiRunDto>): AiRunDto {
  return {
    id: "r",
    conversationId: "c",
    status: "completed",
    attempt: 1,
    seq: 1,
    planMode: false,
    source: "chat",
    answer: "",
    turns: 1,
    tokensIn: 0,
    tokensOut: 0,
    cacheCreationTokens: 0,
    latencyMs: 0,
    retries: 0,
    failures: 0,
    createdAt: 0,
    updatedAt: 0,
    finishedAt: 1,
    ...overrides,
  };
}

describe("aggregateUsageRows", () => {
  it("keeps title usage out of chat totals and averages latency weighted by runs", () => {
    const { chat, title } = aggregateUsageRows(summaryRows);
    expect(chat.runs).toBe(4);
    expect(chat.tokensIn).toBe(400);
    expect(chat.tokensOut).toBe(200);
    expect(chat.cacheCreationTokens).toBe(10);
    expect(chat.averageLatencyMs).toBe(2000);
    expect(title.runs).toBe(8);
    expect(title.tokensIn).toBe(80);
    expect(title.tokensOut).toBe(8);
  });

  it("tolerates empty and malformed rows", () => {
    const { chat, title } = aggregateUsageRows([
      { source: "chat", profileId: "p", runs: Number.NaN, tokensIn: -5, tokensOut: 0, cacheCreationTokens: 0, averageLatencyMs: Number.NaN },
    ]);
    expect(chat.runs).toBe(0);
    expect(chat.tokensIn).toBe(0);
    expect(title.runs).toBe(0);
    expect(aggregateUsageRows([]).chat.runs).toBe(0);
  });

  it("keeps cron and subagent usage out of chat totals", () => {
    const { chat, cron, subagent } = aggregateUsageRows([
      { source: "chat", profileId: "p", runs: 2, tokensIn: 100, tokensOut: 50, cacheCreationTokens: 0, averageLatencyMs: 1000 },
      { source: "cron", profileId: "p", runs: 3, tokensIn: 300, tokensOut: 150, cacheCreationTokens: 0, averageLatencyMs: 2000 },
      { source: "subagent", profileId: "p", runs: 4, tokensIn: 400, tokensOut: 200, cacheCreationTokens: 0, averageLatencyMs: 500 },
    ]);
    expect(chat.runs).toBe(2);
    expect(cron.runs).toBe(3);
    expect(cron.tokensIn).toBe(300);
    expect(subagent.runs).toBe(4);
    expect(subagent.tokensOut).toBe(200);
  });
});

describe("runErrorStats", () => {
  it("counts retries/failures over finished chat runs only", () => {
    const stats = runErrorStats([
      run({ id: "a", retries: 1 }),
      run({ id: "b", failures: 1 }),
      run({ id: "c", source: "title", failures: 5 }),
      run({ id: "d", status: "running", finishedAt: undefined, retries: 3 }),
      run({ id: "e", status: "interrupted", finishedAt: undefined, failures: 2 }),
    ]);
    expect(stats.runs).toBe(2);
    expect(stats.retries).toBe(1);
    expect(stats.failures).toBe(1);
    expect(stats.retryRate).toBe(0.5);
    expect(stats.failureRate).toBe(0.5);
  });

  it("uses retryable and non-retryable error composition for rates", () => {
    const stats = runErrorStats([
      run({ id: "a", retries: 2 }),
      run({ id: "b", failures: 1 }),
    ]);
    expect(stats.retryRate).toBeCloseTo(2 / 3);
    expect(stats.failureRate).toBeCloseTo(1 / 3);
  });

  it("yields zero rates without finished runs", () => {
    const stats = runErrorStats([run({ id: "a", status: "running", finishedAt: undefined, retries: 2 })]);
    expect(stats).toEqual({ runs: 0, retries: 0, failures: 0, retryRate: 0, failureRate: 0 });
  });
});

describe("UsageRing variants", () => {
  it("interactive variant renders a real button carrying the coarse touch target", () => {
    const view = mount(createElement(UsageRing, { loadSummary: () => Promise.resolve([]) }));
    const button = view.container.querySelector("button");
    expect(button).not.toBeNull();
    expect(button!.getAttribute("title")).toBe("View usage details");
    expect(button!.getAttribute("aria-expanded")).toBe("false");
    expect(button!.className).toContain("pointer-coarse:min-h-6");
    expect(button!.className).toContain("pointer-coarse:min-w-6");
    const img = button!.querySelector<HTMLElement>('span[role="img"]');
    expect(img).not.toBeNull();
    expect(img!.tabIndex).toBe(-1);
    expect(img!.getAttribute("aria-label")).toBe("No usage yet");
    view.unmount();
  });

  it("static variant keeps the focusable ring span without a button", () => {
    const view = mount(
      createElement(UsageRing, {
        usage: { promptTokens: 1200, completionTokens: 300, cachedTokens: 600, contextWindow: 8192 },
      }),
    );
    expect(view.container.querySelector("button")).toBeNull();
    const img = view.container.querySelector<HTMLElement>('span[role="img"]');
    expect(img).not.toBeNull();
    expect(img!.tabIndex).toBe(0);
    expect(img!.getAttribute("aria-label")).toContain("Context usage");
    expect(view.container.querySelector(".group-focus-within\\:block")).not.toBeNull();
    view.unmount();
  });
});

describe("UsageRing details", () => {
  it("shows title usage separately plus retry/failure rates, loading the summary lazily", async () => {
    const loadSummary = vi.fn().mockResolvedValue(summaryRows);
    const view = mount(
      createElement(UsageRing, {
        runs: [run({ id: "a", retries: 1 }), run({ id: "b", failures: 1 })],
        loadSummary,
      }),
    );
    const button = view.container.querySelector("button");
    expect(button).not.toBeNull();
    expect(loadSummary).not.toHaveBeenCalled();

    click(button!);
    await flush();
    const text = view.container.textContent ?? "";
    expect(text).toContain("Usage details");
    expect(text).toContain("This conversation: 2 replies");
    expect(text).toContain("retryable errors 1");
    expect(text).toContain("failures 1");
    expect(text).toContain("Chat 4 runs");
    expect(text).toContain("input 400");
    expect(text).toContain("Titles 8 runs");
    expect(text).toContain("(counted separately)");
    expect(loadSummary).toHaveBeenCalledTimes(1);
    // The hover tooltip is replaced by the details popover while it is open.
    expect(view.container.querySelectorAll(".w-72")).toHaveLength(1);
    expect(view.container.textContent ?? "").not.toContain("No usage yet");

    click(button!);
    await flush();
    expect(view.container.textContent ?? "").not.toContain("Usage details");
    view.unmount();
  });

  it("closes the details on Escape and returns focus to the ring button", async () => {
    const view = mount(createElement(UsageRing, { loadSummary: () => Promise.resolve([]) }));
    const button = view.container.querySelector("button")!;
    click(button);
    await flush();
    expect(button.getAttribute("aria-expanded")).toBe("true");
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(button);
    view.unmount();
  });

  it("reports summary load failure without retry spam", async () => {
    const loadSummary = vi.fn().mockRejectedValue(new Error("boom"));
    const view = mount(createElement(UsageRing, { loadSummary }));
    click(view.container.querySelector("button")!);
    await flush();
    expect(view.container.textContent ?? "").toContain("Failed to load usage summary");
    expect(loadSummary).toHaveBeenCalledTimes(1);
    view.unmount();
  });

  it("retries the summary load from the failure row", async () => {
    const loadSummary = vi
      .fn()
      .mockRejectedValueOnce(new Error("boom"))
      .mockResolvedValueOnce(summaryRows);
    const view = mount(
      createElement(UsageRing, {
        runs: [run({ id: "a", retries: 1 })],
        loadSummary,
      }),
    );
    click(view.container.querySelector("button")!);
    await flush();
    expect(view.container.textContent ?? "").toContain("Failed to load usage summary");

    clickButton(view.container, "Retry");
    await flush();
    const text = view.container.textContent ?? "";
    expect(loadSummary).toHaveBeenCalledTimes(2);
    expect(text).not.toContain("Failed to load usage summary");
    expect(text).toContain("Chat 4 runs");
    expect(text).toContain("(all conversations)");
    view.unmount();
  });

  it("shows main and summary token breakdown without inventing prices", () => {
    const view = mount(
      createElement(UsageRing, {
        usage: {
          promptTokens: 120,
          completionTokens: 25,
          cachedTokens: 40,
          contextWindow: 2000,
          summaryPromptTokens: 120,
          summaryCompletionTokens: 21,
        },
      }),
    );
    const text = view.container.textContent ?? "";
    expect(text).toContain("Chat request input 120 · output 25 tokens");
    expect(text).toContain("Context summary: input 120 · output 21 tokens");
    expect(text).not.toMatch(/price/i);
    expect(text).not.toContain("¥");
    expect(text).not.toContain("$");
    view.unmount();
  });
});
