/** @vitest-environment jsdom */
import { describe, expect, it } from "vitest";
import { sanitizeLayout, serializeLayout } from "../../app/layout";
import { mergeLayout, sharedLayoutKey, hasPersistentLayoutChange, type PersistedLayout } from "../../app/layoutMerge";
import { ALL_PROJECTS, filterWorkspacesForProject, projectFocusForGroup } from "../../app/projectFocus";
import { AI_CONSOLE_BOARD_KEY, aiBoardKeyForWorkspace, aiSidebarBoardKey, type AiBoard, type Workspace } from "../../app/store";
import { aiScopeForWorkspace, runScopeForRefs, type RefChip } from "../../features/ai/panel/aiSidebarShared";

function aiWorkspace(id = "ws-ai"): Workspace {
  return {
    id,
    kind: "ai",
    title: "AI assistant",
    panes: [{ id: "p-ai", tabs: [], activeTabId: null }],
    activePaneId: "p-ai",
    closable: true,
  };
}

function consoleBoard(titles: Record<string, { title: string; renamedByUser?: boolean }>): AiBoard {
  const tabs = Object.entries(titles).map(([id, value]) => ({ id, conversationId: `conv-${id}`, ...value }));
  return { tabs, activeTabId: tabs[0].id };
}

function source(workspaces: Workspace[], aiBoards: Record<string, AiBoard>) {
  return {
    leftOpen: true,
    leftMode: "assets" as const,
    rightOpen: true,
    leftWidth: 248,
    rightWidth: 352,
    workspaces,
    activeWorkspaceId: workspaces[0]?.id ?? null,
    aiBoards,
  };
}

function layoutOf(workspaces: Workspace[], aiBoards: Record<string, AiBoard>): PersistedLayout {
  return serializeLayout(source(workspaces, aiBoards))!;
}

