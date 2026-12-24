/** @vitest-environment jsdom */

import { stubCoarsePointer } from "../lib/coarsePointer";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  chooseSelectOption,
  click,
  clickButton,
  deferred,
  flush,
  mount,
  setInputValue,
  waitFor,
  type MountedView,
} from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  update: vi.fn(),
  groupList: vi.fn(),
  groupCreate: vi.fn(),
  groupUpdate: vi.fn(),
  groupDelete: vi.fn(),
  snippetList: vi.fn(),
  snippetCreate: vi.fn(),
  snippetUpdate: vi.fn(),
  snippetDelete: vi.fn(),
  listCredentials: vi.fn(),
  vaultStatus: vi.fn(),
  setCredential: vi.fn(),
  createAsset: vi.fn(),
  probe: vi.fn(),
  write: vi.fn(),
  assetDelete: vi.fn(),
  move: vi.fn(),
  groupMove: vi.fn(),
  disconnect: vi.fn(),
  ask: vi.fn(),
  realAsk: null as null | ((message: string, options?: { title?: string; kind?: "info" | "warning" | "error" }) => Promise<boolean>),
  pickKeyFile: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  mocks.realAsk = actual.ask;
  return { ...actual, ask: mocks.ask, pickKeyFile: mocks.pickKeyFile };
});
vi.mock("../../ipc/webFiles", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/webFiles")>();
  return {
    ...actual,
    browserFilesAvailable: () => false,
    pickBrowserFile: vi.fn(),
  };
});
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: {
      list: mocks.list,
      search: vi.fn(),
      update: mocks.update,
      create: mocks.createAsset,
      delete: mocks.assetDelete,
      move: mocks.move,
      groupMove: mocks.groupMove,
      groupList: mocks.groupList,
      groupCreate: mocks.groupCreate,
      groupUpdate: mocks.groupUpdate,
      groupDelete: mocks.groupDelete,
      snippetList: mocks.snippetList,
      snippetCreate: mocks.snippetCreate,
      snippetUpdate: mocks.snippetUpdate,
      snippetDelete: mocks.snippetDelete,
      readKeyFile: vi.fn(),
    },
    vaultApi: {
      listCredentials: mocks.listCredentials,
      setCredential: mocks.setCredential,
      status: mocks.vaultStatus,
    },
    sessionApi: {
      probe: mocks.probe,
      connect: vi.fn(),
      list: vi.fn(),
      disconnect: mocks.disconnect,
    },
    terminalApi: { write: mocks.write },
    dbApi: {},
  };
});

import { AssetTree, AssetEditor } from "../../features/explorer/AssetTree";
import { useGroupCollapse } from "../../features/explorer/groupCollapse";
import { SnippetsPanel } from "../../features/explorer/SnippetsPanel";
import { useUi } from "../../app/store";
import { dialogLevelForKind } from "../../app/App";
import { registerDialogHandlers } from "../../ui/dialogs";
import { DialogHost } from "../../ui/DialogHost";

const GROUP = {
  id: "g1",
  parentId: null,
  name: "Production",
  sort: 0,
  createdAt: 1,
  updatedAt: 1,
};
const SNIPPETS = [
  { id: "sn1", name: "Check container status", body: "docker ps", groupId: null, sort: 1 },
  { id: "sn2", name: "磁盘水位", body: "df -h", groupId: null, sort: 2 },
];

function mountWithClient(node: ReactNode): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

// Actions that moved into the header or row menus are reached by opening the owning menu first.
const MENU_ROUTES: Record<string, { opener: "group" | "asset" | "view"; item: string }> = {
  "Rename group": { opener: "group", item: "Rename group" },
  "Delete group": { opener: "group", item: "Delete group..." },
  Delete: { opener: "asset", item: "Delete asset..." },
  "Bulk maintenance": { opener: "view", item: "Bulk maintenance" },
  "Compact asset rows": { opener: "view", item: "Compact view" },
  "Show asset host identity": { opener: "view", item: "Show host address" },
};

function buttonByTitle(container: ParentNode, title: string): HTMLButtonElement {
  const route = MENU_ROUTES[title];
  if (route) {
    const opener =
      route.opener === "view"
        ? container.querySelector<HTMLButtonElement>('button[aria-label="View mode"]')
        : route.opener === "group"
          ? container.querySelector<HTMLButtonElement>('[role="treeitem"][aria-expanded] button[aria-label^="More actions for "]')
          : container.querySelector<HTMLButtonElement>('[role="treeitem"]:not([aria-expanded]) button[aria-label^="More actions for "]');
    if (!opener) throw new Error(`Menu opener not found for: ${title}`);
    click(opener);
    const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
      b.textContent?.includes(route.item),
    );
    if (!item) throw new Error(`Menu item not found: ${route.item}`);
    return item;
  }
  const button = [...container.querySelectorAll("button")].find(
    (candidate) => candidate.title === title,
  );
  if (!button) throw new Error(`Button not found by title: ${title}`);
  return button;
}

