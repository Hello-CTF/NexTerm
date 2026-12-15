/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  ask: vi.fn(),
  askChoice: vi.fn(),
  askChoiceRemember: vi.fn(),
  closeTab: vi.fn(),
  listLive: vi.fn(),
  listDurable: vi.fn(),
  sessionList: vi.fn(),
  disconnect: vi.fn(),
  releaseIdle: vi.fn(),
}));
vi.mock("../../ui/dialogs", () => ({ ask: mocks.ask, askChoice: mocks.askChoice, askChoiceRemember: mocks.askChoiceRemember }));
vi.mock("../../ipc/commands", () => ({
  dbApi: {},
  vaultApi: {},
  sessionApi: { list: mocks.sessionList, disconnect: mocks.disconnect, releaseIdle: mocks.releaseIdle },
  terminalApi: { closeTab: mocks.closeTab, listLive: mocks.listLive, listDurable: mocks.listDurable },
}));

import { getTerminalPrefs, setTerminalCloseAction } from "../../app/preferences";
import {
  applyPreconfirmedClose,
  closeWorkspaces,
  collectWorkspaceClose,
  pushWorkspaceCloseToast,
  requestCloseTab,
  useUi,
  type AppTab,
  type Workspace,
} from "../../app/store";
import type { LiveTabInfo, SessionInfo } from "../../ipc/commands";
import { ALL_PROJECTS, projectFocusForGroup, type ProjectInventory } from "../../app/projectFocus";

function terminal(id: string, extra: Partial<AppTab> = {}): AppTab {
  return { id, kind: "terminal", title: id, sessionId: "s", tabId: `kernel-${id}`, closable: true, retainable: true, ...extra };
}

function audit(id: string): AppTab {
  return { id, kind: "audit", title: id, closable: true };
}

function session(): SessionInfo {
  return { id: "s", assetId: "a", name: "session", kind: "ssh", status: "connected", tabs: [], createdAt: 0 };
}

function workspace(id: string, tabs: AppTab[]): Workspace {
  return {
    id,
    kind: "session",
    title: id,
    sessionId: "s",
    assetKind: "ssh",
    panes: [{ id: `${id}-p`, tabs, activeTabId: tabs[0]?.id ?? null }],
    activePaneId: `${id}-p`,
    closable: true,
  };
}

function liveTabs(): LiveTabInfo[] {
  return useUi.getState().workspaces.flatMap((w) =>
    w.panes.flatMap((p) =>
      p.tabs
        .filter((tab) => tab.kind === "terminal" && tab.tabId)
        .map((tab) => ({
          tabId: tab.tabId as string,
          sessionId: "s",
          sessionName: "session",
          sessionKind: "ssh",
          cols: 80,
          rows: 24,
          sizeOwner: null,
          subscribers: 1,
          viewers: 1,
          exited: false,
          lastOutputMsAgo: 0,
        })),
    ),
  );
}

function workspaceIds(): string[] {
  return useUi.getState().workspaces.map((w) => w.id);
}

beforeEach(() => {
  vi.resetAllMocks();
  mocks.listLive.mockImplementation(async () => liveTabs());
  mocks.listDurable.mockResolvedValue([]);
  mocks.sessionList.mockResolvedValue([session()]);
  mocks.disconnect.mockResolvedValue(undefined);
  mocks.releaseIdle.mockResolvedValue(true);
  mocks.closeTab.mockResolvedValue(undefined);
  setTerminalCloseAction("ask");
  useUi.setState({ sessions: [session()], workspaces: [], activeWorkspaceId: null, toasts: [], workspaceRuntime: {} });
});

afterEach(() => {
  setTerminalCloseAction("ask");
});

