/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import {
  click,
  deferred,
  flush,
  mount,
  setInputValue,
  type MountedView,
} from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  chat: vi.fn(),
  steer: vi.fn(),
  cancel: vi.fn(),
  confirm: vi.fn(),
  answer: vi.fn(),
  hitlSnapshot: vi.fn(),
  hitlEvents: vi.fn(),
  getPermission: vi.fn(),
  conversationList: vi.fn(),
  conversationDelete: vi.fn(),
  messages: vi.fn(),
  overview: vi.fn(),
  promptText: vi.fn(),
  ask: vi.fn(),
  takeoverEnter: vi.fn(),
  takeoverRun: vi.fn(),
  takeoverExit: vi.fn(),
  toast: vi.fn(),
  dispose: vi.fn(),
  channels: [] as { onEvent: (ev: Record<string, unknown>) => void }[],
  reopens: new Map<unknown, () => void>(),
}));

vi.mock("../../ipc/commands", () => ({
  aiApi: {
    chat: mocks.chat,
    steer: mocks.steer,
    cancel: mocks.cancel,
    confirm: mocks.confirm,
    answer: mocks.answer,
    hitlSnapshot: mocks.hitlSnapshot,
    hitlEvents: mocks.hitlEvents,
    getPermission: mocks.getPermission,
    conversationList: mocks.conversationList,
    conversationDelete: mocks.conversationDelete,
    messages: mocks.messages,
    takeoverEnter: mocks.takeoverEnter,
    takeoverRun: mocks.takeoverRun,
    takeoverExit: mocks.takeoverExit,
  },
  modelApi: { overview: mocks.overview, activate: vi.fn() },
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: {},
}));
vi.mock("../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/events")>()),
  createAiChannel: (onEvent: (ev: Record<string, unknown>) => void) => {
    const channel = { onEvent };
    mocks.channels.push(channel);
    return channel;
  },
  disposeChannel: mocks.dispose,
  onChannelReopen: (channel: unknown, cb: () => void) => {
    mocks.reopens.set(channel, cb);
    return () => mocks.reopens.delete(channel);
  },
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask, promptText: mocks.promptText }));

import { AiSidebar } from "../../features/ai/AiSidebar";
import { useUi } from "../../app/store";
import { setChatPrivacyChoice } from "../../features/ai/chatPrivacyChoice";

let rafQueue: { cb: FrameRequestCallback; cancelled: boolean }[] = [];

function emit(ev: Record<string, unknown>, channelIndex = -1) {
  const channel = mocks.channels.at(channelIndex);
  if (!channel) throw new Error("no fake channel");
  act(() => channel.onEvent(ev));
}

function textOf(view: MountedView): string {
  return view.container.textContent ?? "";
}

function textareaOf(view: MountedView): HTMLTextAreaElement {
  const textarea = view.container.querySelector("textarea");
  if (!textarea) throw new Error("input textarea not found");
  return textarea;
}

async function send(view: MountedView, text: string) {
  setInputValue(textareaOf(view), text);
  click(view.container.querySelector('button[title="Send (Enter)"]')!);
  await flush();
}

async function steer(view: MountedView, text: string) {
  const textarea = textareaOf(view);
  setInputValue(textarea, text);
  act(() => {
    textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  });
  await flush();
}