function setTerminalWorkspace(tabId: string | null) {
  useUi.setState({
    workspaces: tabId
      ? [
          {
            id: "ws1",
            kind: "session" as const,
            title: "ws",
            closable: true,
            panes: [
              {
                id: "p1",
                activeTabId: "t1",
                tabs: [
                  {
                    id: "t1",
                    kind: "terminal" as const,
                    title: "Terminal 1",
                    tabId,
                    closable: true,
                  },
                ],
              },
            ],
            activePaneId: "p1",
          },
        ]
      : [],
    activeWorkspaceId: tabId ? "ws1" : null,
  });
}

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.resetAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  useGroupCollapse.setState({ collapsedIds: [] });
  mocks.list.mockResolvedValue([]);
  mocks.groupList.mockResolvedValue([{ ...GROUP }]);
  mocks.listCredentials.mockResolvedValue([]);
  mocks.snippetList.mockResolvedValue(SNIPPETS.map((s) => ({ ...s })));
  mocks.ask.mockResolvedValue(true);
  setTerminalWorkspace(null);
  useUi.setState({ leftOpen: true, pushToast: mocks.toast });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("asset group controls", () => {
  it("shows each host identity and remembers compact asset rows", async () => {
    mocks.list.mockResolvedValue([{
      id: "a1", groupId: null, kind: "ssh", name: "unique-host", host: "10.0.0.8",
      port: 22, username: "root", options: {}, builtin: false,
    }]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("unique-host"));
    expect(mounted!.container.textContent).toContain("root@10.0.0.8:22");

    click(buttonByTitle(mounted!.container, "Compact asset rows"));
    expect(mounted!.container.textContent).not.toContain("root@10.0.0.8:22");
    mounted!.unmount();
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("unique-host"));
    expect(mounted!.container.textContent).not.toContain("root@10.0.0.8:22");

    click(buttonByTitle(mounted!.container, "Show asset host identity"));
    expect(mounted!.container.textContent).toContain("root@10.0.0.8:22");
  });

  it("shows an environment badge without exposing variable values", async () => {
    mocks.list.mockResolvedValue([{
      id: "env-1", groupId: null, kind: "ssh", name: "env-host", host: "10.0.0.8",
      port: 22, username: "root", options: { env: { LANG: "zh_CN", SECRET: "do-not-show" } }, builtin: false,
    }]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("env-host"));
    const badge = [...mounted.container.querySelectorAll(".nx-badge")].find((item) => item.textContent?.trim() === "env 2");
    expect(badge).not.toBeUndefined();
    expect(mounted.container.textContent).not.toContain("do-not-show");
  });

  it("renders parent, child, and grandchild groups at their actual tree levels", async () => {
    mocks.groupList.mockResolvedValue([
      { ...GROUP },
      { ...GROUP, id: "g2", parentId: "g1", name: "应用" },
      { ...GROUP, id: "g3", parentId: "g2", name: "Production" },
    ]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.querySelectorAll('[role="treeitem"][aria-expanded]').length).toBe(3));
    const rows = [...mounted.container.querySelectorAll<HTMLElement>('[role="treeitem"][aria-expanded]')];
    expect(rows.map((row) => row.getAttribute("aria-level"))).toEqual(["1", "2", "3"]);
    expect(rows[2].querySelector("button span[title='Production / 应用 / Production']")).not.toBeNull();
    expect(rows[2].querySelector("span[title='Production / 应用']")).not.toBeNull();
    click(rows[0].querySelector("button")!);
    await flush();
    expect(mounted.container.querySelectorAll('[role="treeitem"][aria-expanded]').length).toBe(1);
  });

  it("creates a child group under the selected parent", async () => {
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Production"));
    const row = mounted.container.querySelector<HTMLElement>('[role="treeitem"][aria-expanded]')!;
    void act(() => row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true })));    const childAction = [...mounted.container.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((item) => item.textContent?.includes("New subgroup"));
    expect(childAction).toBeTruthy();
    click(childAction!);
    const modal = mounted.container.querySelector(".nx-modal")!;
    const name = modal.querySelector<HTMLInputElement>('input[placeholder="Production environment"]')!;
    setInputValue(name, "应用");
    expect(modal.querySelector<HTMLButtonElement>('button[aria-label="Parent group"][aria-haspopup="listbox"]')?.textContent).toContain("Production");
    clickButton(modal, "Save");
    await waitFor(() => expect(mocks.groupCreate).toHaveBeenCalledWith("应用", "g1"));
  });

  it("moves a group to a parent using path labels and excludes its own descendants", async () => {
    mocks.groupList.mockResolvedValue([
      { ...GROUP },
      { ...GROUP, id: "g2", parentId: "g1", name: "应用" },
      { ...GROUP, id: "g3", parentId: null, name: "Production" },
    ]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.querySelectorAll('[role="treeitem"][aria-expanded]').length).toBe(3));
    click(buttonByTitle(mounted.container, "Rename group"));
    const modal = mounted.container.querySelector<HTMLElement>(".nx-modal")!;
    const parent = modal.querySelector<HTMLButtonElement>('button[aria-label="Parent group"][aria-haspopup="listbox"]')!;
    click(parent);
    const labels = [...modal.querySelectorAll('[role="listbox"] [role="option"]')].map((option) => option.textContent ?? "");
    click(parent);
    expect(labels.some((label) => label.includes("Production"))).toBe(true);
    // The group's own descendant is not offered as its parent.
    expect(labels.some((label) => label.includes("应用"))).toBe(false);
    chooseSelectOption(modal, "Parent group", "Production");
    clickButton(mounted.container, "Save");
    await waitFor(() => expect(mocks.groupUpdate).toHaveBeenCalledWith("g1", undefined, "g3"));
  });

  it("keeps orphan and cyclic groups visible with an explicit repair action", async () => {
    mocks.groupList.mockResolvedValue([
      { ...GROUP, id: "orphan", parentId: "missing", name: "孤儿" },
      { ...GROUP, id: "a", parentId: "b", name: "循环 A" },
      { ...GROUP, id: "b", parentId: "a", name: "循环 B" },
    ]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("The parent group no longer exists"));
    expect(mounted.container.textContent).toContain("The group hierarchy contains a cycle");
    expect(mounted.container.querySelectorAll('[role="treeitem"][aria-expanded]').length).toBe(3);
    clickButton(mounted.container, "Move to root");
    await waitFor(() => expect(mocks.groupUpdate).toHaveBeenCalledWith("orphan", undefined, null));
  });

  it("renames only through the explicit dialog — never on row selection", async () => {
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Production"));

    const toggle = [...mounted!.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Production"),
    );
    if (!toggle) throw new Error("Group row toggle not found");
    click(toggle);
    expect(mocks.groupUpdate).not.toHaveBeenCalled();
    expect(mocks.groupDelete).not.toHaveBeenCalled();

    click(buttonByTitle(mounted!.container, "Rename group"));
    const input = mounted!.container.querySelector<HTMLInputElement>(".nx-modal input.nx-input");
    if (!input) throw new Error("Rename input not found");
    expect(input.value).toBe("Production");
    setInputValue(input, "Production environment");
    clickButton(mounted!.container, "Save");
    await waitFor(() => expect(mocks.groupUpdate).toHaveBeenCalledWith("g1", "Production environment"));
    await flush();
    expect(mounted!.container.querySelector(".nx-modal input.nx-input")).toBeNull();
  });

  it("keeps a rename failure inline with a working retry", async () => {
    mocks.groupUpdate
      .mockRejectedValueOnce({ code: "internal", message: "boom" })
      .mockResolvedValueOnce({ ...GROUP, name: "Production environment" });
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Production"));

    click(buttonByTitle(mounted!.container, "Rename group"));
    const input = mounted!.container.querySelector<HTMLInputElement>(".nx-modal input.nx-input");
    if (!input) throw new Error("Rename input not found");
    setInputValue(input, "Production environment");
    clickButton(mounted!.container, "Save");
    await waitFor(() => expect(mocks.groupUpdate).toHaveBeenCalledTimes(1));
    await flush();
    expect(mounted!.container.textContent).toContain("An internal app error occurred. Try again later");
    expect(mounted!.container.querySelector(".nx-modal input.nx-input")).not.toBeNull();

    clickButton(mounted!.container, "Save");
    await waitFor(() => expect(mocks.groupUpdate).toHaveBeenCalledTimes(2));
    await flush();
    expect(mounted!.container.querySelector(".nx-modal input.nx-input")).toBeNull();
  });

  it("deletes a group only after the confirmation resolves true", async () => {
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Production"));

    mocks.ask.mockResolvedValueOnce(false);
    click(buttonByTitle(mounted!.container, "Delete group"));
    await flush();
    expect(mocks.ask).toHaveBeenCalledWith(
      expect.stringContaining("Production"),
      expect.objectContaining({ kind: "warning" }),
    );
    expect(mocks.groupDelete).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    click(buttonByTitle(mounted!.container, "Delete group"));
    await waitFor(() => expect(mocks.groupDelete).toHaveBeenCalledWith("g1"));
    expect(mocks.ask).toHaveBeenCalledTimes(2);
  });

  it("shows a delete failure inline and retries without re-asking", async () => {
    mocks.groupDelete
      .mockRejectedValueOnce({ code: "internal", message: "disk on fire" })
      .mockResolvedValueOnce(undefined);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Production"));

    click(buttonByTitle(mounted!.container, "Delete group"));
    await waitFor(() => expect(mocks.groupDelete).toHaveBeenCalledTimes(1));
    await flush();
    expect(mounted!.container.textContent).toContain("Delete failed:");
    expect(mounted!.container.textContent).toContain("An internal app error occurred. Try again later");
    expect(mocks.ask).toHaveBeenCalledTimes(1);

    clickButton(mounted!.container, "Retry");
    await waitFor(() => expect(mocks.groupDelete).toHaveBeenCalledTimes(2));
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    await flush();
    expect(mounted!.container.textContent).not.toContain("An internal app error occurred. Try again later");
  });

  it("moves an asset out of a group with a clear toast", async () => {
    mocks.list.mockResolvedValue([
      {
        id: "a1",
        groupId: "g1",
        kind: "ssh",
        name: "web-1",
        host: "10.0.0.8",
        port: 22,
        username: "root",
        authKind: "password",
        keyPath: null,
        credId: null,
        options: {},
        tags: "",
        note: "",
        sort: 0,
        createdAt: 1,
        updatedAt: 1,
        deletedAt: null,
        builtin: false,
        revision: "r1",
      },
    ]);
    mocks.update.mockResolvedValue(undefined);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("web-1"));

    const tree = mounted!.container.querySelector("[role='tree']");
    if (!tree) throw new Error("Tree not found");
    const drop = new Event("drop", { bubbles: true, cancelable: true });
    Object.defineProperty(drop, "dataTransfer", {
      value: { types: ["application/x-nexterm-asset"], getData: () => "a1" },
    });
    act(() => {
      tree.dispatchEvent(drop);
    });
    await waitFor(() => expect(mocks.update).toHaveBeenCalledWith({ id: "a1", groupId: null, openedRevision: "r1" }));
    expect(mocks.toast).toHaveBeenCalledWith("info", "Moved \"web-1\" out of the group");
  });

  const ASSET_IN_GROUP = {
    id: "a1",
    groupId: "g1",
    kind: "ssh",
    name: "web-1",
    host: "10.0.0.8",
    port: 22,
    username: "root",
    authKind: "password",
    keyPath: null,
    credId: null,
    options: {},
    tags: "",
    note: "",
    sort: 0,
    createdAt: 1,
    updatedAt: 1,
    deletedAt: null,
    builtin: false,
  };

  it("shows an asset whose group is missing and lets the user restore it to the root", async () => {
    mocks.list.mockResolvedValue([{ ...ASSET_IN_GROUP, groupId: "missing" }]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("The group no longer exists, so the item was temporarily placed in the root"));
    expect(mounted.container.textContent).toContain("web-1");
    clickButton(mounted.container, "Move to root");
    await waitFor(() => expect(mocks.update).toHaveBeenCalledWith({ id: "a1", groupId: null }));
  });

  function dropAsset(target: Element, assetId = "a1") {
    const drop = new Event("drop", { bubbles: true, cancelable: true });
    Object.defineProperty(drop, "dataTransfer", {
      value: { types: ["application/x-nexterm-asset"], getData: () => assetId },
    });
    void act(() => target.dispatchEvent(drop));
  }

  it("keeps a failed move in its original group and retries the same target", async () => {
    let current = [{ ...ASSET_IN_GROUP, groupId: "g1" as string | null }];
    mocks.list.mockImplementation(async () => current);
    mocks.update
      .mockRejectedValueOnce({ code: "internal", message: "disk on fire" })
      .mockImplementationOnce(async () => {
        current = [{ ...ASSET_IN_GROUP, groupId: null }];
      });
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("web-1"));

    const tree = mounted!.container.querySelector("[role='tree']");
    if (!tree) throw new Error("Tree not found");
    dropAsset(tree);
    await flush();
    await waitFor(() => expect(mounted!.container.textContent).toContain("Reason: An internal app error occurred. Try again later"));
    expect(mounted!.container.textContent).toContain("it is still in \"Production\" (target: \"Root directory\")");
    expect(mounted!.container.querySelector('[role="treeitem"][aria-expanded]')?.textContent).toContain("web-1");
    expect(mocks.toast).not.toHaveBeenCalledWith("info", "Moved \"web-1\" out of the group");

    clickButton(mounted!.container, "Retry move");
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(2));
    expect(mocks.update).toHaveBeenNthCalledWith(2, { id: "a1", groupId: null });
    await waitFor(() => expect(mounted!.container.textContent).not.toContain("An internal app error occurred. Try again later"));
    expect(mocks.toast).toHaveBeenCalledWith("info", "Moved \"web-1\" out of the group");
    await waitFor(() => expect(mounted!.container.querySelector('[role="treeitem"][aria-expanded]')?.textContent).not.toContain("web-1"));
    expect(mounted!.container.textContent).toContain("web-1");
  });

  it("keeps a failed move to a group at the root until the user cancels retry", async () => {
    mocks.list.mockResolvedValue([{ ...ASSET_IN_GROUP, groupId: null }]);
    mocks.update.mockRejectedValue({ code: "internal", message: "group unavailable" });
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("web-1"));

    const group = mounted!.container.querySelector('[role="treeitem"][aria-expanded]');
    if (!group) throw new Error("Group not found");
    dropAsset(group);
    await flush();
    await waitFor(() => expect(mounted!.container.textContent).toContain("Reason: An internal app error occurred. Try again later"));
    expect(mounted!.container.textContent).toContain("it is still in \"Root directory\" (target: \"Production\")");
    expect(group.textContent).not.toContain("web-1");
    clickButton(mounted!.container, "Cancel move");
    await flush();
    expect(mounted!.container.textContent).not.toContain("An internal app error occurred. Try again later");
    expect(mocks.update).toHaveBeenCalledTimes(1);
    expect(mounted!.container.textContent).toContain("web-1");
  });

  it("reopens the source group to show a move failure that completed after collapse", async () => {
    const pending = deferred<unknown>();
    mocks.list.mockResolvedValue([{ ...ASSET_IN_GROUP }]);
    mocks.update.mockReturnValueOnce(pending.promise);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("web-1"));

    const tree = mounted!.container.querySelector("[role='tree']");
    if (!tree) throw new Error("Tree not found");
    dropAsset(tree);
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1));
    await flush();
    expect(mounted!.container.textContent).toContain("Moving to \"Root directory\"");
    click(groupToggle(mounted!.container));
    await flush();
    expect(mounted!.container.querySelector('[role="treeitem"][aria-expanded]')?.getAttribute("aria-expanded")).toBe("false");

    await act(async () => {
      pending.reject({ code: "internal", message: "network down" });
      await pending.promise.catch(() => undefined);
    });
    await waitFor(() => expect(mounted!.container.textContent).toContain("Reason: An internal app error occurred. Try again later"));
    expect(mounted!.container.textContent).not.toContain("Moving to");
    expect(mounted!.container.querySelector('[role="treeitem"][aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
  });

  function groupToggle(container: ParentNode): HTMLButtonElement {
    const toggle = [...container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Production"),
    );
    if (!toggle) throw new Error("Group row toggle not found");
    return toggle;
  }

  it("keeps a group collapsed across remounts", async () => {
    mocks.list.mockResolvedValue([{ ...ASSET_IN_GROUP }]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("web-1"));

    click(groupToggle(mounted!.container));
    await flush();
    expect(mounted!.container.textContent).not.toContain("web-1");
    expect(JSON.parse(localStorage.getItem("nexterm:collapsed-groups-v1:") ?? "null")).toEqual({ v: 1, collapsed: ["g1"] });

    mounted.unmount();
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Production"));
    expect(mounted!.container.textContent).not.toContain("web-1");

    click(groupToggle(mounted!.container));
    await waitFor(() => expect(mounted!.container.textContent).toContain("web-1"));
  });

  it("creates a group from the tree background context menu", async () => {
    mocks.groupCreate.mockResolvedValue({ ...GROUP, id: "g2", name: "Test" });
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Production"));

    const tree = mounted!.container.querySelector("[role='tree']");
    if (!tree) throw new Error("Tree not found");
    act(() => {
      tree.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 }));
    });
    await flush();
    const item = [...mounted!.container.querySelectorAll<HTMLButtonElement>("[role='menuitem']")].find(
      (b) => b.textContent?.includes("New group"),
    );
    if (!item) throw new Error("Menu item not found: New group");
    click(item);
    await flush();

    const modal = mounted!.container.querySelector(".nx-modal");
    if (!modal) throw new Error("Group editor modal not found");
    const input = modal.querySelector<HTMLInputElement>("input.nx-input");
    if (!input) throw new Error("Group name input not found");
    setInputValue(input, "Test");
    clickButton(mounted!.container, "Save");
    await waitFor(() => expect(mocks.groupCreate).toHaveBeenCalledWith("Test"));
  });

  it("opens the group menu on right-click", async () => {
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Production"));

    const row = [...mounted!.container.querySelectorAll("[role='treeitem']")].find((el) =>
      el.textContent?.includes("Production"),
    );
    if (!row) throw new Error("Group treeitem not found");
    act(() => {
      row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 }));
    });
    await flush();
    const labels = [...mounted!.container.querySelectorAll("[role='menuitem']")].map((b) => b.textContent ?? "");
    expect(labels.some((t) => t.includes("Rename group"))).toBe(true);
    expect(labels.some((t) => t.includes("Delete group..."))).toBe(true);
  });
});

