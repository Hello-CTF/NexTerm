/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, mount, type MountedView } from "./reactTestUtils";
import { THROTTLE_RECOVERED_MS, THROTTLE_RESYNC_MS } from "../../features/terminal/terminalThrottle";

const harness = vi.hoisted(() => ({
  handlers: new Map<string, (payload: unknown) => void>(),
  resyncSubs: new Set<() => void>(),
  sessionList: vi.fn(),
  xtermProps: null as Record<string, unknown> | null,
}));

vi.mock("../../app/platform", () => ({
  isMac: () => false,
  modHint: () => "Ctrl",
  setMacPlatform: () => {},
  wailsDragRegionStyle: {},
  wailsNoDragRegionStyle: {},
  isWailsDragRegionTarget: () => false,
}));

vi.mock("../../ipc/commands", () => ({
  assetApi: {},
  dbApi: {},
  vaultApi: {},
  sessionApi: { connect: vi.fn(), reconnect: vi.fn(), disconnect: vi.fn(), list: harness.sessionList },
  terminalApi: {
    listLive: vi.fn().mockResolvedValue([]),
    write: vi.fn().mockResolvedValue(undefined),
    detach: vi.fn().mockResolvedValue(undefined),
    setVisible: vi.fn().mockResolvedValue(undefined),
  },
}));

vi.mock("../../ipc/webTransport", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/webTransport")>();
  return {
    ...actual,
    onEventsResync: (cb: () => void) => {
      harness.resyncSubs.add(cb);
      return () => harness.resyncSubs.delete(cb);
    },
  };
});

vi.mock("../../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/events")>();
  return {
    ...actual,
    listenEvent: vi.fn((topic: string, handler: (payload: unknown) => void) => {
      harness.handlers.set(topic, handler);
      return Promise.resolve(() => {});
    }),
    EVENTS: { terminalControl: "terminal://control", terminalThrottled: "terminal://throttled" },
  };
});

vi.mock("../../ipc/env", () => ({
  clientId: () => "me",
  TRANSPORT: "desktop",
  WEB: false,
  DESKTOP: true,
}));

vi.mock("../../ui/dialogs", () => ({
  describeTarget: () => "",
  finishSave: vi.fn(),
  pickSavePath: vi.fn(),
  promptText: vi.fn(),
  ask: vi.fn(),
}));

vi.mock("../../features/terminal/CommandBlockPanel", () => ({ CommandBlockPanel: () => null }));
vi.mock("../../features/terminal/TerminalKeysBar", () => ({ TerminalKeysBar: () => null }));

