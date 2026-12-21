/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, flush, mount, waitForRendered, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  assetList: vi.fn(),
  assetSearch: vi.fn(),
  sessionList: vi.fn(),
  vaultStatus: vi.fn(),
}));

vi.mock("../../ipc/commands", () => ({
  assetApi: { list: mocks.assetList, search: mocks.assetSearch },
  sessionApi: {
    list: mocks.sessionList,
    connectLocal: vi.fn(),
    connect: vi.fn(),
    reconnect: vi.fn(),
    probe: vi.fn(),
  },
  vaultApi: { status: mocks.vaultStatus, listCredentials: vi.fn() },
  syncApi: {
    linkGet: vi.fn().mockResolvedValue({
      url: "",
      username: "",
      insecure: false,
      hasPassword: false,
      verifiedAt: 0,
      lastError: null,
    }),
  },
  layoutApi: {
    get: vi.fn().mockResolvedValue({ revision: 0, updatedAt: 0, data: null }),
    put: vi.fn().mockResolvedValue({ saved: true, revision: 1, conflict: false }),
  },
  terminalApi: {},
  dbApi: {},
}));

vi.mock("../../features/terminal/TerminalPane", () => ({ TerminalPane: () => null }));
vi.mock("../../features/terminal/BackgroundSessions", () => ({ BackgroundSessions: () => null }));
vi.mock("../../features/files/FileTree", () => ({ FileTree: () => null }));
vi.mock("../../features/files/MountPanel", () => ({ MountPanel: () => null }));
vi.mock("../../features/files/FileEditor", () => ({ FileEditor: () => null }));
vi.mock("../../features/forward/ForwardPanel", () => ({ ForwardPanel: () => null }));
vi.mock("../../features/docker/DockerPanel", () => ({ DockerPanel: () => null }));
vi.mock("../../features/db/DbPanel", () => ({ DbPanel: () => null }));
vi.mock("../../features/ai/AiSidebar", () => ({ AiSidebar: () => null }));
vi.mock("../../features/settings/SettingsView", () => ({ SettingsView: () => null }));
vi.mock("../../features/settings/AuditView", () => ({ AuditView: () => null }));
vi.mock("../../features/credentials/CredentialsPanel", () => ({ CredentialsPanel: () => null }));
vi.mock("../../features/credentials/CredentialsSidebar", () => ({ CredentialsSidebar: () => null }));
vi.mock("../../features/explorer/AssetTree", () => ({ AssetTree: () => null }));
vi.mock("../../app/JumpPalette", () => ({ JumpPalette: () => null }));
vi.mock("../../app/TakeoverBanner", () => ({ TakeoverBanner: () => null }));

import App from "../../app/App";
import { endTabDrag } from "../../app/workspace/tabDrag";
import { useUi } from "../../app/store";

const TAB_MIME = "application/x-nexterm-tab";

interface StubDataTransfer {
  types: string[];
  effectAllowed: string;
  dropEffect: string;
  setData: (type: string, value: string) => void;
  getData: (type: string) => string;
}

function makeDataTransfer(): StubDataTransfer {
  const data = new Map<string, string>();
  return {
    get types() {
      return [...data.keys()];
    },
    effectAllowed: "",
    dropEffect: "",
    setData: (type, value) => {
      data.set(type, value);
    },
    getData: (type) => data.get(type) ?? "",
  };
}

function dragEvent(type: string, dt: StubDataTransfer, init: MouseEventInit = {}): MouseEvent {
  const event = new MouseEvent(type, { bubbles: true, cancelable: true, ...init });
  Object.defineProperty(event, "dataTransfer", { value: dt });
  return event;
}

function stubRect(el: HTMLElement, left: number, width: number): void {
  el.getBoundingClientRect = () =>
    ({
      left,
      width,
      right: left + width,
      top: 0,
      bottom: 28,
      height: 28,
      x: left,
      y: 0,
      toJSON: () => ({}),
    }) as DOMRect;
}

function keyDown(target: EventTarget, key: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
  act(() => {
    target.dispatchEvent(event);
  });
  return event;
}

