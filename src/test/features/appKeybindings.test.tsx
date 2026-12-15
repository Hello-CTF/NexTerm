/** @vitest-environment jsdom */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { flush, flushUntil, mount, type MountedView } from "./reactTestUtils";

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
vi.mock("../../app/JumpPalette", () => ({
  JumpPalette: (props: { scope?: string }) => (
    <div data-testid={props.scope === "hosts" ? "quick-connect" : "command-palette"} />
  ),
}));
vi.mock("../../app/TakeoverBanner", () => ({ TakeoverBanner: () => null }));

import App from "../../app/App";
import { useUi } from "../../app/store";
import { getKeybinding, resetAllKeybindings, setKeybinding } from "../../app/keybindings";
import { ALL_PROJECTS } from "../../app/projectFocus";
import { getAppearancePrefs, setTerminalFontSize, TERMINAL_FONT_SIZE_MAX } from "../../app/preferences";

function keyDown(target: EventTarget, key: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
  act(() => {
    target.dispatchEvent(event);
  });
  return event;
}

let mounted: MountedView | undefined;

function mountApp(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(App)));
}

function activePaneTabId(): string | null {
  return useUi.getState().workspaces[0]?.panes[0]?.activeTabId ?? null;
}

// The shell loads these panels through React.lazy or dynamic imports. A cold import transforms the module
// in real time, which no tick budget bounds under machine load, so warm them before flushUntil counts ticks.
beforeAll(async () => {
  await Promise.all([
    import("../../app/JumpPalette"),
  ]);
});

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
              { id: "t3", kind: "settings", title: "重命名过的标签", closable: true },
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
  mounted = undefined;
  resetAllKeybindings();
});

describe("Ctrl+Alt+1-9 tab navigation", () => {
  it("switches to the nth tab of the active pane", async () => {
    mounted = mountApp();
    await flush();

    const second = keyDown(window, "2", { ctrlKey: true, altKey: true });
    expect(second.defaultPrevented).toBe(true);
    expect(activePaneTabId()).toBe("t2");

    keyDown(window, "3", { ctrlKey: true, altKey: true });
    expect(activePaneTabId()).toBe("t3");

    const first = keyDown(window, "1", { ctrlKey: true, altKey: true });
    expect(first.defaultPrevented).toBe(true);
    expect(activePaneTabId()).toBe("t1");
  });

  it("keeps renamed tabs addressable by position", async () => {
    mounted = mountApp();
    await flush();
    keyDown(window, "3", { ctrlKey: true, altKey: true });
    expect(activePaneTabId()).toBe("t3");
    const titles = useUi.getState().workspaces[0]?.panes[0]?.tabs.map((t) => t.title);
    expect(titles?.[2]).toBe("重命名过的标签");
  });

  it("does not swallow digits beyond the tab count", async () => {
    mounted = mountApp();
    await flush();
    const event = keyDown(window, "9", { ctrlKey: true, altKey: true });
    expect(event.defaultPrevented).toBe(false);
    expect(activePaneTabId()).toBe("t1");
  });

  it("honours a rebound switchTab binding", async () => {
    setKeybinding("switchTab", "Alt+1-9");
    mounted = mountApp();
    await flush();
    keyDown(window, "2", { altKey: true });
    expect(activePaneTabId()).toBe("t2");
    keyDown(window, "1", { altKey: true });
    expect(activePaneTabId()).toBe("t1");
    const beyond = keyDown(window, "9", { altKey: true });
    expect(beyond.defaultPrevented).toBe(false);
    expect(activePaneTabId()).toBe("t1");
    const legacy = keyDown(window, "1", { ctrlKey: true });
    expect(legacy.defaultPrevented).toBe(false);
    expect(activePaneTabId()).toBe("t1");
  });

  it("switches tabs for shifted-digit key forms end to end", async () => {
    setKeybinding("switchTab", "Mod+Shift+1-9");
    mounted = mountApp();
    await flush();
    keyDown(window, "!", { code: "Digit1", ctrlKey: true, shiftKey: true });
    expect(activePaneTabId()).toBe("t1");
    keyDown(window, "@", { code: "Digit2", ctrlKey: true, shiftKey: true });
    expect(activePaneTabId()).toBe("t2");
    const beyond = keyDown(window, "(", { code: "Digit9", ctrlKey: true, shiftKey: true });
    expect(beyond.defaultPrevented).toBe(false);
    expect(activePaneTabId()).toBe("t2");
  });

  it("switches tabs for non-US layout digit forms with the default binding", async () => {
    mounted = mountApp();
    await flush();
    keyDown(window, "&", { code: "Digit1", ctrlKey: true, altKey: true });
    expect(activePaneTabId()).toBe("t1");
    keyDown(window, "é", { code: "Digit2", ctrlKey: true, altKey: true });
    expect(activePaneTabId()).toBe("t2");
    keyDown(window, "à", { code: "Digit9", ctrlKey: true, altKey: true });
    expect(activePaneTabId()).toBe("t2");
  });
});

