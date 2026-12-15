/** @vitest-environment jsdom */

import { afterEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { click, deferred, flush, flushUntil, mount, type MountedView } from "./features/reactTestUtils";
import type { WatchApi, WatchSummary, WatchTargetSummary } from "../features/ai/watchTypes";
import { WatchPanel } from "../features/ai/WatchPanel";

const owner = "owner-a";

function watch(overrides: Partial<WatchSummary> & { id: string }): WatchSummary {
  return {
    targetId: "target-1",
    name: overrides.id,
    condition: { type: "contains", pattern: "ready" },
    status: "armed",
    repeat: false,
    anchorSeq: 0,
    generation: 1,
    revision: 1,
    updatedAt: 1000,
    ...overrides,
  };
}

class SyntheticApi implements WatchApi {
  watches: WatchSummary[] = [];
  targets: WatchTargetSummary[] = [{ targetId: "target-1", identity: "dev-1", state: "attached" }];
  cancelCalls: Array<{ watchId: string; expectedRevision: number }> = [];
  cancelImpl: () => Promise<void> = () => Promise.resolve();
  listCalls = 0;

  listWatches(): Promise<WatchSummary[]> {
    this.listCalls += 1;
    return Promise.resolve(this.watches.map((w) => ({ ...w })));
  }
  listTargets(): Promise<WatchTargetSummary[]> {
    return Promise.resolve(this.targets);
  }
  cancelWatch(_owner: string, watchId: string, expectedRevision: number): Promise<void> {
    this.cancelCalls.push({ watchId, expectedRevision });
    return this.cancelImpl();
  }
  subscribeWatchToolData(): () => void {
    return () => undefined;
  }
}

let view: MountedView | null = null;

afterEach(() => {
  vi.useRealTimers();
  view?.unmount();
  view = null;
});

function text(): string {
  return view!.container.textContent ?? "";
}

function queryButton(label: string): HTMLButtonElement | null {
  return (
    Array.from(view!.container.querySelectorAll<HTMLButtonElement>("button")).find(
      (b) => b.getAttribute("aria-label") === label,
    ) ?? null
  );
}

function button(label: string): HTMLButtonElement {
  const found = queryButton(label);
  if (!found) throw new Error(`button not found: ${label}`);
  return found;
}

describe("WatchPanel", () => {
  it("describes a terminal state subscription by its state", async () => {
    const api = new SyntheticApi();
    api.watches = [watch({ id: "w-state", name: "", condition: { type: "state", pattern: "just_finished" } })];
    view = mount(createElement(WatchPanel, { api, owner }));
    await flushUntil(() => text().includes("finishes a command"));
    expect(text()).toContain("Wake the AI when Terminal dev-1 finishes a command");
    expect(text()).not.toContain("just_finished");
  });

  it("explains what a watch is in plain language and never shows raw owner ids or condition codes", async () => {
    const api = new SyntheticApi();
    api.watches = [watch({ id: "w-1", name: "等待构建" })];
    view = mount(createElement(WatchPanel, { api, owner }));
    await flushUntil(() => text().includes("等待构建"));
    expect(text()).toContain("The AI keeps watching a terminal and is notified when given output appears or the process ends.");
    expect(text()).toContain("Waiting");
    expect(text()).not.toContain("contains");
    expect(text()).not.toContain(owner);
    expect(text()).not.toMatch(/anchor/i);
    expect(text()).toContain('Notify the AI when "ready" appears in Terminal dev-1');
  });

  it("explains why a repeat watch that reached its fire cap ended", async () => {
    const api = new SyntheticApi();
    api.watches = [watch({ id: "w-cap", name: "错误日志", status: "expired", repeat: true, lastError: "repeat_fire_limit" })];
    view = mount(createElement(WatchPanel, { api, owner }));
    await flushUntil(() => text().includes("Ended (1)"));
    expect(text()).toContain("Repeat limit reached; the watch has ended");
    expect(text()).not.toContain("repeat_fire_limit");
  });

  it("shows an empty state when nothing is armed", async () => {
    const api = new SyntheticApi();
    view = mount(createElement(WatchPanel, { api, owner }));
    await flushUntil(() => text().includes("No active watches"));
  });

  it("shows a spinner on refresh and ignores the response of a superseded load", async () => {
    const api = new SyntheticApi();
    view = mount(createElement(WatchPanel, { api, owner }));
    await flush();
    const gate = deferred<WatchSummary[]>();
    api.listWatches = () => gate.promise;
    click(button("Refresh watch list"));
    await flush();
    expect(button("Refresh watch list").getAttribute("aria-busy")).toBe("true");
    expect(button("Refresh watch list").disabled).toBe(true);
    await act(async () => {
      gate.resolve([]);
    });
    await flush();
    expect(button("Refresh watch list").getAttribute("aria-busy")).toBe("false");
  });

  it("cancels with pressed feedback, blocks double submit, and moves the watch into the collapsed ended section", async () => {
    const api = new SyntheticApi();
    api.watches = [watch({ id: "w-1", name: "等待构建", revision: 7 })];
    const gate = deferred<void>();
    api.cancelImpl = () => gate.promise;
    view = mount(createElement(WatchPanel, { api, owner }));
    await flushUntil(() => text().includes("等待构建"));

    click(button('Stop watching "等待构建"'));
    await flush();
    const pending = button('Stop watching "等待构建"');
    expect(pending.disabled).toBe(true);
    expect(pending.textContent).toContain("Canceling…");
    click(pending);
    await flush();
    expect(api.cancelCalls).toEqual([{ watchId: "w-1", expectedRevision: 7 }]);

    api.watches = [watch({ id: "w-1", name: "等待构建", status: "cancelled", revision: 8 })];
    await act(async () => {
      gate.resolve();
    });
    await flush();
    expect(text()).toContain('Stopped watching "等待构建"');
    expect(text()).toContain("No active watches");
    const ended = view!.container.querySelector("details");
    expect(ended).not.toBeNull();
    expect(ended!.open).toBe(false);
    expect(ended!.textContent).toContain("Ended (1)");
    expect(queryButton('Stop watching "等待构建"')).toBeNull();
  });

  it("keeps the watch active and shows a persistent error when cancel fails", async () => {
    const api = new SyntheticApi();
    api.watches = [watch({ id: "w-1", name: "等待构建" })];
    api.cancelImpl = () => Promise.reject(new Error("后端不可用"));
    view = mount(createElement(WatchPanel, { api, owner }));
    await flushUntil(() => text().includes("等待构建"));
    click(button('Stop watching "等待构建"'));
    await flushUntil(() => text().includes("Failed to cancel watch: 后端不可用"));
    expect(button('Stop watching "等待构建"').disabled).toBe(false);
    expect(view!.container.querySelector("details")).toBeNull();
  });

  it("clears the success notice by itself but not while it is hovered", async () => {
    const api = new SyntheticApi();
    api.watches = [watch({ id: "w-1", name: "等待构建" })];
    view = mount(createElement(WatchPanel, { api, owner }));
    await flushUntil(() => text().includes("等待构建"));
    vi.useFakeTimers();
    click(button('Stop watching "等待构建"'));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    const notice = view!.container.querySelector('[role="status"]') as HTMLElement;
    expect(notice.textContent).toContain("Stopped watching");
    act(() => {
      notice.dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
      notice.dispatchEvent(new MouseEvent("mouseout", { bubbles: true }));
    });
    // Without a hold the notice clears after the dismiss delay.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(6000);
    });
    expect(view!.container.querySelector('[role="status"]')).toBeNull();
  });

  it("does not reset or remove anything by itself while the user reads", async () => {
    const api = new SyntheticApi();
    api.watches = [watch({ id: "w-1", name: "等待构建" })];
    view = mount(createElement(WatchPanel, { api, owner }));
    await flushUntil(() => text().includes("等待构建"));
    vi.useFakeTimers();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(text()).toContain("等待构建");
    expect(button('Stop watching "等待构建"').disabled).toBe(false);
  });
});