function tablist(container: ParentNode): HTMLElement {
  const list = container.querySelector<HTMLElement>('[role="tablist"][aria-label="Tabs"]');
  if (!list) throw new Error("tablist not found");
  return list;
}

function tabsOf(list: HTMLElement): HTMLElement[] {
  return [...list.querySelectorAll<HTMLElement>('[role="tab"]')];
}

function tabByText(list: HTMLElement, text: string): HTMLElement {
  const tab = tabsOf(list).find((candidate) => candidate.textContent?.includes(text));
  if (!tab) throw new Error(`tab not found: ${text}`);
  return tab;
}

function tabByTextIn(container: ParentNode, text: string): HTMLElement {
  const tab = [...container.querySelectorAll<HTMLElement>('[role="tab"]')].find((candidate) =>
    candidate.textContent?.includes(text),
  );
  if (!tab) throw new Error(`tab not found: ${text}`);
  return tab;
}

function paneTabIds(index: number): string[] {
  return useUi.getState().workspaces[0]?.panes[index]?.tabs.map((t) => t.id) ?? [];
}

function tabOrder(): string[] {
  return paneTabIds(0);
}

function activeTabId(): string | null | undefined {
  return useUi.getState().workspaces[0]?.panes[0]?.activeTabId;
}

function menuButton(label: string): HTMLButtonElement {
  const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
    b.textContent?.includes(label),
  );
  if (!item) throw new Error(`menu item not found: ${label}`);
  return item;
}

let mounted: MountedView | undefined;

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.assetList.mockResolvedValue([]);
  mocks.assetSearch.mockResolvedValue([]);
  mocks.sessionList.mockResolvedValue([]);
  mocks.vaultStatus.mockResolvedValue({ initialized: true, unlocked: true });
  useUi.setState({
    sessions: [],
    toasts: [],
    leftOpen: false,
    rightOpen: false,
    leftMode: "assets",
    workspaces: [
      {
        id: "ws1",
        kind: "session",
        title: "ws-1",
        closable: true,
        sessionId: "s1",
        panes: [
          {
            id: "p1",
            activeTabId: "t1",
            tabs: [
              { id: "t1", kind: "settings", title: "Settings", closable: true },
              { id: "t2", kind: "audit", title: "Audit", closable: true },
              { id: "t3", kind: "credentials", title: "Credentials", closable: true },
            ],
          },
        ],
        activePaneId: "p1",
      },
    ],
    activeWorkspaceId: "ws1",
  });
});

afterEach(() => {
  mounted?.unmount();
  // A drag the test left open must not leak into the next one.
  endTabDrag();
  mounted = undefined;
});

function mountApp(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(App)));
}