async function mountEditor(): Promise<void> {
  mounted = mountWithClient(
    createElement(AssetEditor, { kind: "asset", onClose: vi.fn(), onSaved: vi.fn() }),
  );
  await flush();
}

async function setHost(value: string): Promise<void> {
  const host = mounted!.container.querySelector<HTMLInputElement>('input[placeholder="1.2.3.4"]');
  if (!host) throw new Error("Host input not found");
  setInputValue(host, value);
}

describe("asset editor test connection", () => {
  it("probes host/port with an explicit bounded timeout and no credentials", async () => {
    await mountEditor();
    await setHost("10.0.0.8");
    const password = [
      ...mounted!.container.querySelectorAll<HTMLInputElement>('input[type="password"]'),
    ][0];
    if (password) setInputValue(password, "hunter2");

    mocks.probe.mockResolvedValue({ open: true });
    clickButton(mounted!.container, "Test port");
    await waitFor(() => expect(mocks.probe).toHaveBeenCalledTimes(1));
    expect(mocks.probe).toHaveBeenCalledWith("10.0.0.8", 22, 3000);
    expect(mocks.probe.mock.calls[0]).toHaveLength(3);
    await flush();
    expect(mounted!.container.textContent).toContain("Port reachable");
  });

  it("does not double-submit while a probe is in flight", async () => {
    await mountEditor();
    await setHost("10.0.0.8");

    const pending = deferred<{ open: boolean }>();
    mocks.probe.mockReturnValue(pending.promise);
    clickButton(mounted!.container, "Test port");
    clickButton(mounted!.container, "Test port");
    clickButton(mounted!.container, "Test port");
    await flush();
    expect(mocks.probe).toHaveBeenCalledTimes(1);

    pending.resolve({ open: true });
    await flush();
    expect(mounted!.container.textContent).toContain("Port reachable");
  });

  it("discards a stale result when the target changes mid-flight", async () => {
    await mountEditor();
    await setHost("10.0.0.8");

    const pending = deferred<{ open: boolean }>();
    mocks.probe.mockReturnValue(pending.promise);
    clickButton(mounted!.container, "Test port");
    await flush();

    await setHost("10.0.0.9");
    pending.resolve({ open: true });
    await flush();
    expect(mounted!.container.textContent).not.toContain("Port reachable");
  });

  it("surfaces a closed port with the kernel error text", async () => {
    await mountEditor();
    await setHost("10.0.0.8");

    mocks.probe.mockResolvedValue({ open: false, error: "connection refused" });
    clickButton(mounted!.container, "Test port");
    await waitFor(() => expect(mocks.probe).toHaveBeenCalledTimes(1));
    await flush();
    expect(mounted!.container.textContent).toContain("Port unreachable: connection refused");
  });
});

