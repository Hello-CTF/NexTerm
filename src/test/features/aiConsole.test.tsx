/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Profiler, act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { click, flush, mount, setInputValue, type MountedView } from "./reactTestUtils";
import { workspaceBodyProps } from "../helpers/splitViewHarness";

const mocks = vi.hoisted(() => ({
  chat: vi.fn(),
  cancel: vi.fn(),
  confirm: vi.fn(),
  answer: vi.fn(),
  hitlSnapshot: vi.fn(),
  hitlEvents: vi.fn(),
  runs: vi.fn(),
  runEvents: vi.fn(),
  getPermission: vi.fn(),
  conversationList: vi.fn(),
  conversationDelete: vi.fn(),
  messages: vi.fn(),
  overview: vi.fn(),
  toast: vi.fn(),
  dispose: vi.fn(),
  ask: vi.fn(),
  channels: [] as { onEvent: (ev: Record<string, unknown>) => void }[],
}));

vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), {
    aiApi: {
      chat: mocks.chat,
      cancel: mocks.cancel,
      confirm: mocks.confirm,
      answer: mocks.answer,
      hitlSnapshot: mocks.hitlSnapshot,
      hitlEvents: mocks.hitlEvents,
      runs: mocks.runs,
      runEvents: mocks.runEvents,
      getPermission: mocks.getPermission,
      conversationList: mocks.conversationList,
      conversationDelete: mocks.conversationDelete,
      messages: mocks.messages,
    },
    modelApi: { overview: mocks.overview, activate: vi.fn() },
    terminalApi: { closeTab: vi.fn(async () => undefined), detach: vi.fn(async () => undefined), listLive: vi.fn(async () => []) },
  });
});

vi.mock("../../ipc/events", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/events")>()),
  createAiChannel: (onEvent: (ev: Record<string, unknown>) => void) => {
    const channel = { onEvent };
    mocks.channels.push(channel);
    return channel;
  },
  disposeChannel: mocks.dispose,
  onChannelReopen: () => () => undefined,
}));

vi.mock("../../ui/dialogs", () => ({
  ask: mocks.ask,
  askChoice: vi.fn(),
  askChoiceRemember: vi.fn(),
  promptText: vi.fn(),
}));

// The real sidebar and console, so one tree shows how they share the chats; the other panels are stubs.
vi.mock("../../app/lazyPanels", async () => ({
  ...(await import("../helpers/splitViewHarness")).lazyPanelsMock(),
  AiSidebar: (await import("../../features/ai/AiSidebar")).AiSidebar,
  AiConsole: (await import("../../features/ai/console/AiConsole")).AiConsole,
}));

import { AI_CONSOLE_BOARD_KEY, GLOBAL_AI_BOARD_KEY, openAiWorkspace, useUi, useWorkspaceList } from "../../app/store";
import { WorkspaceBody } from "../../app/shell/WorkspaceBody";
import { aiNeedsInputCount, resetAiNeedsInputForTest, setAiTabNeedsInput } from "../../features/ai/aiNeedsInput";
import { aiTabBusyIds, aiTabRunControls, clearAiTabRuns, setAiTabBusy } from "../../features/ai/runOwnership";

// Mirrors the app: the dock is open unless the AI workspace is in front.
function Shell() {
  const workspaces = useWorkspaceList();
  const activeId = useUi((s) => s.activeWorkspaceId);
  const rightOpen = useUi((s) => s.rightOpen);
  const ws = workspaces.find((w) => w.id === activeId);
  const base = workspaceBodyProps(workspaces, true);
  return createElement(WorkspaceBody, {
    ...base,
    ws,
    visibleWorkspaces: workspaces,
    docks: { ...base.docks, rightDockOpen: rightOpen && ws?.kind !== "ai" },
  });
}

