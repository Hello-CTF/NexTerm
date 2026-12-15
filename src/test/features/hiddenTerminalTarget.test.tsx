/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, clickButton, flushUntil, mountWithClient, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  snippetList: vi.fn(),
  assetGet: vi.fn(),
  write: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});

vi.mock("../../ipc/commands", () => ({
  dbApi: {},
  sessionApi: {},
  vaultApi: {},
  terminalApi: { write: mocks.write },
  assetApi: { snippetList: mocks.snippetList, get: mocks.assetGet },
}));

import { SnippetsPanel } from "../../features/explorer/SnippetsPanel";
import { executeSnippet, terminalTarget } from "../../features/explorer/snippetInsert";
import { activeTerminalInsertTarget, selectHasActiveTerminal } from "../../features/terminal/insertCommand";
import { isActiveFileEditor } from "../../features/files/editorGuards";
import { projectFocusForGroup } from "../../app/projectFocus";
import { useUi, type Workspace } from "../../app/store";
import type { Asset, AssetGroup } from "../../ipc/commands";

function terminalWorkspace(id: string, assetId: string, tabId: string): Workspace {
  return {
    id,
    kind: "session",
    title: id,
    assetId,
    activePaneId: `${id}-pane`,
    panes: [
      {
        id: `${id}-pane`,
        activeTabId: `${id}-tab`,
        tabs: [{ id: `${id}-tab`, kind: "terminal", title: id, tabId, closable: true }],
      },
    ],
    closable: true,
  };
}

function editorWorkspace(id: string): Workspace {
  return {
    id,
    kind: "session",
    title: id,
    assetId: "prod",
    activePaneId: `${id}-pane`,
    panes: [
      {
        id: `${id}-pane`,
        activeTabId: `${id}-tab`,
        tabs: [{ id: `${id}-tab`, kind: "files", title: "f", sessionId: "s", path: "/a", closable: true }],
      },
    ],
    closable: true,
  };
}

const groups = [
  { id: "A", parentId: null, name: "A", sort: 0, createdAt: 1, updatedAt: 1 },
  { id: "B", parentId: null, name: "B", sort: 1, createdAt: 1, updatedAt: 1 },
] as AssetGroup[];
const assets = [{ id: "prod", groupId: "A", kind: "ssh", name: "prod" }] as unknown as Asset[];

function focusEmptyProject(workspace: Workspace) {
  useUi.setState({
    workspaces: [workspace],
    activeWorkspaceId: workspace.id,
    activeProject: projectFocusForGroup("B"),
    projectInventory: { assets, groups },
  });
}

function written(): Array<[string, string]> {
  return mocks.write.mock.calls.map(([id, data]) => [id as string, new TextDecoder().decode(data as Uint8Array)]);
}

const snippet = { id: "s1", name: "restart", body: "systemctl restart app", groupId: null, sort: 1 };

beforeEach(() => {
  vi.resetAllMocks();
  mocks.write.mockResolvedValue(undefined);
  mocks.ask.mockResolvedValue(true);
  useUi.setState({ toasts: [], pushToast: mocks.toast });
});

describe("project focus with no visible workspace", () => {
  it("never targets the hidden workspace of another project", () => {
    focusEmptyProject(terminalWorkspace("ws-prod", "prod", "term-prod"));
    const state = useUi.getState();
    expect(terminalTarget()).toHaveProperty("blocked");
    expect(selectHasActiveTerminal(state)).toBe(false);
    expect(activeTerminalInsertTarget()).toBeNull();
  });

  it("does not treat a hidden editor as the active one", () => {
    focusEmptyProject(editorWorkspace("ws-edit"));
    expect(isActiveFileEditor(useUi.getState(), "s", "/a")).toBe(false);
    useUi.setState({ activeProject: projectFocusForGroup("A") });
    expect(isActiveFileEditor(useUi.getState(), "s", "/a")).toBe(true);
  });

  it("does not write a snippet into the hidden terminal and tells the user", async () => {
    focusEmptyProject(terminalWorkspace("ws-prod", "prod", "term-prod"));
    expect(await executeSnippet(snippet)).toBe(false);
    expect(mocks.write).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith("info", expect.stringContaining("Open a terminal first"));
  });

  it("targets the workspace again once its project is focused", () => {
    focusEmptyProject(terminalWorkspace("ws-prod", "prod", "term-prod"));
    useUi.setState({ activeProject: projectFocusForGroup("A") });
    expect(terminalTarget()).toEqual({ tabId: "term-prod" });
  });
});

describe("multi-step snippet whose captured terminal is gone", () => {
  it("stops at once instead of waiting for output", async () => {
    useUi.setState({
      activeProject: "all",
      projectInventory: null,
      workspaces: [terminalWorkspace("ws-b", "asset-b", "term-b")],
      activeWorkspaceId: "ws-b",
    });
    const onWaiting = vi.fn();
    const multi = {
      id: "m", name: "deploy", body: "make", groupId: null, sort: 1,
      steps: [{ id: "s0", name: "", command: "make", waitFor: "ready" }],
    };
    expect(await executeSnippet(multi as never, { tabId: "term-a", onWaiting })).toBe(false);
    expect(mocks.write).not.toHaveBeenCalled();
    expect(onWaiting).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith("info", expect.stringContaining("The original terminal was closed"));
  });
});

describe("snippet target captured when the run starts", () => {
  let mounted: MountedView | undefined;

  beforeEach(() => {
    document.body.replaceChildren();
    mocks.snippetList.mockResolvedValue([
      { id: "s2", name: "who", body: "echo {{asset.name}} {{x}}", groupId: null, sort: 1 },
    ]);
    mocks.assetGet.mockImplementation(async (id: string) => ({ id, name: `host-${id}`, host: "h", tags: "" }));
    useUi.setState({
      activeProject: "all",
      projectInventory: null,
      workspaces: [terminalWorkspace("ws-a", "asset-a", "term-a")],
      activeWorkspaceId: "ws-a",
    });
  });

  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
    document.body.replaceChildren();
  });

  async function startRun() {
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await flushUntil(() => mounted?.container.textContent?.includes("who") ?? false);
    click(mounted.container.querySelector<HTMLButtonElement>(`button[aria-label='Run snippet "who"']`)!);
    await flushUntil(() => document.body.textContent?.includes("Fill in snippet variables") ?? false);
  }

  function submit() {
    const dialog = [...document.body.querySelectorAll<HTMLElement>('[role="dialog"]')].find((d) =>
      d.textContent?.includes("Fill in snippet variables"))!;
    setInputValue(dialog.querySelector<HTMLInputElement>('input[aria-label="Variable x"]')!, "1");
    clickButton(dialog, "Continue");
  }

  it("runs in the terminal its variables were resolved for after focus moves", async () => {
    await startRun();
    useUi.setState({
      workspaces: [...useUi.getState().workspaces, terminalWorkspace("ws-b", "asset-b", "term-b")],
      activeWorkspaceId: "ws-b",
    });
    submit();
    await flushUntil(() => mocks.write.mock.calls.length === 1);
    expect(written()).toEqual([["term-a", "echo host-asset-a 1\r"]]);
  });

  it("does nothing and says so when the captured terminal closed meanwhile", async () => {
    await startRun();
    useUi.setState({ workspaces: [terminalWorkspace("ws-b", "asset-b", "term-b")], activeWorkspaceId: "ws-b" });
    submit();
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.write).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith("info", expect.stringContaining("The original terminal was closed"));
  });
});
