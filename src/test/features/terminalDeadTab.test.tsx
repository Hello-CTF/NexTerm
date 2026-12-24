/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Fragment, act, createElement, type ComponentProps } from "react";
import { clickButton, flush, mount, waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  connect: vi.fn(),
  connectDevice: vi.fn(),
  reconnect: vi.fn(),
  disconnect: vi.fn(),
  knownHostAccept: vi.fn(),
  ask: vi.fn(),
  listLive: vi.fn(),
  listSessions: vi.fn(),
  closeTab: vi.fn(),
  write: vi.fn(),
  helperOperation: vi.fn(),
  helperUpdate: vi.fn(),
  helperEndUnreachable: vi.fn(),
  helperOffline: vi.fn(),
  promptText: vi.fn(),
  listDurable: vi.fn(),
  assetGet: vi.fn(),
}));

vi.mock("../../app/platform", () => ({
  isMac: () => false,
  isWindows: () => false,
  localSessionIsWindows: () => false,
  localSessionIsMac: () => false,
  modHint: () => "Ctrl",
  setMacPlatform: () => {},
  wailsDragRegionStyle: {},
  wailsNoDragRegionStyle: {},
  isWailsDragRegionTarget: () => false,
}));

vi.mock("../../ipc/commands", () => ({
  assetApi: { knownHostAccept: mocks.knownHostAccept, get: mocks.assetGet },
  dbApi: {},
  vaultApi: {},
  sessionApi: {
    connect: mocks.connect,
    connectDevice: mocks.connectDevice,
    reconnect: mocks.reconnect,
    disconnect: mocks.disconnect,
    list: mocks.listSessions,
    probeHostKey: vi.fn().mockResolvedValue({ state: "known" }),
  },
  terminalApi: {
    listLive: mocks.listLive,
    listDurable: mocks.listDurable,
    write: mocks.write,
    closeTab: mocks.closeTab,
    helperOperation: mocks.helperOperation,
    helperUpdate: mocks.helperUpdate,
    helperEndUnreachable: mocks.helperEndUnreachable,
    helperOffline: mocks.helperOffline,
    detach: vi.fn().mockResolvedValue(undefined),
    setVisible: vi.fn().mockResolvedValue(undefined),
  },
}));

vi.mock("../../ipc/events", () => ({
  listenEvent: vi.fn().mockResolvedValue(() => {}),
  EVENTS: { terminalControl: "terminal-control" },
  EventVersionGate: class {
    accept() {
      return true;
    }
  },
}));

vi.mock("../../ipc/env", () => ({ clientId: () => "me", WEB: false }));

vi.mock("../../ui/dialogs", () => ({
  describeTarget: () => "",
  finishSave: vi.fn(),
  pickSavePath: vi.fn(),
  promptText: mocks.promptText,
  ask: mocks.ask,
}));

vi.mock("../../features/terminal/CommandBlockPanel", () => ({ CommandBlockPanel: () => null }));
vi.mock("../../features/terminal/TerminalKeysBar", () => ({ TerminalKeysBar: () => null }));

const harness = vi.hoisted(() => ({
  props: null as Record<string, unknown> | null,
}));

vi.mock("../../features/terminal/XtermView", async () => {
  const { useEffect, useRef } = await import("react");
  return {
    XtermView: (props: Record<string, unknown>) => {
      harness.props = props;
      const onHandleRef = useRef(props.onHandle);
      onHandleRef.current = props.onHandle;
      useEffect(() => {
        (onHandleRef.current as ((handle: unknown) => void) | undefined)?.({
          copyBlock: () => "",
          scrollToBlock: () => {},
          navigateBlock: () => null,
          clearBlocks: () => {},
          clear: () => {},
          getSelection: () => "",
          focus: () => {},
          fit: () => {},
          dimensions: () => ({ cols: 80, rows: 24 }),
        });
      }, []);
      return <div data-testid="xterm-mock" />;
    },
  };
});

import { TerminalPane } from "../../features/terminal/TerminalPane";
import { HelperPanelHost } from "../../features/terminal/HelperPanelHost";
import { useHelperPanel } from "../../features/terminal/helperPanel";
import { ATTACH_CONFIRM_DELAY_MS, ATTACH_RETRY_DELAYS_MS } from "../../features/terminal/attachRecovery";
import { createHelperOperationState } from "../../features/terminal/helperOperationState";
import { assetConnectionProblemKey, useUi, type AppTab } from "../../app/store";

let mounted: MountedView | undefined;

function seedTab(
  patch: Partial<AppTab> = {},
  host: { assetId: string; assetKind: string; title?: string } = { assetId: "asset-1", assetKind: "ssh" },
) {
  const tab: AppTab = {
    id: "t1",
    kind: "terminal",
    title: host.title ?? "web-01",
    sessionId: "s1",
    tabId: "kernel-1",
    closable: true,
    ...patch,
  };
  useUi.setState({
    workspaces: [
      {
        id: "ws1",
        kind: "session",
        title: host.title ?? "web-01",
        sessionId: "s1",
        assetId: host.assetId,
        assetKind: host.assetKind,
        panes: [{ id: "p1", tabs: [tab], activeTabId: tab.id }],
        activePaneId: "p1",
        closable: true,
      },
    ],
    activeWorkspaceId: "ws1",
    sessions: [
      {
        id: "s1",
        assetId: host.assetId,
        name: host.title ?? "web-01",
        kind: host.assetKind,
        status: "disconnected",
        tabs: [],
        createdAt: 0,
      },
    ],
    toasts: [],
    helperProgress: {},
    helperOperations: createHelperOperationState(),
    helperOperationTabs: {},
    helperOperationIntents: {},
    helperRetries: {},
  });
  return tab;
}

function storeTab(): AppTab | undefined {
  return useUi
    .getState()
    .workspaces[0]?.panes[0]?.tabs.find((candidate) => candidate.id === "t1");
}

// The component status window is the app's shared one, rendered beside the pane as the app shell does.
function paneTree(props: ComponentProps<typeof TerminalPane>) {
  return createElement(Fragment, null, createElement(TerminalPane, props), createElement(HelperPanelHost));
}

function mountPane(containerId?: string): MountedView {
  return mount(
    paneTree({
      sessionId: "s1",
      title: "web-01",
      storeTabId: "t1",
      resumeTabId: "kernel-1",
      containerId,
    }),
  );
}

function failAttach(code: string): void {
  act(() => {
    (harness.props?.onAttachFailed as ((failed: string) => void) | undefined)?.(code);
  });
}

function succeedAttach(id = "kernel-1"): void {
  act(() => {
    (harness.props?.onAttach as ((attached: string) => void) | undefined)?.(id);
  });
}

// The pane's restore panel: retrying, exhausted or ended (data-phase), absent while the host is not connected.
function recoveryPanel(): HTMLElement | null {
  return mounted?.container.querySelector<HTMLElement>('[data-testid="terminal-recovery"]') ?? null;
}

function overlay(): HTMLElement | null {
  const panel = recoveryPanel();
  return panel && panel.dataset.phase !== "retrying" ? panel : null;
}

function hostWait(): string | null {
  return mounted?.container.querySelector('[data-testid="terminal-host-wait"]')?.textContent ?? null;
}

function setSessionStatus(status: "connected" | "connecting" | "reconnecting" | "disconnected" | "failed"): void {
  act(() => {
    useUi.setState((state) => ({ sessions: state.sessions.map((session) => ({ ...session, status })) }));
  });
}

// Fails every automatic restore attempt until the pane gives up.
async function exhaustRestore(code = "disconnected", failedAlready = 0): Promise<void> {
  for (const delay of ATTACH_RETRY_DELAYS_MS.slice(failedAlready)) {
    failAttach(code);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(delay);
    });
  }
  failAttach(code);
  await flush();
}

async function openTerminalMenu(): Promise<void> {
  const body = mounted?.container.querySelector<HTMLElement>(".nx-terminal-body .relative");
  if (!body) throw new Error("terminal body not found");
  act(() => {
    body.dispatchEvent(
      new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 }),
    );
  });
  await flush();
}

