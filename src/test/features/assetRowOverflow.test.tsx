/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, flush, mount, waitForRendered, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  assetList: vi.fn(),
  groupList: vi.fn(),
  snippetList: vi.fn(),
  listCredentials: vi.fn(),
  connect: vi.fn(),
  assetDelete: vi.fn(),
  ask: vi.fn(),
  pickKeyFile: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask, pickKeyFile: mocks.pickKeyFile };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: {
      list: mocks.assetList,
      search: vi.fn(),
      update: vi.fn(),
      delete: mocks.assetDelete,
      groupList: mocks.groupList,
      groupUpdate: vi.fn(),
      groupDelete: vi.fn(),
      snippetList: mocks.snippetList,
      snippetCreate: vi.fn(),
      snippetUpdate: vi.fn(),
      snippetDelete: vi.fn(),
      readKeyFile: vi.fn(),
    },
    vaultApi: {
      listCredentials: mocks.listCredentials,
      status: vi.fn().mockResolvedValue({ initialized: true, unlocked: true }),
      setCredential: vi.fn(),
    },
    sessionApi: {
      connect: mocks.connect,
      probe: vi.fn(),
      list: vi.fn().mockResolvedValue([]),
      connectLocal: vi.fn(),
      reconnect: vi.fn(),
    },
    terminalApi: { write: vi.fn() },
    dbApi: {},
  };
});

import { AssetTree } from "../../features/explorer/AssetTree";
import { useUi } from "../../app/store";

const GROUP = {
  id: "g1",
  parentId: null,
  name: "production",
  sort: 0,
  createdAt: 1,
  updatedAt: 1,
};

const WEB = {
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
};

const LOCAL = {
  ...WEB,
  id: "a2",
  name: "local terminal",
  kind: "local",
  host: "",
  port: 0,
  builtin: true,
};

const GROUPED = { ...WEB, id: "a3", groupId: "g1", name: "db-1" };

function stubPointer(coarse: boolean): void {
  vi.stubGlobal(
    "matchMedia",
    (query: string) =>
      ({
        matches: coarse && query.includes("pointer: coarse"),
        media: query,
        onchange: null,
        addEventListener: () => {},
        removeEventListener: () => {},
        addListener: () => {},
        removeListener: () => {},
        dispatchEvent: () => false,
      }) as MediaQueryList,
  );
}

function mountWithClient(node: ReactNode): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, node));
}

function rowByName(container: HTMLElement, name: string): HTMLElement {
  const row = [...container.querySelectorAll<HTMLElement>('[role="treeitem"][title]')].find(
    (r) => (r.getAttribute("title") ?? "").startsWith(name),
  );
  if (!row) throw new Error(`Asset row not found: ${name}`);
  return row;
}

function menuLabels(): string[] {
  return [...document.querySelectorAll('[role="menuitem"]')].map(
    (b) => b.querySelector(".nx-menu-label")?.textContent ?? b.textContent ?? "",
  );
}

function openOverflow(row: HTMLElement): void {
  const more = row.querySelector<HTMLButtonElement>(".nx-row-more");
  if (!more) throw new Error("overflow button not found");
  click(more);
}

function setRowWidths(row: HTMLElement, available: number, nameWidth: number): void {
  const area = row.querySelector<HTMLElement>(".nx-row-name");
  const name = row.querySelector<HTMLElement>(".nx-asset-row-name-measure");
  const actions = row.querySelector<HTMLElement>(".nx-row-actions");
  const more = row.querySelector<HTMLElement>('button[title="More actions"]');
  if (!area || !name || !more) throw new Error("Asset row layout nodes not found");
  const actionWidth = () => actions ? actions.children.length * 24 - 2 : 22;
  Object.defineProperty(area, "clientWidth", {
    configurable: true,
    get: () => Math.max(1, available - actionWidth() - 7),
  });
  name.getBoundingClientRect = () => ({ width: nameWidth }) as DOMRect;
  more.getBoundingClientRect = () => ({ width: 22 }) as DOMRect;
  if (actions) actions.getBoundingClientRect = () => ({ width: actionWidth() }) as DOMRect;
  void act(() => window.dispatchEvent(new Event("resize")));
  void act(() => window.dispatchEvent(new Event("resize")));
}

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.resetAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  mocks.assetList.mockResolvedValue([{ ...WEB }, { ...LOCAL }, { ...GROUPED }]);
  mocks.groupList.mockResolvedValue([{ ...GROUP }]);
  mocks.listCredentials.mockResolvedValue([]);
  mocks.snippetList.mockResolvedValue([]);
  mocks.ask.mockResolvedValue(true);
  mocks.connect.mockResolvedValue({
    id: "s1",
    assetId: "a1",
    name: "web-1",
    kind: "ssh",
    status: "connected",
    tabs: [],
    createdAt: 0,
  });
  useUi.setState({ leftOpen: true, leftWidth: 248, pushToast: mocks.toast, workspaces: [], sessions: [] });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
});

