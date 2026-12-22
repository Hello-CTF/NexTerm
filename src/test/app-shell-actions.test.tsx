/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, clickButton, flush, flushMacrotask, mount, setInputValue, waitForRendered, type MountedView } from "./features/reactTestUtils";

const mocks = vi.hoisted(() => ({
  assetList: vi.fn(),
  sessionList: vi.fn(),
  vaultStatus: vi.fn(),
  connectAsset: vi.fn(),
  connectLocal: vi.fn(),
  dbConnect: vi.fn(),
  updateCheck: vi.fn(),
  closeWindow: vi.fn(),
  minimiseWindow: vi.fn(),
  toggleMaximiseWindow: vi.fn(),
  isWindowFullscreen: vi.fn(async () => false),
  banners: { takeover: false, update: false, dek: false },
  aiSidebarProps: [] as { sessionId?: string }[],
  backgroundProps: [] as { workspaceId?: string; sessionId?: string }[],
  historyProps: [] as { workspaceId?: string; assetId?: string }[],
  aiWorkbenchProps: [] as { kind: string; assetId?: string }[],
  terminalPaneProps: [] as { storeTabId: string }[],
  renameTab: vi.fn(),
  listLive: vi.fn(async () => [] as unknown[]),
  listDurable: vi.fn(async () => [] as unknown[]),
}));

const envState = vi.hoisted(() => ({
  transport: "web" as "desktop" | "web",
}));

vi.mock("../app/store", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../app/store")>();
  return { ...actual, connectAsset: mocks.connectAsset };
});

vi.mock("../ipc/env", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/env")>();
  return {
    ...actual,
    get TRANSPORT() {
      return envState.transport;
    },
    get WEB() {
      return envState.transport === "web";
    },
    get DESKTOP() {
      return envState.transport === "desktop";
    },
  };
});