async function openToolbarOverflow(): Promise<void> {
  const button = mounted?.container.querySelector<HTMLElement>('button[aria-label="More terminal actions"]');
  if (!button) throw new Error("toolbar overflow button not found");
  await act(async () => {
    button.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  });
}

async function clickMenuItem(label: string): Promise<void> {
  const item = [...document.querySelectorAll<HTMLElement>(".nx-menu .nx-menu-item")].find(
    (candidate) => candidate.textContent?.includes(label),
  );
  if (!item) throw new Error(`menu item ${label} not found`);
  await act(async () => {
    item.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  });
}

function menuLabels(): string[] {
  return [...document.querySelectorAll<HTMLElement>(".nx-menu .nx-menu-item")].map(
    (candidate) => candidate.textContent ?? "",
  );
}

function toastTexts(): string {
  return useUi
    .getState()
    .toasts.map((t) => t.text)
    .join("\n");
}

const CHANGED_HOST_KEY = {
  code: "host_key_pending",
  message: "SSH host key for 127.0.0.1:22 changed",
  detail: {
    host: "127.0.0.1",
    port: 22,
    keyType: "ssh-ed25519",
    fingerprint: "SHA256:new",
    key: "ZmFrZS1kZWFkLXRhYi1rZXk=",
    changed: true,
    known: [{ keyType: "ssh-ed25519", fingerprint: "SHA256:old" }],
  },
};