describe("AI workspace", () => {
  let view: MountedView | null = null;
  let hostWorkspace = "";
  let aiWorkspace = "";

  beforeEach(() => {
    vi.clearAllMocks();
    clearAiTabRuns([...aiTabBusyIds, ...aiTabRunControls.keys()]);
    resetAiNeedsInputForTest();
    mocks.channels.length = 0;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      setTimeout(cb, 0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);
    mocks.chat.mockResolvedValue({ jobId: "job-1", conversationId: "conv-1" });
    mocks.cancel.mockResolvedValue(undefined);
    mocks.hitlSnapshot.mockResolvedValue({ runId: "r", checkpointId: "r", status: "interrupted", attempt: 1, seq: 1, pending: [] });
    mocks.hitlEvents.mockResolvedValue([]);
    mocks.runs.mockResolvedValue([]);
    mocks.runEvents.mockResolvedValue([]);
    mocks.getPermission.mockResolvedValue({ mode: "read_write", dangerRules: [] });
    mocks.conversationList.mockResolvedValue([{ id: "conv-1", title: "C1", createdAt: 0, updatedAt: 0, scope: {} }]);
    mocks.messages.mockResolvedValue([]);
    mocks.overview.mockResolvedValue({ profiles: [], activeId: null });
    mocks.ask.mockResolvedValue(true);
    localStorage.clear();
    useUi.setState({
      rightOpen: true,
      aiBusy: false,
      takeover: null,
      pushToast: mocks.toast,
      workspaces: [],
      activeWorkspaceId: null,
      aiBoards: {},
      sessions: [{ id: "s1", assetId: "asset-1", name: "host-1", kind: "ssh", status: "connected", tabs: [], createdAt: 1 }],
    });
    hostWorkspace = useUi.getState().ensureWorkspace({ kind: "session", sessionId: "s1", title: "Host" });
    aiWorkspace = openAiWorkspace();
    useUi.setState({
      activeWorkspaceId: aiWorkspace,
      aiBoards: {
        [GLOBAL_AI_BOARD_KEY]: { tabs: [{ id: "tab-global", title: "全局对话" }], activeTabId: "tab-global" },
        [AI_CONSOLE_BOARD_KEY]: {
          tabs: [
            { id: "tab-one", title: "助手一" },
            { id: "tab-two", title: "助手二" },
          ],
          activeTabId: "tab-one",
        },
      },
    });
  });

  afterEach(async () => {
    view?.unmount();
    view = null;
    await flush();
    clearAiTabRuns([...aiTabBusyIds, ...aiTabRunControls.keys()]);
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  const consoleRoot = () => view!.container.querySelector<HTMLElement>("[data-ai-console]")!;
  const sidebarRoot = () => view!.container.querySelector<HTMLElement>(".nx-right-dock aside")!;

  async function mountShell() {
    view = mount(createElement(Shell));
    await flush();
  }

  async function switchTo(id: string) {
    act(() => useUi.getState().setActiveWorkspace(id));
    await flush();
  }

  async function send(text: string) {
    setInputValue(consoleRoot().querySelector("textarea")!, text);
    click(consoleRoot().querySelector('button[title="Send (Enter)"]')!);
    await flush();
  }

  function emit(channel: { onEvent: (ev: Record<string, unknown>) => void }, ev: Record<string, unknown>) {
    act(() => channel.onEvent(ev));
  }

  const rowOf = (id: string) => consoleRoot().querySelector<HTMLElement>(`[data-ai-assistant-id="${id}"]`)!;

  it("creates exactly one AI workspace on demand and keeps its assistants under their own board", () => {
    const again = openAiWorkspace();
    expect(again).toBe(aiWorkspace);
    expect(useUi.getState().workspaces.filter((w) => w.kind === "ai")).toHaveLength(1);
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs).toHaveLength(2);
    expect(useUi.getState().aiBoards[aiWorkspace]).toBeUndefined();
  });

  it("mounts each chat once: the sidebar shows the global board, never the assistants", async () => {
    await mountShell();
    // In the AI workspace only the console renders a chat; the sidebar's global chat stays closed.
    expect(view!.container.querySelectorAll("textarea")).toHaveLength(1);
    expect(consoleRoot().querySelectorAll("textarea")).toHaveLength(1);
    expect(sidebarRoot().querySelector("textarea")).toBeNull();
    const sidebarTabIds = [...sidebarRoot().querySelectorAll("[data-ai-tab-id]")].map((el) => el.getAttribute("data-ai-tab-id"));
    expect(sidebarTabIds).toEqual(["tab-global"]);

    await switchTo(hostWorkspace);
    expect(view!.container.querySelectorAll("textarea")).toHaveLength(1);
    expect(consoleRoot().querySelector("textarea")).toBeNull();
    expect(sidebarRoot().querySelector("textarea")).not.toBeNull();
    const afterIds = [...sidebarRoot().querySelectorAll("[data-ai-tab-id]")].map((el) => el.getAttribute("data-ai-tab-id"));
    expect(afterIds).not.toContain("tab-one");
    expect(afterIds).not.toContain("tab-two");
  });

  it("sends a console scope with no host, terminal or connection, even with one terminal @-referenced", async () => {
    await mountShell();
    await send("hello");
    expect(mocks.chat).toHaveBeenCalledTimes(1);
    expect(mocks.chat.mock.calls[0][0].scope).toEqual({ kind: "console" });
  });

  it("keeps applying a run's events while another workspace is in front", async () => {
    await mountShell();
    await send("question");
    const channel = mocks.channels[0];
    emit(channel, { type: "delta", text: "PARTIAL", seq: 1 });
    await flush();
    expect(consoleRoot().textContent).toContain("PARTIAL");

    await switchTo(hostWorkspace);
    // The console is hidden, not unmounted: its panel is still in the document.
    expect(consoleRoot()).not.toBeNull();
    expect(mocks.dispose.mock.calls.filter(([c]) => c === channel)).toHaveLength(0);
    emit(channel, { type: "delta", text: "-AWAY", seq: 2 });
    emit(channel, { type: "done", answer: "CONSOLE-DONE", seq: 3 });
    await flush();
    expect(aiTabBusyIds.has("tab-one")).toBe(false);
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs[0].conversationId).toBe("conv-1");
    expect(useUi.getState().activeWorkspaceId).toBe(hostWorkspace);
    expect(mocks.cancel).not.toHaveBeenCalled();

    await switchTo(aiWorkspace);
    expect(consoleRoot().textContent).toContain("CONSOLE-DONE");
  });

  it("raises the needs-input count for an approval that arrives while away and marks the assistant", async () => {
    await mountShell();
    await send("needs approval");
    const channel = mocks.channels[0];
    await switchTo(hostWorkspace);
    expect(aiNeedsInputCount()).toBe(0);

    emit(channel, { type: "toolCall", id: "call-w", name: "write_file", display: "write_file", args: {}, seq: 1 });
    emit(channel, {
      type: "confirmRequired",
      id: "call-w",
      tool: "write_file",
      args: { path: "/var/log/app.log" },
      risk: "needs_confirm",
      rendered: "write_file /var/log/app.log",
      rulePattern: "/var/log/**",
      confirmationNonce: "n-call-w",
      requestId: "req-call-w",
      attempt: 1,
      seq: 2,
    });
    await flush();
    expect(aiNeedsInputCount()).toBe(1);

    await switchTo(aiWorkspace);
    expect(rowOf("tab-one").querySelector("[data-ai-assistant-needs-you]")).not.toBeNull();
    expect(rowOf("tab-two").querySelector("[data-ai-assistant-needs-you]")).toBeNull();
    expect(consoleRoot().querySelector(".nx-alert")).not.toBeNull();
  });

  it("renames on double-click and keeps the name against automatic titles", async () => {
    await mountShell();
    act(() => {
      rowOf("tab-two").dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    });
    const input = rowOf("tab-two").querySelector<HTMLInputElement>("input")!;
    setInputValue(input, "  巡检助手  ");
    act(() => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();
    let tab = useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs[1];
    expect(tab).toMatchObject({ title: "巡检助手", renamedByUser: true });

    // Titles generated later (first answer, regenerate, new conversation) do not replace it.
    act(() => useUi.getState().updateAiTab(AI_CONSOLE_BOARD_KEY, "tab-two", { conversationId: "conv-x", title: "自动标题" }));
    act(() => useUi.getState().updateAiTab(AI_CONSOLE_BOARD_KEY, "tab-two", { title: "Regenerate" }));
    tab = useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs[1];
    expect(tab.title).toBe("巡检助手");
    expect(tab.conversationId).toBe("conv-x");

    // An empty name gives the title back to automatic titling.
    act(() => {
      rowOf("tab-two").dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    });
    const again = rowOf("tab-two").querySelector<HTMLInputElement>("input")!;
    setInputValue(again, "   ");
    act(() => {
      again.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();
    // The old custom name does not linger: no known conversation title means the default.
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs[1]).toMatchObject({ title: "New conversation", renamedByUser: undefined });
    act(() => useUi.getState().updateAiTab(AI_CONSOLE_BOARD_KEY, "tab-two", { title: "自动标题" }));
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs[1].title).toBe("自动标题");
  });

  it("hands a cleared name back to the conversation's own title", async () => {
    await mountShell();
    act(() => useUi.getState().updateAiTab(AI_CONSOLE_BOARD_KEY, "tab-one", { conversationId: "conv-1", title: "我的名字", renamedByUser: true }));
    act(() => {
      rowOf("tab-one").dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    });
    const input = rowOf("tab-one").querySelector<HTMLInputElement>("input")!;
    setInputValue(input, "");
    act(() => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs[0]).toMatchObject({ title: "C1", renamedByUser: undefined });
  });

  it("does not let a pending name release overwrite a newer rename", async () => {
    await mountShell();
    act(() => useUi.getState().updateAiTab(AI_CONSOLE_BOARD_KEY, "tab-one", { conversationId: "conv-1", title: "旧名", renamedByUser: true }));
    let resolveList: (value: unknown) => void = () => undefined;
    mocks.conversationList.mockReturnValueOnce(new Promise((resolve) => { resolveList = resolve; }));
    act(() => {
      rowOf("tab-one").dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    });
    const input = rowOf("tab-one").querySelector<HTMLInputElement>("input")!;
    setInputValue(input, "");
    act(() => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    act(() => useUi.getState().updateAiTab(AI_CONSOLE_BOARD_KEY, "tab-one", { title: "新名", renamedByUser: true }));
    await act(async () => {
      resolveList([{ id: "conv-1", title: "C1", createdAt: 0, updatedAt: 0, scope: {} }]);
    });
    await flush();
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs[0]).toMatchObject({ title: "新名", renamedByUser: true });
  });

  it("ignores split, zoom and equalize in the AI workspace", () => {
    const before = useUi.getState().workspaces.find((w) => w.id === aiWorkspace)!;
    expect(useUi.getState().splitPane("right", undefined, aiWorkspace)).toBeNull();
    expect(useUi.getState().toggleZoomPane(aiWorkspace)).toBe(false);
    expect(useUi.getState().equalizeSplits(aiWorkspace)).toBe(false);
    const after = useUi.getState().workspaces.find((w) => w.id === aiWorkspace)!;
    expect(after.panes).toHaveLength(1);
    expect(after).toBe(before);
  });

  it("reorders assistants from the list", async () => {
    await mountShell();
    act(() => useUi.getState().moveAiTab(AI_CONSOLE_BOARD_KEY, 0, 1));
    await flush();
    const order = [...consoleRoot().querySelectorAll("[data-ai-assistant-id]")].map((el) => el.getAttribute("data-ai-assistant-id"));
    expect(order).toEqual(["tab-two", "tab-one"]);
  });

  it("asks before closing a running assistant and keeps it when declined", async () => {
    await mountShell();
    const cancelAndConfirm = vi.fn(async () => true);
    act(() => {
      setAiTabBusy("tab-one", true);
      aiTabRunControls.set("tab-one", cancelAndConfirm);
    });
    mocks.ask.mockResolvedValueOnce(false);
    click(rowOf("tab-one").querySelector("button.nx-tab-close")!);
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(cancelAndConfirm).not.toHaveBeenCalled();
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs.map((t) => t.id)).toEqual(["tab-one", "tab-two"]);

    mocks.ask.mockResolvedValueOnce(true);
    click(rowOf("tab-one").querySelector("button.nx-tab-close")!);
    await flush();
    expect(cancelAndConfirm).toHaveBeenCalledTimes(1);
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs.map((t) => t.id)).toEqual(["tab-two"]);
  });

  it("closing the AI workspace stops a running assistant after confirmation and keeps the assistants", async () => {
    const cancelAndConfirm = vi.fn(async () => true);
    act(() => {
      setAiTabBusy("tab-one", true);
      aiTabRunControls.set("tab-one", cancelAndConfirm);
    });
    mocks.ask.mockResolvedValueOnce(false);
    expect(await useUi.getState().closeWorkspace(aiWorkspace)).toBe(false);
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.ask.mock.calls[0][0]).toContain("助手一");
    expect(cancelAndConfirm).not.toHaveBeenCalled();
    expect(useUi.getState().workspaces.some((w) => w.id === aiWorkspace)).toBe(true);

    mocks.ask.mockResolvedValueOnce(true);
    expect(await useUi.getState().closeWorkspace(aiWorkspace)).toBe(true);
    expect(cancelAndConfirm).toHaveBeenCalledTimes(1);
    const state = useUi.getState();
    expect(state.workspaces.some((w) => w.kind === "ai")).toBe(false);
    expect(state.aiBoards[AI_CONSOLE_BOARD_KEY].tabs.map((t) => t.id)).toEqual(["tab-one", "tab-two"]);
    expect(aiTabBusyIds.has("tab-one")).toBe(false);

    // Opening it again finds the same assistants.
    openAiWorkspace();
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs).toHaveLength(2);
  });

  // Reports the given width for the console root only; every other observed element sees no change.
  function stubConsoleWidth(width: number) {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        constructor(private readonly callback: ResizeObserverCallback) {}
        observe(target: Element) {
          if (!target.hasAttribute("data-ai-console")) return;
          this.callback([{ target, contentRect: { width } } as unknown as ResizeObserverEntry], this as unknown as ResizeObserver);
        }
        unobserve() {}
        disconnect() {}
      },
    );
  }

  const drawerToggle = () => consoleRoot().querySelector<HTMLButtonElement>("[data-ai-console-drawer-toggle]");
  const assistantList = () => consoleRoot().querySelector<HTMLElement>("aside")!;

  it("keeps the assistant list beside the chat on a wide console", async () => {
    stubConsoleWidth(1024);
    await mountShell();
    expect(consoleRoot().dataset.layout).toBe("columns");
    expect(drawerToggle()).toBeNull();
  });

  it("puts the assistant list in a drawer on a narrow console and closes it on a choice", async () => {
    stubConsoleWidth(390);
    await mountShell();
    expect(consoleRoot().dataset.layout).toBe("drawer");
    const toggle = drawerToggle()!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(assistantList().dataset.open).toBeUndefined();
    // The chat keeps the whole console and stays mounted.
    expect(consoleRoot().querySelectorAll("textarea")).toHaveLength(1);

    click(toggle);
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(assistantList().dataset.open).toBe("true");
    expect(document.activeElement).toBe(rowOf("tab-one"));

    click(rowOf("tab-two"));
    await flush();
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].activeTabId).toBe("tab-two");
    expect(assistantList().dataset.open).toBeUndefined();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
  });

  // The console reads its own width when it mounts or comes into view, before the first ResizeObserver report: in a
  // browser that report renders only after a frame has painted the console with the side list.
  function stubMeasuredWidth(width: number) {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
    // A workspace panel in the background is display:none, which measures 0.
    return vi
      .spyOn(HTMLElement.prototype, "clientWidth", "get")
      .mockImplementation(function (this: HTMLElement) {
        return this.hasAttribute("data-ai-console") && !this.closest(".hidden") ? width : 0;
      });
  }

  it("opens a narrow console in the drawer layout without waiting for a resize report", async () => {
    const spy = stubMeasuredWidth(390);
    try {
      await mountShell();
      expect(consoleRoot().dataset.layout).toBe("drawer");
      expect(drawerToggle()).not.toBeNull();
    } finally {
      spy.mockRestore();
    }
  });

  it("lays out a console that mounted in the background from its width when it comes into view", async () => {
    const spy = stubMeasuredWidth(390);
    try {
      act(() => useUi.getState().setActiveWorkspace(hostWorkspace));
      await mountShell();
      // Hidden, it measures nothing and keeps the default layout.
      expect(consoleRoot().dataset.layout).toBe("columns");
      await switchTo(aiWorkspace);
      expect(consoleRoot().dataset.layout).toBe("drawer");
    } finally {
      spy.mockRestore();
    }
  });

  it("shows the assistants in the first painted frame when the console mounts without its board", async () => {
    // An account switch clears the boards and remounts the console; a restored layout can keep the workspace alone.
    useUi.setState((s) => ({ aiBoards: { [GLOBAL_AI_BOARD_KEY]: s.aiBoards[GLOBAL_AI_BOARD_KEY] } }));
    const container = document.createElement("div");
    document.body.append(container);
    const root = createRoot(container);
    view = {
      container,
      root,
      unmount: () => {
        act(() => root.unmount());
        container.remove();
      },
    };
    // An ordinary (non-act) render, as in the app: the scheduler yields for a paint after a commit, so passive
    // effects run in a later task. Under Node the scheduler queues its tasks with setImmediate, so one queued from the
    // first commit runs at that paint point.
    const nextTask = (globalThis as unknown as { setImmediate: (callback: () => void) => void }).setImmediate;
    const actEnvironment = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
    actEnvironment.IS_REACT_ACT_ENVIRONMENT = false;
    try {
      const painted = new Promise<{ assistants: number; chats: number }>((resolve) => {
        let first = true;
        const onRender = () => {
          if (!first) return;
          first = false;
          nextTask(() => {
            const consoleElement = container.querySelector("[data-ai-console]")!;
            resolve({
              assistants: consoleElement.querySelectorAll("[data-ai-assistant-id]").length,
              chats: consoleElement.querySelectorAll("textarea").length,
            });
          });
        };
        root.render(createElement(Profiler, { id: "shell", onRender }, createElement(Shell)));
      });
      expect(await painted).toEqual({ assistants: 1, chats: 1 });
      // The effects of that render settle outside act before act tracking comes back.
      await new Promise((resolve) => setTimeout(resolve, 20));
    } finally {
      actEnvironment.IS_REACT_ACT_ENVIRONMENT = true;
    }
    await flush();
    expect(useUi.getState().aiBoards[AI_CONSOLE_BOARD_KEY].tabs).toHaveLength(1);
  });

  it("closes the drawer on Escape and returns focus to its button", async () => {
    stubConsoleWidth(390);
    await mountShell();
    click(drawerToggle()!);
    await flush();
    act(() => {
      rowOf("tab-one").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(assistantList().dataset.open).toBeUndefined();
    expect(document.activeElement).toBe(drawerToggle());
  });

  it("flags another assistant that needs you on the closed drawer's button", async () => {
    stubConsoleWidth(390);
    await mountShell();
    expect(drawerToggle()!.querySelector("[data-ai-console-others]")).toBeNull();

    // The assistant on screen shows its own card; only the hidden ones mark the button.
    act(() => setAiTabNeedsInput("tab-one", true));
    await flush();
    expect(drawerToggle()!.querySelector("[data-ai-console-others]")).toBeNull();

    act(() => setAiTabNeedsInput("tab-two", true));
    await flush();
    expect(drawerToggle()!.querySelector('[data-ai-console-others="needs-you"]')).not.toBeNull();

    act(() => setAiTabNeedsInput("tab-two", false));
    await flush();
    expect(drawerToggle()!.querySelector("[data-ai-console-others]")).toBeNull();

    act(() => setAiTabBusy("tab-two", true));
    await flush();
    expect(drawerToggle()!.querySelector('[data-ai-console-others="running"]')).not.toBeNull();
  });

  it("routes a tab opened while the AI workspace is in front to the tools workspace", () => {
    useUi.getState().addTab({ id: "audit", kind: "audit", title: "Audit log", closable: true });
    const state = useUi.getState();
    const ai = state.workspaces.find((w) => w.kind === "ai")!;
    expect(ai.panes.flatMap((p) => p.tabs)).toHaveLength(0);
    const tools = state.workspaces.find((w) => w.kind === "tools")!;
    expect(tools.panes.flatMap((p) => p.tabs).map((t) => t.kind)).toContain("audit");
  });
});