describe("asset row actions on fine pointers", () => {
  it("keeps the hover action strip and hides the overflow button", async () => {
    stubPointer(false);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    const row = rowByName(mounted!.container, "web-1");
    const labels = [...row.querySelectorAll<HTMLButtonElement>(".nx-row-actions button")].map(
      (b) => b.getAttribute("aria-label"),
    );
    expect(labels).toEqual(["Connect web-1", "More actions for web-1"]);
    expect(row.querySelector(".nx-row-more")).toBeNull();
    expect(row.querySelector(".nx-asset-row-name")?.textContent).toBe("web-1");
    expect(row.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");
    expect(row.querySelector(".nx-row-target")).toBeNull();
    expect(row.getAttribute("title")).toContain("10.0.0.8:22");
  });

  it("keeps the simple clone/hide menu on the strip's more button", async () => {
    stubPointer(false);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    const more = rowByName(mounted!.container, "web-1").querySelector<HTMLButtonElement>(
      'button[aria-label="More actions for web-1"]',
    );
    if (!more) throw new Error("more button not found");
    click(more);
    await flush();
    expect(menuLabels()).toEqual(["Connect", "Host details", "Edit", "Clone", "Copy SSH command", "Copy asset link", "Hide from list", "Delete asset..."]);
  });

  it("uses the full overflow menu when the sidebar becomes too narrow for the action strip", async () => {
    stubPointer(false);
    useUi.setState({ leftWidth: 180 });
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    const row = rowByName(mounted!.container, "web-1");
    setRowWidths(row, 104, 75);
    expect(row.querySelectorAll(".nx-row-actions button")).toHaveLength(1);
    openOverflow(row);
    await flush();
    expect(menuLabels()).toEqual(["Connect", "Host details", "Edit", "Clone", "Copy SSH command", "Copy asset link", "Hide from list", "Delete asset..."]);

    act(() => useUi.setState({ leftWidth: 248 }));
    setRowWidths(row, 260, 75);
    expect([...row.querySelectorAll<HTMLButtonElement>(".nx-row-actions button")].map((button) => button.getAttribute("aria-label"))).toEqual([
      "Connect web-1", "More actions for web-1",
    ]);
  });
});

describe("asset name priority in narrow sidebars", () => {
  it("keeps as many actions as each row can fit and moves the rest into its menu", async () => {
    stubPointer(false);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("db-1"));
    const root = rowByName(mounted!.container, "web-1");
    const grouped = rowByName(mounted!.container, "db-1");
    setRowWidths(root, 170, 75);
    setRowWidths(grouped, 240, 75);
    expect([...root.querySelectorAll(".nx-row-actions button")].map((button) => button.getAttribute("title")))
      .toEqual(["Connect", "More actions"]);
    expect(root.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");
    void act(() => window.dispatchEvent(new Event("resize")));
    expect([...root.querySelectorAll(".nx-row-actions button")].map((button) => button.getAttribute("title")))
      .toEqual(["Connect", "More actions"]);
    expect([...grouped.querySelectorAll(".nx-row-actions button")].map((button) => button.getAttribute("title")))
      .toEqual(["Connect", "More actions"]);
    click(root.querySelector<HTMLButtonElement>('button[title="More actions"]')!);
    await flush();
    expect(menuLabels()).toEqual(["Connect", "Host details", "Edit", "Clone", "Copy SSH command", "Copy asset link", "Hide from list", "Delete asset..."]);
  });

  it("updates root and grouped asset identities as available row width changes", async () => {
    stubPointer(false);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("db-1"));

    const root = rowByName(mounted!.container, "web-1");
    const grouped = rowByName(mounted!.container, "db-1");
    setRowWidths(root, 210, 75);
    setRowWidths(grouped, 320, 75);
    expect(root.querySelector(".nx-asset-row-name")?.textContent).toBe("web-1");
    expect(root.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");
    expect(grouped.querySelector(".nx-asset-row-name")?.textContent).toBe("db-1");
    expect(grouped.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");

    setRowWidths(root, 320, 75);
    setRowWidths(grouped, 104, 75);
    expect(root.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");
    expect(grouped.querySelector(".nx-asset-row-identity")).toBeNull();
  });

  it("shows host identities for same-name assets without hovering, including grouped rows", async () => {
    stubPointer(false);
    mocks.assetList.mockResolvedValue([
      { ...WEB, name: "shared" },
      { ...GROUPED, name: "shared", host: "10.0.0.18", username: "deploy" },
    ]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.querySelectorAll('[role="treeitem"][title^="shared"]')).toHaveLength(2));

    const rows = [...mounted!.container.querySelectorAll<HTMLElement>('[role="treeitem"][title^="shared"]')];
    expect(rows.map((row) => row.querySelector(".nx-asset-row-name")?.textContent)).toEqual(["shared", "shared"]);
    expect(rows.map((row) => row.querySelector(".nx-asset-row-identity")?.textContent)).toEqual([
      "root@10.0.0.8:22",
      "deploy@10.0.0.18:22",
    ]);
    expect(rows.every((row) => row.querySelector(".nx-row-target") === null)).toBe(true);
  });

  it("shows identities after names only when space remains, and allows compact rows", async () => {
    stubPointer(false);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    const row = rowByName(mounted!.container, "web-1");
    expect(row.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");
    setRowWidths(row, 170, 36);
    expect(row.querySelector(".nx-asset-row-name")?.textContent).toBe("web-1");
    expect(row.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");
    setRowWidths(row, 260, 36);
    expect(row.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");
    click(mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="View mode"]')!);
    const compact = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
      b.textContent?.includes("Compact view"),
    );
    if (!compact) throw new Error("Compact display item not found");
    click(compact);
    expect(row.querySelector(".nx-asset-row-name")?.textContent).toBe("web-1");
    expect(row.querySelector(".nx-asset-row-identity")).toBeNull();

    click(mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="View mode"]')!);
    const detailed = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
      b.textContent?.includes("Show host address"),
    );
    if (!detailed) throw new Error("Detailed display item not found");
    click(detailed);
    setRowWidths(row, 260, 36);
    expect(row.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");
  });

  it.each([
    "生产环境华东核心交易集群主数据库不可中断管理员入口与灾备切换专用节点",
    "ProductionPrimaryPostgreSQLClusterWithAnExceptionallyLongUnbrokenAssetName0123456789",
  ])("gives the full name priority over host details without truncation: %s", async (name) => {
    stubPointer(false);
    mocks.assetList.mockResolvedValue([{ ...WEB, name }]);
    useUi.setState({ leftWidth: 180 });
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain(name));

    const row = rowByName(mounted!.container, name);
    const label = row.querySelector(".nx-asset-row-name");
    expect(label?.textContent).toBe(name);
    expect(label?.className).toContain("nx-asset-row-name");
    expect(label?.className).not.toContain("truncate");
    expect(label?.parentElement?.className).toContain("flex-1");
    setRowWidths(row, 131, 220);
    expect(row.querySelector(".nx-asset-row-identity")).toBeNull();
    expect(row.querySelector(".nx-row-target")).toBeNull();
    expect(row.querySelector(".nx-row-more")).not.toBeNull();
    expect((mounted!.container.firstElementChild as HTMLElement).style.width).toBe("180px");
  });
});

describe("asset row actions on coarse pointers", () => {
  it("collapses row actions into one overflow button and keeps the name first", async () => {
    stubPointer(true);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    const row = rowByName(mounted!.container, "web-1");
    expect(row.querySelector(".nx-row-actions")).toBeNull();
    const more = row.querySelector<HTMLButtonElement>(".nx-row-more");
    expect(more?.getAttribute("aria-label")).toBe("More actions for web-1");
    expect(row.querySelector(".nx-asset-row-name")?.textContent).toBe("web-1");
    expect(row.querySelector(".nx-asset-row-identity")?.textContent).toBe("root@10.0.0.8:22");
    expect(row.querySelector(".nx-row-target")).toBeNull();
    expect(row.getAttribute("title")).toContain("10.0.0.8:22");
    expect(mocks.connect).not.toHaveBeenCalled();
  });

  it("opens a full menu with connect, edit, delete, clone and hide", async () => {
    stubPointer(true);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    openOverflow(rowByName(mounted!.container, "web-1"));
    await flush();
    expect(menuLabels()).toEqual(["Connect", "Host details", "Edit", "Move to group", "Clone", "Copy SSH command", "Copy asset link", "Hide from list", "Delete asset..."]);
    await waitForRendered(() => expect(document.activeElement?.textContent).toContain("Connect"));
  });

  it("connects only through the explicit menu item", async () => {
    stubPointer(true);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    const row = rowByName(mounted!.container, "web-1");
    click(row.querySelector(".nx-row-name") as HTMLElement);
    await flush();
    expect(mocks.connect).not.toHaveBeenCalled();

    openOverflow(row);
    await flush();
    const connectItem = [...document.querySelectorAll('[role="menuitem"]')].find((b) =>
      b.textContent?.includes("Connect"),
    );
    if (!connectItem) throw new Error("connect item not found");
    click(connectItem);
    await waitForRendered(() => expect(mocks.connect).toHaveBeenCalledWith("a1", false));
    expect(document.querySelector('[role="menu"]')).toBeNull();
  });

  it("keeps delete behind the menu plus confirmation", async () => {
    stubPointer(true);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    openOverflow(rowByName(mounted!.container, "web-1"));
    await flush();
    mocks.ask.mockResolvedValueOnce(false);
    const deleteItem = [...document.querySelectorAll('[role="menuitem"]')].find((b) =>
      b.querySelector(".nx-menu-label")?.textContent === "Delete asset...",
    );
    if (!deleteItem) throw new Error("delete item not found");
    click(deleteItem);
    await flush();
    expect(mocks.ask).toHaveBeenCalledWith(expect.stringContaining("web-1"), expect.anything());
    expect(mocks.assetDelete).not.toHaveBeenCalled();
  });

  it("omits delete for builtin assets", async () => {
    stubPointer(true);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("local terminal"));

    openOverflow(rowByName(mounted!.container, "local terminal"));
    await flush();
    expect(menuLabels()).toEqual(["Connect", "Host details", "Edit", "Clone", "Copy asset link", "Hide from list"]);
  });

  it("closes the menu with Escape", async () => {
    stubPointer(true);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    openOverflow(rowByName(mounted!.container, "web-1"));
    await flush();
    expect(document.querySelector('[role="menu"]')).not.toBeNull();
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(document.querySelector('[role="menu"]')).toBeNull();
    expect(mocks.connect).not.toHaveBeenCalled();
  });

  it("offers the same menu on context menu as on the overflow button", async () => {
    stubPointer(true);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));

    const row = rowByName(mounted!.container, "web-1");
    act(() => {
      row.dispatchEvent(
        new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 }),
      );
    });
    await flush();
    expect(menuLabels()).toEqual(["Connect", "Host details", "Edit", "Move to group", "Clone", "Copy SSH command", "Copy asset link", "Hide from list", "Delete asset..."]);
  });

  it("collapses group row actions into an overflow menu as well", async () => {
    stubPointer(true);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("production"));

    const groupRow = [...mounted!.container.querySelectorAll<HTMLElement>('[role="treeitem"]')].find(
      (r) => r.textContent?.includes("production") && r.querySelector(".nx-count"),
    );
    if (!groupRow) throw new Error("group row not found");
    expect(groupRow.querySelector(".nx-row-actions")).toBeNull();
    openOverflow(groupRow);
    await flush();
    expect(menuLabels()).toEqual(["New asset in this group", "New subgroup", "Rename group", "Connection defaults…", "Delete group..."]);

    const rename = [...document.querySelectorAll('[role="menuitem"]')].find((b) =>
      b.textContent?.includes("Rename group"),
    );
    if (!rename) throw new Error("rename item not found");
    click(rename);
    await waitForRendered(() => expect(mounted!.container.querySelector(".nx-modal")).not.toBeNull());
  });
});

