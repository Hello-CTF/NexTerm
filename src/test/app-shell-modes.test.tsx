/** @vitest-environment jsdom */

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, createElement } from "react";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { flush, flushUntil, mount, type MountedView } from "./features/reactTestUtils";

const mocks = vi.hoisted(() => ({
  assetList: vi.fn(),
  sessionList: vi.fn(),
  vaultStatus: vi.fn(),
  updateCheck: vi.fn(),
  connectLocal: vi.fn(),
  closeWindow: vi.fn(),
  minimiseWindow: vi.fn(),
  toggleMaximiseWindow: vi.fn(),
}));

const device = vi.hoisted(() => ({ mobileUserAgent: false }));

vi.mock("../ipc/env", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/env")>();
  return { ...actual, TRANSPORT: "desktop", WEB: false, DESKTOP: true };
});

// The mobile shell is selected by the iPhone/iPad/Android user agent, which platform.ts reads once at load.
vi.mock("../app/platform", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../app/platform")>();
  return { ...actual, isMobile: () => device.mobileUserAgent };
});

vi.mock("../ipc/commands", () => ({
  assetApi: { list: mocks.assetList, search: vi.fn(), groupList: vi.fn(), snippetList: vi.fn() },
  sessionApi: {
    list: mocks.sessionList,
    connectLocal: mocks.connectLocal,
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
    status: vi.fn().mockResolvedValue({ configured: false }),
  },
  layoutApi: {
    get: vi.fn().mockResolvedValue({ revision: 0, updatedAt: 0, data: null }),
    put: vi.fn().mockResolvedValue({ saved: true, revision: 1, conflict: false }),
  },
  terminalApi: {},
  dbApi: {},
}));

vi.mock("../ipc/wails", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../ipc/wails")>()),
  closeWindow: mocks.closeWindow,
  minimiseWindow: mocks.minimiseWindow,
  toggleMaximiseWindow: mocks.toggleMaximiseWindow,
  listenWailsEvent: vi.fn(() => Promise.resolve(() => {})),
}));
vi.mock("../app/layout", () => ({
  layoutBootstrapped: Promise.resolve(),
  startLayoutSync: () => {},
  advanceLayoutAccount: () => {},
  finishLayoutRestore: vi.fn(),
  layoutRestoreStatus: () => ({ pending: false, preview: false, count: 0 }),
  onRemoteChange: () => {},
  reviewPendingLayoutRestore: vi.fn(),
  subscribeLayoutRestore: () => () => {},
  undoLayoutRestore: vi.fn(),
}));
vi.mock("../app/useUpdate", () => ({ getUpdateState: () => ({ check: mocks.updateCheck, syncInstallState: vi.fn().mockResolvedValue(undefined) }) }));
vi.mock("../features/settings/useWebAutoSync", () => ({
  useDesktopAutoSync: () => {},
  useWebAutoSync: () => {},
}));
vi.mock("../features/terminal/TerminalPane", () => ({
  TerminalPane: (props: { resumeTabId?: string; visible?: boolean }) =>
    createElement("div", { "data-terminal-pane": props.resumeTabId ?? "", "data-visible": String(props.visible) }),
}));
vi.mock("../features/terminal/BackgroundSessions", () => ({ BackgroundSessions: () => null }));
vi.mock("../features/terminal/TranscriptHistoryPanel", () => ({ TranscriptHistoryPanel: () => null }));
vi.mock("../features/files/FileTree", () => ({ FileTree: () => null }));
vi.mock("../features/files/MountPanel", () => ({ MountPanel: () => null }));
vi.mock("../features/files/FileEditor", () => ({ FileEditor: () => null }));
vi.mock("../features/files/LogViewer", () => ({ LogViewer: () => null }));
vi.mock("../features/forward/ForwardPanel", () => ({ ForwardPanel: () => null }));
vi.mock("../features/docker/DockerPanel", () => ({ DockerPanel: () => null }));
vi.mock("../features/db/DbPanel", () => ({ DbPanel: () => null }));
vi.mock("../features/ai/AiSidebar", () => ({ AiSidebar: () => null }));
vi.mock("../features/settings/SettingsView", () => ({ SettingsView: () => null }));
vi.mock("../features/settings/AuditView", () => ({ AuditView: () => null }));
vi.mock("../features/credentials/CredentialsPanel", () => ({ CredentialsPanel: () => null }));
vi.mock("../features/credentials/CredentialsSidebar", () => ({ CredentialsSidebar: () => null }));
vi.mock("../features/explorer/AssetTree", () => ({
  AssetTree: () => createElement("div", { "data-testid": "asset-tree" }),
  AssetEditor: () => null,
}));
vi.mock("../features/fleet/DeviceSessionBoundary", () => ({ DeviceSessionBoundary: () => null }));
// The palette stub exposes only the shell's AI opener, which its ask-AI row calls.
vi.mock("../app/JumpPalette", () => ({
  JumpPalette: (props: { onOpenAi?: () => void; onClose: () => void }) =>
    createElement("button", {
      type: "button",
      "data-palette-ask-ai": "",
      onClick: () => {
        props.onClose();
        props.onOpenAi?.();
      },
    }),
}));
vi.mock("../app/TakeoverBanner", () => ({ TakeoverBanner: () => null }));
vi.mock("../app/UpdateBanner", () => ({ UpdateBanner: () => null }));
vi.mock("../app/DekUnlockBanner", () => ({ DekUnlockBanner: () => null }));

