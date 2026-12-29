/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { clickButton, flush, mount, waitForRendered, type MountedView } from "./features/reactTestUtils";

const harness = vi.hoisted(() => ({
  handlers: new Map<string, (payload: unknown) => void>(),
  resyncSubs: new Set<() => void>(),
  xtermProps: null as Record<string, unknown> | null,
  closeTab: vi.fn(),
  sessionList: vi.fn(),
  listLive: vi.fn(),
  listDurable: vi.fn(),
  fitChanged: true,
}));

vi.mock("../app/platform", () => ({
  isMac: () => false,
  modHint: () => "Ctrl",
  setMacPlatform: () => {},
  wailsDragRegionStyle: {},
  wailsNoDragRegionStyle: {},
  isWailsDragRegionTarget: () => false,
}));

vi.mock("../ipc/commands", () => ({
  assetApi: {},
  dbApi: {},
  vaultApi: {},
  sessionApi: { connect: vi.fn(), reconnect: vi.fn(), disconnect: vi.fn(), list: harness.sessionList },
  terminalApi: {
    listLive: harness.listLive,
    listDurable: harness.listDurable,
    write: vi.fn().mockResolvedValue(undefined),
    detach: vi.fn().mockResolvedValue(undefined),
    setVisible: vi.fn().mockResolvedValue(undefined),
    closeTab: harness.closeTab,
  },
}));

vi.mock("../ipc/webTransport", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/webTransport")>();
  return {
    ...actual,
    onEventsResync: (cb: () => void) => {
      harness.resyncSubs.add(cb);
      return () => harness.resyncSubs.delete(cb);
    },
  };
});

vi.mock("../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/events")>();
  return {
    ...actual,
    listenEvent: vi.fn((topic: string, handler: (payload: unknown) => void) => {
      harness.handlers.set(topic, handler);
      return Promise.resolve(() => {});
    }),
    EVENTS: { terminalControl: "terminal://control", terminalThrottled: "terminal://throttled" },
  };
});

vi.mock("../ipc/env", () => ({
  clientId: () => "me",
  TRANSPORT: "desktop",
  WEB: false,
  DESKTOP: true,
}));

vi.mock("../ui/dialogs", () => ({
  describeTarget: () => "",
  finishSave: vi.fn(),
  pickSavePath: vi.fn(),
  promptText: vi.fn(),
  ask: vi.fn(),
}));

vi.mock("../features/terminal/CommandBlockPanel", () => ({ CommandBlockPanel: () => null }));
vi.mock("../features/terminal/TerminalKeysBar", () => ({ TerminalKeysBar: () => null }));

vi.mock("../features/terminal/XtermView", async () => {
  const { useEffect, useRef } = await import("react");
  return {
    XtermView: (props: Record<string, unknown>) => {
      harness.xtermProps = props;
      const onHandleRef = useRef(props.onHandle);
      const onAttachRef = useRef(props.onAttach);
      onHandleRef.current = props.onHandle;
      onAttachRef.current = props.onAttach;
      useEffect(() => {
        (onHandleRef.current as ((h: unknown) => void) | undefined)?.({
          copyBlock: () => "",
          scrollToBlock: () => {},
          navigateBlock: () => null,
          clearBlocks: () => {},
          clear: () => {},
          getSelection: () => "",
          focus: () => {},
          fit: () => harness.fitChanged,
          dimensions: () => ({ cols: 80, rows: 24 }),
        });
        (onAttachRef.current as ((id: string) => void) | undefined)?.("kernel-1");
      }, []);
      return <div className="h-full w-full min-h-0" />;
    },
  };
});

import { TerminalPane } from "../features/terminal/TerminalPane";
import { setTerminalCloseAction } from "../app/preferences";
import { useUi } from "../app/store";

let mounted: MountedView | undefined;

function mountPane(): MountedView {
  return mount(
    createElement(TerminalPane, { sessionId: "s1", title: "term", storeTabId: "t1" }),
  );
}

function alert(): HTMLElement | null {
  return mounted?.container.querySelector<HTMLElement>('[role="alert"]') ?? null;
}

function alertButton(text: string): HTMLButtonElement | undefined {
  return [...(alert()?.querySelectorAll("button") ?? [])].find(
    (candidate) => candidate.textContent?.trim() === text,
  );
}

function status(text: string): HTMLElement | null {
  return (
    [...(mounted?.container.querySelectorAll<HTMLElement>('[role="status"]') ?? [])].find(
      (candidate) => candidate.textContent?.trim() === text,
    ) ?? null
  );
}