describe("one menu for right-click, overflow button and keyboard", () => {
  function menuSnapshot(): { label: string; hint: string }[] {
    return [...document.querySelectorAll('[role="menuitem"]')].map((b) => ({
      label: b.querySelector(".nx-menu-label")?.textContent ?? "",
      hint: b.querySelector(".nx-menu-hint")?.textContent ?? "",
    }));
  }

  async function closeMenu(): Promise<void> {
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(document.querySelector('[role="menu"]')).toBeNull();
  }

  it("shows identical items, hints and order for every entry point on desktop", async () => {
    stubPointer(false);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));
    const row = rowByName(mounted!.container, "web-1");

    act(() => {
      row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 }));
    });
    await flush();
    const viaContext = menuSnapshot();
    expect(viaContext.map((item) => item.label)).toEqual(
      ["Connect", "Host details", "Edit", "Clone", "Copy SSH command", "Copy asset link", "Hide from list", "Delete asset..."],
    );
    expect(viaContext.find((item) => item.label === "Hide from list")?.hint).not.toBe("");
    await closeMenu();

    const more = row.querySelector<HTMLButtonElement>('button[aria-label="More actions for web-1"]');
    if (!more) throw new Error("more button not found");
    click(more);
    await flush();
    expect(menuSnapshot()).toEqual(viaContext);
    await closeMenu();

    act(() => {
      row.focus();
      row.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(menuSnapshot()).toEqual(viaContext);
    await closeMenu();

    act(() => {
      row.dispatchEvent(new KeyboardEvent("keydown", { key: "F10", shiftKey: true, bubbles: true, cancelable: true }));
    });
    await flush();
    expect(menuSnapshot()).toEqual(viaContext);
  });
});

