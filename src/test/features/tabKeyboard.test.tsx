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
    status: vi.fn().mockResolvedValue({ configured: false, loggedIn: false, lastError: "", warnings: [] }),
    kindOptInGet: vi.fn().mockResolvedValue({ knownHost: false, aiProfile: false, aiPermission: false, aiGrant: false, preferences: false, stateRules: false, skills: false, memory: false, cron: false, voice: false }),
    wake: vi.fn().mockResolvedValue(undefined),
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
import { useUi } from "../../app/store";

function keyDown(target: EventTarget, key: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
  act(() => {
    target.dispatchEvent(event);
  });
  return event;
}

function tablist(container: ParentNode, label: string): HTMLElement {
  const list = container.querySelector<HTMLElement>(`[role="tablist"][aria-label="${label}"]`);
  if (!list) throw new Error(`tablist not found: ${label}`);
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

let mounted: MountedView | undefined;

function mountApp(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(App)));
}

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
            ],
          },
        ],
        activePaneId: "p1",
      },
      {
        id: "ws2",
        kind: "session",
        title: "ws-2",
        closable: true,
        sessionId: "s2",
        panes: [
          {
            id: "p2",
            activeTabId: "t3",
            tabs: [{ id: "t3", kind: "settings", title: "Settings", closable: true }],
          },
        ],
        activePaneId: "p2",
      },
    ],
    activeWorkspaceId: "ws1",
  });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("workspace switcher", () => {
  function switcherButton(): HTMLButtonElement {
    const button = mounted?.container.querySelector<HTMLButtonElement>(
      'header button[aria-haspopup="menu"]',
    );
    if (!button) throw new Error("workspace switcher not found");
    return button;
  }

  function menuItems(): HTMLButtonElement[] {
    return [...document.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitem"]')];
  }

  it("lists every workspace in a labeled menu and switches on select", async () => {
    mounted = mountApp();
    await flush();

    const switcher = switcherButton();
    expect(switcher.getAttribute("aria-label")).toContain("ws-1");
    click(switcher);

    const menu = document.querySelector<HTMLElement>('[role="menu"]');
    expect(menu).not.toBeNull();
    expect(menu?.getAttribute("aria-label")).toBe("Workspace");
    const labels = menuItems().map((i) => i.textContent ?? "");
    expect(labels.some((t) => t.includes("ws-1"))).toBe(true);
    expect(labels.some((t) => t.includes("ws-2"))).toBe(true);

    const target = menuItems().find((i) => i.textContent?.includes("ws-2"));
    click(target as HTMLButtonElement);
    await flush();
    expect(useUi.getState().activeWorkspaceId).toBe("ws2");
    expect(document.querySelector('[role="menu"]')).toBeNull();
  });

  it("closes a workspace from the switcher menu", async () => {
    mounted = mountApp();
    await flush();

    click(switcherButton());
    const close = menuItems().find((i) => i.getAttribute("aria-label") === "Close workspace ws-1");
    expect(close).toBeTruthy();
    click(close as HTMLButtonElement);
    await waitForRendered(() => expect(useUi.getState().workspaces).toHaveLength(1));
    expect(useUi.getState().activeWorkspaceId).toBe("ws2");
  });

  it("menu is keyboard navigable and Escape closes it", async () => {
    mounted = mountApp();
    await flush();

    click(switcherButton());
    const menu = document.querySelector<HTMLElement>('[role="menu"]');
    expect(menu).not.toBeNull();

    const first = menuItems()[0];
    expect(document.activeElement).toBe(first);
    keyDown(first, "ArrowDown");
    expect(document.activeElement).toBe(menuItems()[1]);

    keyDown(document.activeElement as HTMLElement, "Escape");
    await waitForRendered(() => expect(document.querySelector('[role="menu"]')).toBeNull());
  });
});

describe("a tab that grows after it opened", () => {
  it("is scrolled back into the strip, unless the user scrolled it away", async () => {
    const observers: { callback: ResizeObserverCallback; targets: Set<Element> }[] = [];
    vi.stubGlobal("ResizeObserver", class {
      private readonly entry: (typeof observers)[number];
      constructor(callback: ResizeObserverCallback) {
        this.entry = { callback, targets: new Set() };
        observers.push(this.entry);
      }
      observe(target: Element) { this.entry.targets.add(target); }
      unobserve(target: Element) { this.entry.targets.delete(target); }
      disconnect() { this.entry.targets.clear(); }
    });
    const scrollIntoView = vi.fn();
    const original = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = scrollIntoView;
    try {
      mounted = mountApp();
      await flush();
      const tab = tabByText(tablist(mounted.container, "Tabs"), "Settings");
      const strip = tab.closest<HTMLElement>(".nx-tabstrip-scroll")!;
      const place = (element: Element, left: number, right: number) => {
        element.getBoundingClientRect = () => ({ left, right, top: 0, bottom: 44, width: right - left, height: 44, x: left, y: 0, toJSON: () => ({}) });
      };
      const resized = () => act(() => {
        for (const observer of observers) if (observer.targets.has(tab)) observer.callback([], {} as ResizeObserver);
      });
      place(strip, 0, 200);
      place(tab, 40, 180);
      scrollIntoView.mockClear();
      resized();
      expect(scrollIntoView).not.toHaveBeenCalled();
      place(tab, 40, 230);
      resized();
      expect(scrollIntoView.mock.contexts).toEqual([tab]);

      // Scrolled away by hand: a title that changes later must not pull the strip back.
      place(tab, -150, 40);
      act(() => void strip.dispatchEvent(new Event("scroll")));
      scrollIntoView.mockClear();
      resized();
      expect(scrollIntoView).not.toHaveBeenCalled();
    } finally {
      Element.prototype.scrollIntoView = original;
    }
  });
});

describe("pane tab strip keyboard support", () => {
  it("switches tabs with arrows and closes with a real, labeled button", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container, "Tabs");
    const settings = tabByText(list, "Settings");
    expect(settings.getAttribute("aria-selected")).toBe("true");
    act(() => settings.focus());

    keyDown(settings, "ArrowRight");
    expect(useUi.getState().workspaces[0]?.panes[0]?.activeTabId).toBe("t2");
    expect(document.activeElement).toBe(tabByText(list, "Audit"));

    const close = list.querySelector<HTMLButtonElement>('button[aria-label="Close tab Audit"]');
    expect(close).not.toBeNull();
    click(close as HTMLButtonElement);
    await waitForRendered(() =>
      expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toHaveLength(1),
    );
    expect(useUi.getState().workspaces[0]?.panes[0]?.activeTabId).toBe("t1");
  });

  it("opens the tab context menu with Shift+F10 and closes it with Escape", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container, "Tabs");
    const settings = tabByText(list, "Settings");
    act(() => settings.focus());

    keyDown(settings, "F10", { shiftKey: true });
    const menu = document.querySelector<HTMLElement>('[role="menu"]');
    expect(menu).not.toBeNull();
    expect(menu?.getAttribute("aria-label")).toBe("Settings");
    expect(menu?.textContent).toContain("Close tab");

    keyDown(document.activeElement as HTMLElement, "Escape");
    await waitForRendered(() => expect(document.querySelector('[role="menu"]')).toBeNull());
    expect(document.activeElement).toBe(settings);
  });

  it("never swallows Enter pressed on the tab's own close button", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container, "Tabs");
    const close = list.querySelector<HTMLButtonElement>('button[aria-label="Close tab Settings"]');
    if (!close) throw new Error("close button not found");
    act(() => close.focus());

    const event = keyDown(close, "Enter");
    expect(event.defaultPrevented).toBe(false);
    expect(useUi.getState().workspaces[0]?.panes[0]?.activeTabId).toBe("t1");

    click(close);
    await waitForRendered(() => expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toHaveLength(1));
  });
});