describe("tab drag reorder", () => {
  it("sets the custom mime, move effect, and drag-state style on dragstart", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const audit = tabByText(list, "Audit");
    expect(audit.getAttribute("draggable")).toBe("true");

    const dt = makeDataTransfer();
    act(() => {
      audit.dispatchEvent(dragEvent("dragstart", dt));
    });
    expect(dt.getData(TAB_MIME)).toBe("t2");
    expect(dt.effectAllowed).toBe("move");
    expect(audit.className).toContain("nx-drag-source");

    act(() => {
      audit.dispatchEvent(dragEvent("dragend", dt));
    });
    expect(audit.className).not.toContain("nx-drag-source");
  });

  it("shows before/after insertion indicators based on pointer position during dragover", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const dt = makeDataTransfer();
    act(() => {
      tabByText(list, "Settings").dispatchEvent(dragEvent("dragstart", dt));
    });

    const cred = tabByText(list, "Credentials");
    stubRect(cred, 100, 80);
    const overBefore = dragEvent("dragover", dt, { clientX: 110 });
    act(() => {
      cred.dispatchEvent(overBefore);
    });
    expect(overBefore.defaultPrevented).toBe(true);
    expect(dt.dropEffect).toBe("move");
    expect(cred.className).toContain("nx-drop-before");

    const overAfter = dragEvent("dragover", dt, { clientX: 170 });
    act(() => {
      cred.dispatchEvent(overAfter);
    });
    expect(cred.className).toContain("nx-drop-after");
    expect(cred.className).not.toContain("nx-drop-before");
  });

  it("does not consume dragover or show an indicator over the dragged tab itself", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const audit = tabByText(list, "Audit");
    stubRect(audit, 0, 80);
    const dt = makeDataTransfer();
    act(() => {
      audit.dispatchEvent(dragEvent("dragstart", dt));
    });

    const over = dragEvent("dragover", dt, { clientX: 10 });
    act(() => {
      audit.dispatchEvent(over);
    });
    expect(over.defaultPrevented).toBe(false);
    expect(audit.className).not.toContain("nx-drop-before");
    expect(audit.className).not.toContain("nx-drop-after");
  });

  it("inserts before the target on a left-half drop and preserves activeTabId", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const dt = makeDataTransfer();
    act(() => {
      tabByText(list, "Settings").dispatchEvent(dragEvent("dragstart", dt));
    });

    const cred = tabByText(list, "Credentials");
    stubRect(cred, 100, 80);
    const drop = dragEvent("drop", dt, { clientX: 110 });
    act(() => {
      cred.dispatchEvent(drop);
    });
    expect(drop.defaultPrevented).toBe(true);
    expect(tabOrder()).toEqual(["t2", "t1", "t3"]);
    expect(activeTabId()).toBe("t1");
    expect(tabByText(list, "Settings").getAttribute("aria-selected")).toBe("true");
    expect(cred.className).not.toContain("nx-drop-before");
  });

  it("inserts after the target on a right-half drop", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const dt = makeDataTransfer();
    act(() => {
      tabByText(list, "Credentials").dispatchEvent(dragEvent("dragstart", dt));
    });

    const settings = tabByText(list, "Settings");
    stubRect(settings, 0, 80);
    act(() => {
      settings.dispatchEvent(dragEvent("drop", dt, { clientX: 70 }));
    });
    expect(tabOrder()).toEqual(["t1", "t3", "t2"]);
    expect(activeTabId()).toBe("t1");
  });

  it("does not change order when dropping onto the dragged tab itself", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const audit = tabByText(list, "Audit");
    const dt = makeDataTransfer();
    act(() => {
      audit.dispatchEvent(dragEvent("dragstart", dt));
      audit.dispatchEvent(dragEvent("drop", dt, { clientX: 10 }));
    });
    expect(tabOrder()).toEqual(["t1", "t2", "t3"]);
  });

  it("does not activate a tab on click while dragging and restores activation after dragend", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const audit = tabByText(list, "Audit");
    const dt = makeDataTransfer();
    act(() => {
      audit.dispatchEvent(dragEvent("dragstart", dt));
    });
    click(audit);
    expect(activeTabId()).toBe("t1");

    act(() => {
      audit.dispatchEvent(dragEvent("dragend", dt));
    });
    click(audit);
    expect(activeTabId()).toBe("t2");
  });
});