describe("rebound app shortcuts", () => {
  it("opens the palette via the new binding and not the old one", async () => {
    setKeybinding("commandPalette", "Mod+Shift+O");
    mounted = mountApp();
    await flush();

    keyDown(window, "o", { ctrlKey: true, shiftKey: true });
    await flushUntil(() => (mounted?.container.querySelector('[data-testid="command-palette"]') ?? null) !== null);
    expect(mounted?.container.querySelector('[data-testid="command-palette"]')).not.toBeNull();

    mounted.unmount();
    mounted = mountApp();
    await flush();
    keyDown(window, "p", { ctrlKey: true, shiftKey: true });
    expect(mounted.container.querySelector('[data-testid="command-palette"]')).toBeNull();
    keyDown(window, "o", { ctrlKey: true, shiftKey: true });
    await flushUntil(() => (mounted?.container.querySelector('[data-testid="command-palette"]') ?? null) !== null);
    expect(mounted?.container.querySelector('[data-testid="command-palette"]')).not.toBeNull();
  });

  it("opens settings with Mod+, and focuses the AI input with Mod+Shift+A", async () => {
    mounted = mountApp();
    await flush();

    keyDown(window, ",", { ctrlKey: true });
    await flushUntil(() => useUi.getState().workspaces.some((w) => w.panes.some((p) => p.tabs.some((t) => t.kind === "settings"))));

    keyDown(window, "a", { ctrlKey: true, shiftKey: true });
    await flush();
    expect(useUi.getState().rightOpen).toBe(true);
  });

  it("closes the active tab via a rebound closeTab binding", async () => {
    setKeybinding("closeTab", "Mod+Shift+W");
    mounted = mountApp();
    await flush();

    keyDown(window, "w", { ctrlKey: true });
    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toHaveLength(3);

    keyDown(window, "w", { ctrlKey: true, shiftKey: true });
    await flush();
    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs).toHaveLength(2);
    expect(getKeybinding("closeTab")).toBe("Mod+Shift+w");
  });

  it("closes the active pane with its shortcut and keeps its tabs in the remaining pane", async () => {
    useUi.setState((state) => ({
      workspaces: state.workspaces.map((workspace) => ({
        ...workspace,
        panes: [
          workspace.panes[0],
          { id: "p2", activeTabId: "t4", tabs: [{ id: "t4", kind: "audit", title: "Audit 2", closable: true }] },
        ],
        activePaneId: "p2",
      })),
    }));
    mounted = mountApp();
    await flush();

    // jsdom runs as the web build, whose default is Ctrl+Shift+Alt+W (browsers keep Ctrl+Shift+W; Ctrl+Alt+W closes the tab).
    expect(getKeybinding("closePane")).toBe("Ctrl+Shift+Alt+w");
    const event = keyDown(window, "W", { code: "KeyW", ctrlKey: true, shiftKey: true, altKey: true });
    expect(event.defaultPrevented).toBe(true);
    const panes = useUi.getState().workspaces[0].panes;
    expect(panes.map((pane) => pane.id)).toEqual(["p1"]);
    expect(panes[0].tabs.map((tab) => tab.id)).toEqual(["t1", "t2", "t3", "t4"]);
    expect(panes[0].activeTabId).toBe("t4");

    // With a single pane there is nothing to close, so the window-level handler does not consume the
    // key; a focused terminal still never receives it while the binding is set (as with every app binding).
    expect(keyDown(window, "W", { code: "KeyW", ctrlKey: true, shiftKey: true, altKey: true }).defaultPrevented).toBe(false);
  });

  it("persists reboundings across remounts through localStorage", async () => {
    setKeybinding("toggleSidebar", "Mod+Shift+B");
    mounted = mountApp();
    await flush();
    expect(useUi.getState().leftOpen).toBe(false);
    keyDown(window, "b", { ctrlKey: true, shiftKey: true });
    await flush();
    expect(useUi.getState().leftOpen).toBe(true);

    mounted.unmount();
    useUi.setState({ leftOpen: false });
    mounted = mountApp();
    await flush();
    expect(useUi.getState().leftOpen).toBe(false);
    keyDown(window, "b", { ctrlKey: true, shiftKey: true });
    await flush();
    expect(useUi.getState().leftOpen).toBe(true);
    const plain = keyDown(window, "b", { ctrlKey: true });
    expect(plain.defaultPrevented).toBe(false);
  });

  it("leaves the shortcut inert when its binding is cleared", async () => {
    setKeybinding("toggleAiSidebar", null);
    mounted = mountApp();
    await flush();
    const event = keyDown(window, "j", { ctrlKey: true });
    expect(event.defaultPrevented).toBe(false);
    expect(useUi.getState().rightOpen).toBe(false);
  });

  it("opens quick connect via the binding shown in the palette hint", async () => {
    setKeybinding("quickConnect", "Alt+q");
    mounted = mountApp();
    await flush();

    keyDown(window, "q", { altKey: true });
    await flushUntil(() => (mounted?.container.querySelector('[data-testid="quick-connect"]') ?? null) !== null);
    expect(mounted?.container.querySelector('[data-testid="quick-connect"]')).not.toBeNull();

    mounted.unmount();
    mounted = mountApp();
    await flush();
    keyDown(window, "k", { ctrlKey: true, shiftKey: true });
    expect(mounted.container.querySelector('[data-testid="quick-connect"]')).toBeNull();
  });
});