describe("pane tab context menu bulk close", () => {
  function openMenu(tab: HTMLElement): HTMLElement | null {
    keyDown(tab, "F10", { shiftKey: true });
    return document.querySelector<HTMLElement>('[role="menu"]');
  }

  function menuButton(label: string): HTMLButtonElement {
    const item = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
      (b) => b.textContent?.includes(label),
    );
    if (!item) throw new Error(`menu item not found: ${label}`);
    return item;
  }

  it("includes batch close items and disables the side with no tabs", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container, "Tabs");
    expect(openMenu(tabByText(list, "Settings"))).not.toBeNull();
    expect(menuButton("Close tab").disabled).toBe(false);
    expect(menuButton("Close all tabs to the left").disabled).toBe(true);
    expect(menuButton("Close all tabs to the right").disabled).toBe(false);
    keyDown(document.activeElement as HTMLElement, "Escape");
    await waitForRendered(() => expect(document.querySelector('[role="menu"]')).toBeNull());

    expect(openMenu(tabByText(list, "Audit"))).not.toBeNull();
    expect(menuButton("Close all tabs to the left").disabled).toBe(false);
    expect(menuButton("Close all tabs to the right").disabled).toBe(true);
  });

  it("closes only the tabs to the left", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container, "Tabs");
    openMenu(tabByText(list, "Audit"));
    click(menuButton("Close all tabs to the left"));
    await waitForRendered(() =>
      expect(useUi.getState().workspaces[0]?.panes[0]?.tabs.map((t) => t.id)).toEqual(["t2"]),
    );
  });

  it("closes only the tabs to the right", async () => {
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container, "Tabs");
    openMenu(tabByText(list, "Settings"));
    click(menuButton("Close all tabs to the right"));
    await waitForRendered(() =>
      expect(useUi.getState().workspaces[0]?.panes[0]?.tabs.map((t) => t.id)).toEqual(["t1"]),
    );
  });
});