describe("asset editor shared credential hint", () => {
  const PASSWORD_CRED = {
    id: "c1",
    name: "生产密码",
    kind: "password",
    createdAt: 1,
    updatedAt: 1,
    usedBy: [{ id: "a9", name: "db-1", kind: "mysql" }],
    source: "inline",
    refPath: null,
    hasPassphrase: false,
  };
  const KEY_CRED = {
    id: "k1",
    name: "部署密钥",
    kind: "private_key",
    createdAt: 1,
    updatedAt: 1,
    usedBy: [{ id: "a8", name: "web-1", kind: "ssh" }],
    source: "inline",
    refPath: null,
    hasPassphrase: false,
  };

  // selectOffers opens the select named by its aria-label, reports whether an option contains text, and closes it.
  function selectOffers(label: string, text: string): boolean {
    const trigger = mounted!.container.querySelector<HTMLButtonElement>(`button[aria-label="${label}"][aria-haspopup="listbox"]`);
    if (!trigger) return false;
    click(trigger);
    const offered = [...mounted!.container.querySelectorAll('[role="listbox"] [role="option"]')].some((option) => option.textContent?.includes(text));
    click(trigger);
    return offered;
  }

  it("warns about shared effects when selecting an existing password credential", async () => {
    mocks.listCredentials.mockResolvedValue([PASSWORD_CRED]);
    await mountEditor();
    await waitFor(() => expect(mocks.listCredentials).toHaveBeenCalled());
    await flush();
    expect(selectOffers("Password", "生产密码")).toBe(true);

    chooseSelectOption(mounted!.container, "Password", "生产密码");
    await flush();
    expect(mounted!.container.textContent).toContain("↳ Changing this credential affects all assets that use it.");
  });

  it("does not imply that an unused password credential is already shared by multiple assets", async () => {
    mocks.listCredentials.mockResolvedValue([{ ...PASSWORD_CRED, usedBy: [] }]);
    await mountEditor();
    await waitFor(() => expect(mocks.listCredentials).toHaveBeenCalled());
    await flush();
    expect(selectOffers("Password", "生产密码")).toBe(true);

    chooseSelectOption(mounted!.container, "Password", "生产密码");
    await flush();
    expect(mounted!.container.textContent).toContain("↳ Changing this credential affects all assets that use it.");
    expect(mounted!.container.textContent).not.toContain("被多个资产共用");
  });

  it("shows the same sharing hint when selecting an existing private-key credential", async () => {
    mocks.listCredentials.mockResolvedValue([KEY_CRED]);
    await mountEditor();

    chooseSelectOption(mounted!.container, "Authentication method", "Private key file");
    await flush();
    clickButton(mounted!.container, "Save to credential vault");
    await flush();
    chooseSelectOption(mounted!.container, "Private key credential source", "Choose an existing private key credential");
    await waitFor(() => expect(mocks.listCredentials).toHaveBeenCalled());
    await flush();
    expect(selectOffers("Choose private key credential", "部署密钥")).toBe(true);

    chooseSelectOption(mounted!.container, "Choose private key credential", "部署密钥");
    await flush();
    expect(mounted!.container.textContent).toContain("↳ Changing this credential affects all assets that use it.");
  });
});