describe("chords a terminal already consumed", () => {
  it("does not run the app action for a chord the terminal sent to its program", async () => {
    setKeybinding("nextTab", "Shift+Enter");
    mounted = mountApp();
    await flush();
    const xterm = document.body.appendChild(document.createElement("div"));
    xterm.className = "xterm";
    const textarea = xterm.appendChild(document.createElement("textarea"));
    try {
      // An alternate-screen program got Shift+Enter as bytes: the terminal prevented the default and let it bubble.
      textarea.addEventListener("keydown", (event) => event.preventDefault(), { once: true });
      keyDown(textarea, "Enter", { code: "Enter", shiftKey: true });
      expect(activePaneTabId()).toBe("t1");
      // A chord the terminal left alone still reaches the app.
      keyDown(textarea, "Enter", { code: "Enter", shiftKey: true });
      expect(activePaneTabId()).toBe("t2");
    } finally {
      xterm.remove();
    }
  });
});

describe("held app shortcuts outside the terminal", () => {
  it("keeps cycling tabs while the navigation chord auto-repeats", async () => {
    useUi.setState({ activeProject: ALL_PROJECTS });
    setKeybinding("nextTab", "Alt+n");
    mounted = mountApp();
    await flush();
    keyDown(window, "n", { code: "KeyN", altKey: true });
    expect(activePaneTabId()).toBe("t2");
    const repeat = keyDown(window, "n", { code: "KeyN", altKey: true, repeat: true });
    expect(repeat.defaultPrevented).toBe(true);
    expect(activePaneTabId()).toBe("t3");
  });

  it("runs a one-shot shortcut once per press and swallows its repeats", async () => {
    mounted = mountApp();
    await flush();
    const repeat = keyDown(window, "2", { code: "Digit2", ctrlKey: true, altKey: true, repeat: true });
    expect(repeat.defaultPrevented).toBe(true);
    expect(activePaneTabId()).toBe("t1");
    keyDown(window, "B", { code: "KeyB", ctrlKey: true, shiftKey: true, repeat: true });
    expect(useUi.getState().leftOpen).toBe(false);
  });

  // Ctrl+Shift+T restoring a tab is covered end to end in r09RestoreUx.test.tsx.
  it("leaves Ctrl+Shift+T alone once restoreClosedTab is unbound", async () => {
    setKeybinding("restoreClosedTab", null);
    mounted = mountApp();
    await flush();
    const cleared = keyDown(window, "T", { code: "KeyT", ctrlKey: true, shiftKey: true });
    expect(cleared.defaultPrevented).toBe(false);
  });

  it("steps the terminal font size within its limits and resets it", async () => {
    mounted = mountApp();
    await flush();
    setTerminalFontSize(14);
    // jsdom runs as the web build, which adds Alt so the browser keeps Ctrl+= / Ctrl+- for page zoom.
    expect(keyDown(window, "=", { code: "Equal", ctrlKey: true, altKey: true }).defaultPrevented).toBe(true);
    expect(getAppearancePrefs().terminalFontSize).toBe(15);
    keyDown(window, "-", { code: "Minus", ctrlKey: true, altKey: true });
    keyDown(window, "-", { code: "Minus", ctrlKey: true, altKey: true });
    expect(getAppearancePrefs().terminalFontSize).toBe(13);
    setTerminalFontSize(TERMINAL_FONT_SIZE_MAX);
    keyDown(window, "=", { code: "Equal", ctrlKey: true, altKey: true });
    expect(getAppearancePrefs().terminalFontSize).toBe(TERMINAL_FONT_SIZE_MAX);
    keyDown(window, "0", { code: "Digit0", ctrlKey: true, altKey: true });
    // Reset drops the override, so the builtin default applies (no server default here).
    expect(getAppearancePrefs().terminalFontSize).toBe(13);
    // The keypad plus counts as the plus key.
    keyDown(window, "+", { code: "NumpadAdd", ctrlKey: true, altKey: true });
    expect(getAppearancePrefs().terminalFontSize).toBe(14);
  });

  it("zooms the active pane with its shortcut and restores the layout on the second press", async () => {
    useUi.setState((state) => ({
      zoomedPanes: {},
      workspaces: state.workspaces.map((workspace) => ({
        ...workspace,
        panes: [
          workspace.panes[0],
          { id: "p2", activeTabId: "t4", tabs: [{ id: "t4", kind: "audit", title: "Audit 2", closable: true }] },
        ],
        activePaneId: "p2",
      })),
    }));
    mounted = mountApp();
    await flush();
    const event = keyDown(window, "Enter", { code: "Enter", ctrlKey: true, shiftKey: true });
    expect(event.defaultPrevented).toBe(true);
    expect(useUi.getState().zoomedPanes).toEqual({ ws1: "p2" });
    await flush();
    expect(document.querySelector('[data-pane-id="p1"]')?.className).toBe("hidden");
    expect(document.querySelector('[data-pane-id="p2"] [aria-pressed="true"]')).not.toBeNull();
    keyDown(window, "Enter", { code: "Enter", ctrlKey: true, shiftKey: true });
    expect(useUi.getState().zoomedPanes).toEqual({});
  });

  it("opens the shortcut cheat sheet with Mod+/ and closes it with Escape", async () => {
    mounted = mountApp();
    await flush();
    keyDown(window, "/", { code: "Slash", ctrlKey: true });
    await flush();
    const sheet = document.querySelector<HTMLElement>('[role="dialog"][aria-labelledby]');
    expect(sheet?.textContent).toContain("Keyboard shortcuts");
    keyDown(sheet!.querySelector("input")!, "Escape");
    await flush();
    expect(document.querySelector('input[aria-label="筛选快捷键"]')).toBeNull();
  });

  it("ignores AltGr chords that happen to match a binding", async () => {
    setKeybinding("toggleSidebar", "Ctrl+Alt+b");
    mounted = mountApp();
    await flush();
    const event = new KeyboardEvent("keydown", { key: "b", code: "KeyB", ctrlKey: true, altKey: true, bubbles: true, cancelable: true });
    Object.defineProperty(event, "getModifierState", { value: (key: string) => key === "AltGraph" });
    act(() => {
      window.dispatchEvent(event);
    });
    expect(useUi.getState().leftOpen).toBe(false);
  });
});
