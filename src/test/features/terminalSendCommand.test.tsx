/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, mount, waitForRendered, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  listLive: vi.fn(),
  write: vi.fn(),
  promptText: vi.fn(),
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
  sessionApi: { probeHostKey: vi.fn().mockResolvedValue({ state: "known" }) },
  terminalApi: {
    listLive: mocks.listLive,
    write: mocks.write,
    detach: vi.fn().mockResolvedValue(undefined),
    setVisible: vi.fn().mockResolvedValue(undefined),
  },
  fsApi: { write: vi.fn() },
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

vi.mock("../../ipc/env", () => ({
  clientId: () => "me",
  WEB: false,
}));

vi.mock("../../ui/dialogs", () => ({
  describeTarget: () => "",
  finishSave: vi.fn(),
  pickSavePath: vi.fn(),
  promptText: mocks.promptText,
  ask: vi.fn(),
}));

vi.mock("../../features/terminal/CommandBlockPanel", () => ({ CommandBlockPanel: () => null }));
vi.mock("../../features/terminal/TerminalKeysBar", () => ({ TerminalKeysBar: () => null }));

vi.mock("../../features/terminal/XtermView", async () => {
  const { useEffect, useRef } = await import("react");
  return {
    XtermView: (props: Record<string, unknown>) => {
      const onHandleRef = useRef(props.onHandle);
      const onAttachRef = useRef(props.onAttach);
      const registerSearchRef = useRef(props.registerSearch);
      onHandleRef.current = props.onHandle;
      onAttachRef.current = props.onAttach;
      registerSearchRef.current = props.registerSearch;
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
          paste: () => {},
          dimensions: () => ({ cols: 80, rows: 24 }),
        });
        (onAttachRef.current as ((id: string) => void) | undefined)?.("kernel-1");
        (registerSearchRef.current as ((api: unknown) => void) | undefined)?.({
          findNext: () => {},
          findPrevious: () => {},
          clear: () => {},
        });
      }, []);
      return <div data-testid="xterm-mock" />;
    },
  };
});

import { TerminalPane } from "../../features/terminal/TerminalPane";
import { useUi, type AppTab } from "../../app/store";

let mounted: MountedView | undefined;

function seedTab() {
  const tab: AppTab = {
    id: "t1",
    kind: "terminal",
    title: "web-01",
    sessionId: "s1",
    tabId: "kernel-1",
    closable: true,
  };
  useUi.setState({
    workspaces: [
      {
        id: "ws1",
        kind: "session",
        title: "web-01",
        sessionId: "s1",
        assetId: "asset-1",
        assetKind: "ssh",
        panes: [{ id: "p1", tabs: [tab], activeTabId: tab.id }],
        activePaneId: "p1",
        closable: true,
      },
    ],
    activeWorkspaceId: "ws1",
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
    toasts: [],
  });
}

function toastTexts(): string[] {
  return useUi.getState().toasts.map((t) => `${t.kind}:${t.text}`);
}

async function clickMenuItem(label: string): Promise<void> {
  const body = document.querySelector<HTMLElement>(".nx-terminal-body .relative");
  if (!body) throw new Error("terminal body not found");
  act(() => {
    body.dispatchEvent(
      new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 }),
    );
  });
  await flush();
  const item = [...document.querySelectorAll<HTMLElement>(".nx-menu .nx-menu-item")].find(
    (candidate) => candidate.textContent?.includes(label),
  );
  if (!item) throw new Error(`menu item ${label} not found`);
  await act(async () => {
    item.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  });
}

describe("TerminalPane truthful command-input send feedback", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    document.body.replaceChildren();
    mocks.listLive.mockResolvedValue([]);
    mocks.write.mockResolvedValue(undefined);
    mocks.promptText.mockResolvedValue("echo hi");
  });

  afterEach(() => {
    mounted?.unmount();
    mounted = undefined;
    useUi.setState({ toasts: [] });
  });

  it("shows the command-sent toast only after the write succeeds", async () => {
    seedTab();
    mounted = mount(
      createElement(TerminalPane, {
        sessionId: "s1",
        title: "web-01",
        storeTabId: "t1",
        resumeTabId: "kernel-1",
      }),
    );
    await flush();

    await clickMenuItem("Command input");
    await waitForRendered(() => expect(toastTexts()).toContain("success:Command sent"));

    expect(mocks.write).toHaveBeenCalledTimes(1);
    const [tabId, data] = mocks.write.mock.calls[0] as [string, Uint8Array];
    expect(tabId).toBe("kernel-1");
    expect(new TextDecoder().decode(data)).toBe("echo hi\n");
  });

  it("sends commands from a view whose size another device owns", async () => {
    seedTab();
    mocks.listLive.mockResolvedValue([
      {
        tabId: "kernel-1",
        sessionId: "s1",
        sessionName: "web-01",
        sessionKind: "ssh",
        cols: 80,
        rows: 24,
        sizeOwner: "other-device",
        subscribers: 2,
        viewers: 2,
        exited: false,
        lastOutputMsAgo: 0,
      },
    ]);
    mounted = mount(
      createElement(TerminalPane, {
        sessionId: "s1",
        title: "web-01",
        storeTabId: "t1",
        resumeTabId: "kernel-1",
      }),
    );
    await flush();

    await clickMenuItem("Command input");
    await waitForRendered(() => expect(toastTexts()).toContain("success:Command sent"));

    expect(mocks.write).toHaveBeenCalledTimes(1);
  });

  it("shows the real error when the write fails and does not show command-sent", async () => {
    seedTab();
    mocks.write.mockRejectedValue(new Error("boom"));
    mounted = mount(
      createElement(TerminalPane, {
        sessionId: "s1",
        title: "web-01",
        storeTabId: "t1",
        resumeTabId: "kernel-1",
      }),
    );
    await flush();

    await clickMenuItem("Command input");
    await waitForRendered(() =>
      expect(toastTexts().some((t) => t.startsWith("error:Failed to write to the terminal: "))).toBe(true),
    );

    expect(toastTexts().some((t) => t.includes("boom"))).toBe(true);
    expect(toastTexts()).not.toContain("success:Command sent");
  });
});