describe("closing a running terminal from a key chord", () => {
  it("asks once before a kill preference ends the process, with Cancel as the safe answer", async () => {
    setTerminalCloseAction("kill");
    useUi.setState({ workspaces: [workspace("w1", [terminal("t1")])], activeWorkspaceId: "w1" });
    mocks.ask.mockResolvedValueOnce(false);

    await requestCloseTab("t1", { viaShortcut: true });

    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.ask.mock.calls[0][1]).toMatchObject({ kind: "warning", confirmLabel: "End process" });
    expect(mocks.closeTab).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    await requestCloseTab("t1", { viaShortcut: true });
    expect(mocks.ask).toHaveBeenCalledTimes(2);
    expect(mocks.closeTab).toHaveBeenCalledWith("kernel-t1", "kill", "s");
  });

  it("still ends the process without a dialog when the kill preference is used with the mouse", async () => {
    setTerminalCloseAction("kill");
    useUi.setState({ workspaces: [workspace("w1", [terminal("t1")])], activeWorkspaceId: "w1" });

    await requestCloseTab("t1");

    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.closeTab).toHaveBeenCalledWith("kernel-t1", "kill", "s");
  });

  it("focuses Cancel in the background-or-end choice it opens", async () => {
    useUi.setState({ workspaces: [workspace("w1", [terminal("t1")])], activeWorkspaceId: "w1" });
    mocks.askChoiceRemember.mockResolvedValueOnce(null);

    await requestCloseTab("t1", { viaShortcut: true });
    expect(mocks.askChoiceRemember.mock.calls[0][1]).toMatchObject({ focusCancel: true });

    mocks.askChoiceRemember.mockResolvedValueOnce(null);
    await requestCloseTab("t1");
    expect(mocks.askChoiceRemember.mock.calls[1][1]).toMatchObject({ focusCancel: false });
    expect(mocks.closeTab).not.toHaveBeenCalled();
  });

  it("asks before ending a terminal that cannot go to the background even with the kill preference", async () => {
    setTerminalCloseAction("kill");
    useUi.setState({ workspaces: [workspace("w1", [terminal("e1", { containerId: "c1" })])], activeWorkspaceId: "w1" });
    mocks.ask.mockResolvedValueOnce(false);

    await requestCloseTab("e1", { viaShortcut: true });

    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.closeTab).not.toHaveBeenCalled();
  });
});

describe("closing a workspace", () => {
  it("asks once, with the remember option, when it would also end a terminal that cannot go to the background", async () => {
    useUi.setState({
      workspaces: [workspace("w1", [terminal("t1"), terminal("e1", { containerId: "c1" })])],
      activeWorkspaceId: "w1",
    });
    mocks.askChoiceRemember.mockResolvedValueOnce({ key: "detach", remember: true });

    expect(await useUi.getState().closeWorkspace("w1")).toBe(true);

    expect(mocks.askChoiceRemember).toHaveBeenCalledTimes(1);
    const [message, options] = mocks.askChoiceRemember.mock.calls[0];
    expect(message).toContain("Container exec");
    expect(options.rememberLabel).toBe("Always use this choice");
    // Either choice ends the exec terminal too, so the dialog warns and focuses Cancel.
    expect(options).toMatchObject({ level: "warning", focusCancel: true });
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.closeTab).toHaveBeenCalledWith("kernel-t1", "detach", "s");
    expect(mocks.closeTab).toHaveBeenCalledWith("kernel-e1", "kill");
    expect(getTerminalPrefs().closeAction).toBe("detach");
  });

  it("activates the right neighbour of the closed active workspace, or the left one at the end", async () => {
    useUi.setState({
      workspaces: [workspace("w1", [audit("a1")]), workspace("w2", [audit("a2")]), workspace("w3", [audit("a3")]), workspace("w4", [audit("a4")])],
      activeWorkspaceId: "w2",
    });
    expect(await useUi.getState().closeWorkspace("w2")).toBe(true);
    expect(useUi.getState().activeWorkspaceId).toBe("w3");
    useUi.setState({ activeWorkspaceId: "w4" });
    expect(await useUi.getState().closeWorkspace("w4")).toBe(true);
    expect(useUi.getState().activeWorkspaceId).toBe("w3");
  });
});

describe("closing a workspace in a focused project", () => {
  afterEach(() => {
    useUi.setState({ activeProject: ALL_PROJECTS, projectInventory: null });
  });

  it("activates the next workspace the strip shows, not one of another project", async () => {
    const asset = (id: string, groupId: string) => ({
      id, groupId, kind: "ssh", name: id, host: null, port: null, username: null, authKind: null, keyPath: null, credId: null,
      options: {}, tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 1, deletedAt: null, builtin: false,
    });
    const inventory = {
      groups: [
        { id: "p1", parentId: null, name: "P1", sort: 0, createdAt: 1, updatedAt: 1 },
        { id: "p2", parentId: null, name: "P2", sort: 1, createdAt: 1, updatedAt: 1 },
      ],
      assets: [asset("x1", "p1"), asset("y", "p2"), asset("x2", "p1")],
    } as unknown as ProjectInventory;
    const inProject = (id: string, assetId: string) => ({ ...workspace(id, [audit(`${id}-a`)]), assetId });
    useUi.setState({
      workspaces: [inProject("w1", "x1"), inProject("w2", "y"), inProject("w3", "x2")],
      projectInventory: inventory,
      activeProject: projectFocusForGroup("p1"),
      activeWorkspaceId: "w1",
    });
    expect(await useUi.getState().closeWorkspace("w1")).toBe(true);
    expect(useUi.getState().activeWorkspaceId).toBe("w3");
  });
});