describe("snippets panel", () => {
  it("renders loading, then the list", async () => {
    const pending = deferred<typeof SNIPPETS>();
    mocks.snippetList.mockReturnValue(pending.promise);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    expect(mounted.container.textContent).toContain("Loading snippets…");
    pending.resolve(SNIPPETS.map((s) => ({ ...s })));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));
    expect(mounted.container.textContent).toContain("磁盘水位");
  });

  it("renders the empty state", async () => {
    mocks.snippetList.mockResolvedValue([]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Save frequently used commands as snippets"));
  });

  it("surfaces a list failure with a retry that refetches", async () => {
    mocks.snippetList
      .mockRejectedValueOnce({ code: "internal", message: "db locked" })
      .mockResolvedValueOnce(SNIPPETS.map((s) => ({ ...s })));
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("An internal app error occurred. Try again later"));
    expect(mounted!.container.textContent).toContain("Failed to load snippets");
    clickButton(mounted!.container, "Retry");
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));
    expect(mocks.snippetList).toHaveBeenCalledTimes(2);
  });

  it("creates a snippet through the editor", async () => {
    mocks.snippetCreate.mockResolvedValue({ id: "sn9" });
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));

    click(buttonByTitle(mounted.container, "New snippet"));
    const modal = mounted.container.querySelectorAll(".nx-modal")[1];
    const name = modal?.querySelectorAll("input.nx-input")[0];
    const body = modal?.querySelector("textarea");
    if (!name || !body) throw new Error("Snippet editor fields not found");
    setInputValue(name as HTMLInputElement, "看日志");
    setInputValue(body as HTMLTextAreaElement, "tail -f /var/log/app.log");
    clickButton(mounted.container, "Save");
    await waitFor(() =>
      expect(mocks.snippetCreate).toHaveBeenCalledWith("看日志", "tail -f /var/log/app.log"),
    );
  });

  it("creates a snippet with leading/trailing spaces and Tab preserved verbatim", async () => {
    mocks.snippetCreate.mockResolvedValue({ id: "sn9" });
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));

    click(buttonByTitle(mounted.container, "New snippet"));
    const modal = mounted.container.querySelectorAll(".nx-modal")[1];
    const name = modal?.querySelectorAll("input.nx-input")[0];
    const body = modal?.querySelector("textarea");
    if (!name || !body) throw new Error("Snippet editor fields not found");
    setInputValue(name as HTMLInputElement, "带空白");
    setInputValue(body as HTMLTextAreaElement, "  docker ps \t ");
    clickButton(mounted.container, "Save");
    await waitFor(() => expect(mocks.snippetCreate).toHaveBeenCalledTimes(1));
    expect(mocks.snippetCreate).toHaveBeenCalledWith("带空白", "  docker ps \t ");
  });

  it("edits a snippet keeping the raw body — trailing CR/LF is meaningful content", async () => {
    mocks.snippetList.mockResolvedValue([
      { id: "sn9", name: "带CRLF", body: "echo done\r\n", groupId: null, sort: 1 },
    ]);
    mocks.snippetUpdate.mockResolvedValue(undefined);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("带CRLF"));

    click(buttonByTitle(mounted.container, "Edit snippet"));
    clickButton(mounted.container, "Save");
    await waitFor(() => expect(mocks.snippetUpdate).toHaveBeenCalledTimes(1));
    expect(mocks.snippetUpdate).toHaveBeenCalledWith("sn9", "带CRLF", "echo done\r\n");
  });

  it("refuses a whitespace-only body — trim is validation, not a write", async () => {
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));

    click(buttonByTitle(mounted.container, "New snippet"));
    const modal = mounted.container.querySelectorAll(".nx-modal")[1];
    const name = modal?.querySelectorAll("input.nx-input")[0];
    const body = modal?.querySelector("textarea");
    if (!name || !body) throw new Error("Snippet editor fields not found");
    setInputValue(name as HTMLInputElement, "Whitespace body");
    setInputValue(body as HTMLTextAreaElement, " \t\r\n ");
    const save = [...mounted.container.querySelectorAll(".nx-modal")[1]!.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Save",
    );
    if (!save) throw new Error("Save button not found");
    expect(save).toHaveProperty("disabled", true);
    click(save);
    await flush();
    expect(mocks.snippetCreate).not.toHaveBeenCalled();
    expect(mocks.snippetUpdate).not.toHaveBeenCalled();
  });

  it("a saved multi-line snippet inserts with one execute-risk confirm and original bytes", async () => {
    setTerminalWorkspace("kernel-1");
    const created = { id: "sn9", name: "两段", body: "echo a\necho b", groupId: null, sort: 3 };
    mocks.snippetCreate.mockResolvedValue({ id: "sn9" });
    mocks.snippetList
      .mockResolvedValueOnce(SNIPPETS.map((s) => ({ ...s })))
      .mockResolvedValue([...SNIPPETS.map((s) => ({ ...s })), created]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));

    click(buttonByTitle(mounted.container, "New snippet"));
    const modal = mounted.container.querySelectorAll(".nx-modal")[1];
    const name = modal?.querySelectorAll("input.nx-input")[0];
    const body = modal?.querySelector("textarea");
    if (!name || !body) throw new Error("Snippet editor fields not found");
    setInputValue(name as HTMLInputElement, "两段");
    setInputValue(body as HTMLTextAreaElement, "echo a\necho b");
    clickButton(mounted.container, "Save");
    await waitFor(() => expect(mocks.snippetCreate).toHaveBeenCalledWith("两段", "echo a\necho b"));
    await waitFor(() => expect(mounted!.container.textContent).toContain("两段"));

    const rows = [...mounted.container.querySelectorAll("[data-snippet-row]")];
    const createdRow = rows.find((r) => r.textContent?.includes("两段"));
    if (!createdRow) throw new Error("Created snippet row not found");
    click(buttonByTitle(createdRow, "Insert into the current terminal"));
    await waitFor(() => expect(mocks.write).toHaveBeenCalledTimes(1));
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.ask).toHaveBeenCalledWith(
      expect.stringContaining("carriage returns or line breaks"),
      expect.objectContaining({ kind: "warning" }),
    );
    const [tabId, bytes] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(tabId).toBe("kernel-1");
    expect(new TextDecoder().decode(bytes)).toBe("echo a\necho b");
  });

  it("edits a snippet without ever writing to the terminal", async () => {
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));

    click(buttonByTitle(mounted.container, "Edit snippet"));
    const modal = mounted.container.querySelectorAll(".nx-modal")[1];
    const body = modal?.querySelector("textarea");
    if (!body) throw new Error("Snippet body textarea not found");
    expect((body as HTMLTextAreaElement).value).toBe("docker ps");
    setInputValue(body as HTMLTextAreaElement, "docker ps -a");
    clickButton(mounted.container, "Save");
    await waitFor(() =>
      expect(mocks.snippetUpdate).toHaveBeenCalledWith("sn1", "Check container status", "docker ps -a"),
    );
    expect(mocks.write).not.toHaveBeenCalled();
  });

  it("insert writes the body into the active terminal without executing it", async () => {
    setTerminalWorkspace("kernel-1");
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));

    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await waitFor(() => expect(mocks.write).toHaveBeenCalledTimes(1));
    expect(mocks.ask).not.toHaveBeenCalled();
    const [tabId, bytes] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(tabId).toBe("kernel-1");
    const text = new TextDecoder().decode(bytes);
    expect(text).toBe("docker ps");
    expect(text.endsWith("\n")).toBe(false);
    expect(text.endsWith("\r")).toBe(false);
  });

  it("asks before inserting a multi-line snippet (each line would execute)", async () => {
    setTerminalWorkspace("kernel-1");
    mocks.snippetList.mockResolvedValue([
      { id: "sn9", name: "两段", body: "echo a\necho b", groupId: null, sort: 1 },
    ]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("两段"));

    mocks.ask.mockResolvedValueOnce(false);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.write).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.write).toHaveBeenCalledTimes(1);
    expect(mocks.ask).toHaveBeenCalledTimes(2);
    const toastText = mocks.toast.mock.calls.at(-1)?.[1] as string;
    expect(toastText).not.toContain("未执行");
  });

  it("gates a CR-only snippet — bare \\r submits the line in a PTY", async () => {
    setTerminalWorkspace("kernel-1");
    mocks.snippetList.mockResolvedValue([
      { id: "sn9", name: "cr", body: "echo M59_R_EXECUTED\r#", groupId: null, sort: 1 },
    ]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("cr"));

    mocks.ask.mockResolvedValueOnce(false);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.write).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.write).toHaveBeenCalledTimes(1);
    expect(mocks.ask).toHaveBeenCalledTimes(2);
    const [, bytes] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(new TextDecoder().decode(bytes)).toBe("echo M59_R_EXECUTED\r#");
    const toastText = mocks.toast.mock.calls.at(-1)?.[1] as string;
    expect(toastText).not.toContain("未执行");
  });

  it("gates a snippet with an embedded CR mid-body", async () => {
    setTerminalWorkspace("kernel-1");
    mocks.snippetList.mockResolvedValue([
      { id: "sn9", name: "内嵌CR", body: "echo a\recho b", groupId: null, sort: 1 },
    ]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("内嵌CR"));

    mocks.ask.mockResolvedValueOnce(false);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.write).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.write).toHaveBeenCalledTimes(1);
    expect(mocks.ask).toHaveBeenCalledTimes(2);
    const [, bytes] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(new TextDecoder().decode(bytes)).toBe("echo a\recho b");
  });

  it("gates a CRLF snippet like any other line submission", async () => {
    setTerminalWorkspace("kernel-1");
    mocks.snippetList.mockResolvedValue([
      { id: "sn9", name: "CRLF", body: "echo a\r\necho b", groupId: null, sort: 1 },
    ]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("CRLF"));

    mocks.ask.mockResolvedValueOnce(false);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.write).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.write).toHaveBeenCalledTimes(1);
    expect(mocks.ask).toHaveBeenCalledTimes(2);
    const [, bytes] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(new TextDecoder().decode(bytes)).toBe("echo a\r\necho b");
  });

  it("gates terminal control characters that can change state without executing", async () => {
    setTerminalWorkspace("kernel-1");
    mocks.snippetList.mockResolvedValue([
      { id: "sn9", name: "ctrl", body: "echo a\u0003", groupId: null, sort: 1 },
    ]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("ctrl"));

    mocks.ask.mockResolvedValueOnce(false);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.write).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.write).toHaveBeenCalledTimes(1);
    expect(mocks.ask).toHaveBeenCalledTimes(2);
    const [, bytes] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(new TextDecoder().decode(bytes)).toBe("echo a\u0003");
    const toastText = mocks.toast.mock.calls.at(-1)?.[1] as string;
    expect(toastText).not.toContain("未执行");
  });

  it("gates Tab — programmable completion runs shell code without Enter", async () => {
    setTerminalWorkspace("kernel-1");
    mocks.snippetList.mockResolvedValue([
      { id: "sn9", name: "tab", body: "foo \t", groupId: null, sort: 1 },
    ]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("tab"));

    mocks.ask.mockResolvedValueOnce(false);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.write).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.write).toHaveBeenCalledTimes(1);
    expect(mocks.ask).toHaveBeenCalledTimes(2);
    const [, bytes] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(new TextDecoder().decode(bytes)).toBe("foo \t");
    const toastText = mocks.toast.mock.calls.at(-1)?.[1] as string;
    expect(toastText).not.toContain("未执行");
  });

  it.each([
    ["DEL", "ab\u007f"],
    ["NUL", "a\u0000b"],
    ["ESC", "a\u001bb"],
    ["C1 NEL", "a\u0085b"],
  ])("gates %s as a terminal-state control character", async (_label, body) => {
    setTerminalWorkspace("kernel-1");
    mocks.snippetList.mockResolvedValue([
      { id: "sn9", name: "边界", body, groupId: null, sort: 1 },
    ]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("边界"));

    mocks.ask.mockResolvedValueOnce(false);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.write).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await flush();
    expect(mocks.write).toHaveBeenCalledTimes(1);
    expect(mocks.ask).toHaveBeenCalledTimes(2);
    const [, bytes] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(new TextDecoder().decode(bytes)).toBe(body);
  });

  it("does not gate truly printable content (space, ~, CJK)", async () => {
    setTerminalWorkspace("kernel-1");
    mocks.snippetList.mockResolvedValue([
      { id: "sn9", name: "可打印", body: "df -h ~ /中文", groupId: null, sort: 1 },
    ]);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("可打印"));

    click(buttonByTitle(mounted.container, "Insert into the current terminal"));
    await waitFor(() => expect(mocks.write).toHaveBeenCalledTimes(1));
    expect(mocks.ask).not.toHaveBeenCalled();
    const [, bytes] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(new TextDecoder().decode(bytes)).toBe("df -h ~ /中文");
  });

  it("disables insert and execute with the reason when no terminal is active", async () => {
    setTerminalWorkspace(null);
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));

    const insert = [...mounted.container.querySelectorAll("button")].find(
      (b) => b.getAttribute("aria-label") === "Insert snippet \"Check container status\"",
    ) as HTMLButtonElement;
    expect(insert.disabled).toBe(true);
    expect(insert.title).toContain("Open a terminal first");
    expect(mounted.container.querySelector('[role="status"]')?.textContent).toContain("Open a terminal first to insert or run snippets");
    click(insert);
    await flush();
    expect(mocks.write).not.toHaveBeenCalled();
  });

  it("deletes a snippet only after the confirmation resolves true", async () => {
    mounted = mountWithClient(createElement(SnippetsPanel, { onClose: vi.fn() }));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Check container status"));

    mocks.ask.mockResolvedValueOnce(false);
    click(buttonByTitle(mounted.container, "Delete snippet"));
    await flush();
    expect(mocks.snippetDelete).not.toHaveBeenCalled();

    mocks.ask.mockResolvedValueOnce(true);
    click(buttonByTitle(mounted.container, "Delete snippet"));
    await waitFor(() => expect(mocks.snippetDelete).toHaveBeenCalledWith("sn1"));
    expect(mocks.ask).toHaveBeenCalledTimes(2);
  });
});