describe("cross-pane strip drops", () => {
  function useSplitPanes(): void {
    useUi.setState({
      workspaces: [
        {
          id: "ws1",
          kind: "session",
          title: "ws-1",
          closable: true,
          sessionId: "s1",
          panes: [
            {
              id: "p1",
              activeTabId: "t1",
              tabs: [
                { id: "t1", kind: "settings", title: "Settings", closable: true },
                { id: "t2", kind: "audit", title: "Audit", closable: true },
              ],
            },
            {
              id: "p2",
              activeTabId: "t3",
              tabs: [{ id: "t3", kind: "credentials", title: "Credentials", closable: true }],
            },
          ],
          activePaneId: "p1",
        },
      ],
      activeWorkspaceId: "ws1",
    });
  }

  it("moves a tab dropped on another pane's tab next to it, showing the insertion indicator", async () => {
    useSplitPanes();
    mounted = mountApp();
    await flush();

    const settings = tabByTextIn(mounted.container, "Settings");
    const cred = tabByTextIn(mounted.container, "Credentials");
    stubRect(cred, 100, 80);
    const dt = makeDataTransfer();
    act(() => {
      settings.dispatchEvent(dragEvent("dragstart", dt));
    });
    expect(settings.className).toContain("nx-drag-source");

    const over = dragEvent("dragover", dt, { clientX: 110 });
    act(() => {
      cred.dispatchEvent(over);
    });
    expect(over.defaultPrevented).toBe(true);
    expect(cred.className).toContain("nx-drop-before");

    const drop = dragEvent("drop", dt, { clientX: 110 });
    act(() => {
      cred.dispatchEvent(drop);
    });
    expect(drop.defaultPrevented).toBe(true);
    expect(paneTabIds(0)).toEqual(["t2"]);
    expect(paneTabIds(1)).toEqual(["t1", "t3"]);
    expect(useUi.getState().workspaces[0].panes[1].activeTabId).toBe("t1");
    expect(useUi.getState().workspaces[0].activePaneId).toBe("p2");
  });

  it("appends a tab dropped on another pane's strip outside any tab, and lands after a right-half drop", async () => {
    useSplitPanes();
    mounted = mountApp();
    await flush();

    const audit = tabByTextIn(mounted.container, "Audit");
    const strip = tabByTextIn(mounted.container, "Credentials").closest<HTMLElement>(".nx-tabstrip-scroll")!;
    const dt = makeDataTransfer();
    act(() => {
      audit.dispatchEvent(dragEvent("dragstart", dt));
    });
    const over = dragEvent("dragover", dt);
    act(() => {
      strip.dispatchEvent(over);
    });
    expect(over.defaultPrevented).toBe(true);
    act(() => {
      strip.dispatchEvent(dragEvent("drop", dt));
    });
    expect(paneTabIds(0)).toEqual(["t1"]);
    expect(paneTabIds(1)).toEqual(["t3", "t2"]);

    // Dropping on the right half of a tab in another pane inserts after it.
    const settings = tabByTextIn(mounted.container, "Settings");
    const cred = tabByTextIn(mounted.container, "Credentials");
    stubRect(cred, 100, 80);
    const second = makeDataTransfer();
    act(() => {
      settings.dispatchEvent(dragEvent("dragstart", second));
    });
    act(() => {
      cred.dispatchEvent(dragEvent("drop", second, { clientX: 170 }));
    });
    // The source pane gave up its last tab, so it closed.
    expect(useUi.getState().workspaces[0].panes.map((pane) => pane.id)).toEqual(["p2"]);
    expect(paneTabIds(0)).toEqual(["t3", "t1", "t2"]);
  });

  it("ignores tab drags that did not start in this window", async () => {
    useSplitPanes();
    mounted = mountApp();
    await flush();

    const cred = tabByTextIn(mounted.container, "Credentials");
    stubRect(cred, 100, 80);
    const dt = makeDataTransfer();
    dt.setData(TAB_MIME, "t1");
    const over = dragEvent("dragover", dt, { clientX: 110 });
    act(() => {
      cred.dispatchEvent(over);
    });
    expect(over.defaultPrevented).toBe(false);
    const drop = dragEvent("drop", dt, { clientX: 110 });
    act(() => {
      cred.dispatchEvent(drop);
    });
    expect(drop.defaultPrevented).toBe(false);
    expect(paneTabIds(0)).toEqual(["t1", "t2"]);
    expect(paneTabIds(1)).toEqual(["t3"]);
  });

  it("allows same-pane drag reorder in split view", async () => {
    useSplitPanes();
    mounted = mountApp();
    await flush();

    const settings = tabByTextIn(mounted.container, "Settings");
    const audit = tabByTextIn(mounted.container, "Audit");
    stubRect(audit, 0, 80);
    const dt = makeDataTransfer();
    act(() => {
      settings.dispatchEvent(dragEvent("dragstart", dt));
    });
    act(() => {
      audit.dispatchEvent(dragEvent("drop", dt, { clientX: 70 }));
    });
    expect(paneTabIds(0)).toEqual(["t2", "t1"]);
    expect(paneTabIds(1)).toEqual(["t3"]);
    expect(activeTabId()).toBe("t1");
  });

  it("focuses an inactive split pane reordered by drag so its tabs are not left dimmed", async () => {
    useSplitPanes();
    useUi.setState((st) => ({ workspaces: st.workspaces.map((w) => ({ ...w, activePaneId: "p2" })) }));
    mounted = mountApp();
    await flush();

    const settings = tabByTextIn(mounted.container, "Settings");
    const audit = tabByTextIn(mounted.container, "Audit");
    expect(settings.closest(".nx-tabstrip")?.classList.contains("is-active-pane")).toBe(false);
    stubRect(audit, 0, 80);
    const dt = makeDataTransfer();
    act(() => {
      settings.dispatchEvent(dragEvent("dragstart", dt));
    });
    act(() => {
      audit.dispatchEvent(dragEvent("drop", dt, { clientX: 70 }));
    });
    expect(paneTabIds(0)).toEqual(["t2", "t1"]);
    expect(useUi.getState().workspaces[0]?.activePaneId).toBe("p1");
    expect(activeTabId()).toBe("t1");
    expect(tabByTextIn(mounted.container, "Settings").closest(".nx-tabstrip")?.classList.contains("is-active-pane")).toBe(true);
  });
});