describe("closing all workspaces", () => {
  function seedTwo() {
    useUi.setState({
      workspaces: [workspace("w1", [terminal("t1"), audit("a1")]), workspace("w2", [terminal("t2")])],
      activeWorkspaceId: "w1",
    });
  }

  it("asks once for every workspace, and Cancel closes nothing", async () => {
    seedTwo();
    mocks.askChoiceRemember.mockResolvedValueOnce(null);

    await closeWorkspaces(["w2", "w1"]);

    expect(mocks.askChoiceRemember).toHaveBeenCalledTimes(1);
    expect(mocks.askChoiceRemember.mock.calls[0][0]).toContain("2 terminals");
    expect(mocks.askChoiceRemember.mock.calls[0][1]).toMatchObject({ title: "Close 2 workspaces" });
    // Only terminals that can go to the background: no other loss, so the background choice stays the default.
    expect(mocks.askChoiceRemember.mock.calls[0][1].focusCancel).toBeUndefined();
    expect(mocks.closeTab).not.toHaveBeenCalled();
    expect(workspaceIds()).toEqual(["w1", "w2"]);
  });

  it("closes every workspace under the one decision", async () => {
    seedTwo();
    mocks.askChoiceRemember.mockResolvedValueOnce({ key: "detach", remember: false });

    await closeWorkspaces(["w2", "w1"]);

    expect(mocks.askChoiceRemember).toHaveBeenCalledTimes(1);
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.closeTab).toHaveBeenCalledWith("kernel-t1", "detach", "s");
    expect(mocks.closeTab).toHaveBeenCalledWith("kernel-t2", "detach", "s");
    expect(workspaceIds()).toEqual([]);
  });

  it("confirms a workspace again when it would end something the batch dialog did not name", () => {
    const tabs = [terminal("t1")];
    const confirmed = collectWorkspaceClose(tabs, "ssh", "session", "w1");
    const same = collectWorkspaceClose(tabs, "ssh", "session", "w1");
    expect(applyPreconfirmedClose(same, { action: "kill", confirmed })).toBe(true);
    expect(same.preferredKills.map((tab) => tab.id)).toEqual(["t1"]);

    const grown = collectWorkspaceClose([...tabs, terminal("t9")], "ssh", "session", "w1");
    expect(applyPreconfirmedClose(grown, { action: "kill", confirmed })).toBe(false);
    expect(grown.preferredKills).toEqual([]);
  });

  it("confirms again when a terminal confirmed to keep running would now be ended", () => {
    // Confirmed as one to move to the background; before the close it turned out to be a regular SSH terminal.
    const confirmed = collectWorkspaceClose([terminal("t1")], "ssh", "session", "w1");
    expect(confirmed.detachable.map((tab) => tab.id)).toEqual(["t1"]);
    const regular = collectWorkspaceClose([terminal("t1", { durable: false, retainable: false })], "ssh", "session", "w1");
    expect(regular.blocked.map((tab) => tab.id)).toEqual(["t1"]);
    expect(applyPreconfirmedClose(regular, { action: "detach", confirmed })).toBe(false);

    // The other way round is covered: a terminal confirmed as ending may go to the background instead.
    const confirmedEnding = collectWorkspaceClose([terminal("t1", { durable: false, retainable: false })], "ssh", "session", "w1");
    const nowDetachable = collectWorkspaceClose([terminal("t1")], "ssh", "session", "w1");
    expect(applyPreconfirmedClose(nowDetachable, { action: "detach", confirmed: confirmedEnding })).toBe(true);
  });
});

describe("closing a tab", () => {
  it("activates the right neighbour of the closed active tab, or the left one at the end", async () => {
    useUi.setState({ workspaces: [workspace("w1", [audit("a1"), audit("a2"), audit("a3"), audit("a4")])], activeWorkspaceId: "w1" });
    useUi.getState().setActiveTab("a2");
    await requestCloseTab("a2");
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("a3");
    useUi.getState().setActiveTab("a4");
    await requestCloseTab("a4");
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("a3");
  });
});