vi.mock("../../features/terminal/XtermView", async () => {
  const { useEffect, useRef } = await import("react");
  return {
    XtermView: (props: Record<string, unknown>) => {
      harness.xtermProps = props;
      const onHandleRef = useRef(props.onHandle);
      const onAttachRef = useRef(props.onAttach);
      onHandleRef.current = props.onHandle;
      onAttachRef.current = props.onAttach;
      const onChannelRef = useRef(props.onChannel);
      onChannelRef.current = props.onChannel;
      useEffect(() => {
        (onHandleRef.current as ((h: unknown) => void) | undefined)?.({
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
        (onAttachRef.current as ((id: string) => void) | undefined)?.("kernel-1");
        (onChannelRef.current as ((id: string) => void) | undefined)?.("a-1");
      }, []);
      return <div className="h-full w-full min-h-0" />;
    },
  };
});

import { TerminalPane } from "../../features/terminal/TerminalPane";
import { useUi } from "../../app/store";

let mounted: MountedView | undefined;

function badge(text: string): HTMLElement | null {
  return (
    [...(mounted?.container.querySelectorAll<HTMLElement>(".nx-badge") ?? [])].find((b) =>
      b.textContent?.includes(text),
    ) ?? null
  );
}

beforeEach(async () => {
  vi.clearAllMocks();
  harness.handlers.clear();
  document.body.replaceChildren();
  harness.sessionList.mockImplementation(async () => useUi.getState().sessions);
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
  mounted = mount(
    createElement(TerminalPane, { sessionId: "s1", title: "term", storeTabId: "t1" }),
  );
  await flush();
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.useRealTimers();
});

describe("terminal://throttled badge", () => {
  it("shows active on entry, stays active without recovery, recovered only on drain event", async () => {
    vi.useFakeTimers();
    await act(async () => {
      await flush();
    });
    const throttled = harness.handlers.get("terminal://throttled");
    expect(throttled).toBeDefined();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 8192, version: 1 });
    });
    expect(badge("Delivery delay")).not.toBeNull();

    await act(async () => {
      vi.advanceTimersByTime(60_000);
    });
    expect(badge("Delivery delay")).not.toBeNull();
    expect(badge("Output restored")).toBeNull();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 128, recovered: true, version: 2 });
    });
    expect(badge("Delivery delay")).toBeNull();
    expect(badge("Output restored")).not.toBeNull();

    await act(async () => {
      vi.advanceTimersByTime(THROTTLE_RECOVERED_MS + 100);
    });
    expect(badge("Output restored")).toBeNull();
  });

  it("recovers on the single tab-level recovered after both channels drain (real production sequence)", async () => {
    vi.useFakeTimers();
    await act(async () => {
      await flush();
    });
    const throttled = harness.handlers.get("terminal://throttled");

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 4096, version: 1 });
    });
    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "b-1", inflightBytes: 8192, version: 2 });
    });
    expect(badge("Delivery delay")).not.toBeNull();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "b-1", inflightBytes: 64, recovered: true, version: 3 });
    });
    expect(badge("Delivery delay")).toBeNull();
    expect(badge("Output restored")).not.toBeNull();
  });

  it("clears the whole set on discard/detach-style tab-level recovered", async () => {
    vi.useFakeTimers();
    await act(async () => {
      await flush();
    });
    const throttled = harness.handlers.get("terminal://throttled");

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 4096, version: 1 });
    });
    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "b-1", inflightBytes: 8192, version: 2 });
    });
    expect(badge("Delivery delay")).not.toBeNull();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 0, recovered: true, version: 3 });
    });
    expect(badge("Delivery delay")).toBeNull();
    expect(badge("Output restored")).not.toBeNull();
  });

  it("re-arms active on a new episode and ignores stale replayed events", async () => {
    vi.useFakeTimers();
    await act(async () => {
      await flush();
    });
    const throttled = harness.handlers.get("terminal://throttled");

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 8192, version: 1 });
    });
    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 128, recovered: true, version: 2 });
    });
    expect(badge("Output restored")).not.toBeNull();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 16384, version: 3 });
    });
    expect(badge("Output restored")).toBeNull();
    expect(badge("Delivery delay")).not.toBeNull();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 128, recovered: true, version: 2 });
    });
    expect(badge("Delivery delay")).not.toBeNull();
    expect(badge("Output restored")).toBeNull();
  });

  it("clears stale backlog on events resync and on channel reattach", async () => {
    vi.useFakeTimers();
    await act(async () => {
      await flush();
    });
    const throttled = harness.handlers.get("terminal://throttled");

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 8192, version: 1 });
    });
    expect(badge("Delivery delay")).not.toBeNull();

    act(() => {
      for (const cb of [...harness.resyncSubs]) cb();
    });
    await flush();
    expect(badge("Delivery delay")).toBeNull();
    expect(badge("Output restored")).toBeNull();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-2", inflightBytes: 8192, version: 2 });
    });
    expect(badge("Delivery delay")).not.toBeNull();

    act(() => {
      (harness.xtermProps?.onAttachInfo as ((info: unknown) => void) | undefined)?.({
        sizeOwner: "me",
        subscribers: 1,
        viewers: 1,
        exited: false,
      });
    });
    expect(badge("Delivery delay")).toBeNull();
    expect(badge("Output restored")).toBeNull();
  });

  it("accepts a genuine rewound episode after resync resets the version gate", async () => {
    vi.useFakeTimers();
    await act(async () => {
      await flush();
    });
    const throttled = harness.handlers.get("terminal://throttled");

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 4096, version: 1 });
    });
    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 128, recovered: true, version: 2 });
    });
    expect(badge("Output restored")).not.toBeNull();

    act(() => {
      for (const cb of [...harness.resyncSubs]) cb();
    });
    await flush();
    expect(badge("Output restored")).toBeNull();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 8192, version: 1 });
    });
    expect(badge("Delivery delay")).not.toBeNull();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 64, recovered: true, version: 2 });
    });
    expect(badge("Delivery delay")).toBeNull();
    expect(badge("Output restored")).not.toBeNull();
  });

  it("ignores throttle events for other tabs", async () => {
    vi.useFakeTimers();
    await act(async () => {
      await flush();
    });
    const throttled = harness.handlers.get("terminal://throttled");

    act(() => {
      throttled?.({ tabId: "someone-else", channelId: "a-1", inflightBytes: 8192, version: 1 });
    });
    expect(badge("Delivery delay")).toBeNull();
    expect(badge("Output restored")).toBeNull();
  });

  it("shows a neutral resync notice when this view's channel is dropped, not when another one is", async () => {
    vi.useFakeTimers();
    await act(async () => {
      await flush();
    });
    const throttled = harness.handlers.get("terminal://throttled");

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "b-1", inflightBytes: 0, resync: true, version: 1 });
    });
    expect(badge("重新同步")).toBeNull();

    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 8192, version: 2 });
    });
    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 0, resync: true, version: 4 });
    });
    // The detach's own recovery is older and must not replace the notice.
    act(() => {
      throttled?.({ tabId: "kernel-1", channelId: "a-1", inflightBytes: 0, recovered: true, version: 3 });
    });
    const notice = badge("Output is too fast; syncing the display");
    expect(notice).not.toBeNull();
    expect(notice?.className).not.toContain("amber");
    expect(badge("Delivery delay")).toBeNull();
    expect(badge("Output restored")).toBeNull();

    await act(async () => {
      vi.advanceTimersByTime(THROTTLE_RESYNC_MS + 100);
    });
    expect(badge("重新同步")).toBeNull();
  });
});