describe("AI workspace persistence", () => {
  it("round-trips the workspace, the console board and a rename lock", () => {
    const board = consoleBoard({ a: { title: "巡检", renamedByUser: true }, b: { title: "New conversation" } });
    const stored = JSON.parse(JSON.stringify(layoutOf([aiWorkspace()], { [AI_CONSOLE_BOARD_KEY]: board })));
    const restored = sanitizeLayout(stored)!;
    expect(restored.workspaces.map((w) => w.kind)).toEqual(["ai"]);
    expect(restored.aiBoards[AI_CONSOLE_BOARD_KEY].tabs).toEqual([
      expect.objectContaining({ id: "a", title: "巡检", renamedByUser: true }),
      expect.objectContaining({ id: "b", title: "New conversation" }),
    ]);
    expect(restored.aiBoards[AI_CONSOLE_BOARD_KEY].tabs[1].renamedByUser).toBeUndefined();
  });

  it("keeps the assistants when the workspace is not part of the layout", () => {
    const stored = JSON.parse(JSON.stringify(layoutOf([], { [AI_CONSOLE_BOARD_KEY]: consoleBoard({ a: { title: "A" } }) })));
    expect(Object.keys(sanitizeLayout(stored)!.aiBoards)).toEqual([AI_CONSOLE_BOARD_KEY]);
  });

  it("writes a format version a client without the AI workspace refuses to read", () => {
    const stored = layoutOf([aiWorkspace()], {});
    expect(stored.v).toBeGreaterThan(4);
  });

  it("merges one AI workspace per account and carries a rename across devices", () => {
    const base = layoutOf([aiWorkspace("ws-1")], { [AI_CONSOLE_BOARD_KEY]: consoleBoard({ a: { title: "New conversation" } }) });
    const local = layoutOf([aiWorkspace("ws-1")], { [AI_CONSOLE_BOARD_KEY]: consoleBoard({ a: { title: "New conversation" } }) });
    const remote = layoutOf([aiWorkspace("ws-2")], {
      [AI_CONSOLE_BOARD_KEY]: consoleBoard({ a: { title: "运维", renamedByUser: true } }),
    });
    const merged = mergeLayout(base, local, remote);
    expect(merged.workspaces.filter((w) => w.kind === "ai")).toHaveLength(1);
    expect(merged.aiBoards[AI_CONSOLE_BOARD_KEY].tabs[0]).toMatchObject({ title: "运维", renamedByUser: true });
    expect(sharedLayoutKey(merged)).toContain("renamedByUser");
    expect(hasPersistentLayoutChange({ workspaces: local.workspaces, aiBoards: local.aiBoards }, { workspaces: remote.workspaces, aiBoards: remote.aiBoards })).toBe(true);
  });

  it("keeps a name typed on one device against an automatic title set on another", () => {
    const tab = (title: string, renamedByUser?: boolean): AiBoard => ({
      tabs: [{ id: "a", conversationId: "conv-a", title, ...(renamedByUser ? { renamedByUser } : {}) }],
      activeTabId: "a",
    });
    const base = layoutOf([aiWorkspace()], { [AI_CONSOLE_BOARD_KEY]: tab("New conversation") });
    const renamed = layoutOf([aiWorkspace()], { [AI_CONSOLE_BOARD_KEY]: tab("Mine", true) });
    const auto = layoutOf([aiWorkspace()], { [AI_CONSOLE_BOARD_KEY]: tab("Auto") });
    for (const [local, remote] of [[renamed, auto], [auto, renamed]]) {
      expect(mergeLayout(base, local, remote).aiBoards[AI_CONSOLE_BOARD_KEY].tabs[0]).toMatchObject({ title: "Mine", renamedByUser: true });
    }
    // Without a base (both devices added the assistant) the typed name still wins.
    expect(mergeLayout(null, renamed, auto).aiBoards[AI_CONSOLE_BOARD_KEY].tabs[0]).toMatchObject({ title: "Mine", renamedByUser: true });
    expect(mergeLayout(null, auto, renamed).aiBoards[AI_CONSOLE_BOARD_KEY].tabs[0]).toMatchObject({ title: "Mine", renamedByUser: true });
  });

  it("reduces a synced AI workspace to one empty pane", () => {
    const split: Workspace = {
      ...aiWorkspace(),
      panes: [
        { id: "p1", tabs: [], activeTabId: null },
        { id: "p2", tabs: [], activeTabId: null },
      ],
      layoutTree: { type: "split", id: "s", direction: "right", ratio: 0.5, a: { type: "leaf", id: "l1", paneId: "p1" }, b: { type: "leaf", id: "l2", paneId: "p2" } },
    } as unknown as Workspace;
    const stored = JSON.parse(JSON.stringify({ ...layoutOf([aiWorkspace()], {}), workspaces: [split] }));
    const restored = sanitizeLayout(stored)!;
    expect(restored.workspaces[0].panes).toHaveLength(1);
    expect(restored.workspaces[0].panes[0].id).toBe("p1");
  });

  it("keeps a console board that only one side has", () => {
    const local = layoutOf([aiWorkspace()], { [AI_CONSOLE_BOARD_KEY]: consoleBoard({ a: { title: "A" } }) });
    const remote = layoutOf([], {});
    const merged = mergeLayout(null, local, remote);
    expect(merged.workspaces.map((w) => w.kind)).toEqual(["ai"]);
    expect(Object.keys(merged.aiBoards)).toEqual([AI_CONSOLE_BOARD_KEY]);
  });

  it("is not hidden by a project focus", () => {
    const inventory = { assets: [], groups: [] };
    expect(filterWorkspacesForProject([aiWorkspace()], projectFocusForGroup("g1"), inventory)).toHaveLength(1);
    expect(filterWorkspacesForProject([aiWorkspace()], ALL_PROJECTS, inventory)).toHaveLength(1);
  });
});

describe("AI workspace boards and scope", () => {
  it("maps each workspace kind to its board", () => {
    expect(aiBoardKeyForWorkspace("ai", "ws-ai")).toBe(AI_CONSOLE_BOARD_KEY);
    expect(aiBoardKeyForWorkspace("tools", "ws-t")).toBe("global");
    expect(aiBoardKeyForWorkspace("session", "ws-s")).toBe("ws-s");
    // The sidebar never shows the console board.
    expect(aiSidebarBoardKey(aiWorkspace())).toBe("global");
  });

  it("builds a console scope with no implicit target", () => {
    expect(aiScopeForWorkspace(null, "s1", "t1", AI_CONSOLE_BOARD_KEY)).toEqual({ kind: "console" });
    expect(aiScopeForWorkspace(null, "s1", "t1", "ws-s")).toEqual({ sessionId: "s1", tabId: "t1" });
  });

  it("keeps the console scope when exactly one terminal is referenced", () => {
    const ref: RefChip = { id: "tab:1", kind: "tab", label: "t", detail: "d", refId: "kernel-1", sessionId: "s9" };
    expect(runScopeForRefs({ kind: "console" }, [ref])).toEqual({ kind: "console" });
    expect(runScopeForRefs({}, [ref])).toEqual({ sessionId: "s9", tabId: "kernel-1" });
  });
});