describe("asset row keyboard and remote desktop menu", () => {
  function press(row: HTMLElement, key: string): KeyboardEvent {
    const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
    act(() => {
      row.focus();
      row.dispatchEvent(event);
    });
    return event;
  }

  it("connects on Enter but not on Space", async () => {
    stubPointer(false);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));
    const row = rowByName(mounted.container, "web-1");

    expect(press(row, " ").defaultPrevented).toBe(true);
    await flush();
    expect(mocks.connect).not.toHaveBeenCalled();

    press(row, "Enter");
    await waitForRendered(() => expect(mocks.connect).toHaveBeenCalledWith("a1", false));
  });

  it("offers a second connection to a remote desktop from the row menu", async () => {
    stubPointer(false);
    mocks.assetList.mockResolvedValue([{ ...WEB, id: "r1", kind: "rdp", name: "win-1", port: 3389 }]);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("win-1"));
    const row = rowByName(mounted.container, "win-1");

    press(row, "Enter");
    await waitForRendered(() => expect(useUi.getState().workspaces).toHaveLength(1));
    press(row, "Enter");
    await flush();
    expect(useUi.getState().workspaces).toHaveLength(1);

    act(() => {
      row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 }));
    });
    await flush();
    expect(menuLabels()).toContain("New connection");
    const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
      (candidate) => candidate.textContent?.includes("New connection"),
    );
    click(item!);
    await waitForRendered(() => expect(useUi.getState().workspaces).toHaveLength(2));
    expect(useUi.getState().workspaces.every((workspace) => workspace.kind === "remote" && workspace.assetId === "r1")).toBe(true);
  });

  it("does not offer a second connection for a terminal host", async () => {
    stubPointer(false);
    mounted = mountWithClient(createElement(AssetTree));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("web-1"));
    act(() => {
      rowByName(mounted!.container, "web-1").dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 }));
    });
    await flush();
    expect(menuLabels()).not.toContain("New connection");
  });
});