describe("terminal dead-tab overlay", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    document.body.replaceChildren();
    useHelperPanel.setState({ openSessionId: null, entries: {} });
    harness.props = null;
    mocks.listLive.mockResolvedValue([]);
    mocks.listSessions.mockImplementation(async () => useUi.getState().sessions);
    mocks.write.mockResolvedValue(undefined);
    mocks.closeTab.mockResolvedValue(undefined);
    mocks.connect.mockResolvedValue({
      id: "s2",
      assetId: "asset-1",
      name: "web-01",
      kind: "ssh",
      status: "connected",
      tabs: [],
      createdAt: 1,
    });
    mocks.connectDevice.mockResolvedValue({
      id: "s-dev",
      assetId: "device/d-1",
      name: "build-box",
      kind: "device",
      status: "connected",
      tabs: [],
      createdAt: 1,
    });
    mocks.knownHostAccept.mockResolvedValue(undefined);
    mocks.ask.mockResolvedValue(false);
    mocks.listDurable.mockResolvedValue([{ id: "kernel-1", dead: false, cols: 80, rows: 24 }]);
    mocks.assetGet.mockResolvedValue({ id: "asset-1", name: "web-01" });
  });

  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
    vi.useRealTimers();
  });

  // The host is not connected: the pane only waits (the workspace bar reconnects), and a failed attach in that state
  // says nothing about the terminal.
  it("does not attach a restored terminal before session_list confirms the host session", async () => {
    seedTab({ durable: true });
    act(() => useUi.setState({ sessions: [], sessionResyncCompleted: false }));
    mounted = mountPane();
    await flush();
    expect(harness.props?.sessionConnected).toBe(false);
    expect(hostWait()).toContain("Waiting for the host to connect");

    act(() =>
      useUi.setState({
        sessions: [{ id: "s1", assetId: "asset-1", name: "web-01", kind: "ssh", status: "connected", tabs: [], createdAt: 0 }],
        sessionResyncCompleted: true,
      }),
    );
    expect(harness.props?.sessionConnected).toBe(true);
    expect(harness.props?.resumeTabId).toBe("kernel-1");
  });

  it("waits for a disconnected host without a terminal reconnect or a dead mark", async () => {
    seedTab({ durable: true });
    mounted = mountPane();
    await flush();
    expect(harness.props?.sessionConnected).toBe(false);

    failAttach("not_found");
    await flush();

    expect(recoveryPanel()).toBeNull();
    expect(hostWait()).toContain("Disconnected from the host. The persistent terminal keeps running there");
    expect([...mounted.container.querySelectorAll("button")].some((button) => button.textContent?.includes("Reconnect"))).toBe(false);
    expect(storeTab()?.dead).not.toBe(true);
    expect(storeTab()?.tabId).toBe("kernel-1");
    expect(mocks.connect).not.toHaveBeenCalled();

    setSessionStatus("reconnecting");
    expect(hostWait()).toContain("Reconnecting to the host; this terminal resumes once it is back");
    setSessionStatus("connected");
    expect(hostWait()).toBeNull();
    expect(harness.props?.sessionConnected).toBe(true);
    expect(harness.props?.resumeTabId).toBe("kernel-1");
  });

  it.each([
    { kind: "ssh", expected: ["kernel-1", "detach", "s1"] },
    { kind: "device", expected: ["kernel-1", "detach", "s1"] },
    { kind: "local", expected: ["kernel-1", "detach"] },
  ])("detaches a $kind terminal closed while it is being restored", async ({ kind, expected }) => {
    seedTab({}, { assetId: kind === "device" ? "device/d-1" : "asset-1", assetKind: kind });
    setSessionStatus("connected");
    mounted = mountPane();
    await flush();
    failAttach("disconnected");
    await waitFor(() => expect(recoveryPanel()?.dataset.phase).toBe("retrying"));

    clickButton(mounted.container, "Close tab (move to background)");

    await waitFor(() => expect(mocks.closeTab).toHaveBeenCalledWith(...expected));
    expect(mocks.closeTab).not.toHaveBeenCalledWith("kernel-1", "kill", expect.anything());
    expect(storeTab()).toBeUndefined();
  });

  it("opens a genuinely new ordinary shell only after the restore gave up and the user chose it", async () => {
    vi.useFakeTimers();
    seedTab();
    setSessionStatus("connected");
    mounted = mountPane();
    await flush();
    failAttach("disconnected");
    await flush();
    expect(useUi.getState().toasts.some((toast) => toast.text.includes("Failed to restore the original persistent terminal"))).toBe(false);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ATTACH_RETRY_DELAYS_MS[0]);
    });

    await exhaustRestore("disconnected", 1);
    expect(overlay()?.dataset.phase).toBe("exhausted");
    expect(overlay()?.textContent).toContain("This terminal cannot be restored right now");

    expect(mounted.container.querySelector('[role="dialog"]')).toBeNull();
    await flush();
    const notice = useUi.getState().toasts.find((toast) => toast.text.includes("Failed to restore the original persistent terminal"));
    expect(notice?.action?.label).toBe("View options");
    act(() => notice?.action?.onSelect());
    clickButton(mounted.container, "New temporary terminal");

    await waitFor(() => expect(harness.props?.forceRegular).toBe(true));
    expect(harness.props?.resumeTabId).toBeUndefined();
    expect(storeTab()?.dead).toBe(true);
    expect(storeTab()?.tabId).toBeUndefined();
    expect(useUi.getState().helperOperations.operations.t1?.originalSession).toBe("not_restored");

    succeedAttach("kernel-new-ordinary");

    await waitFor(() => expect(storeTab()?.dead).toBe(false));
    expect(storeTab()?.tabId).toBe("kernel-new-ordinary");
    expect(useUi.getState().helperOperations.operations.t1).toBeUndefined();
  });

  it("keeps remote survival uncertainty visible when detach returns not_found", async () => {
    mocks.closeTab.mockRejectedValue({ code: "not_found", message: "local tab missing" });
    seedTab();
    mounted = mountPane();
    await flush();
    setSessionStatus("connected");
    failAttach("disconnected");
    await waitFor(() => expect(recoveryPanel()).not.toBeNull());

    clickButton(mounted.container, "Close tab (move to background)");

    await waitFor(() => expect(storeTab()).toBeUndefined());
    expect(toastTexts()).toContain("The remote persistent terminal may still be running");
  });

  it("closes a dead remote tab while keeping unknown survival visible on disconnected", async () => {
    mocks.closeTab.mockRejectedValue({ code: "disconnected", message: "close outcome unknown" });
    seedTab();
    mounted = mountPane();
    await flush();
    setSessionStatus("connected");
    failAttach("disconnected");
    await waitFor(() => expect(recoveryPanel()).not.toBeNull());

    clickButton(mounted.container, "Close tab (move to background)");

    await waitFor(() => expect(storeTab()).toBeUndefined());
    expect(toastTexts()).toContain("The remote persistent terminal may still be running");
  });

  it.each([false, true])("synchronizes attach info with exited=%s and clears stale close state", async (exited) => {
    seedTab({ dead: true, exited: !exited, closeError: "stale" });
    mocks.listLive.mockResolvedValue([{
      tabId: "kernel-1",
      sessionId: "s1",
      sessionName: "web-01",
      sessionKind: "ssh",
      cols: 80,
      rows: 24,
      sizeOwner: "me",
      subscribers: 1,
      viewers: 1,
      exited,
      lastOutputMsAgo: 0,
    }]);
    mounted = mountPane();
    await flush();

    act(() => {
      (harness.props?.onAttachInfo as ((info: Record<string, unknown>) => void) | undefined)?.({
        tabId: "kernel-1",
        sizeOwner: "me",
        subscribers: 1,
        viewers: 1,
        exited,
        retainable: true,
        shell: "posix",
      });
      (harness.props?.onAttach as ((id: string) => void) | undefined)?.("kernel-1");
    });

    await waitFor(() => {
      expect(storeTab()?.exited).toBe(exited);
      expect(storeTab()?.dead).toBe(false);
      expect(storeTab()?.closeError).toBeUndefined();
    });
  });

  it("keeps the terminal on other attach failures such as bad_param", async () => {
    seedTab();
    mounted = mountPane();
    await flush();

    failAttach("bad_param");

    await flush();
    expect(overlay()).toBeNull();
    expect(storeTab()?.dead).not.toBe(true);
  });

  it("restores the same terminal by id while the host is connected, without connecting the host", async () => {
    vi.useFakeTimers();
    seedTab({ durable: true });
    setSessionStatus("connected");
    mounted = mountPane();
    await flush();

    failAttach("disconnected");
    await flush();
    expect(recoveryPanel()?.dataset.phase).toBe("retrying");
    expect(recoveryPanel()?.getAttribute("role")).toBe("status");
    expect(recoveryPanel()?.textContent).toContain("Restoring terminal (attempt 1, retrying in 1s)");
    const firstView = harness.props;

    await act(async () => {
      await vi.advanceTimersByTimeAsync(ATTACH_RETRY_DELAYS_MS[0]);
    });
    expect(harness.props).not.toBe(firstView);
    expect(harness.props?.resumeTabId).toBe("kernel-1");
    expect(recoveryPanel()?.textContent).toContain("Restoring terminal…");

    succeedAttach();
    await flush();
    expect(recoveryPanel()).toBeNull();
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(mocks.reconnect).not.toHaveBeenCalled();
    expect(storeTab()?.dead).toBe(false);
    expect(storeTab()?.durableLost).toBeUndefined();
    expect(storeTab()?.tabId).toBe("kernel-1");
  });

  it("retries at once from 立即重试 and stops while the host reconnects", async () => {
    vi.useFakeTimers();
    seedTab({ durable: true });
    setSessionStatus("connected");
    mounted = mountPane();
    await flush();
    failAttach("timeout");
    await flush();
    const before = harness.props;

    clickButton(mounted.container, "Retry now");
    await flush();
    expect(harness.props).not.toBe(before);
    expect(harness.props?.resumeTabId).toBe("kernel-1");

    failAttach("timeout");
    await flush();
    expect(recoveryPanel()?.dataset.phase).toBe("retrying");
    setSessionStatus("reconnecting");
    expect(recoveryPanel()).toBeNull();
    const waiting = harness.props;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    // No attempt runs while the host is away; the view attaches by itself once it is back.
    expect(harness.props).toBe(waiting);
    setSessionStatus("connected");
    expect(recoveryPanel()).toBeNull();
    expect(harness.props?.sessionConnected).toBe(true);
    expect(mocks.connect).not.toHaveBeenCalled();
  });

  it("says the terminal ended only when the host reports it dead", async () => {
    seedTab({ durable: true });
    setSessionStatus("connected");
    mocks.listDurable.mockResolvedValue([{ id: "kernel-1", dead: true, cols: 80, rows: 24 }]);
    mounted = mountPane();
    await flush();
    failAttach("not_found");

    await waitFor(() => expect(overlay()?.dataset.phase).toBe("ended"));
    expect(overlay()?.textContent).toContain("The terminal process has ended");
    expect(overlay()?.textContent).toContain("The host no longer has this terminal; its process has ended");
    expect(storeTab()).toMatchObject({ exited: true, exitConfirmed: true });
    expect(mounted.container.textContent).not.toContain("Retry now");
  });

  it("asks the host again about a terminal it does not list, and never calls a miss an ended process", async () => {
    vi.useFakeTimers();
    seedTab({ durable: true });
    setSessionStatus("connected");
    mocks.listDurable.mockResolvedValue([{ id: "other", dead: false, cols: 80, rows: 24 }]);
    mounted = mountPane();
    await flush();

    failAttach("not_found");
    await flush();
    expect(recoveryPanel()?.dataset.phase).toBe("retrying");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(ATTACH_CONFIRM_DELAY_MS);
    });
    expect(harness.props?.resumeTabId).toBe("kernel-1");
    failAttach("not_found");
    await flush();
    expect(overlay()?.dataset.phase).toBe("exhausted");
    expect(overlay()?.textContent).toContain("This terminal can no longer be found on the host; the process may have ended");
    expect(overlay()?.textContent).toContain("Retry now");
    expect(storeTab()?.exitConfirmed).toBeUndefined();
    expect(mocks.listDurable).toHaveBeenCalledTimes(2);
  });

  it("keeps restoring a remote terminal while the host's helper lists nothing yet", async () => {
    vi.useFakeTimers();
    seedTab({ durable: true });
    setSessionStatus("connected");
    mocks.listDurable.mockResolvedValue([]);
    mounted = mountPane();
    await flush();

    for (const delay of ATTACH_RETRY_DELAYS_MS.slice(0, 2)) {
      failAttach("not_found");
      await flush();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(delay);
      });
    }

    expect(recoveryPanel()?.dataset.phase).toBe("retrying");
    expect(storeTab()?.exited).not.toBe(true);
    expect(storeTab()?.tabId).toBe("kernel-1");
  });

  it("stops retrying when an attempt fails for a reason that needs the user", async () => {
    vi.useFakeTimers();
    seedTab({ durable: true });
    setSessionStatus("connected");
    mounted = mountPane();
    await flush();
    failAttach("timeout");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ATTACH_RETRY_DELAYS_MS[0]);
    });
    expect(recoveryPanel()?.textContent).toContain("Restoring terminal…");

    failAttach("durable_unrecoverable");
    await flush();

    expect(overlay()?.dataset.phase).toBe("exhausted");
    const button = [...(overlay()?.querySelectorAll("button") ?? [])].find((candidate) => candidate.textContent?.includes("Retry now"));
    expect(button?.disabled).toBe(false);
    const view = harness.props;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(harness.props).toBe(view);
  });

  it("keeps restoring a local terminal while the local helper lists nothing", async () => {
    vi.useFakeTimers();
    seedTab({ durable: true }, { assetId: "asset-1", assetKind: "local" });
    setSessionStatus("connected");
    mocks.listDurable.mockResolvedValue([]);
    mounted = mountPane();
    await flush();

    failAttach("not_found");
    await flush();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ATTACH_RETRY_DELAYS_MS[0]);
    });
    failAttach("not_found");
    await flush();

    expect(recoveryPanel()?.dataset.phase).toBe("retrying");
    expect(storeTab()?.tabId).toBe("kernel-1");
    expect(toastTexts()).not.toContain("The original terminal no longer exists");
  });

  it("opens a new local terminal once the local helper confirms the old one is gone", async () => {
    vi.useFakeTimers();
    seedTab({ durable: true }, { assetId: "asset-1", assetKind: "local" });
    setSessionStatus("connected");
    mocks.listDurable.mockResolvedValue([{ id: "other", dead: false, cols: 80, rows: 24 }]);
    mounted = mountPane();
    await flush();

    failAttach("not_found");
    await flush();
    expect(storeTab()?.tabId).toBe("kernel-1");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ATTACH_CONFIRM_DELAY_MS);
    });
    failAttach("not_found");
    await flush();

    expect(storeTab()?.tabId).toBeUndefined();
    expect(harness.props?.resumeTabId).toBeUndefined();
    expect(recoveryPanel()).toBeNull();
    expect(toastTexts()).toContain("The original terminal no longer exists; a new terminal was opened for you");
  });

  it("retries a restored tab when the initial session list arrives after the layout", async () => {
    seedTab();
    useUi.setState({ sessions: [], sessionResyncCompleted: false });
    mounted = mountPane();
    await flush();
    failAttach("not_found");
    await flush();
    expect(recoveryPanel()).toBeNull();
    expect(hostWait()).toContain("Waiting for the host to connect");
    act(() => {
      useUi.getState().setSessions([{
        id: "s1", assetId: "asset-1", name: "web-01", kind: "ssh",
        status: "connected", tabs: [], createdAt: 1,
      }]);
    });
    succeedAttach();
    await waitFor(() => expect(overlay()).toBeNull());
    expect(harness.props?.resumeTabId).toBe("kernel-1");
    expect(storeTab()?.tabId).toBe("kernel-1");
    expect(mocks.connect).not.toHaveBeenCalled();
  });

  it("calls a host whose session record is gone disconnected once the session list has loaded", async () => {
    seedTab({ durable: true });
    useUi.setState({ sessions: [], sessionResyncCompleted: false });
    mounted = mountPane();
    await flush();
    failAttach("not_found");
    await flush();
    act(() => {
      useUi.setState({ sessions: [], sessionResyncCompleted: true });
    });

    expect(hostWait()).toContain("Disconnected from the host. The persistent terminal keeps running there");
    expect(hostWait()).not.toContain("Waiting for the host to connect");
    expect(mounted.container.querySelector('[data-testid="terminal-host-wait"] .animate-spin')).toBeNull();
    expect(recoveryPanel()).toBeNull();
    expect(storeTab()?.dead).not.toBe(true);
  });

  it("follows a second backend tab id across a layout identity change without creating a third id", async () => {
    seedTab();
    mounted = mountPane();
    await flush();
    expect(harness.props?.resumeTabId).toBe("kernel-1");

    act(() => {
      useUi.getState().updateTab("t1", { tabId: "kernel-2" });
      mounted!.root.render(
        createElement(TerminalPane, {
          sessionId: "s1",
          title: "web-01",
          storeTabId: "t1",
          resumeTabId: "kernel-2",
        }),
      );
    });

    await waitFor(() => expect(harness.props?.resumeTabId).toBe("kernel-2"));
    expect(storeTab()?.tabId).toBe("kernel-2");
  });

  it("does not resume again when its own attached id is written back to the layout", async () => {
    seedTab({ tabId: undefined }, { assetId: "local", assetKind: "local" });
    mounted = mount(
      createElement(TerminalPane, {
        sessionId: "s1",
        title: "local",
        storeTabId: "t1",
        resumeTabId: undefined,
      }),
    );
    await flush();
    mocks.listSessions.mockResolvedValue(useUi.getState().sessions);

    act(() => {
      (harness.props?.onAttach as ((id: string) => void) | undefined)?.("kernel-1");
    });
    await waitFor(() => expect(storeTab()?.tabId).toBe("kernel-1"));
    act(() => {
      mounted!.root.render(
        createElement(TerminalPane, {
          sessionId: "s1",
          title: "local",
          storeTabId: "t1",
          resumeTabId: "kernel-1",
        }),
      );
    });

    await flush();
    expect(harness.props?.resumeTabId).toBeUndefined();
  });

  it("reconnects a device whose session record is gone through the fleet device path from the menu", async () => {
    seedTab({}, { assetId: "device/d-1", assetKind: "device", title: "build-box" });
    useUi.setState({ sessions: [] });
    mounted = mountPane();
    await flush();

    await openTerminalMenu();
    await clickMenuItem("Reconnect");

    await waitFor(() => expect(storeTab()?.sessionId).toBe("s-dev"));
    expect(mocks.connectDevice).toHaveBeenCalledWith("d-1", "build-box");
    expect(mocks.connectDevice).toHaveBeenCalledTimes(1);
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(storeTab()?.tabId).toBe("kernel-1");
  });

  it("keeps the original remote terminal identity while the host still lists it", async () => {
    vi.useFakeTimers();
    seedTab({ durable: true });
    setSessionStatus("connected");
    mounted = mountPane();
    await flush();

    failAttach("not_found");
    await flush();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ATTACH_RETRY_DELAYS_MS[0]);
    });
    expect(harness.props?.resumeTabId).toBe("kernel-1");
    failAttach("not_found");
    await flush();

    expect(recoveryPanel()?.dataset.phase).toBe("retrying");
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(storeTab()?.tabId).toBe("kernel-1");
    expect(storeTab()?.exited).not.toBe(true);
  });

  it("marks a missing container exec as ended and offers an explicit new process", async () => {
    seedTab({ containerId: "c1" });
    useUi.setState({
      sessions: [
        {
          id: "s1",
          assetId: "asset-1",
          name: "web-01",
          kind: "ssh",
          status: "connected",
          tabs: [],
          createdAt: 0,
        },
      ],
    });
    mounted = mount(
      createElement(TerminalPane, {
        sessionId: "s1",
        title: "web-01",
        storeTabId: "t1",
        resumeTabId: "kernel-1",
        containerId: "c1",
      }),
    );
    await flush();

    failAttach("not_found");

    await waitFor(() => expect(mounted?.container.textContent).toContain("The command in the container was interrupted"));
    expect(storeTab()?.dead).not.toBe(true);
    expect(storeTab()?.exited).toBe(true);
    expect(storeTab()?.tabId).toBe("kernel-1");
  });

  it("does not open a fresh terminal when the host key confirmation is cancelled", async () => {
    seedTab();
    useUi.setState({ sessions: [] });
    mounted = mountPane();
    await flush();
    mocks.connect.mockRejectedValue({
      code: "host_key_pending",
      message: "unknown SSH host key for 127.0.0.1:22",
      detail: {
        host: "127.0.0.1",
        port: 22,
        keyType: "ssh-ed25519",
        fingerprint: "SHA256:new",
        changed: false,
      },
    });

    await openTerminalMenu();
    await clickMenuItem("Reconnect");

    await waitFor(() => expect(mocks.ask).toHaveBeenCalledTimes(1));
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("First connection to 127.0.0.1:22");
    await waitFor(() => expect(toastTexts()).toContain("Reconnect canceled"));
    expect(mocks.connect).toHaveBeenCalledTimes(1);
    expect(mocks.knownHostAccept).not.toHaveBeenCalled();
    expect(storeTab()?.tabId).toBe("kernel-1");
    expect(storeTab()?.sessionId).toBe("s1");
  });

  it("never auto-trusts a changed host key during reconnect", async () => {
    seedTab();
    useUi.setState({ sessions: [] });
    mounted = mountPane();
    await flush();
    mocks.connect.mockRejectedValue({
      code: "host_key_pending",
      message: "The host key has changed",
      detail: {
        host: "127.0.0.1",
        port: 22,
        keyType: "ssh-ed25519",
        fingerprint: "SHA256:new",
        changed: true,
        known: [{ keyType: "ssh-ed25519", fingerprint: "SHA256:old" }],
      },
    });

    await openTerminalMenu();
    await clickMenuItem("Reconnect");

    await waitFor(() => expect(mocks.connect).toHaveBeenCalledTimes(1));
    await flush();
    expect(mocks.knownHostAccept).not.toHaveBeenCalled();
    expect(mocks.connect).toHaveBeenCalledTimes(1);
    expect(storeTab()?.sessionId).toBe("s1");
  });

  it("discards helper metadata returned by an old session after reconnect", async () => {
    let resolveStatus: ((value: unknown) => void) | undefined;
    mocks.helperOperation.mockReturnValue(new Promise((resolve) => {
      resolveStatus = resolve;
    }));
    seedTab();
    mounted = mountPane();
    await flush();
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    act(() => {
      useUi.getState().setHelperProgress({
        sessionId: "s1",
        assetId: "asset-1",
        operationId: "stale-operation",
        attempt: 1,
        attempts: 3,
        deadline: Date.now() + 60_000,
        step: 1,
        steps: 6,
        stage: "discover",
        transferred: 0,
        total: 0,
        percent: -1,
        done: false,
      });
    });
    expect(useUi.getState().helperOperations.operations.t1?.operationId).toBe("stale-operation");

    act(() => {
      mounted!.root.render(paneTree({
        sessionId: "s2",
        title: "web-01",
        storeTabId: "t1",
        resumeTabId: "kernel-1",
      }));
    });
    resolveStatus?.({
      sessionId: "s1",
      action: "status",
      accepted: false,
      local: { known: true, release: "stale-release", protocol: 2, sha256: "d".repeat(64) },
      running: { known: false },
      compatibility: "unknown",
    });
    await flush();

    expect(useUi.getState().helperOperations.operations.t1).toBeUndefined();
    expect(mounted.container.textContent).not.toContain("stale-release");
    expect(mounted.container.textContent).not.toContain("Persistent terminal component");
  });

  it("opens the component status from the menu after a failed deployment moved on to a temporary terminal", async () => {
    mocks.helperOperation.mockResolvedValue({
      sessionId: "s1",
      action: "status",
      accepted: false,
      local: { known: true, release: "v2.0.0", protocol: 3, sha256: "a".repeat(64) },
      running: { known: true, release: "v1.4.3-rc.1", protocol: 3, sha256: "b".repeat(64) },
      compatibility: "compatible",
      update: { status: "available" },
    });
    seedTab();
    act(() => {
      useUi.setState((state) => ({
        helperOperations: {
          ...state.helperOperations,
          operations: {
            ...state.helperOperations.operations,
            t1: {
              operationId: "failed-deploy", tabId: "t1", kind: "deploy", status: "failed", stage: "failed",
              reason: { kind: "permanent", code: "deploy_failed" }, attempt: 3, maxAttempts: 3, budgetMs: 600_000,
              deadline: Date.now() + 60_000, retryAt: null, quickConnect: false, assetId: "asset-1",
              runningVersion: { known: false }, activity: { known: false }, ssh: "preserved", existingDurable: "preserved",
              remoteProcess: "unknown", originalSession: "not_applicable", choice: "ordinary", ordinary: "existing",
              cleanupFailure: null, path: null, transport: null,
            },
          },
        },
      }));
    });
    mounted = mountPane();
    await flush();

    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");

    await waitFor(() => expect(mocks.helperOperation).toHaveBeenCalledWith("s1", "", "status"));
    await waitFor(() => expect(document.body.textContent).toContain("v1.4.3-rc.1"));
    expect(document.body.textContent).toContain("Update component");
  });

  it("keeps only the newest same-session status result when update finishes first", async () => {
    let resolveStaleStatus: ((value: unknown) => void) | undefined;
    const currentSHA = "e".repeat(64);
    mocks.helperOperation
      .mockResolvedValueOnce({
        sessionId: "s1",
        action: "status",
        accepted: false,
        local: { known: true, release: "current", protocol: 2, sha256: currentSHA },
        running: { known: true, release: "running", protocol: 2, sha256: currentSHA },
        compatibility: "compatible",
        update: { status: "available" },
      })
      .mockReturnValueOnce(new Promise((resolve) => {
        resolveStaleStatus = resolve;
      }));
    mocks.helperUpdate.mockResolvedValue({
      sessionId: "s1",
      action: "update_interrupt",
      accepted: true,
      local: { known: true, release: "updated", protocol: 2, sha256: "f".repeat(64) },
      running: { known: true, release: "updated-running", protocol: 2, sha256: "f".repeat(64) },
      compatibility: "compatible",
      update: { status: "updated", updated: true, interrupted: true, rolledBack: false },
    });
    seedTab();
    mounted = mountPane();
    await flush();
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("An update is available for the persistent terminal component."));

    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    mocks.ask.mockResolvedValueOnce(true);
    clickButton(mounted.container, "Interrupt active processes and update");
    await waitFor(() => expect(mocks.helperUpdate).toHaveBeenCalledWith("s1", true, -1));
    await waitFor(() => expect(mounted?.container.querySelector('[role="dialog"]')).toBeNull());

    resolveStaleStatus?.({
      sessionId: "s1",
      action: "status",
      accepted: false,
      local: { known: true, release: "stale-before-update", protocol: 2, sha256: "d".repeat(64) },
      running: { known: true, release: "stale-running", protocol: 2, sha256: "d".repeat(64) },
      compatibility: "compatible",
      update: { status: "available" },
    });
    await flush();

    expect(mounted.container.querySelector('[role="dialog"]')).toBeNull();
    expect(mounted.container.textContent).not.toContain("stale-before-update");
    expect(mounted.container.textContent).not.toContain("stale-running");
  });

  it("closes the helper window on later and Escape without requesting an update", async () => {
    mocks.helperOperation.mockResolvedValue({
      sessionId: "s1", action: "status", accepted: false,
      local: { known: true, protocol: 2, sha256: "a".repeat(64) },
      running: { known: true, protocol: 2, sha256: "b".repeat(64) },
      compatibility: "compatible", update: { status: "available" },
    });
    seedTab();
    mounted = mountPane();
    await flush();
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("An update is available for the persistent terminal component."));
    expect(mounted.container.querySelector("details")?.open).toBe(false);
    clickButton(mounted.container, "Update later");
    expect(mounted.container.querySelector('[role="dialog"]')).toBeNull();
    expect(mocks.helperUpdate).not.toHaveBeenCalled();
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("An update is available for the persistent terminal component."));
    act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(mounted.container.querySelector('[role="dialog"]')).toBeNull();
  });

  it("requires confirmation before interrupting active processes", async () => {
    mocks.helperOperation.mockResolvedValue({
      sessionId: "s1", action: "status", accepted: false,
      local: { known: true, protocol: 2, sha256: "a".repeat(64) },
      running: { known: true, protocol: 2, sha256: "b".repeat(64) },
      compatibility: "compatible", update: { status: "available" },
    });
    mocks.ask.mockResolvedValueOnce(false);
    seedTab();
    mounted = mountPane();
    await flush();
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("An update is available for the persistent terminal component."));
    clickButton(mounted.container, "Interrupt active processes and update");
    await flush();
    expect(mocks.ask).toHaveBeenCalledWith(expect.stringContaining("cannot be recovered"), expect.objectContaining({ kind: "warning" }));
    expect(mocks.helperUpdate).not.toHaveBeenCalled();
    expect(mounted.container.querySelector('[role="dialog"]')).not.toBeNull();
  });

  it.each(["current", "deferred"])("closes the update window with visible %s feedback", async (status) => {
    const metadata = { known: true, protocol: 2, sha256: "a".repeat(64) };
    mocks.helperOperation.mockResolvedValue({
      sessionId: "s1", action: "status", accepted: false, local: metadata, running: metadata,
      compatibility: "compatible", update: { status: "available" },
    });
    mocks.helperUpdate.mockResolvedValue({
      sessionId: "s1", action: "update", accepted: true, local: metadata, running: metadata,
      compatibility: "compatible", update: { status },
    });
    seedTab();
    mounted = mountPane();
    await flush();
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("An update is available for the persistent terminal component."));
    clickButton(mounted.container, "Update component");
    await waitFor(() => expect(mocks.helperUpdate).toHaveBeenCalledWith("s1", false, -1));
    await flush();
    expect(mounted.container.querySelector('[role="dialog"]')).toBeNull();
    expect(useUi.getState().toasts.some((toast) => toast.text.includes(status === "current" ? "is up to date" : "postponed"))).toBe(true);
  });

  it("reports a locked update by its cause and does not offer interrupting for it", async () => {
    const metadata = { known: true, protocol: 2, sha256: "a".repeat(64) };
    mocks.helperOperation.mockResolvedValue({
      sessionId: "s1", action: "status", accepted: false, local: metadata, running: { ...metadata, sha256: "b".repeat(64) },
      compatibility: "compatible", update: { status: "available", activityKnown: true, activeSessions: 0, activeExec: 0 },
    });
    mocks.helperUpdate.mockResolvedValue({
      sessionId: "s1", action: "update", accepted: true, local: metadata, running: { ...metadata, sha256: "b".repeat(64) },
      compatibility: "compatible", update: { status: "deferred", deferReason: "locked", detail: "another helper update is in progress" },
    });
    seedTab();
    mounted = mountPane();
    await flush();
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("An update is available for the persistent terminal component."));
    clickButton(mounted.container, "Update component");
    await waitFor(() => expect(mocks.helperUpdate).toHaveBeenCalledWith("s1", false, 0));
    await flush();
    const toast = useUi.getState().toasts.find((item) => item.text.includes("Another update of this host's persistent terminal component is in progress"));
    expect(toast).toBeDefined();
    expect(useUi.getState().toasts.some((item) => item.text.includes("Processes are"))).toBe(false);
    act(() => toast?.action?.onSelect());
    await flush();
    const dialog = mounted.container.querySelector('[role="dialog"]');
    expect(dialog?.textContent).toContain("or an earlier one did not finish");
    expect([...(dialog?.querySelectorAll("button") ?? [])].some((button) => button.textContent === "Interrupt active processes and update")).toBe(false);
  });

  it("stays quiet while the helper deploys and offers a durable tab when ready", async () => {
    seedTab({ tabId: undefined });
    mounted = mountPane();
    await flush();
    const progress = {
      sessionId: "s1", assetId: "asset-1", operationId: "first-install", attempt: 1, attempts: 3,
      deadline: Date.now() + 600_000, step: 3, steps: 6, stage: "upload", transferred: 50, total: 100, percent: 50, done: false,
    };
    act(() => useUi.getState().setHelperProgress(progress));
    const hint = () => mounted?.container.querySelector<HTMLElement>('[data-testid="persistence-hint"]');
    expect(hint()).toBeNull();
    expect(mounted.container.querySelector('[role="dialog"]')).toBeNull();
    expect(mounted.container.textContent).not.toContain("Attempts");
    act(() => useUi.getState().setHelperProgress({ ...progress, stage: "ready", done: true }));
    await flush();
    expect(hint()?.textContent).toContain("The persistent terminal for this host is ready");
    expect([...(hint()?.querySelectorAll("button") ?? [])].map((button) => button.textContent)).toContain("New persistent terminal");
    expect(mounted.container.querySelector('[role="dialog"]')).toBeNull();
    expect(useUi.getState().toasts.some((toast) => toast.text.includes("Persistent terminal ready"))).toBe(false);
    expect(mocks.helperOperation).not.toHaveBeenCalled();
  });

  it("keeps the update result when reopened while the update is still running", async () => {
    const status = {
      sessionId: "s1", action: "status", accepted: false,
      local: { known: true, protocol: 2, sha256: "a".repeat(64) },
      running: { known: true, protocol: 2, sha256: "b".repeat(64) },
      compatibility: "compatible", update: { status: "available" },
    };
    let finishUpdate: ((value: unknown) => void) | undefined;
    mocks.helperOperation.mockResolvedValue(status);
    mocks.helperUpdate.mockImplementation(() => new Promise((resolve) => { finishUpdate = resolve; }));
    seedTab();
    mounted = mountPane();
    await flush();
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await flush();
    clickButton(mounted.container, "Update component");
    await flush();
    expect(mounted.container.textContent).toContain("Updating persistent terminal component");
    const close = mounted.container.querySelector<HTMLButtonElement>('[aria-label="Close persistent terminal component window"]');
    if (!close) throw new Error("Missing close button");
    act(() => close.click());
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await flush();
    expect(mocks.helperOperation).toHaveBeenCalledTimes(1);
    expect(mounted.container.textContent).toContain("Updating persistent terminal component");
    finishUpdate?.({ ...status, action: "update", update: { status: "updated", updated: true } });
    await flush();
    expect(mounted.container.querySelector('[role="dialog"]')).toBeNull();
    expect(useUi.getState().toasts.some((toast) => toast.text.includes("Persistent terminal component updated"))).toBe(true);
  });

  it("shows real helper versions and sends explicit default/interrupt update actions", async () => {
    const localSHA = "a".repeat(64);
    const runningSHA = "b".repeat(64);
    const status = {
      sessionId: "s1",
      action: "status",
      accepted: false,
      local: { known: true, release: "v1.4.0", commit: "local-commit", protocol: 2, sha256: localSHA },
      running: { known: true, release: "v1.3.9", commit: "running-commit", protocol: 2, sha256: runningSHA },
      compatibility: "compatible",
      update: { status: "available", detail: "检测到活动 PTY" },
    };
    mocks.helperOperation.mockResolvedValue(status);
    mocks.helperUpdate.mockImplementation(async (_sessionId, interruptActive) => ({
      ...status,
      action: interruptActive ? "update_interrupt" : "update",
      accepted: true,
      update: { status: "updated", detail: interruptActive ? "已明确中断活动进程" : "已完成空闲更新" },
    }));
    seedTab();
    mounted = mountPane();
    await flush();

    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");

    await waitFor(() => expect(mounted?.container.textContent).toContain("v1.4.0"));
    expect(mounted.container.textContent).toContain("local-commit");
    expect(mounted.container.textContent).toContain(localSHA);
    expect(mounted.container.textContent).toContain("v1.3.9");
    expect(mounted.container.textContent).toContain(runningSHA);
    expect(mounted.container.textContent).toContain("Protocol compatible; you can keep using it");
    expect(mocks.helperOperation).toHaveBeenCalledWith("s1", "", "status");

    clickButton(mounted.container, "Update component");
    await waitFor(() => expect(mocks.helperUpdate).toHaveBeenCalledWith("s1", false, -1));
    await waitFor(() => expect(mounted?.container.querySelector('[role="dialog"]')).toBeNull());
    expect(useUi.getState().toasts.some((toast) => toast.text.includes("Persistent terminal component updated"))).toBe(true);

    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("An update is available for the persistent terminal component."));
    mocks.ask.mockResolvedValueOnce(true);
    clickButton(mounted.container, "Interrupt active processes and update");
    await waitFor(() => expect(mocks.helperUpdate).toHaveBeenCalledWith("s1", true, -1));
    // A status check does not count the running sessions: the consent names an unknown number, not 0.
    expect(String(mocks.ask.mock.calls.at(-1)?.[0])).toContain("Sessions of unknown number");
  });

  it.each([
    { name: "a counted status", update: { activeSessions: 2, activityKnown: true }, text: "2 sessions", agreed: 2 },
    { name: "an uncounted status", update: { activeSessions: 0, activityKnown: false }, text: "Sessions of unknown number", agreed: -1 },
    { name: "a status without the known flag", update: { activeSessions: 0 }, text: "Sessions of unknown number", agreed: -1 },
  ])("names the sessions an interrupting update ends after $name", async ({ update, text, agreed }) => {
    const status = {
      sessionId: "s1",
      action: "status",
      accepted: false,
      local: { known: true, release: "v1.4.0", protocol: 2, sha256: "a".repeat(64) },
      running: { known: true, release: "v1.3.9", protocol: 2, sha256: "b".repeat(64) },
      compatibility: "compatible",
      update: { status: "available", ...update },
    };
    mocks.helperOperation.mockResolvedValue(status);
    mocks.helperUpdate.mockResolvedValue({ ...status, action: "update_interrupt", accepted: true, update: { status: "updated", updated: true } });
    seedTab();
    mounted = mountPane();
    await flush();

    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("An update is available for the persistent terminal component."));
    mocks.ask.mockResolvedValueOnce(true);
    clickButton(mounted.container, "Interrupt active processes and update");
    await waitFor(() => expect(mocks.helperUpdate).toHaveBeenCalledWith("s1", true, agreed));
    const message = String(mocks.ask.mock.calls.at(-1)?.[0]);
    expect(message).toContain(text);
    expect(message).not.toMatch(/\b0 sessions/);
  });

  it.each([
    { name: "a counted component", unreachable: { sessions: 2, sessionsKnown: true }, text: "2 sessions" },
    { name: "an uncounted component", unreachable: { sessions: 0, sessionsKnown: false }, text: "Sessions of unknown number" },
  ])("ends $name that cannot be reached after naming its sessions", async ({ unreachable, text }) => {
    const status = {
      sessionId: "s1",
      action: "status",
      accepted: false,
      local: { known: false },
      running: { known: false },
      compatibility: "unknown",
      unreachable: { pid: 4242, stateDir: "/tmp/nexterm-501/nexterm/daemon", consentToken: "unreachable.token", reason: "pid 4242 cannot be reached", ...unreachable },
    };
    mocks.helperOperation.mockResolvedValue(status);
    mocks.helperEndUnreachable.mockResolvedValue({ ...status, action: "end_unreachable", accepted: true, unreachable: null });
    seedTab();
    mounted = mountPane();
    await flush();

    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("pid 4242 cannot be reached"));
    mocks.ask.mockResolvedValueOnce(true);
    clickButton(mounted.container, `End unreachable persistent terminal component (ends ${text})`);
    await waitFor(() => expect(mocks.helperEndUnreachable).toHaveBeenCalledWith("s1", "unreachable.token"));
    const message = String(mocks.ask.mock.calls.at(-1)?.[0]);
    expect(message).toContain(text);
    expect(message).not.toMatch(/\b0 sessions/);
  });

  it("renders structured rollback details from update errors", async () => {
    const status = {
      sessionId: "s1",
      action: "status",
      accepted: false,
      local: { known: true, release: "v1.4.0", protocol: 2, sha256: "a".repeat(64) },
      running: { known: true, release: "v1.3.9", protocol: 2, sha256: "b".repeat(64) },
      compatibility: "compatible",
      update: { status: "available" },
    };
    mocks.helperOperation.mockResolvedValue(status);
    mocks.helperUpdate.mockRejectedValue({
      code: "unavailable",
      message: "helper update failed; previous daemon restored",
      detail: {
        ...status,
        action: "update",
        update: {
          status: "rolled_back",
          detail: "previous daemon restored",
          updated: false,
          interrupted: false,
          rolledBack: true,
        },
      },
    });
    seedTab();
    mounted = mountPane();
    await flush();
    await openToolbarOverflow();
    await clickMenuItem("Persistent terminal component…");
    await waitFor(() => expect(mounted?.container.textContent).toContain("An update is available for the persistent terminal component."));

    clickButton(mounted.container, "Update component");

    await waitFor(() => expect(mocks.helperUpdate).toHaveBeenCalledWith("s1", false, -1));
    await waitFor(() => expect(mounted?.container.textContent).toContain("Restored the pre-update version"));
    expect(mounted.container.textContent).toContain("The update failed and the original version was restored.");
    expect(mounted.container.textContent).toContain("The operation did not succeed. Try again later");
  });

  it("requires an explicit offline SHA confirmation through the real terminal menu", async () => {
    const sha256 = "c".repeat(64);
    const inspected = {
      sessionId: "s1",
      action: "offline",
      accepted: false,
      local: { known: true, release: "v1.4.0", commit: "offline-commit", protocol: 2, sha256 },
      running: { known: false },
      compatibility: "compatible",
      offline: { fileName: "offline-helper", sha256, protocol: 2, compatibility: "compatible", trusted: false },
    };
    mocks.promptText.mockResolvedValue("/tmp/offline-helper");
    mocks.helperOffline
      .mockResolvedValueOnce(inspected)
      .mockResolvedValueOnce({
        ...inspected,
        accepted: true,
        offline: { ...inspected.offline, trusted: true },
      });
    seedTab();
    mounted = mountPane();
    await flush();

    await openToolbarOverflow();
    await clickMenuItem("Import offline component file…");

    await waitFor(() => expect(mounted?.container.textContent).toContain(sha256));
    expect(mounted.container.textContent).toContain("Protocol compatible; a different release version does not prevent continuing.");
    clickButton(mounted.container, "Confirm SHA-256 and trust the offline file");

    await waitFor(() => expect(mocks.helperOffline).toHaveBeenCalledWith("s1", "/tmp/offline-helper", sha256, true));
    await waitFor(() => expect(mounted?.container.textContent).not.toContain("Confirm SHA-256 and trust the offline file"));
  });
});