describe("tab context menu move", () => {
  function openMenu(tab: HTMLElement): HTMLElement {
    keyDown(tab, "F10", { shiftKey: true });
    const menu = document.querySelector<HTMLElement>('[role="menu"]');
    if (!menu) throw new Error("menu not found");
    return menu;
  }

  it("disables move items at the corresponding boundary tabs", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    openMenu(tabByText(list, "Settings"));
    expect(menuButton("Move tab left").disabled).toBe(true);
    expect(menuButton("Move tab right").disabled).toBe(false);
    keyDown(document.activeElement as HTMLElement, "Escape");
    await waitForRendered(() => expect(document.querySelector('[role="menu"]')).toBeNull());

    openMenu(tabByText(list, "Credentials"));
    expect(menuButton("Move tab left").disabled).toBe(false);
    expect(menuButton("Move tab right").disabled).toBe(true);
  });

  it("preserves activeTabId after moving a tab right", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    openMenu(tabByText(list, "Settings"));
    click(menuButton("Move tab right"));
    await waitForRendered(() => expect(tabOrder()).toEqual(["t2", "t1", "t3"]));
    expect(activeTabId()).toBe("t1");
    expect(tabByText(list, "Settings").getAttribute("aria-selected")).toBe("true");
  });

  it("moves a middle tab left", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    openMenu(tabByText(list, "Credentials"));
    click(menuButton("Move tab left"));
    await waitForRendered(() => expect(tabOrder()).toEqual(["t1", "t3", "t2"]));
    expect(activeTabId()).toBe("t1");
  });
});

describe("tab keyboard move", () => {
  it("moves the active tab right with Ctrl+Shift+ArrowRight and follows focus", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const settings = tabByText(list, "Settings");
    act(() => settings.focus());

    const event = keyDown(settings, "ArrowRight", { ctrlKey: true, shiftKey: true });
    expect(event.defaultPrevented).toBe(true);
    expect(tabOrder()).toEqual(["t2", "t1", "t3"]);
    expect(activeTabId()).toBe("t1");
    expect(document.activeElement).toBe(tabByText(list, "Settings"));
  });

  it("moves the last tab left with Ctrl+Shift+ArrowLeft", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const cred = tabByText(list, "Credentials");
    act(() => cred.focus());

    keyDown(cred, "ArrowLeft", { ctrlKey: true, shiftKey: true });
    expect(tabOrder()).toEqual(["t1", "t3", "t2"]);
    expect(document.activeElement).toBe(tabByText(list, "Credentials"));
  });

  it("does not consume Ctrl+Shift+ArrowLeft at the boundary or move the tab", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const settings = tabByText(list, "Settings");
    act(() => settings.focus());

    const event = keyDown(settings, "ArrowLeft", { ctrlKey: true, shiftKey: true });
    expect(event.defaultPrevented).toBe(false);
    expect(tabOrder()).toEqual(["t1", "t2", "t3"]);
    expect(document.activeElement).toBe(settings);
  });

  it("keeps plain ArrowRight limited to activation navigation", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container);
    const settings = tabByText(list, "Settings");
    act(() => settings.focus());

    keyDown(settings, "ArrowRight");
    expect(tabOrder()).toEqual(["t1", "t2", "t3"]);
    expect(activeTabId()).toBe("t2");
  });
});