describe("notices about processes left running", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("keeps a skipped remote kill on screen until dismissed, also when newer notices arrive", () => {
    vi.useFakeTimers();
    pushWorkspaceCloseToast("w1", {
      detached: 0,
      killed: 0,
      killUnreachable: 1,
      failed: 0,
      dbFailed: 0,
      succeededTabIds: new Set(),
      succeededDbConnIds: new Set(),
    }, true);
    const notice = useUi.getState().toasts.find((toast) => toast.text.includes("could not be ended"));
    expect(notice?.persistent).toBe(true);
    for (let i = 0; i < 6; i++) useUi.getState().pushToast("info", `notice ${i}`);
    vi.advanceTimersByTime(60_000);
    expect(useUi.getState().toasts.map((toast) => toast.id)).toEqual([notice?.id]);
    useUi.getState().dismissToast(notice!.id);
    expect(useUi.getState().toasts).toEqual([]);
  });

  it("folds repeated skipped-kill notices into one that counts them, and never drops the newest toast", () => {
    const outcome = {
      detached: 0,
      killed: 0,
      killUnreachable: 1,
      failed: 0,
      dbFailed: 0,
      succeededTabIds: new Set<string>(),
      succeededDbConnIds: new Set<string>(),
    };
    for (const title of ["w1", "w2", "w3", "w4", "w5"]) pushWorkspaceCloseToast(title, outcome, true);
    const notices = useUi.getState().toasts.filter((toast) => toast.text.includes("could not be ended"));
    expect(notices).toHaveLength(1);
    expect(notices[0].text).toContain('Closed "w5"');
    expect(notices[0].text).toContain("(5 similar notifications)");

    // Other persistent notices fill the stack: a new timed toast still shows.
    for (let i = 0; i < 4; i++) useUi.getState().pushToast("error", `left running ${i}`, undefined, { persistent: true });
    useUi.getState().pushToast("info", "newest");
    expect(useUi.getState().toasts.map((toast) => toast.text)).toContain("newest");
    expect(useUi.getState().toasts.filter((toast) => toast.persistent)).toHaveLength(5);
  });
});

describe("releasing the connection of a closed workspace", () => {
  async function flushReleases(): Promise<void> {
    for (let i = 0; i < 5; i += 1) await Promise.resolve();
  }

  it("asks the backend to release the session, keeping it for background terminals by default", async () => {
    useUi.setState({ workspaces: [workspace("w1", [audit("a1")])], activeWorkspaceId: "w1" });
    await useUi.getState().closeWorkspace("w1");
    await flushReleases();
    expect(workspaceIds()).toEqual([]);
    expect(mocks.releaseIdle).toHaveBeenCalledWith("s", true);
  });

  it("keeps the session while another workspace still uses it", async () => {
    useUi.setState({ workspaces: [workspace("w1", [audit("a1")]), workspace("w2", [audit("a2")])], activeWorkspaceId: "w1" });
    await useUi.getState().closeWorkspace("w1");
    await flushReleases();
    expect(workspaceIds()).toEqual(["w2"]);
    expect(mocks.releaseIdle).not.toHaveBeenCalled();
  });

  it("offers to disconnect after moving terminals to the background and releases the session when chosen", async () => {
    useUi.setState({ workspaces: [workspace("w1", [terminal("t1")])], activeWorkspaceId: "w1" });
    mocks.askChoiceRemember.mockResolvedValueOnce({ key: "detach-disconnect", remember: false });
    await useUi.getState().closeWorkspace("w1");
    await flushReleases();
    const choices = (mocks.askChoiceRemember.mock.calls[0][1] as { choices: { key: string }[] }).choices.map((c) => c.key);
    expect(choices).toEqual(["detach", "detach-disconnect", "kill"]);
    expect(mocks.closeTab).toHaveBeenCalledWith("kernel-t1", "detach", "s");
    expect(mocks.releaseIdle).toHaveBeenCalledWith("s", false);
    expect(getTerminalPrefs().closeAction).toBe("ask");
  });

  it("remembers the disconnect choice and applies it to the next close without asking", async () => {
    useUi.setState({ workspaces: [workspace("w1", [terminal("t1")])], activeWorkspaceId: "w1" });
    mocks.askChoiceRemember.mockResolvedValueOnce({ key: "detach-disconnect", remember: true });
    await useUi.getState().closeWorkspace("w1");
    expect(getTerminalPrefs().closeAction).toBe("detach-disconnect");

    mocks.releaseIdle.mockClear();
    useUi.setState({ workspaces: [workspace("w2", [terminal("t2")])], activeWorkspaceId: "w2" });
    await useUi.getState().closeWorkspace("w2");
    await flushReleases();
    expect(mocks.askChoiceRemember).toHaveBeenCalledTimes(1);
    expect(mocks.closeTab).toHaveBeenCalledWith("kernel-t2", "detach", "s");
    expect(mocks.releaseIdle).toHaveBeenCalledWith("s", false);
  });

  it("does not offer to disconnect when closing a single terminal tab", async () => {
    useUi.setState({ workspaces: [workspace("w1", [terminal("t1"), audit("a1")])], activeWorkspaceId: "w1" });
    mocks.askChoiceRemember.mockResolvedValueOnce({ key: "detach", remember: false });
    await requestCloseTab("t1");
    await flushReleases();
    const options = mocks.askChoiceRemember.mock.calls[0]?.[1] as { choices: { key: string }[] } | undefined;
    expect(options?.choices.map((c) => c.key) ?? []).not.toContain("detach-disconnect");
    expect(mocks.releaseIdle).not.toHaveBeenCalled();
  });
});