describe("rail and toast accessibility", () => {
  it("labels every rail button and marks the active panel", async () => {
    mounted = mountApp();
    await flush();

    const buttons = [...mounted.container.querySelectorAll<HTMLButtonElement>(".nx-rail button")];
    expect(buttons.length).toBeGreaterThan(0);
    expect(buttons.every((b) => b.getAttribute("aria-label"))).toBe(true);
    // The test workspace is a host workspace: its sidebar shows the file tree, so no panel button is active.
    const assets = buttons.find((b) => b.getAttribute("aria-label") === "Assets");
    expect(assets?.getAttribute("aria-current")).toBeNull();
    const credentials = buttons.find((b) => b.getAttribute("aria-label") === "Credentials");
    expect(credentials?.getAttribute("aria-current")).toBeNull();
    expect(buttons.find((b) => b.getAttribute("aria-label") === "File tree")).toBeUndefined();
  });

  it("renders the success toast with semantic tokens instead of raw colors", async () => {
    mounted = mountApp();
    await flush();

    act(() => {
      useUi.getState().pushToast("success", "Saved");
    });
    const toast = mounted.container.querySelector<HTMLElement>(".nx-toast");
    expect(toast).not.toBeNull();
    expect(toast?.textContent).toContain("Saved");
    expect(toast?.className).toContain("nx-alert-success");
    expect(toast?.className).not.toMatch(/#[0-9a-fA-F]{3,8}/);
  });
});

describe("pane tab strip persistence marks", () => {
  it("marks only the explicitly non-durable terminal tab", async () => {
    useUi.setState((state) => ({
      workspaces: state.workspaces.map((ws) =>
        ws.id !== "ws1"
          ? ws
          : {
              ...ws,
              panes: ws.panes.map((pane) => ({
                ...pane,
                tabs: [
                  ...pane.tabs,
                  { id: "t4", kind: "terminal", title: "持久的终端", sessionId: "s1", durable: true, closable: true },
                  { id: "t5", kind: "terminal", title: "普通的终端", sessionId: "s1", regularReason: "The persistent terminal component was not ready when opened", closable: true },
                  { id: "t6", kind: "terminal", title: "临时的终端", sessionId: "s1", durable: false, closable: true },
                  { id: "t7", kind: "terminal", title: "未知的终端", sessionId: "s1", closable: true },
                ],
              })),
            },
      ),
    }));
    mounted = mountApp();
    await flush();

    const list = tablist(mounted.container, "Tabs");
    expect(tabByText(list, "持久的终端").querySelector('[role="img"]')).toBeNull();
    expect(tabByText(list, "持久的终端").getAttribute("title")).toContain("Persistent terminal");
    expect(tabByText(list, "未知的终端").querySelector('[role="img"]')).toBeNull();
    expect(tabByText(list, "临时的终端").querySelector('[role="img"][aria-label^="Temporary terminal"]')).not.toBeNull();
    expect(tabByText(list, "普通的终端").querySelector('[role="img"]')).toBeNull();
    expect(tabByText(list, "普通的终端").getAttribute("title")).toContain("Temporary terminal: The persistent terminal component was not ready when opened");
  });
});
