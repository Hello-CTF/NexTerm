/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, flush, flushUntil, mount, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  getPermission: vi.fn(),
  conversationList: vi.fn(),
  conversationDelete: vi.fn(),
  messages: vi.fn(),
  runs: vi.fn(),
  overview: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../../ipc/commands", () => ({
  aiApi: {
    chat: vi.fn(),
    cancel: vi.fn(),
    confirm: vi.fn(),
    answer: vi.fn(),
    hitlSnapshot: vi.fn(),
    hitlEvents: vi.fn(),
    getPermission: mocks.getPermission,
    conversationList: mocks.conversationList,
    conversationDelete: mocks.conversationDelete,
    messages: mocks.messages,
    runs: mocks.runs,
    takeoverEnter: vi.fn(),
    takeoverRun: vi.fn(),
    takeoverExit: vi.fn(),
  },
  modelApi: { overview: mocks.overview, activate: vi.fn() },
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: {},
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask, promptText: vi.fn() }));

import { AiSidebar, runStatusOf } from "../../features/ai/AiSidebar";
import { useUi } from "../../app/store";
import type { AiRunDto } from "../../ipc/types";

let rafQueue: { cb: FrameRequestCallback; cancelled: boolean }[] = [];

function runOf(overrides: Partial<AiRunDto>): AiRunDto {
  return {
    id: "run-1",
    conversationId: "c-1",
    status: "completed",
    attempt: 1,
    seq: 0,
    planMode: false,
    source: "chat",
    answer: "",
    turns: 0,
    tokensIn: 0,
    tokensOut: 0,
    cacheCreationTokens: 0,
    latencyMs: 0,
    retries: 0,
    failures: 0,
    createdAt: 1000,
    updatedAt: 1000,
    ...overrides,
  };
}

describe("runStatusOf", () => {
  it("flags running and unfinished interrupted runs as in-flight", () => {
    expect(runStatusOf([])).toBeNull();
    expect(runStatusOf([runOf({ status: "completed" })])).toBeNull();
    expect(runStatusOf([runOf({ status: "failed" })])).toBeNull();
    expect(runStatusOf([runOf({ status: "interrupted", finishedAt: 1500 })])).toBeNull();
    expect(runStatusOf([runOf({ status: "interrupted" })])).toBe("interrupted");
    expect(runStatusOf([runOf({ status: "running" })])).toBe("running");
    expect(
      runStatusOf([runOf({ status: "interrupted" }), runOf({ id: "r2", status: "running" })]),
    ).toBe("running");
  });
});