describe("AiSidebar mid-run steering", () => {
  let view: MountedView | null = null;

  beforeEach(async () => {
    rafQueue = [];
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      rafQueue.push({ cb, cancelled: false });
      return rafQueue.length;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => {
      const entry = rafQueue[id - 1];
      if (entry) entry.cancelled = true;
    });
    mocks.channels.length = 0;
    mocks.reopens.clear();
    mocks.chat.mockResolvedValue({ jobId: "job-1", conversationId: "conv-1" });
    mocks.steer.mockResolvedValue(undefined);
    mocks.cancel.mockResolvedValue(undefined);
    mocks.confirm.mockResolvedValue(undefined);
    mocks.answer.mockResolvedValue(undefined);
    mocks.hitlSnapshot.mockResolvedValue({
      runId: "job-1",
      checkpointId: "job-1",
      status: "running",
      attempt: 1,
      seq: 0,
      pending: [],
    });
    mocks.hitlEvents.mockResolvedValue([]);
    mocks.getPermission.mockResolvedValue({ mode: "read_write", dangerRules: [] });
    mocks.overview.mockResolvedValue({ profiles: [], activeId: null });
    mocks.conversationList.mockResolvedValue([]);
    mocks.conversationDelete.mockResolvedValue(undefined);
    mocks.messages.mockResolvedValue([]);
    mocks.promptText.mockResolvedValue("Install nginx");
    mocks.ask.mockResolvedValue(true);
    mocks.takeoverEnter.mockResolvedValue({ token: "tok-1" });
    mocks.takeoverRun.mockResolvedValue({ jobId: "job-t", token: "tok-2" });
    mocks.takeoverExit.mockResolvedValue(undefined);
    useUi.setState({
      rightOpen: true,
      aiBusy: false,
      takeover: null,
      pushToast: mocks.toast,
      workspaces: [],
      aiBoards: {},
      sessions: [],
    });
    view = mount(createElement(AiSidebar, { sessionId: "s1", tabId: "t1" }));
    await flush();
  });

  afterEach(() => {
    view?.unmount();
    view = null;
  });

  it("steers the running job through the same input — no new panel, no new run", async () => {
    await send(view!, "Investigate");
    expect(mocks.chat).toHaveBeenCalledOnce();
    expect(textareaOf(view!).placeholder).toContain("press Enter to send an extra instruction");
    expect(view!.container.querySelectorAll("textarea")).toHaveLength(1);

    await steer(view!, "Check memory as well");
    expect(mocks.steer).toHaveBeenCalledWith("job-1", "Check memory as well");
    expect(mocks.chat).toHaveBeenCalledOnce();
    expect(textOf(view!)).toContain("Check memory as well");
    expect(textOf(view!)).toContain("Waiting to be delivered");

    emit({ type: "steered", text: "Check memory as well" });
    await flush();
    expect(textOf(view!)).toContain("Extra instruction · Delivered");
    expect(textOf(view!)).not.toContain("Waiting to be delivered");

    emit({ type: "done", answer: "Investigation complete" });
    await flush();
    expect(textOf(view!)).toContain("Investigation complete");
  });

  it("keeps the bubble delivered when the steered event races ahead of the RPC response", async () => {
    await send(view!, "Run a long task");
    const rpc = deferred<void>();
    mocks.steer.mockReturnValueOnce(rpc.promise);

    const textarea = textareaOf(view!);
    setInputValue(textarea, "Do not touch the database");
    act(() => {
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    emit({ type: "steered", text: "Do not touch the database" });
    await flush();
    expect(textOf(view!)).toContain("Extra instruction · Delivered");

    rpc.resolve();
    await flush();
    expect(textOf(view!)).toContain("Extra instruction · Delivered");
    emit({ type: "done", answer: "Done" });
    await flush();
  });

  it("sends the chat tab's temporary redaction choice with its messages", async () => {
    const tabKey = useUi.getState().aiBoards.global.tabs[0].id;
    act(() => setChatPrivacyChoice(tabKey, "off"));
    try {
      await send(view!, "Look at the logs");
      expect(mocks.chat.mock.calls[0][0]).toMatchObject({ message: "Look at the logs", privacy: "off" });
    } finally {
      act(() => setChatPrivacyChoice(tabKey, null));
    }
  });

  it("sends an instruction the kernel rejected as a new turn once the run completes", async () => {
    await send(view!, "Run a command");
    mocks.steer.mockRejectedValueOnce(new Error("AI task does not exist or has ended"));
    await steer(view!, "Actually, check the logs first");
    expect(mocks.steer).toHaveBeenCalledWith("job-1", "Actually, check the logs first");
    expect(mocks.toast).not.toHaveBeenCalledWith("error", expect.anything());

    mocks.chat.mockResolvedValueOnce({ jobId: "job-2", conversationId: "conv-1" });
    emit({ type: "done", answer: "Command finished" });
    await flush();
    await flush();
    expect(mocks.chat).toHaveBeenCalledTimes(2);
    expect(mocks.chat.mock.calls[1][0]).toMatchObject({ message: "Actually, check the logs first" });
    expect(textOf(view!)).not.toContain("Not delivered");
  });

  it("sends an instruction the run ended without reading as a new turn", async () => {
    await send(view!, "Continue");
    await steer(view!, "Then restart nginx");
    mocks.chat.mockResolvedValueOnce({ jobId: "job-2", conversationId: "conv-1" });
    emit({ type: "steerDropped", text: "Then restart nginx" });
    emit({ type: "done", answer: "Done" });
    await flush();
    await flush();
    expect(mocks.chat).toHaveBeenCalledTimes(2);
    expect(mocks.chat.mock.calls[1][0]).toMatchObject({ message: "Then restart nginx" });
  });

  it("hands an undelivered instruction back to the composer when the run fails", async () => {
    await send(view!, "Run a command");
    await steer(view!, "Use sudo");
    emit({ type: "steerDropped", text: "Use sudo" });
    emit({ type: "error", message: "boom" });
    await flush();
    expect(mocks.chat).toHaveBeenCalledTimes(1);
    expect(textareaOf(view!).value).toBe("Use sudo");
    expect(textOf(view!)).not.toContain("Not delivered");
  });

  it("sends a steer typed after the run ended as a new message", async () => {
    await send(view!, "Quick question");
    emit({ type: "done", answer: "Answer" });
    await flush();
    mocks.chat.mockResolvedValueOnce({ jobId: "job-2", conversationId: "conv-1" });
    await steer(view!, "Follow-up");
    expect(mocks.chat).toHaveBeenCalledTimes(2);
  });

  it("settles steer bubbles in FIFO order — dropped first, then delivered", async () => {
    await send(view!, "Continue");
    await steer(view!, "First");
    await steer(view!, "Second");
    expect(textOf(view!).match(/Waiting to be delivered/g)?.length).toBe(2);

    emit({ type: "steerDropped", text: "First" });
    await flush();
    let texts = textOf(view!);
    expect(texts).toContain("First");
    expect(texts.indexOf("Not delivered")).toBeLessThan(texts.indexOf("Second"));
    expect(texts.match(/Waiting to be delivered/g)?.length).toBe(1);

    emit({ type: "steered", text: "Second" });
    await flush();
    texts = textOf(view!);
    expect(texts).toContain("Extra instruction · Delivered");
    expect(texts).not.toContain("Waiting to be delivered");

    emit({ type: "steered", text: "Second" });
    await flush();
    expect(textOf(view!)).toBe(texts);
  });

  it("starts a new run with a steer still pending when the run completes", async () => {
    await send(view!, "Check it");
    await steer(view!, "Wait, check the disk first");
    expect(textOf(view!)).toContain("Waiting to be delivered");

    emit({ type: "done", answer: "Done checking" });
    await flush();
    await flush();
    expect(mocks.chat).toHaveBeenCalledTimes(2);
    expect(mocks.chat.mock.calls[1][0]).toMatchObject({ message: "Wait, check the disk first" });
    expect(mocks.steer).toHaveBeenCalledOnce();
    expect(textOf(view!)).not.toContain("Not delivered");
  });

  it("stop drops pending steers immediately", async () => {
    await send(view!, "Start it");
    await steer(view!, "Add a note");
    expect(textOf(view!)).toContain("Waiting to be delivered");

    click(view!.container.querySelector('button[title^="Stop the current task"]')!);
    await flush();
    expect(mocks.cancel).toHaveBeenCalledWith("job-1");
    expect(textOf(view!)).toContain("Not delivered");
  });

  it("Enter with an empty input while busy is a no-op", async () => {
    await send(view!, "Running");
    await steer(view!, "   ");
    expect(mocks.steer).not.toHaveBeenCalled();
    expect(mocks.chat).toHaveBeenCalledOnce();
  });
});