describe("terminal dead-tab context menu reconnect", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    document.body.replaceChildren();
    useHelperPanel.setState({ openSessionId: null, entries: {} });
    harness.props = null;
    mocks.listLive.mockResolvedValue([]);
    mocks.connect.mockResolvedValue({
      id: "s2",
      assetId: "asset-1",
      name: "web-01",
      kind: "ssh",
      status: "connected",
      tabs: [],
      createdAt: 1,
    });
    mocks.knownHostAccept.mockResolvedValue(undefined);
    mocks.ask.mockResolvedValue(false);
    mocks.assetGet.mockResolvedValue({ id: "asset-1", name: "web-01" });
    mocks.listDurable.mockResolvedValue([{ id: "kernel-1", dead: false, cols: 80, rows: 24 }]);
  });

  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
  });

  it("offers the fresh host connect instead of StartReconnect and reuses the tab", async () => {
    seedTab();
    useUi.setState({ sessions: [] });
    mounted = mountPane();
    await flush();

    await openTerminalMenu();
    expect(menuLabels().filter((t) => t.includes("Reconnect"))).toHaveLength(1);

    await clickMenuItem("Reconnect");

    await waitFor(() => expect(mocks.connect).toHaveBeenCalledWith("asset-1", false));
    await waitFor(() => expect(storeTab()?.sessionId).toBe("s2"));
    succeedAttach();
    await flush();
    expect(mocks.reconnect).not.toHaveBeenCalled();
    const st = useUi.getState();
    expect(st.workspaces).toHaveLength(1);
    expect(st.workspaces[0]?.panes[0]?.tabs).toHaveLength(1);
    expect(storeTab()?.dead).toBe(false);
    expect(storeTab()?.tabId).toBe("kernel-1");
    expect(toastTexts()).not.toContain("reconnected");
  });

  it("restores the terminal after the session reconnects from the menu", async () => {
    seedTab();
    mocks.reconnect.mockResolvedValue(true);
    mocks.listSessions.mockResolvedValue([
      {
        id: "s1",
        assetId: "asset-1",
        name: "web-01",
        kind: "ssh",
        status: "connected",
        tabs: [],
        createdAt: 1,
      },
    ]);
    mounted = mountPane();
    await flush();

    await openTerminalMenu();
    expect(menuLabels().some((t) => t.includes("Reconnect"))).toBe(true);
    await clickMenuItem("Reconnect");

    await waitFor(() => expect(mocks.reconnect).toHaveBeenCalledWith("s1", false));
    await waitFor(() => expect(harness.props?.resumeTabId).toBe("kernel-1"));
    expect(storeTab()?.tabId).toBe("kernel-1");
    expect(useUi.getState().sessions.find((s) => s.id === "s1")?.status).toBe("connected");
    expect(toastTexts()).not.toContain("reconnected");

    // A terminal the reconnected host does not attach yet is restored by id, not declared lost.
    failAttach("not_found");

    await waitFor(() => expect(recoveryPanel()?.dataset.phase).toBe("retrying"));
    expect(harness.props?.resumeTabId).toBe("kernel-1");
    expect(storeTab()?.tabId).toBe("kernel-1");
    expect(storeTab()?.exited).not.toBe(true);
  });

  it("records a current-session reconnect failure and clears it after retry", async () => {
    useUi.setState({ workspaceRuntime: {}, connectionProblems: {} });
    seedTab();
    mocks.reconnect.mockResolvedValueOnce(false).mockResolvedValue(true);
    mounted = mountPane();
    await flush();

    await openTerminalMenu();
    await clickMenuItem("Reconnect");
    await waitFor(() => expect(toastTexts()).toContain("Reconnect failed: Reconnecting could not start"));
    expect(useUi.getState().workspaceRuntime.ws1?.problems?.[0]).toMatchObject({
      connectionKey: assetConnectionProblemKey("asset-1"),
      summary: "Reconnecting could not start",
    });

    mocks.listSessions.mockResolvedValue([
      {
        id: "s1",
        assetId: "asset-1",
        name: "web-01",
        kind: "ssh",
        status: "connected",
        tabs: [],
        createdAt: 1,
      },
    ]);
    await openTerminalMenu();
    await clickMenuItem("Reconnect");
    await flush();
    expect(toastTexts()).not.toContain("reconnected");
    expect(useUi.getState().workspaceRuntime.ws1?.problems ?? []).toEqual([]);
  });

  it("cancelling the changed host key confirmation neither trusts nor retries", async () => {
    seedTab();
    useUi.setState({ sessions: [] });
    mounted = mountPane();
    await flush();
    mocks.connect.mockRejectedValue(CHANGED_HOST_KEY);

    await openTerminalMenu();
    await clickMenuItem("Reconnect");

    await waitFor(() => expect(mocks.ask).toHaveBeenCalledTimes(1));
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("The key of host 127.0.0.1:22 has changed");
    await waitFor(() => expect(toastTexts()).toContain("Reconnect canceled"));
    expect(mocks.knownHostAccept).not.toHaveBeenCalled();
    expect(mocks.connect).toHaveBeenCalledTimes(1);
    expect(storeTab()?.sessionId).toBe("s1");
  });

  it("accepting the changed host key trusts it and recovers the same tab", async () => {
    seedTab();
    useUi.setState({ sessions: [] });
    mounted = mountPane();
    await flush();
    mocks.connect.mockRejectedValueOnce(CHANGED_HOST_KEY);
    mocks.ask.mockResolvedValue(true);

    await openTerminalMenu();
    await clickMenuItem("Reconnect");

    await waitFor(() => expect(mocks.connect).toHaveBeenCalledTimes(2));
    expect(toastTexts()).not.toContain("reconnected");
    expect(mocks.knownHostAccept).toHaveBeenCalledWith("127.0.0.1", 22, "ssh-ed25519", "SHA256:new", "ZmFrZS1kZWFkLXRhYi1rZXk=");
    expect(mocks.connect).toHaveBeenCalledTimes(2);
    await waitFor(() => expect(storeTab()?.sessionId).toBe("s2"));
    const st = useUi.getState();
    expect(st.workspaces).toHaveLength(1);
    expect(st.workspaces[0]?.panes[0]?.tabs).toHaveLength(1);
    succeedAttach();
    await waitFor(() => expect(storeTab()?.dead).toBe(false));
    expect(storeTab()?.tabId).toBe("kernel-1");
  });

  it("keeps the tab and reports the error when the fresh connect fails", async () => {
    seedTab();
    useUi.setState({ sessions: [] });
    mounted = mountPane();
    await flush();
    mocks.connect.mockRejectedValue(new Error("dial tcp 127.0.0.1:22: connect: connection refused"));

    await openTerminalMenu();
    await clickMenuItem("Reconnect");

    await waitFor(() => expect(toastTexts()).toContain("Reconnect failed"));
    expect(mocks.reconnect).not.toHaveBeenCalled();
    expect(storeTab()?.sessionId).toBe("s1");
    expect(storeTab()?.tabId).toBe("kernel-1");
  });

  it("drops the StartReconnect item when the session was deleted without a dead tab", async () => {
    seedTab();
    useUi.setState({ sessions: [] });
    mounted = mountPane();
    await flush();

    await openTerminalMenu();
    expect(menuLabels().filter((t) => t.includes("Reconnect"))).toHaveLength(1);

    await clickMenuItem("Reconnect");

    await waitFor(() => expect(mocks.connect).toHaveBeenCalledWith("asset-1", false));
    expect(mocks.reconnect).not.toHaveBeenCalled();
    await waitFor(() => expect(storeTab()?.sessionId).toBe("s2"));
    expect(storeTab()?.dead).not.toBe(true);
  });

  it("ends container exec on host reconnect and only starts a new process after an explicit retry", async () => {
    seedTab({ containerId: "container-1", tabId: undefined }, { assetId: "asset-1", assetKind: "docker" });
    useUi.setState((state) => ({ sessions: state.sessions.map((session) => ({ ...session, status: "connected" as const })) }));
    mounted = mountPane("container-1");
    await flush();
    act(() => {
      (harness.props?.onAttach as ((id: string) => void) | undefined)?.("exec-1");
    });
    await waitFor(() => expect(storeTab()?.tabId).toBe("exec-1"));

    act(() => {
      useUi.setState((state) => ({ sessions: state.sessions.map((session) => ({ ...session, status: "reconnecting" as const })) }));
    });
    await waitFor(() => expect(mounted?.container.textContent).toContain("The command in the container was interrupted"));
    expect(storeTab()?.exited).toBe(true);
    expect(mocks.closeTab).toHaveBeenCalledWith("exec-1", "kill", "s1");
    act(() => {
      (harness.props?.onData as ((text: string) => void) | undefined)?.("unsafe-input\n");
    });
    expect(mocks.write).not.toHaveBeenCalled();

    act(() => {
      useUi.setState((state) => ({ sessions: state.sessions.map((session) => ({ ...session, status: "connected" as const })) }));
    });
    expect(mounted.container.textContent).toContain("the original process and input cannot be recovered");
    expect(storeTab()?.tabId).toBe("exec-1");
    clickButton(mounted.container, "Reopen");
    await waitFor(() => expect(storeTab()?.exited).toBeUndefined());
    expect(storeTab()?.tabId).toBeUndefined();
  });

  it("does not restart a container exec against a changed asset", async () => {
    seedTab({ containerId: "container-1", tabId: undefined }, { assetId: "asset-1", assetKind: "docker" });
    useUi.setState((state) => ({ sessions: state.sessions.map((session) => ({ ...session, status: "connected" as const })) }));
    mounted = mountPane("container-1");
    await flush();
    failAttach("interrupted");
    act(() => {
      useUi.setState((state) => ({ sessions: state.sessions.map((session) => ({ ...session, assetId: "asset-2" })) }));
    });
    await waitFor(() => expect(mounted?.container.textContent).toContain("The original host has changed"));
    const retry = [...mounted.container.querySelectorAll("button")].find((button) => button.textContent?.includes("Reopen"));
    expect(retry?.disabled).toBe(true);
  });
  it("switches to the workspace that already shows the durable terminal and never closes it from here", async () => {
    seedTab({ tabId: "durable-1" }, { assetId: "local", assetKind: "local", title: "This device" });
    const state = useUi.getState();
    useUi.setState({
      workspaces: [
        ...state.workspaces,
        {
          id: "ws-agent",
          kind: "session",
          title: "build-box",
          sessionId: "s-dev",
          assetId: "device/d-1",
          assetKind: "device",
          panes: [{ id: "p-agent", tabs: [{ id: "t-agent", kind: "terminal", title: "build-box", sessionId: "s-dev", tabId: "durable-1", closable: true }], activeTabId: "t-agent" }],
          activePaneId: "p-agent",
          closable: true,
        },
      ],
    });
    mounted = mountPane();
    await flush();

    failAttach("tab_open_elsewhere");
    await waitFor(() => expect(useUi.getState().activeWorkspaceId).toBe("ws-agent"));
    expect(useUi.getState().workspaces.flatMap((w) => w.panes).flatMap((p) => p.tabs).some((t) => t.id === "t1")).toBe(false);
    expect(mocks.closeTab).not.toHaveBeenCalled();
    expect(toastTexts()).toContain('already open in workspace "build-box"');
  });
});