function deliverControl(payload: Record<string, unknown>): void {
  const handler = harness.handlers.get("terminal://control");
  expect(handler).toBeDefined();
  act(() => {
    handler?.(payload);
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  harness.handlers.clear();
  harness.resyncSubs.clear();
  document.body.replaceChildren();
  setTerminalCloseAction("detach");
  harness.closeTab.mockResolvedValue(undefined);
  harness.sessionList.mockImplementation(async () => useUi.getState().sessions);
  harness.listLive.mockResolvedValue([]);
  harness.listDurable.mockResolvedValue([]);
  harness.fitChanged = true;
  useUi.setState({
    sessions: [
      {
        id: "s1",
        assetId: "a1",
        name: "web-01",
        kind: "ssh",
        status: "connected",
        tabs: [],
        createdAt: 0,
      },
    ],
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
              {
                id: "t1",
                kind: "terminal",
                title: "term",
                sessionId: "s1",
                tabId: "kernel-1",
                closable: true,
              },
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
});

describe("terminal overlay accessibility", () => {
  it("announces the process-ended overlay and focuses its close action", async () => {
    mounted = mountPane();
    await act(async () => {
      await flush();
    });
    deliverControl({
      tabId: "kernel-1",
      version: 1,
      sizeOwner: "me",
      subscribers: 1,
      viewers: 1,
      exited: true,
      cols: 80,
      rows: 24,
      gridRevision: 0,
    });

    expect(alert()?.textContent).toContain("The terminal process has ended");
    const close = alertButton("Close tab");
    expect(close).toBeDefined();
    expect(document.activeElement).toBe(close);
  });

  it("offers to take over a durable terminal whose exit is unconfirmed, and says ended when proven", async () => {
    mounted = mountPane();
    await act(async () => {
      await flush();
    });
    const control = { tabId: "kernel-1", sizeOwner: "me", subscribers: 1, viewers: 1, exited: true, durable: true, cols: 80, rows: 24, gridRevision: 0 };
    deliverControl({ ...control, version: 1 });
    expect(alert()?.textContent).toContain("The terminal connection was interrupted");
    expect(alertButton("Take over again")).toBeDefined();
    expect(alertButton("View in background sessions")).toBeDefined();
    expect(alertButton("Close tab")).toBeDefined();

    deliverControl({ ...control, version: 2, exitCode: 0 });
    expect(alert()?.textContent).toContain("The terminal process has ended");
    expect(alertButton("Take over again")).toBeUndefined();
  });

  const currentLiveTab = (exited: boolean) => ({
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
  });

  it("uses default close from the process-ended action when the current tab is exited", async () => {
    mounted = mountPane();
    await act(async () => {
      await flush();
    });
    deliverControl({
      tabId: "kernel-1",
      version: 1,
      sizeOwner: "me",
      subscribers: 1,
      viewers: 1,
      exited: true,
      cols: 80,
      rows: 24,
      gridRevision: 0,
    });
    expect(alertButton("Close tab")).toBeDefined();
    harness.listLive.mockResolvedValue([currentLiveTab(true)]);

    clickButton(mounted.container, "Close tab");

    await waitForRendered(() => expect(harness.closeTab).toHaveBeenCalledWith("kernel-1", undefined, "s1"));
    expect(harness.closeTab).not.toHaveBeenCalledWith("kernel-1", "kill", "s1");
    const tabs = useUi.getState().workspaces[0]?.panes[0]?.tabs ?? [];
    expect(tabs.find((candidate) => candidate.id === "t1")).toBeUndefined();
  });

  it("detaches from the process-ended action when the current tab is still live", async () => {
    mounted = mountPane();
    await act(async () => {
      await flush();
    });
    deliverControl({
      tabId: "kernel-1",
      version: 1,
      sizeOwner: "me",
      subscribers: 1,
      viewers: 1,
      exited: true,
      cols: 80,
      rows: 24,
      gridRevision: 0,
    });
    expect(alertButton("Close tab")).toBeDefined();
    harness.listLive.mockResolvedValue([currentLiveTab(false)]);
    act(() => useUi.getState().updateTab("t1", { retainable: true }));

    clickButton(mounted.container, "Close tab");

    await waitForRendered(() => expect(harness.closeTab).toHaveBeenCalledWith("kernel-1", "detach", "s1"));
    expect(harness.closeTab).not.toHaveBeenCalledWith("kernel-1", "kill", "s1");
    const tabs = useUi.getState().workspaces[0]?.panes[0]?.tabs ?? [];
    expect(tabs.find((candidate) => candidate.id === "t1")).toBeUndefined();
  });

  it("says a disconnected host is awaited without an alert or a focus change", async () => {
    mounted = mountPane();
    await act(async () => {
      await flush();
    });
    const before = document.activeElement;
    act(() => {
      useUi.setState({ sessions: useUi.getState().sessions.map((item) => ({ ...item, status: "disconnected" as const })) });
    });
    act(() => {
      (harness.xtermProps?.onAttachFailed as ((code: string) => void) | undefined)?.("not_found");
    });
    await act(async () => {
      await flush();
    });

    expect(alert()).toBeNull();
    const notice = mounted.container.querySelector('[data-testid="terminal-host-wait"]');
    expect(notice?.getAttribute("role")).toBe("status");
    expect(notice?.textContent).toContain("Disconnected from the host");
    expect(document.activeElement).toBe(before);
  });

  it("announces an ended terminal and focuses its close action", async () => {
    harness.listDurable.mockResolvedValue([{ id: "kernel-1", dead: true, cols: 80, rows: 24 }]);
    mounted = mountPane();
    await act(async () => {
      await flush();
    });
    act(() => {
      (harness.xtermProps?.onAttachFailed as ((code: string) => void) | undefined)?.("not_found");
    });
    await act(async () => {
      await flush();
    });

    expect(alert()?.textContent).toContain("The terminal process has ended");
    const close = alertButton("Close tab");
    expect(close).toBeDefined();
    expect(document.activeElement).toBe(close);
  });

  it("does not steal focus while the user is typing in an input", async () => {
    mounted = mountPane();
    await act(async () => {
      await flush();
    });
    const input = document.createElement("input");
    document.body.append(input);
    act(() => input.focus());

    deliverControl({
      tabId: "kernel-1",
      version: 1,
      sizeOwner: "me",
      subscribers: 1,
      viewers: 1,
      exited: true,
      cols: 80,
      rows: 24,
      gridRevision: 0,
    });

    expect(alert()?.textContent).toContain("The terminal process has ended");
    expect(document.activeElement).toBe(input);
  });

  it("does not steal focus for the ended-terminal overlay while typing", async () => {
    harness.listDurable.mockResolvedValue([{ id: "kernel-1", dead: true, cols: 80, rows: 24 }]);
    mounted = mountPane();
    await act(async () => {
      await flush();
    });
    const input = document.createElement("input");
    document.body.append(input);
    act(() => input.focus());

    act(() => {
      (harness.xtermProps?.onAttachFailed as ((code: string) => void) | undefined)?.("not_found");
    });
    await act(async () => {
      await flush();
    });

    expect(alert()?.textContent).toContain("The terminal process has ended");
    expect(document.activeElement).toBe(input);
  });

  it("places focus when a hidden pane showing the overlay becomes visible", async () => {
    mounted = mount(
      createElement(TerminalPane, {
        sessionId: "s1",
        title: "term",
        storeTabId: "t1",
        visible: false,
      }),
    );
    await act(async () => {
      await flush();
    });
    deliverControl({
      tabId: "kernel-1",
      version: 1,
      sizeOwner: "me",
      subscribers: 1,
      viewers: 1,
      exited: true,
      cols: 80,
      rows: 24,
      gridRevision: 0,
    });

    expect(alert()?.textContent).toContain("The terminal process has ended");
    expect(document.activeElement).not.toBe(alertButton("Close tab"));

    act(() => {
      mounted!.root.render(
        createElement(TerminalPane, {
          sessionId: "s1",
          title: "term",
          storeTabId: "t1",
          visible: true,
        }),
      );
    });

    expect(document.activeElement).toBe(alertButton("Close tab"));
  });

  it("does not re-steal focus on repeated control renders", async () => {
    mounted = mountPane();
    await act(async () => {
      await flush();
    });
    deliverControl({
      tabId: "kernel-1",
      version: 1,
      sizeOwner: "me",
      subscribers: 1,
      viewers: 1,
      exited: true,
      cols: 80,
      rows: 24,
      gridRevision: 0,
    });
    expect(document.activeElement).toBe(alertButton("Close tab"));

    const input = document.createElement("input");
    document.body.append(input);
    act(() => input.focus());

    deliverControl({
      tabId: "kernel-1",
      version: 2,
      sizeOwner: "me",
      subscribers: 2,
      viewers: 2,
      exited: true,
      cols: 80,
      rows: 24,
      gridRevision: 0,
    });

    expect(alert()?.textContent).toContain("The terminal process has ended");
    expect(document.activeElement).toBe(input);
  });

  it("shows a brief sync overlay when a hidden terminal becomes visible", async () => {
    mounted = mount(
      createElement(TerminalPane, {
        sessionId: "s1",
        title: "term",
        storeTabId: "t1",
        visible: false,
      }),
    );
    await act(async () => {
      await flush();
    });

    vi.useFakeTimers();
    try {
      await act(async () => {
        mounted!.root.render(
          createElement(TerminalPane, {
            sessionId: "s1",
            title: "term",
            storeTabId: "t1",
            visible: true,
          }),
        );
        await Promise.resolve();
      });
      expect(status("Switching terminal…")).not.toBeNull();

      act(() => {
        vi.advanceTimersByTime(650);
      });
      expect(status("Switching terminal…")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not show a switch overlay when fitting keeps the same size", async () => {
    harness.fitChanged = false;
    mounted = mount(
      createElement(TerminalPane, {
        sessionId: "s1",
        title: "term",
        storeTabId: "t1",
        visible: false,
      }),
    );
    await act(async () => {
      await flush();
    });

    act(() => {
      mounted!.root.render(
        createElement(TerminalPane, {
          sessionId: "s1",
          title: "term",
          storeTabId: "t1",
          visible: true,
        }),
      );
    });

    expect(status("Switching terminal…")).toBeNull();
  });
});