import App from "../app/App";
import { setMacPlatform } from "../app/platform";
import { useShell } from "../app/shell";
import { openCredentialsTab, useUi } from "../app/store";
import { resetMobileHomeForTest } from "../app/shell/mobileHome";
import { overlaySidebarsFor, shellModeFor, singlePaneFor } from "../app/shell/shellMode";
import { isPhoneScreen } from "../app/device";
import { workspaceViewport } from "../features/terminal/workspaceLayout";

interface DeviceProfile {
  mobileUserAgent: boolean;
  coarsePointer: boolean;
  width: number;
  height: number;
}

const DESKTOP: DeviceProfile = { mobileUserAgent: false, coarsePointer: false, width: 1440, height: 900 };
const NARROW_WINDOW: DeviceProfile = { mobileUserAgent: false, coarsePointer: false, width: 700, height: 900 };
const PHONE: DeviceProfile = { mobileUserAgent: true, coarsePointer: true, width: 390, height: 844 };
const TABLET_LANDSCAPE: DeviceProfile = { mobileUserAgent: true, coarsePointer: true, width: 1180, height: 820 };

function stubDevice(profile: DeviceProfile): void {
  device.mobileUserAgent = profile.mobileUserAgent;
  window.matchMedia = ((query: string) => ({
    matches: profile.coarsePointer && query === "(pointer: coarse)",
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  Object.defineProperty(window, "innerWidth", { configurable: true, value: profile.width });
  Object.defineProperty(window, "innerHeight", { configurable: true, value: profile.height });
}

let mounted: MountedView | undefined;

function mountApp(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(App)));
}

function button(label: string): HTMLButtonElement | null {
  return document.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`);
}

async function openAssetsSidebar(): Promise<void> {
  act(() => button("Assets")?.click());
  await flush();
}

function doubleClickHeaderBlank(): void {
  const blank = document.querySelector<HTMLElement>(".nx-app-header .nx-spacer");
  expect(blank).not.toBeNull();
  act(() => {
    blank?.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
  });
}

const realMatchMedia = window.matchMedia;
const realInnerWidth = window.innerWidth;
const realInnerHeight = window.innerHeight;

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  setMacPlatform(false);
  resetMobileHomeForTest();
  mocks.assetList.mockResolvedValue([]);
  mocks.sessionList.mockResolvedValue([]);
  mocks.vaultStatus.mockResolvedValue({ initialized: true, unlocked: true });
  mocks.updateCheck.mockResolvedValue(undefined);
  useUi.setState({
    sessions: [],
    toasts: [],
    leftOpen: false,
    rightOpen: false,
    leftMode: "assets",
    workspaces: [],
    activeWorkspaceId: null,
    connectingAssetIds: [],
  });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  device.mobileUserAgent = false;
  window.matchMedia = realMatchMedia;
  Object.defineProperty(window, "innerWidth", { configurable: true, value: realInnerWidth });
  Object.defineProperty(window, "innerHeight", { configurable: true, value: realInnerHeight });
});

// The mobile home loads the status wall through React.lazy. Warm it so the awaited flushes only cover mocked work.
beforeAll(async () => {
  await import("../features/mobile/StatusWall");
});

describe("useShell", () => {
  function ShellProbe() {
    return createElement("output", { "data-shell": useShell() });
  }

  function shellOf(profile: DeviceProfile): string | null {
    stubDevice(profile);
    const view = mount(createElement(ShellProbe));
    const mode = view.container.querySelector("output")?.getAttribute("data-shell") ?? null;
    view.unmount();
    return mode;
  }

  it("classifies devices into desktop, compact and mobile shells", () => {
    expect(shellOf(DESKTOP)).toBe("desktop");
    expect(shellOf(NARROW_WINDOW)).toBe("compact");
    expect(shellOf({ ...DESKTOP, coarsePointer: true, width: 820, height: 400 })).toBe("compact");
    expect(shellOf(PHONE)).toBe("mobile");
    expect(shellOf(TABLET_LANDSCAPE)).toBe("mobile");
  });

  it("follows the viewport across the compact threshold", () => {
    stubDevice(DESKTOP);
    const view = mount(createElement(ShellProbe));
    const mode = () => view.container.querySelector("output")?.getAttribute("data-shell");
    expect(mode()).toBe("desktop");
    act(() => {
      stubDevice(NARROW_WINDOW);
      window.dispatchEvent(new Event("resize"));
    });
    expect(mode()).toBe("compact");
    view.unmount();
  });

  it("keeps a foldable in the mobile shell while unfolding crosses the overlay threshold", () => {
    stubDevice({ mobileUserAgent: true, coarsePointer: true, width: 460, height: 669 });
    const view = mount(createElement(ShellProbe));
    const mode = () => view.container.querySelector("output")?.getAttribute("data-shell");
    expect(mode()).toBe("mobile");
    for (const width of [700, 821, 1376, 460]) {
      act(() => {
        stubDevice({ mobileUserAgent: true, coarsePointer: true, width, height: 995 });
        window.dispatchEvent(new Event("resize"));
      });
      expect(mode()).toBe("mobile");
    }
    view.unmount();
  });
});

// A foldable resizes the viewport while sessions stay attached: the cover screen is a phone, the inner screen a
// tablet, and the docks become overlays up to 820 CSS px whatever the device.
describe("fold widths", () => {
  function layoutAt(width: number, height: number) {
    const viewport = workspaceViewport(width, true, height);
    const mode = shellModeFor(true, overlaySidebarsFor(viewport.overlaySidebars, false));
    return {
      overlay: viewport.overlaySidebars,
      singlePane: singlePaneFor(mode, viewport.compact, isPhoneScreen(width, height)),
      keys: viewport.terminalKeys,
    };
  }

  it("shows one pane with overlay docks on the cover screen and split panes on the inner screen", () => {
    expect(layoutAt(280, 653)).toEqual({ overlay: true, singlePane: true, keys: true });
    expect(layoutAt(460, 669)).toEqual({ overlay: true, singlePane: true, keys: true });
    expect(layoutAt(673, 841)).toEqual({ overlay: true, singlePane: false, keys: true });
    expect(layoutAt(700, 995)).toEqual({ overlay: true, singlePane: false, keys: true });
    expect(layoutAt(995, 700)).toEqual({ overlay: false, singlePane: false, keys: true });
  });

  it("splits at the 600px tablet line and docks beside the panes above 820px", () => {
    expect(isPhoneScreen(599, 900)).toBe(true);
    expect(isPhoneScreen(600, 900)).toBe(false);
    expect(isPhoneScreen(601, 900)).toBe(false);
    expect(layoutAt(820, 1180).overlay).toBe(true);
    expect(layoutAt(821, 1180).overlay).toBe(false);
    expect(shellModeFor(false, workspaceViewport(820, false).overlaySidebars)).toBe("compact");
    expect(shellModeFor(false, workspaceViewport(821, false).overlaySidebars)).toBe("desktop");
  });
});

describe("app shell modes", () => {
  it("desktop: docked sidebar, window controls and double-click maximise", async () => {
    stubDevice(DESKTOP);
    mounted = mountApp();
    await flush();

    expect(button("Minimize window")).not.toBeNull();
    expect(button("Close window")).not.toBeNull();
    doubleClickHeaderBlank();
    expect(mocks.toggleMaximiseWindow).toHaveBeenCalledTimes(1);

    await openAssetsSidebar();
    expect(document.querySelector('[role="navigation"][aria-label="Left sidebar"]')).not.toBeNull();
    expect(button("Collapse sidebar")).toBeNull();
    expect(document.documentElement.querySelector(".nx-app.is-compact")).toBeNull();
    expect([...document.querySelectorAll("button")].some((b) => b.textContent?.includes("Open local terminal"))).toBe(true);
  });

  it("compact: the desktop chrome stays but sidebars open as overlays", async () => {
    stubDevice(NARROW_WINDOW);
    mounted = mountApp();
    await flush();

    expect(button("Minimize window")).not.toBeNull();
    await openAssetsSidebar();
    expect(document.querySelector('[role="navigation"][aria-label="Left sidebar"]')).not.toBeNull();
    const backdrop = button("Collapse sidebar");
    expect(backdrop).not.toBeNull();
    act(() => backdrop?.click());
    expect(document.querySelector('[role="navigation"][aria-label="Left sidebar"]')).toBeNull();
  });

  it("compact: the jump palette opens the AI sidebar as the overlay drawer", async () => {
    stubDevice(NARROW_WINDOW);
    mounted = mountApp();
    await flush();
    expect(button("AI assistant")?.getAttribute("aria-pressed")).toBe("false");

    act(() => document.querySelector<HTMLButtonElement>('button[aria-label^="Jump palette"]')?.click());
    await flushUntil(() => document.querySelector("[data-palette-ask-ai]") !== null);
    act(() => document.querySelector<HTMLButtonElement>("[data-palette-ask-ai]")!.click());
    await flush();

    expect(button("AI assistant")?.getAttribute("aria-pressed")).toBe("true");
    expect(document.querySelector(".nx-right-dock:not(.is-hidden)")).not.toBeNull();
  });

  it("mobile: overlay sidebars, no window controls, no double-click maximise and no local terminal", async () => {
    stubDevice(PHONE);
    mounted = mountApp();
    await flush();

    expect(button("Minimize window")).toBeNull();
    expect(button("Maximize or restore window")).toBeNull();
    expect(button("Close window")).toBeNull();
    doubleClickHeaderBlank();
    expect(mocks.toggleMaximiseWindow).not.toHaveBeenCalled();

    expect(document.querySelector(".nx-app.is-compact")).not.toBeNull();
    await openAssetsSidebar();
    expect(document.querySelector('[role="navigation"][aria-label="Left sidebar"]')).not.toBeNull();
    expect(button("Collapse sidebar")).not.toBeNull();
    expect([...document.querySelectorAll("button")].some((b) => b.textContent?.includes("Open local terminal"))).toBe(false);
  });

  it("mobile: launches on the status wall in the workspace area; the docks stay usable and the rail overview button toggles it", async () => {
    stubDevice(PHONE);
    mounted = mountApp();
    await flush();

    const wall = () => document.querySelector("[data-status-wall]");
    const area = () => document.querySelector("[data-workspace-area]");
    const home = () => button("Terminal overview");
    expect(wall()).not.toBeNull();
    expect(area()?.classList.contains("hidden")).toBe(true);
    expect(home()?.getAttribute("aria-pressed")).toBe("true");
    // The asset drawer opens over the wall without closing it.
    await openAssetsSidebar();
    expect(wall()).not.toBeNull();
    expect(document.querySelector('[role="navigation"][aria-label="Left sidebar"]')).not.toBeNull();
    act(() => home()?.click());
    expect(wall()).toBeNull();
    expect(area()?.classList.contains("hidden")).toBe(false);
    expect(home()?.getAttribute("aria-pressed")).toBe("false");
  });

  it("mobile: a saved layout with an active terminal keeps the wall open at launch, with the terminal hidden under it", async () => {
    stubDevice(PHONE);
    useUi.setState({
      workspaces: [{
        id: "ws",
        kind: "session",
        title: "web-01",
        sessionId: "s1",
        closable: true,
        panes: [{
          id: "pane",
          tabs: [
            { id: "t1", kind: "terminal", title: "构建", sessionId: "s1", tabId: "T1", closable: true },
            { id: "t2", kind: "terminal", title: "Logs", sessionId: "s1", tabId: "T2", closable: true },
          ],
          activeTabId: "t1",
        }],
        activePaneId: "pane",
      }],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();
    await flush();

    const wall = () => document.querySelector("[data-status-wall]");
    const visible = (tabId: string) => document.querySelector(`[data-terminal-pane="${tabId}"]`)?.getAttribute("data-visible");
    expect(wall()).not.toBeNull();
    expect(visible("T1")).toBe("false");
    // A layout restored after launch brings tabs this client never showed and activates one: not the user going somewhere.
    act(() => useUi.setState((state) => ({
      workspaces: state.workspaces.map((workspace) => ({
        ...workspace,
        panes: workspace.panes.map((pane) => ({
          ...pane,
          tabs: [...pane.tabs, { id: "t3", kind: "terminal", title: "同步来的", sessionId: "s1", tabId: "T3", closable: true }],
          activeTabId: "t3",
        })),
      })),
    })));
    await flush();
    expect(wall()).not.toBeNull();
    expect(visible("T3")).toBe("false");
    // Opening a session from the wall shows it.
    act(() => document.querySelector<HTMLButtonElement>('[data-wall-card="T1"] button')?.click());
    await flush();
    expect(wall()).toBeNull();
    expect(visible("T1")).toBe("true");
  });

  it("desktop and compact windows open the status wall from the rail on demand, never at launch", async () => {
    stubDevice(NARROW_WINDOW);
    mounted = mountApp();
    await flush();
    const wall = () => document.querySelector("[data-status-wall]");
    expect(wall()).toBeNull();
    expect(button("Terminal overview")?.getAttribute("aria-pressed")).toBe("false");
    act(() => button("Terminal overview")?.click());
    expect(wall()).not.toBeNull();
    expect(button("Terminal overview")?.getAttribute("aria-pressed")).toBe("true");
    act(() => button("Terminal overview")?.click());
    expect(wall()).toBeNull();
  });

  it("desktop: choosing a docked sidebar panel from the rail leaves the status wall", async () => {
    stubDevice(DESKTOP);
    mounted = mountApp();
    await flush();
    const wall = () => document.querySelector("[data-status-wall]");
    for (const panel of ["Assets", "Credentials"]) {
      act(() => button("Terminal overview")?.click());
      expect(wall()).not.toBeNull();
      act(() => button(panel)?.click());
      await flush();
      expect(wall()).toBeNull();
      expect(button("Terminal overview")?.getAttribute("aria-pressed")).toBe("false");
    }
  });

  it("opening the credentials page leaves the status wall", async () => {
    stubDevice(NARROW_WINDOW);
    mounted = mountApp();
    await flush();
    act(() => button("Terminal overview")?.click());
    expect(document.querySelector("[data-status-wall]")).not.toBeNull();
    act(() => openCredentialsTab());
    await flush();
    expect(document.querySelector("[data-status-wall]")).toBeNull();
  });

  it("mobile on a wide tablet keeps docked sidebars and still hides the desktop window chrome", async () => {
    stubDevice(TABLET_LANDSCAPE);
    mounted = mountApp();
    await flush();

    expect(button("Minimize window")).toBeNull();
    await openAssetsSidebar();
    expect(document.querySelector('[role="navigation"][aria-label="Left sidebar"]')).not.toBeNull();
    expect(button("Collapse sidebar")).toBeNull();
  });

  it("mobile: entering a terminal tab collapses the overlay sidebar and leaving it restores the sidebar", async () => {
    stubDevice(PHONE);
    useUi.setState({
      workspaces: [{
        id: "ws",
        kind: "tools",
        title: "Tools",
        closable: true,
        panes: [{
          id: "pane",
          tabs: [
            { id: "settings", kind: "settings", title: "Settings", closable: true },
            { id: "term", kind: "terminal", title: "Terminal", closable: true },
          ],
          activeTabId: "settings",
        }],
        activePaneId: "pane",
      }],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();

    await openAssetsSidebar();
    expect(button("Collapse sidebar")).not.toBeNull();
    act(() => useUi.getState().setActiveTab("term"));
    expect(button("Collapse sidebar")).toBeNull();
    act(() => useUi.getState().setActiveTab("settings"));
    expect(button("Collapse sidebar")).not.toBeNull();
  });

  it("compact on a non-mobile device does not collapse the overlay sidebar for terminal tabs", async () => {
    stubDevice(NARROW_WINDOW);
    useUi.setState({
      workspaces: [{
        id: "ws",
        kind: "tools",
        title: "Tools",
        closable: true,
        panes: [{
          id: "pane",
          tabs: [
            { id: "settings", kind: "settings", title: "Settings", closable: true },
            { id: "term", kind: "terminal", title: "Terminal", closable: true },
          ],
          activeTabId: "settings",
        }],
        activePaneId: "pane",
      }],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();

    await openAssetsSidebar();
    act(() => useUi.getState().setActiveTab("term"));
    expect(button("Collapse sidebar")).not.toBeNull();
  });
});