describe("AiSidebar history conversation run status", () => {
  let mounted: MountedView | undefined;

  beforeEach(async () => {
    document.body.replaceChildren();
    rafQueue = [];
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      rafQueue.push({ cb, cancelled: false });
      return rafQueue.length;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => {
      const entry = rafQueue[id - 1];
      if (entry) entry.cancelled = true;
    });
    mocks.getPermission.mockResolvedValue({ mode: "read_write", dangerRules: [] });
    mocks.conversationList.mockResolvedValue([
      { id: "c-1", title: "在途会话", updatedAt: 0 },
      { id: "c-2", title: "空闲会话", updatedAt: 0 },
    ]);
    mocks.conversationDelete.mockResolvedValue(undefined);
    mocks.messages.mockResolvedValue([]);
    mocks.runs.mockImplementation(async (id: string) =>
      id === "c-1" ? [runOf({ status: "running" })] : [],
    );
    mocks.ask.mockResolvedValue(true);
    localStorage.clear();
    useUi.setState({
      rightOpen: true,
      aiBusy: false,
      takeover: null,
      pushToast: mocks.toast,
      workspaces: [],
      aiBoards: {},
      sessions: [],
    });
    mounted = mount(createElement(AiSidebar, { sessionId: "s1", tabId: "t1" }));
    await flush();
  });

  afterEach(async () => {
    await flush();
    mounted?.unmount();
    mounted = undefined;
    vi.unstubAllGlobals();
    localStorage.clear();
  });

  function text(): string {
    return mounted?.container.textContent ?? "";
  }

  async function openHistory() {
    const btn = mounted!.container.querySelector<HTMLButtonElement>('button[title="Conversation history"]');
    if (!btn) throw new Error("history button not found");
    click(btn);
    await flush();
  }

  it("shows a running badge for in-flight conversations and no badge for idle conversations", async () => {
    await openHistory();
    await flushUntil(() => text().includes("Running"));
    expect(text()).toContain("在途会话");
    expect(text()).toContain("空闲会话");
    const badges = [...mounted!.container.querySelectorAll(".nx-badge")].map(
      (b) => b.textContent?.trim(),
    );
    expect(badges).toContain("Running");
    expect(badges).not.toContain("Pending resume");
  });

  it("shows a resume-pending badge for unfinished interrupted conversations", async () => {
    mocks.runs.mockImplementation(async (id: string) =>
      id === "c-1" ? [runOf({ status: "interrupted" })] : [],
    );
    await openHistory();
    await flushUntil(() => text().includes("Pending resume"));
  });

  it("keeps badges out of the open button text", async () => {
    await openHistory();
    await flushUntil(() => text().includes("Running"));
    const row = [...mounted!.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "在途会话",
    );
    expect(row).toBeTruthy();
  });

  it("blocks deleting conversations with in-flight runs without asking for confirmation", async () => {
    await openHistory();
    await flushUntil(() => text().includes("Running"));

    click(mounted!.container.querySelector(`button[title='Delete "在途会话"']`)!);
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("info", expect.stringContaining("The AI is working in this conversation."));
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.conversationDelete).not.toHaveBeenCalled();
    expect(text()).toContain("在途会话");
  });

  it("blocks deleting conversations with interrupted runs awaiting resume", async () => {
    mocks.runs.mockImplementation(async (id: string) =>
      id === "c-1" ? [runOf({ status: "interrupted" })] : [],
    );
    await openHistory();
    await flushUntil(() => text().includes("Pending resume"));

    click(mounted!.container.querySelector(`button[title='Delete "在途会话"']`)!);
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("info", expect.stringContaining("This conversation has an interrupted AI task."));
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.conversationDelete).not.toHaveBeenCalled();
  });

  it("still confirms deletion for idle conversations", async () => {
    await openHistory();
    await flushUntil(() => text().includes("Running"));

    click(mounted!.container.querySelector(`button[title='Delete "空闲会话"']`)!);
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    expect(mocks.ask).toHaveBeenCalledWith(expect.stringContaining("空闲会话"), expect.anything());
    await flushUntil(() => mocks.conversationDelete.mock.calls.length > 0);
    expect(mocks.conversationDelete).toHaveBeenCalledWith("c-2");
    expect(text()).not.toContain("空闲会话");
  });

  it("keeps a conversation and says so when its runs cannot be checked before deletion", async () => {
    mocks.runs.mockRejectedValue(new Error("Network jitter"));
    await openHistory();
    await flush();

    click(mounted!.container.querySelector(`button[title='Delete "在途会话"']`)!);
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("Could not check whether an AI task is running in this conversation; not deleted"));
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.conversationDelete).not.toHaveBeenCalled();
    expect(text()).toContain("在途会话");
  });

  it("shows the backend's refusal to delete a conversation with an active run", async () => {
    mocks.conversationDelete.mockRejectedValueOnce({ code: "forbidden", message: "This conversation still has a task running or awaiting confirmation; stop it or wait for it to finish before deleting" });
    await openHistory();
    await flushUntil(() => text().includes("Running"));

    click(mounted!.container.querySelector(`button[title='Delete "空闲会话"']`)!);
    await flushUntil(() => mocks.conversationDelete.mock.calls.length > 0);
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("still has a task running"));
    expect(text()).toContain("空闲会话");
  });
});