vi.mock("../ipc/commands", () => ({
  assetApi: {
    list: mocks.assetList,
    search: vi.fn(),
    groupList: vi.fn(),
    snippetList: vi.fn(),
  },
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
  },
  terminalApi: { renameTab: mocks.renameTab, listLive: mocks.listLive, listDurable: mocks.listDurable },
  dbApi: { connect: mocks.dbConnect },
}));
vi.mock("../ipc/wails", () => ({
  closeWindow: mocks.closeWindow,
  minimiseWindow: mocks.minimiseWindow,
  toggleMaximiseWindow: mocks.toggleMaximiseWindow,
  isWindowFullscreen: mocks.isWindowFullscreen,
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
vi.mock("../app/useUpdate", () => ({
  getUpdateState: () => ({ check: mocks.updateCheck, syncInstallState: vi.fn().mockResolvedValue(undefined) }),
}));
vi.mock("../features/settings/useWebAutoSync", () => ({
  useDesktopAutoSync: () => {},
  useWebAutoSync: () => {},
}));

vi.mock("../features/terminal/TerminalPane", () => ({
  TerminalPane: (props: { storeTabId: string }) => {
    mocks.terminalPaneProps.push(props);
    return null;
  },
}));
vi.mock("../features/terminal/BackgroundSessions", () => ({
  BackgroundSessions: (props: { workspaceId?: string; sessionId?: string }) => {
    mocks.backgroundProps.push(props);
    return null;
  },
}));
vi.mock("../features/terminal/TranscriptHistoryPanel", () => ({
  TranscriptHistoryPanel: (props: { workspaceId?: string; assetId?: string }) => {
    mocks.historyProps.push(props);
    return null;
  },
}));
vi.mock("../features/ai/workbench/AiWorkbenchView", () => ({
  AiWorkbenchView: (props: { assetId?: string }) => {
    mocks.aiWorkbenchProps.push({ kind: "global", assetId: props.assetId });
    return null;
  },
  HostAiHistoryPanel: (props: { assetId?: string }) => {
    mocks.aiWorkbenchProps.push({ kind: "host", assetId: props.assetId });
    return null;
  },
}));
vi.mock("../features/files/FileTree", () => ({
  FileTree: (props: { sessionId: string }) => <div data-testid="file-tree" data-session={props.sessionId} />,
}));
vi.mock("../features/files/MountPanel", () => ({ MountPanel: () => null }));
vi.mock("../features/files/FileEditor", () => ({ FileEditor: () => null }));
vi.mock("../features/files/LogViewer", () => ({ LogViewer: () => null }));
vi.mock("../features/forward/ForwardPanel", () => ({ ForwardPanel: () => null }));
vi.mock("../features/docker/DockerPanel", () => ({ DockerPanel: () => null }));
vi.mock("../features/db/DbPanel", () => ({ DbPanel: () => null }));
vi.mock("../features/ai/AiSidebar", () => ({
  AiSidebar: (props: { sessionId?: string }) => {
    mocks.aiSidebarProps.push(props);
    return null;
  },
}));
vi.mock("../features/settings/SettingsView", () => ({ SettingsView: () => null }));
vi.mock("../features/settings/AuditView", () => ({ AuditView: () => null }));
vi.mock("../features/credentials/CredentialsPanel", () => ({ CredentialsPanel: () => null }));
vi.mock("../features/credentials/CredentialsSidebar", () => ({ CredentialsSidebar: () => <div data-testid="credentials-sidebar" /> }));
vi.mock("../features/explorer/AssetTree", () => ({ AssetTree: () => <div data-testid="asset-tree" />, AssetEditor: () => null }));
vi.mock("../app/JumpPalette", () => ({
  JumpPalette: (props: { scope?: string }) => <div data-testid="quick-connect" data-scope={props.scope} />,
}));
vi.mock("../app/TakeoverBanner", () => ({
  TakeoverBanner: () =>
    mocks.banners.takeover ? <div data-testid="takeover-banner" /> : null,
}));
vi.mock("../app/UpdateBanner", () => ({
  UpdateBanner: () => (mocks.banners.update ? <div data-testid="update-banner" /> : null),
}));
vi.mock("../app/DekUnlockBanner", () => ({
  DekUnlockBanner: () => (mocks.banners.dek ? <div data-testid="dek-banner" /> : null),
}));

import App from "../app/App";
import { getKeybinding, parseBinding, resetAllKeybindings, setKeybinding } from "../app/keybindings";
import { setMacPlatform } from "../app/platform";
import { useUi, type AppTab, type Workspace } from "../app/store";
import { resetUnreadTabs, setTabUnread } from "../app/unreadStore";
import type { Asset, SessionInfo } from "../ipc/commands";
import { isMultiHostLogTabId } from "../features/logs/logTailTab";

function assetOf(extra: Partial<Asset> & { id: string; name: string }): Asset {
  return {
    groupId: null,
    kind: "ssh",
    host: "127.0.0.1",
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
    ...extra,
  };
}

function sessionOf(id: string): SessionInfo {
  return { id, assetId: null, name: id, kind: "ssh", status: "connected", tabs: [], createdAt: 1 };
}

function workspaceOf(sessionId?: string, tabs: AppTab[] = []): Workspace {
  return {
    id: "ws",
    kind: "session",
    title: "workspace",
    sessionId,
    panes: [{ id: "pane", tabs, activeTabId: tabs[0]?.id ?? null }],
    activePaneId: "pane",
    closable: true,
  };
}

let mounted: MountedView | undefined;
let client: QueryClient | undefined;

function appElement(queryClient: QueryClient) {
  return createElement(QueryClientProvider, { client: queryClient }, createElement(App));
}

function mountApp(): MountedView {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(appElement(client));
}

function setBanners(patch: Partial<typeof mocks.banners>): void {
  Object.assign(mocks.banners, patch);
  if (!mounted || !client) throw new Error("App is not mounted");
  const root = mounted.root;
  const queryClient = client;
  act(() => root.render(appElement(queryClient)));
}

function expectShellOrder(expected: string[]): void {
  const container = mounted?.container;
  if (!container) throw new Error("App is not mounted");
  const elements = [
    ...container.querySelectorAll<HTMLElement>(
      ".nx-app-header, [data-testid='takeover-banner'], [data-testid='update-banner'], [data-testid='dek-banner'], .nx-workspace-body",
    ),
  ];
  const actual = elements.map((element) => {
    if (element.classList.contains("nx-app-header")) return "header";
    if (element.classList.contains("nx-workspace-body")) return "workspace-body";
    return element.dataset.testid?.replace("-banner", "") ?? "unknown";
  });
  expect(actual).toEqual(expected);

  const column = container.querySelector(".nx-app-header")?.parentElement;
  expect(column).not.toBeNull();
  for (const element of elements) expect(element.parentElement).toBe(column);
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  localStorage.clear();
  Element.prototype.scrollIntoView = vi.fn();
  envState.transport = "web";
  setMacPlatform(false);
  Object.assign(mocks.banners, { takeover: false, update: false, dek: false });
  mocks.aiSidebarProps.length = 0;
  mocks.backgroundProps.length = 0;
  mocks.historyProps.length = 0;
  mocks.aiWorkbenchProps.length = 0;
  mocks.terminalPaneProps.length = 0;
  resetUnreadTabs();
  mocks.assetList.mockResolvedValue([]);
  mocks.sessionList.mockResolvedValue([]);
  mocks.vaultStatus.mockResolvedValue({ initialized: true, unlocked: true });
  mocks.connectAsset.mockResolvedValue({ ok: true });
  mocks.dbConnect.mockResolvedValue({ connId: "db-conn" });
  mocks.updateCheck.mockResolvedValue(undefined);
  useUi.setState({
    accountEpoch: useUi.getState().accountEpoch + 1,
    sessions: [],
    toasts: [],
    leftOpen: false,
    rightOpen: false,
    leftMode: "assets",
    leftOverride: null,
    workspaces: [],
    activeWorkspaceId: null,
    connectingAssetIds: [],
  });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  resetAllKeybindings();
});

function hostWorkspace(id: string, sessionId: string, assetId?: string): Workspace {
  const paneId = `${id}-pane`;
  return {
    id,
    kind: "session",
    title: id,
    sessionId,
    assetId,
    panes: [{ id: paneId, tabs: [], activeTabId: null }],
    activePaneId: paneId,
    closable: true,
  };
}

function nonHostWorkspace(kind: "tools" | "db"): Workspace {
  const id = `ws-${kind}`;
  const paneId = `${id}-pane`;
  return {
    id,
    kind,
    title: kind,
    connId: kind === "db" ? "db-conn" : undefined,
    panes: [{ id: paneId, tabs: [], activeTabId: null }],
    activePaneId: paneId,
    closable: true,
  };
}

function railButton(label: string): HTMLButtonElement {
  const button = mounted?.container.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`);
  if (!button) throw new Error(`Rail button not found: ${label}`);
  return button;
}

async function clickRail(label: string): Promise<void> {
  click(railButton(label));
  await flush();
}

function allTabs(): AppTab[] {
  return useUi.getState().workspaces.flatMap((workspace) =>
    workspace.panes.flatMap((pane) => pane.tabs),
  );
}


describe("App workspace actions", () => {
  const tree = (id: string) => mounted?.container.querySelector(`[data-testid="${id}"]`) ?? null;
  const active = (label: string) => railButton(label).getAttribute("aria-current") === "true";

  it("has no file tree rail button; a host workspace shows its file tree by default with no panel highlighted", async () => {
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: [hostWorkspace("ws-a", "s1")],
      activeWorkspaceId: "ws-a",
      leftOpen: true,
    });
    mounted = mountApp();
    await flush();

    expect(mounted.container.querySelector('button[aria-label="File tree"]')).toBeNull();
    expect(tree("file-tree")?.getAttribute("data-session")).toBe("s1");
    expect(tree("asset-tree")).toBeNull();
    expect(active("Assets")).toBe(false);
    expect(active("Credentials")).toBe(false);
    // The tools area keeps its saved choice meanwhile.
    expect(useUi.getState().leftMode).toBe("assets");
  });

  it("the tools area shows the asset tree and credentials per the rail, highlighting the match", async () => {
    useUi.setState({ workspaces: [nonHostWorkspace("tools")], activeWorkspaceId: "ws-tools", leftOpen: true });
    mounted = mountApp();
    await flush();
    expect(tree("asset-tree")).not.toBeNull();
    expect(active("Assets")).toBe(true);

    await clickRail("Credentials");
    expect(tree("credentials-sidebar")).not.toBeNull();
    expect(active("Credentials")).toBe(true);
    expect(active("Assets")).toBe(false);
    expect(useUi.getState().leftMode).toBe("credentials");
    expect(useUi.getState().leftOverride).toBeNull();
    expect(tree("file-tree")).toBeNull();
  });

  it("collapses the docked sidebar when the active panel is clicked outside a host workspace, and reopens it on the next click", async () => {
    useUi.setState({ workspaces: [nonHostWorkspace("tools")], activeWorkspaceId: "ws-tools", leftOpen: true });
    mounted = mountApp();
    await flush();
    expect(active("Assets")).toBe(true);

    await clickRail("Assets");
    expect(useUi.getState().leftOpen).toBe(false);
    expect(tree("asset-tree")).toBeNull();

    await clickRail("Assets");
    expect(useUi.getState().leftOpen).toBe(true);
    expect(tree("asset-tree")).not.toBeNull();

    // Another panel switches without collapsing.
    await clickRail("Credentials");
    expect(useUi.getState().leftOpen).toBe(true);
    expect(tree("credentials-sidebar")).not.toBeNull();
  });

  it("labels each rail tooltip with the button name and the click-again hint while a host workspace override is shown", async () => {
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: [hostWorkspace("ws-a", "s1")],
      activeWorkspaceId: "ws-a",
      leftOpen: true,
    });
    mounted = mountApp();
    await flush();
    expect(railButton("Assets").getAttribute("data-tip")).toBe("Assets · Hosts and databases");

    await clickRail("Assets");
    expect(railButton("Assets").getAttribute("data-tip")).toBe("Assets · Click again to return to the file tree");
    expect(railButton("Credentials").getAttribute("data-tip")).toBe("Credentials · Passwords and private keys");
  });

  describe("temporary sidebar override in a host workspace", () => {
    async function mountHost() {
      useUi.setState({
        sessions: [sessionOf("s1"), sessionOf("s2")],
        workspaces: [hostWorkspace("ws-a", "s1"), hostWorkspace("ws-b", "s2")],
        activeWorkspaceId: "ws-a",
        leftOpen: true,
      });
      mounted = mountApp();
      await flush();
    }

    it("switches to the asset tree or credentials and highlights the matching button", async () => {
      await mountHost();
      await clickRail("Assets");
      expect(tree("asset-tree")).not.toBeNull();
      expect(tree("file-tree")).toBeNull();
      expect(active("Assets")).toBe(true);
      expect(active("Credentials")).toBe(false);
      // The persisted tools-area choice is untouched.
      expect(useUi.getState().leftMode).toBe("assets");

      await clickRail("Credentials");
      expect(tree("credentials-sidebar")).not.toBeNull();
      expect(active("Credentials")).toBe(true);
      expect(active("Assets")).toBe(false);
      expect(useUi.getState().leftMode).toBe("assets");
    });

    it("reverts when the active button is clicked again", async () => {
      await mountHost();
      await clickRail("Credentials");
      await clickRail("Credentials");
      expect(tree("file-tree")).not.toBeNull();
      expect(active("Credentials")).toBe(false);
    });

    it("keeps the asset tree when the active workspace changes", async () => {
      await mountHost();
      await clickRail("Assets");
      act(() => useUi.getState().setActiveWorkspace("ws-b"));
      await flush();
      expect(tree("asset-tree")).not.toBeNull();
      expect(active("Assets")).toBe(true);
    });

    it("returns to the file tree when a host is opened (connect focus)", async () => {
      await mountHost();
      await clickRail("Assets");
      act(() => useUi.getState().bumpConnectFocusRevision());
      await flush();
      expect(tree("file-tree")).not.toBeNull();
      expect(active("Assets")).toBe(false);
      expect(useUi.getState().leftOverride).toBeNull();
    });

    it("keeps the asset tree while the user works in the main area", async () => {
      await mountHost();
      await clickRail("Assets");
      const main = mounted!.container.querySelector<HTMLElement>("#nx-main")!;
      act(() => {
        main.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
        main.dispatchEvent(new FocusEvent("focus", { bubbles: true }));
      });
      await flush();
      expect(tree("asset-tree")).not.toBeNull();
      expect(active("Assets")).toBe(true);

      await clickRail("Assets");
      expect(tree("file-tree")).not.toBeNull();
      expect(active("Assets")).toBe(false);
    });
  });

  it.each([
    { name: "no workspace", workspace: null },
    { name: "tools workspace", workspace: nonHostWorkspace("tools") },
    { name: "database workspace", workspace: nonHostWorkspace("db") },
  ])("host tools are not offered without an explicit host: $name", async ({ workspace }) => {
    mocks.sessionList.mockResolvedValue([sessionOf("s1")]);
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: workspace ? [workspace] : [],
      activeWorkspaceId: workspace?.id ?? null,
    });
    mounted = mountApp();
    await flush();

    for (const label of ["File tree", "Host details", "Containers", "Disk mount", "Port forwarding", "Logs", "Background sessions"]) {
      expect(mounted.container.querySelector(`button[aria-label="${label}"]`)).toBeNull();
    }
    // History needs no host, so it stays.
    expect(railButton("Terminal history")).toBeTruthy();
  });

  it("opens the current host's detail page from the rail", async () => {
    const ssh = { ...hostWorkspace("ws-ssh", "s1", "asset-ssh"), assetKind: "ssh" };
    const device = { ...hostWorkspace("ws-dev", "s2", "device/d-1"), assetKind: "device" };
    useUi.setState({
      sessions: [sessionOf("s1"), sessionOf("s2")],
      workspaces: [ssh, device],
      activeWorkspaceId: device.id,
    });
    mounted = mountApp();
    await flush();

    await clickRail("Host details");
    const detailHosts = () =>
      useUi.getState().workspaces.flatMap((workspace) => workspace.panes).flatMap((pane) => pane.tabs).filter((tab) => tab.kind === "host").map((tab) => tab.assetId);
    expect(detailHosts()).toEqual(["device/d-1"]);

    // Another host opens its own detail tab next to the first.
    act(() => useUi.getState().setActiveWorkspace(ssh.id));
    await flush();
    await clickRail("Host details");
    expect(detailHosts()).toEqual(["device/d-1", "asset-ssh"]);
  });

  it("opens files, mount, docker and forward in the explicit current host and logs in the tools workspace", async () => {
    const first = hostWorkspace("ws-a", "s1");
    const second = hostWorkspace("ws-b", "s2");
    useUi.setState({
      sessions: [sessionOf("s1"), sessionOf("s2")],
      workspaces: [first, second],
      activeWorkspaceId: second.id,
    });
    mounted = mountApp();
    await flush();

    for (const label of ["Disk mount", "Containers", "Port forwarding", "Logs"]) {
      await clickRail(label);
    }

    const secondTabs = useUi
      .getState()
      .workspaces.find((workspace) => workspace.id === second.id)
      ?.panes.flatMap((pane) => pane.tabs);
    expect(secondTabs).toEqual([
      expect.objectContaining({ kind: "mount", sessionId: "s2" }),
      expect.objectContaining({ kind: "docker", sessionId: "s2" }),
      expect.objectContaining({ kind: "forward", sessionId: "s2" }),
    ]);
    // The merged log is a cross-host tool: it opens in the tools workspace with the current host preselected.
    const logTab = useUi
      .getState()
      .workspaces.find((workspace) => workspace.kind === "tools")
      ?.panes.flatMap((pane) => pane.tabs)
      .find((tab) => tab.kind === "log");
    expect(isMultiHostLogTabId(logTab?.id ?? "")).toBe(true);
    expect(logTab).toEqual(expect.objectContaining({ title: "Multi-host logs", logSessionIds: ["s2"] }));
    expect(
      useUi
        .getState()
        .workspaces.find((workspace) => workspace.id === first.id)
        ?.panes.flatMap((pane) => pane.tabs),
    ).toEqual([]);
  });

  it("keeps one background tab per owning host across A/B and repeated opens", async () => {
    const first = hostWorkspace("ws-a", "s1", "asset-1");
    const second = hostWorkspace("ws-b", "s2", "asset-2");
    for (const workspace of [first, second]) {
      workspace.panes[0].tabs.push({ id: `term-${workspace.id}`, kind: "terminal", title: "terminal", sessionId: workspace.sessionId, tabId: `kernel-${workspace.id}`, retainable: true, closable: true });
    }
    useUi.setState({
      sessions: [sessionOf("s1"), sessionOf("s2")],
      workspaces: [first, second],
      activeWorkspaceId: first.id,
    });
    mounted = mountApp();
    await flush();

    await clickRail("Background sessions");
    act(() => useUi.getState().setActiveWorkspace(second.id));
    await flush();
    await clickRail("Background sessions");
    await clickRail("Background sessions");

    for (const [workspaceId, sessionId, assetId] of [
      [first.id, "s1", "asset-1"],
      [second.id, "s2", "asset-2"],
    ] as const) {
      const backgrounds = useUi
        .getState()
        .workspaces.find((workspace) => workspace.id === workspaceId)
        ?.panes.flatMap((pane) => pane.tabs)
        .filter((tab) => tab.kind === "background");
      expect(backgrounds).toHaveLength(1);
      expect(backgrounds?.[0]).toMatchObject({
        id: `background-${workspaceId}`,
        sessionId,
        assetId,
      });
    }
    expect(useUi.getState().workspaces.some((workspace) => workspace.kind === "tools")).toBe(false);
    expect(useUi.getState().activeWorkspaceId).toBe(second.id);
  });

  it.each([false])("hides background sessions for a confirmed direct terminal: %s", async (retainable) => {
    const terminal: AppTab = { id: "direct", kind: "terminal", title: "terminal", sessionId: "s1", tabId: "kernel-direct", retainable, closable: true };
    useUi.setState({ sessions: [sessionOf("s1")], workspaces: [workspaceOf("s1", [terminal])], activeWorkspaceId: "ws" });
    mounted = mountApp();
    await flush();

    expect(mounted.container.querySelector('button[aria-label="Background sessions"]')).toBeNull();
    act(() => useUi.getState().updateTab("direct", { retainable: true }));
    expect(mounted.container.querySelector('button[aria-label="Background sessions"]')).not.toBeNull();
  });

  it("keeps the background entry with a count on SSH hosts that only have direct terminals", async () => {
    const terminal: AppTab = { id: "direct", kind: "terminal", title: "terminal", sessionId: "s1", tabId: "kernel-direct", retainable: false, closable: true };
    const workspace = workspaceOf("s1", [terminal]);
    workspace.assetKind = "ssh";
    workspace.assetId = "asset-1";
    const owned = { ...sessionOf("s1"), assetId: "asset-1" };
    mocks.listDurable.mockResolvedValue([
      { id: "old-durable", dead: false },
      { id: "kernel-direct", dead: false },
      { id: "finished", dead: true },
    ]);
    mocks.sessionList.mockResolvedValue([owned]);
    useUi.setState({ sessions: [owned], workspaces: [workspace], activeWorkspaceId: "ws" });
    mounted = mountApp();
    await flush();

    const entry = () => mounted?.container.querySelector('button[aria-label="Background sessions"]');
    expect(entry()).not.toBeNull();
    await waitForRendered(() => expect(entry()?.querySelector(".nx-rail-count")?.textContent).toBe("1"));
    await clickRail("Background sessions");
    expect(allTabs().some((tab) => tab.kind === "background")).toBe(true);
  });

  it("keeps background access after the final durable tab is moved to the background", async () => {
    const terminal: AppTab = { id: "last-durable", kind: "terminal", title: "terminal", sessionId: "s1", tabId: "kernel-last", retainable: true, closable: true };
    useUi.setState({ sessions: [sessionOf("s1")], workspaces: [workspaceOf("s1", [terminal])], activeWorkspaceId: "ws" });
    mounted = mountApp();
    await flush();
    act(() => useUi.setState({ workspaces: [workspaceOf("s1", [{ ...terminal, id: "direct", tabId: "kernel-direct", retainable: false }])] }));

    expect(mounted.container.querySelector('button[aria-label="Background sessions"]')).not.toBeNull();
    await clickRail("Background sessions");
    expect(allTabs().some((tab) => tab.kind === "background")).toBe(true);
  });

  it("keeps an explicit discovery entry for SSH hosts before cold-restored capabilities arrive", async () => {
    const workspace = workspaceOf("s1", [{ id: "restored", kind: "terminal", title: "terminal", sessionId: "s1", restorePending: true, closable: true }]);
    workspace.assetKind = "ssh";
    useUi.setState({ sessions: [sessionOf("s1")], workspaces: [workspace], activeWorkspaceId: "ws" });
    mounted = mountApp();
    await flush();

    expect(mounted.container.querySelector('button[aria-label="Background sessions"]')).not.toBeNull();
  });

  it("keeps an already opened background page accessible with only direct terminals", async () => {
    const background: AppTab = { id: "background-ws", kind: "background", title: "Background sessions", sessionId: "s1", closable: true };
    useUi.setState({ sessions: [sessionOf("s1")], workspaces: [workspaceOf("s1", [background])], activeWorkspaceId: "ws" });
    mounted = mountApp();
    await flush();

    expect(mounted.container.querySelector('button[aria-label="Background sessions"]')).not.toBeNull();
    await clickRail("Background sessions");
    expect(allTabs().filter((tab) => tab.kind === "background")).toHaveLength(1);
  });

  it("ordinary history opens preserve the existing filter", async () => {
    const tools = nonHostWorkspace("tools");
    tools.panes[0] = {
      ...tools.panes[0],
      tabs: [
        {
          id: "history",
          kind: "history",
          title: "Terminal history",
          assetId: "asset-user",
          closable: true,
        },
      ],
      activeTabId: "history",
    };
    useUi.setState({ workspaces: [tools], activeWorkspaceId: tools.id });
    mounted = mountApp();
    await flush();

    await clickRail("Terminal history");

    const histories = allTabs().filter((tab) => tab.kind === "history");
    expect(histories).toHaveLength(1);
    expect(histories[0]).toMatchObject({ assetId: "asset-user" });
    expect(histories[0].sessionId).toBeUndefined();
    expect(allTabs().some((tab) => tab.kind === "hostHistory")).toBe(false);
  });

  it("opens history inside the active host workspace scoped to its host and focuses it on reopen", async () => {
    const tools = nonHostWorkspace("tools");
    const host = hostWorkspace("ws-b", "s2", "asset-2");
    useUi.setState({
      sessions: [sessionOf("s2")],
      workspaces: [tools, host],
      activeWorkspaceId: host.id,
    });
    mounted = mountApp();
    await flush();

    await clickRail("Terminal history");
    await clickRail("Terminal history");

    const hostTabs = useUi.getState().workspaces.find((w) => w.id === host.id)!.panes.flatMap((p) => p.tabs);
    const histories = hostTabs.filter((tab) => tab.kind === "hostHistory");
    expect(histories).toHaveLength(1);
    expect(histories[0]).toMatchObject({ sessionId: "s2", assetId: "asset-2" });
    expect(allTabs().filter((tab) => tab.kind === "history")).toHaveLength(0);
    expect(mocks.historyProps[mocks.historyProps.length - 1]).toMatchObject({ assetId: "asset-2" });
  });

  it("opens the AI workbench scoped to the active host workspace", async () => {
    const tools = nonHostWorkspace("tools");
    const host = hostWorkspace("ws-b", "s2", "asset-2");
    useUi.setState({ sessions: [sessionOf("s2")], workspaces: [tools, host], activeWorkspaceId: host.id });
    mounted = mountApp();
    await flush();

    await clickRail("AI workbench");
    await clickRail("AI workbench");

    const hostTabs = useUi.getState().workspaces.find((w) => w.id === host.id)!.panes.flatMap((p) => p.tabs);
    const scoped = hostTabs.filter((tab) => tab.kind === "hostAiHistory");
    expect(scoped).toHaveLength(1);
    expect(scoped[0]).toMatchObject({ sessionId: "s2", assetId: "asset-2" });
    expect(allTabs().some((tab) => tab.kind === "aiWorkbench")).toBe(false);
    await flush();
    expect(mocks.aiWorkbenchProps[mocks.aiWorkbenchProps.length - 1]).toEqual({ kind: "host", assetId: "asset-2" });
  });

  it("opens the global AI workbench in the tools workspace outside a host workspace", async () => {
    const tools = nonHostWorkspace("tools");
    useUi.setState({ workspaces: [tools], activeWorkspaceId: tools.id });
    mounted = mountApp();
    await flush();

    await clickRail("AI workbench");

    const toolsTabs = useUi.getState().workspaces.find((w) => w.kind === "tools")!.panes.flatMap((p) => p.tabs);
    expect(toolsTabs.filter((tab) => tab.kind === "aiWorkbench")).toHaveLength(1);
    expect(allTabs().some((tab) => tab.kind === "hostAiHistory")).toBe(false);
    await flush();
    expect(mocks.aiWorkbenchProps[mocks.aiWorkbenchProps.length - 1]).toEqual({ kind: "global", assetId: undefined });
  });

  it("gives terminal history, the audit log and the AI workbench distinct rail icons", async () => {
    mounted = mountApp();
    await flush();
    const icons = ["Terminal history", "Audit log", "AI workbench"].map((label) => railButton(label).querySelector("svg")?.innerHTML ?? "");
    expect(icons.every((icon) => icon !== "")).toBe(true);
    expect(new Set(icons).size).toBe(3);
  });

  it("a single database asset uses the standard connectAsset flow", async () => {
    mocks.assetList.mockResolvedValue([
      assetOf({ id: "pg", name: "postgres", kind: "postgres", port: 5432 }),
    ]);
    mounted = mountApp();
    await flush();
    await flush();

    const databaseButton = mounted.container.querySelector<HTMLButtonElement>(
      'button[aria-label="Databases"]',
    );
    expect(databaseButton?.getAttribute("data-tip")).toContain("MySQL / PostgreSQL / Redis");
    if (!databaseButton) throw new Error("Database button not found");
    click(databaseButton);
    await flush();

    expect(mocks.connectAsset).toHaveBeenCalledWith(expect.objectContaining({ id: "pg" }));
    expect(mocks.dbConnect).not.toHaveBeenCalled();
  });

  it("multiple database assets open the existing quick connect picker", async () => {
    mocks.assetList.mockResolvedValue([
      assetOf({ id: "mysql", name: "mysql", kind: "mysql", port: 3306 }),
      assetOf({ id: "pg", name: "postgres", kind: "postgres", port: 5432 }),
    ]);
    mounted = mountApp();
    await flush();
    await flush();

    const databaseButton = mounted.container.querySelector('button[aria-label="Databases"]');
    if (!databaseButton) throw new Error("Database button not found");
    click(databaseButton);
    await flush();

    expect(mounted.container.querySelector('[data-testid="quick-connect"]')).not.toBeNull();
    expect(mocks.connectAsset).not.toHaveBeenCalled();
    expect(mocks.dbConnect).not.toHaveBeenCalled();
  });
});

describe("App workspace scope", () => {
  it("closes a workspace from its row and offers a bulk close action", async () => {
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: [workspaceOf("s1"), { ...workspaceOf(), id: "ws-2", title: "second" }],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();
    const switcher = mounted.container.querySelector('button[aria-label^="Switch workspace"]');
    if (!switcher) throw new Error("Workspace switcher not found");
    click(switcher);
    await flush();
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Close all workspaces");
    expect(text).not.toContain("End all terminal processes");
    expect(text).not.toContain("New workspace");
    const rowClose = mounted.container.querySelector<HTMLButtonElement>('button[aria-label="Close workspace workspace"]');
    if (!rowClose) throw new Error("Workspace row close action not found");
    click(rowClose);
    await flush();
    expect(useUi.getState().workspaces.map((workspace) => workspace.id)).toEqual(["ws-2"]);

    const nextSwitcher = mounted.container.querySelector('button[aria-label^="Switch workspace"]');
    if (!nextSwitcher) throw new Error("Workspace switcher not found after close");
    click(nextSwitcher);
    await flush();
    const closeAll = [...mounted.container.querySelectorAll<HTMLButtonElement>(".nx-menu-item")].find(
      (button) => button.querySelector(".nx-menu-label")?.textContent === "Close all workspaces",
    );
    if (!closeAll) throw new Error("Bulk workspace close action not found");
    click(closeAll);
    await flush();
    expect(useUi.getState().workspaces).toEqual([]);
  });

  it("passes stored source ids after the source workspace closes", async () => {
    useUi.setState({
      sessions: [sessionOf("s2")],
      workspaces: [
        {
          ...workspaceOf(),
          id: "ws-tools",
          kind: "tools",
          title: "Tools",
          panes: [
            {
              id: "pane",
              tabs: [
                {
                  id: "background",
                  kind: "background",
                  title: "Background sessions",
                  sessionId: "s2",
                  assetId: "asset-2",
                  closable: true,
                },
                {
                  id: "history",
                  kind: "history",
                  title: "Terminal history",
                  sessionId: "s2",
                  assetId: "asset-2",
                  closable: true,
                },
              ],
              activeTabId: "background",
            },
          ],
        },
      ],
      activeWorkspaceId: "ws-tools",
    });
    mounted = mountApp();
    await flush();
    expect(mocks.backgroundProps[mocks.backgroundProps.length - 1]).toMatchObject({
      workspaceId: "ws-tools",
      sessionId: "s2",
    });
    expect(mocks.historyProps[mocks.historyProps.length - 1]).toMatchObject({
      workspaceId: "ws-tools",
      assetId: "asset-2",
    });
  });

  it("does not bind the AI sidebar to a session in a database workspace", async () => {
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: [
        {
          id: "ws",
          kind: "db",
          title: "db-01 · MySQL",
          connId: "c1",
          panes: [{ id: "pane", tabs: [], activeTabId: null }],
          activePaneId: "pane",
          closable: true,
        },
      ],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();
    expect(mocks.aiSidebarProps[mocks.aiSidebarProps.length - 1]?.sessionId).toBeUndefined();
  });

  it("binds the AI sidebar only to an explicit workspace session", async () => {
    mocks.sessionList.mockResolvedValue([sessionOf("s1"), sessionOf("s2")]);
    useUi.setState({
      sessions: [sessionOf("s1"), sessionOf("s2")],
      workspaces: [workspaceOf("s2")],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();
    expect(mocks.aiSidebarProps[mocks.aiSidebarProps.length - 1]?.sessionId).toBe("s2");

    mounted.unmount();
    mounted = undefined;
    mocks.sessionList.mockResolvedValue([sessionOf("s1")]);
    useUi.setState({ sessions: [sessionOf("s1")], workspaces: [], activeWorkspaceId: null });
    mounted = mountApp();
    await flush();
    expect(mocks.aiSidebarProps[mocks.aiSidebarProps.length - 1]?.sessionId).toBeUndefined();
  });

  it("does not bind the AI sidebar to the first session in a tools workspace", async () => {
    const tools = nonHostWorkspace("tools");
    mocks.sessionList.mockResolvedValue([sessionOf("s1")]);
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: [tools],
      activeWorkspaceId: tools.id,
    });
    mounted = mountApp();
    await flush();

    expect(mocks.aiSidebarProps[mocks.aiSidebarProps.length - 1]?.sessionId).toBeUndefined();
  });
});

describe("App empty states", () => {
  it("keeps the welcome actions on a first desktop launch instead of opening the local host", async () => {
    envState.transport = "desktop";
    mocks.assetList.mockResolvedValue([assetOf({ id: "local", name: "This computer", kind: "local", builtin: true })]);
    try {
      mounted = mountApp();
      await flush();
      await flush();
      expect(mocks.connectAsset).not.toHaveBeenCalled();
      expect(useUi.getState().workspaces).toEqual([]);
      const main = mounted.container.querySelector("main");
      expect(main?.querySelector("[data-testid='welcome-page']")).not.toBeNull();
      expect([...(main?.querySelectorAll("button") ?? [])].some((button) => button.textContent?.trim() === "Open local terminal")).toBe(true);
    } finally {
      envState.transport = "web";
    }
  });

  it("points the top guidance to assets when no workspace exists", async () => {
    mounted = mountApp();
    await flush();
    expect(mounted.container.querySelector("header")?.textContent).toContain(
      "No workspaces yet. Double-click an asset on the left to connect to a host.",
    );
  });

  it("keeps the palette action when onPalette is provided", async () => {
    mounted = mountApp();
    await flush();

    const main = mounted.container.querySelector("main");
    expect(
      [...(main?.querySelectorAll("button") ?? [])].some(
        (button) => button.textContent?.trim() === "Jump palette",
      ),
    ).toBe(true);
    expect(main?.textContent).toContain("databases, and AI in one workbench");
  });

  it("hides the palette action without onPalette and uses stable keys for duplicate bindings", async () => {
    setKeybinding("newTerminal", "Mod+Shift+x");
    setKeybinding("quickConnect", "Mod+Shift+x");
    const errorSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    useUi.setState({
      workspaces: [
        workspaceOf(undefined, [
          { id: "broken-files", kind: "files", title: "Files", closable: true },
        ]),
      ],
      activeWorkspaceId: "ws",
    });

    try {
      mounted = mountApp();
      await flush();

      const main = mounted.container.querySelector("main");
      expect(
        [...(main?.querySelectorAll("button") ?? [])].some(
          (button) => button.textContent?.trim() === "Jump palette",
        ),
      ).toBe(false);
      expect(main?.textContent).toContain("databases, and AI in one workbench");
      const duplicateKeyWarnings = errorSpy.mock.calls.filter((args) =>
        args.some((arg) => String(arg).includes("same key")),
      );
      expect(duplicateKeyWarnings).toEqual([]);
    } finally {
      errorSpy.mockRestore();
    }
  });
});

// Presses the default new-terminal chord of this build (Ctrl+Shift+T on the desktop, Ctrl+Alt+N on the web).
function pressCtrlT(): void {
  const parsed = parseBinding(getKeybinding("newTerminal") ?? "");
  if (!parsed) throw new Error("newTerminal is unbound");
  const key = parsed.shift ? parsed.key.toUpperCase() : parsed.key;
  act(() => {
    window.dispatchEvent(
      new KeyboardEvent("keydown", { key, code: `Key${parsed.key.toUpperCase()}`, ctrlKey: true, shiftKey: parsed.shift, altKey: parsed.alt, cancelable: true }),
    );
  });
}

describe("App new-terminal shortcut", () => {
  it("creates a terminal tab in the current workspace when its session is connected", async () => {
    mocks.sessionList.mockResolvedValue([sessionOf("s1")]);
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: [workspaceOf("s1")],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();

    pressCtrlT();
    await flush();

    const tabs = useUi.getState().workspaces[0]?.panes[0]?.tabs ?? [];
    expect(tabs.filter((t) => t.kind === "terminal" && t.sessionId === "s1")).toHaveLength(1);
    expect(mocks.connectLocal).not.toHaveBeenCalled();
  });

  it("falls back to a local terminal when no workspace exists", async () => {
    mocks.connectLocal.mockResolvedValue(sessionOf("local-1"));
    mounted = mountApp();
    await flush();

    pressCtrlT();
    await flush();

    expect(mocks.connectLocal).toHaveBeenCalledTimes(1);
    const st = useUi.getState();
    expect(st.workspaces).toHaveLength(1);
    expect(
      st.workspaces[0].panes[0].tabs.some((t) => t.kind === "terminal" && t.sessionId === "local-1"),
    ).toBe(true);
  });

  it("also falls back to a local terminal for a database workspace", async () => {
    mocks.connectLocal.mockResolvedValue(sessionOf("local-2"));
    useUi.setState({
      workspaces: [
        {
          id: "ws",
          kind: "db",
          title: "db-01 · MySQL",
          assetId: "a-db",
          connId: "c1",
          panes: [{ id: "pane", tabs: [], activeTabId: null }],
          activePaneId: "pane",
          closable: true,
        },
      ],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();

    pressCtrlT();
    await flush();

    expect(mocks.connectLocal).toHaveBeenCalledTimes(1);
  });
});

async function pressNavigationKey(
  key: string,
  code: string,
  init: KeyboardEventInit = {},
): Promise<KeyboardEvent> {
  const event = new KeyboardEvent("keydown", {
    key,
    code,
    bubbles: true,
    cancelable: true,
    ...init,
  });
  await act(async () => {
    window.dispatchEvent(event);
  });
  return event;
}

describe("App workspace navigation in browser mode", () => {
  it("cycles workspaces with the non-reserved browser bindings", async () => {
    useUi.setState({
      workspaces: [
        hostWorkspace("ws-a", "s1"),
        hostWorkspace("ws-b", "s2"),
        hostWorkspace("ws-c", "s3"),
      ],
      activeWorkspaceId: "ws-b",
    });
    mounted = mountApp();
    await flush();

    expect((await pressNavigationKey("ArrowRight", "ArrowRight", { ctrlKey: true, altKey: true })).defaultPrevented).toBe(true);
    expect(useUi.getState().activeWorkspaceId).toBe("ws-c");
    await pressNavigationKey("ArrowRight", "ArrowRight", { ctrlKey: true, altKey: true });
    expect(useUi.getState().activeWorkspaceId).toBe("ws-a");
    await pressNavigationKey("ArrowLeft", "ArrowLeft", { ctrlKey: true, altKey: true });
    expect(useUi.getState().activeWorkspaceId).toBe("ws-c");
  });

  it("cycles tabs with browser alternatives and leaves Ctrl+Tab unclaimed", async () => {
    const current = workspaceOf("s1", [
      { id: "t1", kind: "terminal", title: "Terminal 1", sessionId: "s1", closable: true },
      { id: "t2", kind: "terminal", title: "Terminal 2", sessionId: "s1", closable: true },
    ]);
    useUi.setState({ workspaces: [current], activeWorkspaceId: "ws" });
    mounted = mountApp();
    await flush();

    const reserved = await pressNavigationKey("Tab", "Tab", { ctrlKey: true });
    expect(reserved.defaultPrevented).toBe(false);
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("t1");

    expect((await pressNavigationKey("]", "BracketRight", { ctrlKey: true, altKey: true })).defaultPrevented).toBe(true);
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("t2");
    await pressNavigationKey("]", "BracketRight", { ctrlKey: true, altKey: true });
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("t1");
    await pressNavigationKey("[", "BracketLeft", { ctrlKey: true, altKey: true });
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("t2");

    const reservedPrevious = await pressNavigationKey("Tab", "Tab", { ctrlKey: true, shiftKey: true });
    expect(reservedPrevious.defaultPrevented).toBe(false);
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("t2");
  });

  it("leaves Safari's macOS bracket shortcuts unclaimed and uses the browser alternative", async () => {
    setMacPlatform(true);
    const current = workspaceOf("s1", [
      { id: "t1", kind: "terminal", title: "Terminal 1", sessionId: "s1", closable: true },
      { id: "t2", kind: "terminal", title: "Terminal 2", sessionId: "s1", closable: true },
    ]);
    useUi.setState({ workspaces: [current], activeWorkspaceId: "ws" });
    mounted = mountApp();
    await flush();

    const safariNext = await pressNavigationKey("}", "BracketRight", { metaKey: true, shiftKey: true });
    expect(safariNext.defaultPrevented).toBe(false);
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("t1");
    await pressNavigationKey("]", "BracketRight", { ctrlKey: true, altKey: true });
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("t2");
    const safariPrevious = await pressNavigationKey("{", "BracketLeft", { metaKey: true, shiftKey: true });
    expect(safariPrevious.defaultPrevented).toBe(false);
    expect(useUi.getState().workspaces[0].panes[0].activeTabId).toBe("t2");
  });

  it("moves pane focus by geometry across every rendered pane and stops at the edge", async () => {
    const current = workspaceOf("s1", [
      { id: "t1", kind: "terminal", title: "Terminal 1", sessionId: "s1", closable: true },
    ]);
    current.panes.push(
      {
        id: "lower",
        tabs: [{ id: "t2", kind: "terminal", title: "Terminal 2", sessionId: "s1", closable: true }],
        activeTabId: "t2",
      },
      { id: "third", tabs: [], activeTabId: null },
    );
    useUi.setState({ workspaces: [current], activeWorkspaceId: "ws" });
    mounted = mountApp();
    await flush();

    expect((await pressNavigationKey("ArrowDown", "ArrowDown", { ctrlKey: true, altKey: true })).defaultPrevented).toBe(true);
    expect(useUi.getState().workspaces[0].activePaneId).toBe("lower");
    await pressNavigationKey("ArrowDown", "ArrowDown", { ctrlKey: true, altKey: true });
    expect(useUi.getState().workspaces[0].activePaneId).toBe("third");
    expect((await pressNavigationKey("ArrowDown", "ArrowDown", { ctrlKey: true, altKey: true })).defaultPrevented).toBe(false);
    expect(useUi.getState().workspaces[0].activePaneId).toBe("third");
    await pressNavigationKey("ArrowUp", "ArrowUp", { ctrlKey: true, altKey: true });
    expect(useUi.getState().workspaces[0].activePaneId).toBe("lower");
  });
});

describe("App tab markers", () => {
  function renderCount(tabId: string): number {
    return mocks.terminalPaneProps.filter((props) => props.storeTabId === tabId).length;
  }

  it("renders unread and close-failure markers on the tab and in its tooltip", async () => {
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: [
        workspaceOf("s1", [
          {
            id: "t1",
            kind: "terminal",
            title: "Terminal 1",
            sessionId: "s1",
            tabId: "T1",
            closable: true,
            closeError: "资源不存在：tab not found",
          },
        ]),
      ],
      activeWorkspaceId: "ws",
    });
    setTabUnread("t1", true);
    mounted = mountApp();
    await flush();

    const tabEl = mounted.container.querySelector('[data-tab-id="t1"]');
    expect(tabEl?.getAttribute("title")).toContain("New output");
    expect(tabEl?.getAttribute("title")).toContain("Last close failed: 资源不存在：tab not found");
    expect(tabEl?.querySelector('[role="img"][aria-label="New output"]')).not.toBeNull();
    expect(tabEl?.querySelector('[role="img"][aria-label="Close failed: 资源不存在：tab not found"]')).not.toBeNull();
  });

  it("updates unread markers without rerendering terminal panes", async () => {
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: [
        workspaceOf("s1", [
          { id: "t1", kind: "terminal", title: "Terminal 1", sessionId: "s1", tabId: "T1", closable: true },
          { id: "t2", kind: "terminal", title: "Terminal 2", sessionId: "s1", tabId: "T2", closable: true },
        ]),
      ],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();
    const before = mocks.terminalPaneProps.length;

    act(() => setTabUnread("t2", true));
    await flush();

    const tabEl = mounted.container.querySelector('[data-tab-id="t2"]');
    expect(tabEl?.getAttribute("title")).toContain("New output");
    expect(tabEl?.querySelector('[aria-label="New output"]')).not.toBeNull();
    expect(mocks.terminalPaneProps.length).toBe(before);
    expect(renderCount("t1")).toBeGreaterThan(0);
    expect(renderCount("t2")).toBeGreaterThan(0);

    act(() => setTabUnread("t2", false));
    await flush();
    expect(mocks.terminalPaneProps.length).toBe(before);
  });

  it("rerenders only the updated terminal pane when a title changes", async () => {
    useUi.setState({
      sessions: [sessionOf("s1")],
      workspaces: [
        workspaceOf("s1", [
          { id: "t1", kind: "terminal", title: "Terminal 1", sessionId: "s1", tabId: "T1", closable: true },
          { id: "t2", kind: "terminal", title: "Terminal 2", sessionId: "s1", tabId: "T2", closable: true },
        ]),
      ],
      activeWorkspaceId: "ws",
    });
    mounted = mountApp();
    await flush();
    const beforeTarget = renderCount("t2");
    const beforeOther = renderCount("t1");

    act(() => useUi.getState().updateTab("t2", { title: "Renamed" }));
    await flush();

    expect(renderCount("t2")).toBe(beforeTarget + 1);
    expect(renderCount("t1")).toBe(beforeOther);
  });
});

async function submitRenameDraft(draft: string): Promise<void> {
  useUi.setState({
    sessions: [sessionOf("s1")],
    workspaces: [
      workspaceOf("s1", [
        {
          id: "t1",
          kind: "terminal",
          title: "original",
          sessionId: "s1",
          tabId: "T1",
          closable: true,
        },
      ]),
    ],
    activeWorkspaceId: "ws",
  });
  mounted = mountApp();
  await flush();
  const tab = mounted.container.querySelector('[data-tab-id="t1"]');
  if (!tab) throw new Error("terminal tab not found");
  act(() => {
    tab.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 12, clientY: 12 }));
  });
  await flush();
  clickButton(mounted.container, "Rename");
  await flush();
  const input = mounted.container.querySelector<HTMLInputElement>(".nx-modal input");
  if (!input) throw new Error("rename input not found");
  setInputValue(input, draft);
  clickButton(mounted.container, "OK");
  await flush();
}

describe("App terminal rename", () => {
  it("keeps the decision time the backend recorded (a clamped clock)", async () => {
    mocks.renameTab.mockResolvedValue({ title: "deploy", titleCustom: true, titleChangedAt: 42 });
    await submitRenameDraft("deploy");
    const tabs = useUi.getState().workspaces[0]?.panes[0]?.tabs ?? [];
    expect(tabs[0]?.customTitleAt).toBe(42);
  });

  it("uses the remotely confirmed canonical title", async () => {
    mocks.renameTab.mockResolvedValue({ title: "remote-canonical" });
    await submitRenameDraft("draft-title");
    expect(mocks.renameTab).toHaveBeenCalledWith("T1", "draft-title", expect.any(Number));
    const tabs = useUi.getState().workspaces[0]?.panes[0]?.tabs ?? [];
    expect(tabs[0]?.title).toBe("remote-canonical");
    expect(tabs[0]?.renamedByUser).toBe(true);
    expect(tabs[0]?.customTitleAt).toBe(mocks.renameTab.mock.calls[0]?.[2]);
  });

  it("keeps the edit draft and shows the conflict instead of swallowing it", async () => {
    mocks.renameTab.mockRejectedValue({
      code: "metadata_conflict",
      message: "metadata changed",
      detail: { title: "remote-current", metadataRevision: 4 },
    });
    await submitRenameDraft("draft-title");
    await flush();
    const modal = mounted?.container.querySelector(".nx-modal");
    expect(modal?.textContent).toContain("The name was changed by another operation");
    const input = modal?.querySelector<HTMLInputElement>("input");
    expect(input?.value).toBe("draft-title");
    const tabs = useUi.getState().workspaces[0]?.panes[0]?.tabs ?? [];
    expect(tabs[0]?.title).toBe("original");
  });
});

describe("App shell notification layout", () => {
  it("keeps the header first and preserves notification order as each one disappears", async () => {
    const resize = async (width: number, height: number): Promise<void> => {
      Object.defineProperty(window, "innerWidth", {
        value: width,
        configurable: true,
        writable: true,
      });
      Object.defineProperty(window, "innerHeight", {
        value: height,
        configurable: true,
        writable: true,
      });
      await act(async () => {
        window.dispatchEvent(new Event("resize"));
        await flushMacrotask();
      });
    };

    Object.assign(mocks.banners, { takeover: true, update: true, dek: true });
    mounted = mountApp();
    await flush();

    expectShellOrder(["header", "takeover", "update", "dek", "workspace-body"]);
    await resize(960, 600);
    expectShellOrder(["header", "takeover", "update", "dek", "workspace-body"]);

    setBanners({ takeover: false });
    expectShellOrder(["header", "update", "dek", "workspace-body"]);
    await resize(1280, 720);
    expectShellOrder(["header", "update", "dek", "workspace-body"]);

    setBanners({ update: false });
    expectShellOrder(["header", "dek", "workspace-body"]);
    await resize(800, 500);
    expectShellOrder(["header", "dek", "workspace-body"]);

    setBanners({ dek: false });
    expectShellOrder(["header", "workspace-body"]);
    await resize(1024, 768);
    expectShellOrder(["header", "workspace-body"]);
  });

  it("places traffic-light window controls to the left of the NexTerm title on macOS", async () => {
    envState.transport = "desktop";
    setMacPlatform(true);
    try {
      mounted = mountApp();
      await flush();

      const header = mounted.container.querySelector<HTMLElement>(".nx-app-header");
      const controls = header?.querySelector<HTMLElement>(".nx-mac-controls");
      const title = header?.querySelector<HTMLElement>(".nx-app-name");
      expect(controls).not.toBeNull();
      expect(title).not.toBeNull();
      // Traffic lights sit immediately before the NexTerm title in the header, and are not repeated on the right.
      expect(controls?.nextElementSibling).toBe(title);
      expect(header?.querySelector(".nx-window-controls")).toBeNull();
      for (const [label, action] of [
        ["Close window", mocks.closeWindow],
        ["Minimize window", mocks.minimiseWindow],
        ["Maximize or restore window", mocks.toggleMaximiseWindow],
      ] as const) {
        const button = controls?.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`);
        if (!button) throw new Error(`Window control not found: ${label}`);
        expect(button.style.getPropertyValue("--wails-draggable")).toBe("no-drag");
        click(button);
        expect(action).toHaveBeenCalledTimes(1);
      }

      // Grey while the window is inactive, like the native buttons.
      await act(async () => window.dispatchEvent(new Event("blur")));
      expect(header?.querySelector(".nx-mac-controls")?.getAttribute("data-inactive")).toBe("true");
      await act(async () => window.dispatchEvent(new Event("focus")));
      expect(header?.querySelector(".nx-mac-controls")?.hasAttribute("data-inactive")).toBe(false);
      // Gone in fullscreen, where macOS shows no window buttons. A burst of resize events reads the state once it settles.
      mocks.isWindowFullscreen.mockClear();
      mocks.isWindowFullscreen.mockResolvedValue(true);
      for (let i = 0; i < 5; i += 1) await act(async () => window.dispatchEvent(new Event("resize")));
      await waitForRendered(() => expect(header?.querySelector(".nx-mac-controls")).toBeNull());
      expect(mocks.isWindowFullscreen).toHaveBeenCalledTimes(1);
      mocks.isWindowFullscreen.mockResolvedValue(false);
      await act(async () => window.dispatchEvent(new Event("resize")));
      await waitForRendered(() => expect(header?.querySelector(".nx-mac-controls")).not.toBeNull());
    } finally {
      setMacPlatform(false);
    }
  });

  it("keeps desktop window controls interactive and outside notification hit regions", async () => {
    envState.transport = "desktop";
    Object.assign(mocks.banners, { takeover: true, update: true, dek: true });
    mounted = mountApp();
    await flush();

    const header = mounted.container.querySelector<HTMLElement>(".nx-app-header");
    const workspaceBody = mounted.container.querySelector<HTMLElement>(".nx-workspace-body");
    expect(header).not.toBeNull();
    expect(workspaceBody).not.toBeNull();
    expect(header?.style.getPropertyValue("--wails-draggable")).toBe("drag");

    const controls = [
      ["Minimize window", mocks.minimiseWindow],
      ["Maximize or restore window", mocks.toggleMaximiseWindow],
      ["Close window", mocks.closeWindow],
    ] as const;
    for (const [label, action] of controls) {
      const button = header?.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`);
      expect(button).not.toBeNull();
      expect(button?.disabled).toBe(false);
      expect(button?.style.getPropertyValue("--wails-draggable")).toBe("no-drag");
      if (!button) throw new Error(`Window control not found: ${label}`);
      click(button);
      expect(action).toHaveBeenCalledTimes(1);
    }

    mocks.toggleMaximiseWindow.mockClear();
    const dragRegion = header?.querySelector<HTMLElement>(
      '.nx-spacer[data-wails-drag-region]',
    );
    expect(dragRegion).not.toBeNull();
    if (!dragRegion) throw new Error("Header drag region not found");
    act(() => {
      dragRegion.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    });
    expect(mocks.toggleMaximiseWindow).toHaveBeenCalledTimes(1);

    for (const testId of ["takeover-banner", "update-banner", "dek-banner"]) {
      const banner = mounted.container.querySelector<HTMLElement>(`[data-testid="${testId}"]`);
      if (!banner) throw new Error(`Banner not found: ${testId}`);
      act(() => {
        banner.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
      });
    }
    expect(mocks.toggleMaximiseWindow).toHaveBeenCalledTimes(1);
  });
});