describe("asset delete confirmation (R42 audit pin, real DialogHost)", () => {
  it("asset delete renders a warning alertdialog: soft delete is recoverable", async () => {
    mocks.ask.mockImplementation((message: string, options?: { title?: string; kind?: "info" | "warning" | "error" }) =>
      mocks.realAsk!(message, options),
    );
    registerDialogHandlers({
      ask: (message, options) =>
        new Promise<boolean>((resolve) => {
          useUi.getState().openAppDialog({
            kind: "ask",
            message,
            title: options?.title,
            level: dialogLevelForKind(options?.kind),
            resolve,
          });
        }),
      confirm: (message) =>
        new Promise<boolean>((resolve) => {
          useUi.getState().openAppDialog({ kind: "confirm", message, level: "warning", resolve });
        }),
      message: (message) =>
        new Promise<void>((resolve) => {
          useUi
            .getState()
            .openAppDialog({ kind: "message", message, level: "info", resolve: () => resolve() });
        }),
      choose: vi.fn(),
    });
    useUi.setState({ appDialog: null });
    mocks.list.mockResolvedValue([
      {
        id: "a1",
        groupId: null,
        kind: "ssh",
        name: "web-1",
        host: "10.0.0.8",
        port: 22,
        username: "root",
        authKind: "password",
        keyPath: null,
        credId: null,
        options: {},
        tags: "",
        note: "",
        sort: 0,
        createdAt: 1,
        updatedAt: 1,
        deletedAt: null,
        builtin: false,
      },
    ]);
    mounted = mountWithClient(
      createElement(
        "div",
        null,
        createElement(AssetTree),
        createElement(DialogHost),
      ),
    );
    await waitFor(() => expect(mounted!.container.textContent).toContain("web-1"));

    async function openModal(): Promise<HTMLElement> {
      await waitFor(() =>
        expect(mounted!.container.querySelector(".nx-modal")).not.toBeNull(),
      );
      return mounted!.container.querySelector<HTMLElement>(".nx-modal")!;
    }
    async function closeModal(modal: HTMLElement, button: "Cancel" | "OK"): Promise<void> {
      clickButton(modal, button);
      await waitFor(() =>
        expect(mounted!.container.querySelector(".nx-modal")).toBeNull(),
      );
    }

    click(buttonByTitle(mounted!.container, "Delete"));
    const modal = await openModal();
    expect(modal.getAttribute("role")).toBe("alertdialog");
    expect(modal.textContent).toContain("credentials in the credential vault are kept");
    await closeModal(modal, "Cancel");
    expect(mocks.assetDelete).not.toHaveBeenCalled();

    click(buttonByTitle(mounted!.container, "Delete"));
    const modal2 = await openModal();
    expect(modal2.getAttribute("role")).toBe("alertdialog");
    await closeModal(modal2, "OK");
    await waitFor(() => expect(mocks.assetDelete).toHaveBeenCalledWith("a1"));
  });

  it("does not delete in B when A's confirmed disconnect-mode delete resolves its disconnect after a switch", async () => {
    // Register a real choose handler so the delete-with-sessions choice dialog opens for real.
    registerDialogHandlers({
      ask: (message, options) =>
        new Promise<boolean>((resolve) => {
          useUi.getState().openAppDialog({
            kind: "ask",
            message,
            title: options?.title,
            level: dialogLevelForKind(options?.kind),
            resolve,
          });
        }),
      confirm: (message) =>
        new Promise<boolean>((resolve) => {
          useUi.getState().openAppDialog({ kind: "confirm", message, level: "warning", resolve });
        }),
      message: (message) =>
        new Promise<void>((resolve) => {
          useUi
            .getState()
            .openAppDialog({ kind: "message", message, level: "info", resolve: () => resolve() });
        }),
      choose: (message, options) =>
        new Promise<{ key: string; remember: boolean } | null>((resolve) => {
          useUi.getState().openAppChoice({
            title: options?.title ?? "Choose",
            message,
            options: options?.choices ?? [],
            level: options?.level ?? "warning",
            rememberLabel: options?.rememberLabel,
            resolve: (key, remember) => resolve(key === null ? null : { key, remember }),
          });
        }),
    });
    useUi.setState({
      appDialog: null,
      appChoice: null,
      accountEpoch: 0,
      sessions: [{ id: "s-a", assetId: "a1", name: "web-1", kind: "ssh", status: "connected", tabs: [], createdAt: 1 }],
    });
    mocks.list.mockResolvedValue([{
      id: "a1",
      groupId: null,
      kind: "ssh",
      name: "web-1",
      host: "10.0.0.8",
      port: 22,
      username: "root",
      authKind: "password",
      keyPath: null,
      credId: null,
      options: {},
      tags: "",
      note: "",
      sort: 0,
      createdAt: 1,
      updatedAt: 1,
      deletedAt: null,
      builtin: false,
    }]);
    mounted = mountWithClient(
      createElement("div", null, createElement(AssetTree), createElement(DialogHost)),
    );
    await waitFor(() => expect(mounted!.container.textContent).toContain("web-1"));

    // A confirms "断开会话并删除资产"; the disconnect RPC stays pending across the switch.
    let resolveDisconnect!: () => void;
    mocks.disconnect.mockImplementation(() => new Promise<void>((resolve) => {
      resolveDisconnect = resolve;
    }));
    click(buttonByTitle(mounted.container, "Delete"));
    await waitFor(() => expect(mounted!.container.querySelector(".nx-modal")).not.toBeNull());
    const disconnectOption = [...mounted!.container.querySelectorAll<HTMLButtonElement>(".nx-modal button")]
      .find((button) => button.textContent?.includes("Disconnect the session and delete the asset"));
    if (!disconnectOption) throw new Error("disconnect option not found");
    click(disconnectOption);
    await waitFor(() => expect(mocks.disconnect).toHaveBeenCalledWith("s-a"));

    // Account switch: bump the epoch, reset workspaces, and unmount A before the disconnect resolves.
    act(() => {
      useUi.getState().advanceAccountEpoch();
      useUi.getState().resetAccountWorkspaces();
    });
    mounted?.unmount();
    resolveDisconnect();
    await flush();

    expect(mocks.assetDelete).not.toHaveBeenCalled();
  });
});

describe("asset editor save across an account switch", () => {
  async function fillAndSave(): Promise<void> {
    await mountEditor();
    const name = mounted!.container.querySelector<HTMLInputElement>('input[placeholder="web-01"]');
    if (!name) throw new Error("Name input not found");
    setInputValue(name, "A production");
    await setHost("10.0.0.8");
    const password = [
      ...mounted!.container.querySelectorAll<HTMLInputElement>('input[type="password"]'),
    ][0];
    if (!password) throw new Error("Password input not found");
    setInputValue(password, "a-secret");
    clickButton(mounted!.container, "Save");
  }

  it("does not write A's credential or asset into B when the vault status resolves after a switch", async () => {
    useUi.setState({ accountEpoch: 0 });
    const status = deferred<{ initialized: boolean; unlocked: boolean }>();
    mocks.vaultStatus.mockReturnValue(status.promise);
    mocks.setCredential.mockResolvedValue({ id: "cred-a" });
    mocks.createAsset.mockResolvedValue({ id: "a-new" });
    await fillAndSave();
    await waitFor(() => expect(mounted!.container.textContent).toContain("Saving…"));

    // Account switch while the vault status fetch is still in flight.
    act(() => {
      useUi.getState().advanceAccountEpoch();
      useUi.getState().resetAccountWorkspaces();
    });
    mounted?.unmount();
    status.resolve({ initialized: true, unlocked: true });
    await flush();

    expect(mocks.setCredential).not.toHaveBeenCalled();
    expect(mocks.createAsset).not.toHaveBeenCalled();
  });

  it("does not create A's asset in B when the credential write resolves after a switch", async () => {
    useUi.setState({ accountEpoch: 0 });
    const cred = deferred<{ id: string }>();
    mocks.vaultStatus.mockResolvedValue({ initialized: true, unlocked: true });
    mocks.setCredential.mockReturnValue(cred.promise);
    mocks.createAsset.mockResolvedValue({ id: "a-new" });
    await fillAndSave();
    await waitFor(() => expect(mocks.setCredential).toHaveBeenCalledTimes(1));
    expect(mocks.setCredential.mock.calls[0]?.[0]).toBe("A production");

    // Account switch while the credential write is still in flight.
    act(() => {
      useUi.getState().advanceAccountEpoch();
      useUi.getState().resetAccountWorkspaces();
    });
    mounted?.unmount();
    cred.resolve({ id: "cred-b" });
    await flush();

    expect(mocks.createAsset).not.toHaveBeenCalled();
  });
});

describe("asset bulk maintenance entry", () => {
  it("opens and closes the maintenance dialog from the asset toolbar", async () => {
    mocks.list.mockResolvedValue([{
      id: "bulk-a",
      groupId: null,
      kind: "ssh",
      name: "bulk-host",
      host: "10.0.0.9",
      port: 22,
      username: "root",
      authKind: "key",
      keyPath: null,
      credId: null,
      options: {},
      tags: "",
      note: "",
      sort: 0,
      createdAt: 1,
      updatedAt: 1,
      deletedAt: null,
      builtin: false,
    }]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("bulk-host"));

    click(buttonByTitle(mounted!.container, "Bulk maintenance"));
    await waitFor(() => expect(document.body.querySelector('[role="dialog"][aria-label="Bulk host maintenance"]')).not.toBeNull());
    expect(document.body.textContent).toContain("Bulk edit");
    expect(document.body.textContent).toContain("Deploy public key");
    expect(document.body.textContent).toContain("Connection test");

    const close = document.body.querySelector<HTMLButtonElement>('button[aria-label="Close bulk maintenance"]');
    if (!close) throw new Error("bulk maintenance close button not found");
    click(close);
    await waitFor(() => expect(document.body.querySelector('[role="dialog"][aria-label="Bulk host maintenance"]')).toBeNull());
  });
});

describe("asset order", () => {
  const rootAsset = (id: string, name: string, extra: Record<string, unknown> = {}) => ({
    id, groupId: null, kind: "ssh", name, host: `${name}.lan`, port: 22, username: "root", authKind: "password",
    keyPath: null, credId: null, options: {}, tags: "", note: "", sort: 0, createdAt: 1, updatedAt: 1, deletedAt: null,
    builtin: false, ...extra,
  });
  const LOCAL = rootAsset("local", "This device", { kind: "local", host: null, port: null, username: null, builtin: true, sort: -1 });

  function rowOf(name: string): HTMLElement {
    const row = [...mounted!.container.querySelectorAll<HTMLElement>('[role="treeitem"]:not([aria-expanded])')].find((item) =>
      item.textContent?.includes(name),
    );
    if (!row) throw new Error(`row not found: ${name}`);
    return row;
  }

  function dragOnto(target: Element, type: string, id: string, half: "top" | "bottom", extraTypes: string[] = []) {
    const dataTransfer = { types: [type, ...extraTypes], getData: (wanted: string) => (wanted === type ? id : "") };
    // jsdom lays nothing out, so a row spans y = 0; a negative clientY is its top half.
    const over = new Event("dragover", { bubbles: true, cancelable: true });
    Object.defineProperty(over, "dataTransfer", { value: dataTransfer });
    Object.defineProperty(over, "clientY", { value: half === "top" ? -1 : 1 });
    act(() => {
      target.dispatchEvent(over);
    });
    const drop = new Event("drop", { bubbles: true, cancelable: true });
    Object.defineProperty(drop, "dataTransfer", { value: dataTransfer });
    act(() => {
      target.dispatchEvent(drop);
    });
  }

  it("keeps the built-in local asset first even when another asset sorts lower", async () => {
    mocks.list.mockResolvedValue([rootAsset("a", "alpha", { sort: -5 }), LOCAL]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("alpha"));
    const names = [...mounted!.container.querySelectorAll('[role="treeitem"]:not([aria-expanded])')].map((row) => row.textContent ?? "");
    expect(names[0]).toContain("This device");
  });

  it("places a dropped asset before or after the row it lands on", async () => {
    mocks.list.mockResolvedValue([LOCAL, rootAsset("a", "alpha"), rootAsset("b", "bravo"), rootAsset("c", "charlie")]);
    mocks.move.mockResolvedValue(undefined);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("charlie"));

    dragOnto(rowOf("alpha"), "application/x-nexterm-asset", "c", "top");
    await waitFor(() => expect(mocks.move).toHaveBeenLastCalledWith("c", null, "a"));

    dragOnto(rowOf("bravo"), "application/x-nexterm-asset", "a", "bottom");
    await waitFor(() => expect(mocks.move).toHaveBeenLastCalledWith("a", null, "c"));

    dragOnto(rowOf("charlie"), "application/x-nexterm-asset", "a", "bottom");
    await waitFor(() => expect(mocks.move).toHaveBeenLastCalledWith("a", null, undefined));

    // Dropping on the local asset places the dragged one first, right below it.
    dragOnto(rowOf("This device"), "application/x-nexterm-asset", "c", "top");
    await waitFor(() => expect(mocks.move).toHaveBeenLastCalledWith("c", null, "a"));
    expect(mocks.update).not.toHaveBeenCalled();
  });

  it("moves an asset up, down and to the top from its menu", async () => {
    mocks.list.mockResolvedValue([rootAsset("a", "alpha"), rootAsset("b", "bravo"), rootAsset("c", "charlie")]);
    mocks.move.mockResolvedValue(undefined);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("charlie"));
    const choose = (name: string, label: string) => {
      click(rowOf(name).querySelector<HTMLButtonElement>('button[aria-label^="More actions for "]')!);
      const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((button) => button.textContent?.includes(label));
      if (!item) throw new Error(`menu item not found: ${label}`);
      click(item);
    };

    choose("charlie", "Move up");
    await waitFor(() => expect(mocks.move).toHaveBeenLastCalledWith("c", null, "b"));
    choose("charlie", "Move to top");
    await waitFor(() => expect(mocks.move).toHaveBeenLastCalledWith("c", null, "a"));
    choose("alpha", "Move down");
    await waitFor(() => expect(mocks.move).toHaveBeenLastCalledWith("a", null, "c"));
  });

  it("moves an asset into a group from its menu on touch, where it cannot be dragged", async () => {
    stubCoarsePointer();
    try {
      mocks.list.mockResolvedValue([rootAsset("a", "alpha")]);
      mocks.groupList.mockResolvedValue([{ ...GROUP, id: "g1", name: "Production" }]);
      mocks.update.mockResolvedValue(undefined);
      mounted = mountWithClient(createElement(AssetTree));
      await waitFor(() => expect(mounted!.container.textContent).toContain("alpha"));
      click(rowOf("alpha").querySelector<HTMLButtonElement>('button[aria-label^="More actions for "]')!);
      const item = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((button) => button.textContent?.includes(label));
      click(item("Move to group")!);
      await waitFor(() => expect(item("Production")).toBeDefined());
      click(item("Production")!);
      await waitFor(() => expect(mocks.update).toHaveBeenCalledWith({ id: "a", groupId: "g1" }));
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("moves a group among its siblings from its menu", async () => {
    mocks.groupList.mockResolvedValue([
      { ...GROUP, id: "g1", name: "Production" },
      { ...GROUP, id: "g2", name: "Staging" },
      { ...GROUP, id: "g3", name: "Testing" },
    ]);
    mocks.groupMove.mockResolvedValue(undefined);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Testing"));
    const labelsOf = (name: string) => {
      const row = [...mounted!.container.querySelectorAll<HTMLElement>('[role="treeitem"][aria-expanded] > .nx-row')].find((item) => item.textContent?.includes(name))!;
      act(() => void row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true })));
      return [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')];
    };
    const choose = (name: string, label: string) => {
      const item = labelsOf(name).find((button) => button.textContent?.includes(label));
      if (!item) throw new Error(`menu item not found: ${label}`);
      click(item);
    };
    choose("Testing", "Move up");
    await waitFor(() => expect(mocks.groupMove).toHaveBeenLastCalledWith("g3", "g2"));
    choose("Production", "Move down");
    await waitFor(() => expect(mocks.groupMove).toHaveBeenLastCalledWith("g1", "g3"));
    choose("Staging", "Move down");
    await waitFor(() => expect(mocks.groupMove).toHaveBeenLastCalledWith("g2", undefined));
    expect(labelsOf("Production").some((item) => item.textContent?.includes("Move up"))).toBe(false);
  });

  it("reorders groups only among groups with the same parent", async () => {
    mocks.groupList.mockResolvedValue([
      { ...GROUP, id: "g1", name: "Production" },
      { ...GROUP, id: "g2", name: "Test" },
      { ...GROUP, id: "g3", name: "子组", parentId: "g1" },
    ]);
    mocks.groupMove.mockResolvedValue(undefined);
    mounted = mountWithClient(createElement(AssetTree));
    await waitFor(() => expect(mounted!.container.textContent).toContain("Test"));
    const header = (name: string) => {
      const node = [...mounted!.container.querySelectorAll<HTMLElement>('[role="treeitem"][aria-expanded] > .nx-row')].find((row) =>
        row.textContent?.includes(name),
      );
      if (!node) throw new Error(`group header not found: ${name}`);
      return node;
    };

    dragOnto(header("Production"), "application/x-nexterm-group", "g2", "top", ["application/x-nexterm-group-parent-root"]);
    await waitFor(() => expect(mocks.groupMove).toHaveBeenLastCalledWith("g2", "g1"));

    dragOnto(header("Production"), "application/x-nexterm-group", "g3", "top", ["application/x-nexterm-group-parent-g1"]);
    expect(mocks.groupMove).toHaveBeenCalledTimes(1);
  });
});
