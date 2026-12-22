/** @vitest-environment jsdom */

import { stubCoarsePointer } from "../lib/coarsePointer";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { declared, installCompiledCSS, styleRules } from "../lib/cssom";
import { click, flush, mount, waitFor, type MountedView } from "./reactTestUtils";

const harness = vi.hoisted(() => ({
  mac: false,
  web: false,
  previewActive: false,
  switchEncoding: vi.fn(),
  listLive: vi.fn(),
  sessionList: vi.fn(),
}));

vi.mock("../../app/platform", () => ({
  isMac: () => harness.mac,
  modHint: () => (harness.mac ? "⌘" : "Ctrl"),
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
    listLive: harness.listLive,
    write: vi.fn().mockResolvedValue(undefined),
    detach: vi.fn().mockResolvedValue(undefined),
    setVisible: vi.fn().mockResolvedValue(undefined),
    switchEncoding: harness.switchEncoding,
    claim: vi.fn().mockResolvedValue(null),
    exportLog: vi.fn().mockResolvedValue(0),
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

vi.mock("../../ipc/env", () => ({
  clientId: () => "me",
  get WEB() {
    return harness.web;
  },
}));

vi.mock("../../features/sharing/PreviewShareMenu", async () => {
  const { useEffect } = await import("react");
  return {
    PreviewShareMenu: (props: { openRequest?: number; onActiveChange?: (active: boolean) => void }) => {
      const { onActiveChange } = props;
      useEffect(() => onActiveChange?.(harness.previewActive), [onActiveChange]);
      return <div data-testid="preview-menu" data-open-request={props.openRequest} />;
    },
  };
});

vi.mock("../../ui/dialogs", () => ({
  describeTarget: () => "",
  finishSave: vi.fn(),
  pickSavePath: vi.fn(),
  promptText: vi.fn(),
  ask: vi.fn(),
  askChoice: vi.fn(),
}));

vi.mock("../../features/terminal/CommandBlockPanel", () => ({ CommandBlockPanel: () => null }));
vi.mock("../../features/terminal/TerminalKeysBar", () => ({ TerminalKeysBar: () => null }));

vi.mock("../../features/terminal/XtermView", async () => {
  const { useEffect, useRef } = await import("react");
  return {
    XtermView: (props: Record<string, unknown>) => {
      const onHandleRef = useRef(props.onHandle);
      const registerSearchRef = useRef(props.registerSearch);
      const onAttachRef = useRef(props.onAttach);
      onHandleRef.current = props.onHandle;
      registerSearchRef.current = props.registerSearch;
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
          fit: () => {},
          dimensions: () => ({ cols: 80, rows: 24 }),
        });
        (registerSearchRef.current as ((api: unknown) => void) | undefined)?.({
          findNext: () => {},
          findPrevious: () => {},
          clear: () => {},
        });
        (onAttachRef.current as ((id: string) => void) | undefined)?.("kernel-1");
      }, []);
      return <div className="h-full w-full min-h-0" />;
    },
  };
});

import { TerminalPane } from "../../features/terminal/TerminalPane";
import { useUi } from "../../app/store";
import { finishSave, pickSavePath } from "../../ui/dialogs";

let mounted: MountedView | undefined;

function keyDown(target: EventTarget, key: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
  act(() => {
    target.dispatchEvent(event);
  });
  return event;
}

function overflowButton(): HTMLButtonElement {
  const button = mounted?.container.querySelector<HTMLButtonElement>(
    'button[aria-label="More terminal actions"]',
  );
  if (!button) throw new Error("toolbar overflow button not found");
  return button;
}

function menuLabels(): string[] {
  return [...document.querySelectorAll('[role="menuitem"]')]
    .filter((el) => el.closest(".nx-submenu") === null)
    .map((b) => b.querySelector(".nx-menu-label")?.textContent ?? b.textContent ?? "");
}

function clickMenuItem(label: string): void {
  const item = [...document.querySelectorAll('[role="menuitem"]')].find((b) =>
    b.querySelector(".nx-menu-label")?.textContent?.includes(label),
  );
  if (!item) throw new Error(`menu item not found: ${label}`);
  click(item);
}

beforeEach(async () => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  harness.mac = false;
  harness.listLive.mockResolvedValue([]);
  harness.sessionList.mockImplementation(async () => useUi.getState().sessions);
  harness.switchEncoding.mockResolvedValue(undefined);
  vi.mocked(pickSavePath).mockResolvedValue(null);
  vi.mocked(finishSave).mockResolvedValue(null);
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
  harness.web = false;
  harness.previewActive = false;
});

async function remountWithPreview(active: boolean): Promise<void> {
  mounted?.unmount();
  harness.web = true;
  harness.previewActive = active;
  mounted = mount(createElement(TerminalPane, { sessionId: "s1", title: "term", storeTabId: "t1" }));
  await flush();
}

describe("terminal toolbar overflow", () => {
  it("keeps every command in the overflow menu on narrow screens", async () => {
    await flush();
    click(overflowButton());
    await flush();

    expect(menuLabels()).toEqual([
      "Search terminal content",
      "Quick select",
      "Voice input",
      "Session sidebar",
      "Previous command",
      "Next command",
      "Copy output of last command",
      "Generate command with AI",
      "Command list",
      "Broadcast to the current split panes",
      "Broadcast to all terminals",
      "Choose broadcast targets…",
      "Starting recording…",
      "Character encoding",
      "Persistent terminal component…",
      "Import offline component file…",
    ]);
    await waitFor(() =>
      expect(document.activeElement?.textContent).toContain("Search terminal content"),
    );
  });

  it("keeps the wide toolbar free of the encoding select", async () => {
    await flush();
    const toolbar = mounted!.container.querySelector(".nx-toolbar");
    if (!toolbar) throw new Error("toolbar not found");
    expect(toolbar.querySelector("select")).toBeNull();
    const encodingBadge = [...toolbar.querySelectorAll(".nx-badge")].find((b) =>
      /utf-8|gbk|gb18030|big5|latin1/.test(b.textContent ?? ""),
    );
    expect(encodingBadge).toBeUndefined();
    const search = toolbar.querySelector<HTMLButtonElement>('button[title^="Search terminal content"]');
    expect(search?.className).toContain("@max-[560px]:hidden");
    const blocks = [...toolbar.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes("Command list"),
    );
    expect(blocks?.className).toContain("@max-[560px]:hidden");
    expect(overflowButton().className).not.toContain("hidden");
  });

  it("opens terminal search from the overflow menu", async () => {
    await flush();
    click(overflowButton());
    await flush();
    clickMenuItem("Search terminal content");
    await flush();
    const input = mounted!.container.querySelector<HTMLInputElement>(
      'input[placeholder="Search terminal content…"]',
    );
    expect(input).not.toBeNull();
    await waitFor(() => expect(document.activeElement).toBe(input));
    expect(document.querySelector('[role="menu"]')).toBeNull();
  });

  it("switches encoding through the overflow submenu", async () => {
    await flush();
    click(overflowButton());
    await flush();
    clickMenuItem("Character encoding");
    await flush();

    const submenu = document.querySelector(".nx-submenu");
    expect(submenu).not.toBeNull();
    const labels = [...submenu!.querySelectorAll('[role="menuitem"]')].map(
      (b) => b.querySelector(".nx-menu-label")?.textContent,
    );
    expect(labels).toEqual(["utf-8", "gbk", "gb18030", "big5", "latin1"]);
    const current = [...submenu!.querySelectorAll('[role="menuitem"]')].find((b) =>
      b.textContent?.includes("Current"),
    );
    expect(current?.textContent).toContain("utf-8");

    clickMenuItem("gbk");
    await waitFor(() =>
      expect(harness.switchEncoding).toHaveBeenCalledWith("kernel-1", "gbk"),
    );
    expect(document.querySelector('[role="menu"]')).toBeNull();

    const badge = [...mounted!.container.querySelectorAll(".nx-toolbar .nx-badge")].find((b) =>
      b.textContent?.includes("gbk"),
    );
    expect(badge).not.toBeUndefined();
  });

  it("navigates the overflow menu with arrow keys and closes with Escape", async () => {
    await flush();
    click(overflowButton());
    await flush();
    await waitFor(() =>
      expect(document.activeElement?.textContent).toContain("Search terminal content"),
    );

    keyDown(document.activeElement as Element, "ArrowDown");
    await flush();
    expect(document.activeElement?.textContent).toContain("Quick select");

    keyDown(document.activeElement as Element, "ArrowUp");
    await flush();
    expect(document.activeElement?.textContent).toContain("Search terminal content");

    keyDown(document.activeElement as Element, "Escape");
    await flush();
    expect(document.querySelector('[role="menu"]')).toBeNull();
  });

  it("collapses the toolbar by pane width so the overflow button stays inside the pane", async () => {
    await flush();
    const pane = mounted!.container.querySelector(".nx-pane");
    expect(pane?.className).toContain("@container/term");

    const toolbar = mounted!.container.querySelector(".nx-toolbar");
    if (!toolbar) throw new Error("toolbar not found");
    const collapsible = [
      toolbar.querySelector('button[title^="Search terminal content"]'),
      toolbar.querySelector('button[title="Previous command"]'),
      toolbar.querySelector('button[title="Next command"]'),
      [...toolbar.querySelectorAll("button")].find((b) => b.textContent?.includes("Command list")),
      toolbar.querySelector(".nx-divider-v"),
    ];
    for (const el of collapsible) {
      expect(el?.className).toContain("@max-[560px]:hidden");
    }
    expect(overflowButton().className).not.toContain("hidden");

    const installed = await installCompiledCSS("src/styles.css");
    try {
      expect(
        declared(styleRules(installed), ".nx-toolbar", "overflow-x", "term (max-width: 560px)"),
      ).toBe("auto");
    } finally {
      installed.remove();
    }
  });

  it("offers the preview link in the overflow menu and opens the panel from it", async () => {
    await remountWithPreview(false);
    const panel = () => mounted!.container.querySelector('[data-testid="preview-menu"]')!;
    expect(panel().getAttribute("data-open-request")).toBe("0");
    click(overflowButton());
    await flush();
    expect(menuLabels()).toContain("Preview link");
    clickMenuItem("Preview link");
    await flush();
    expect(panel().getAttribute("data-open-request")).toBe("1");
    expect(mounted!.container.querySelector('[data-testid="preview-active-dot"]')).toBeNull();
  });

  it("keeps an active preview visible on the overflow button and in the menu", async () => {
    await remountWithPreview(true);
    expect(mounted!.container.querySelector('[data-testid="preview-active-dot"]')).not.toBeNull();
    click(overflowButton());
    await flush();
    const item = [...document.querySelectorAll('[role="menuitem"]')].find((b) =>
      b.querySelector(".nx-menu-label")?.textContent?.includes("Preview link"),
    );
    expect(item?.textContent).toContain("Sharing");
  });

  it("lists second-row status in the overflow menu and flags it on the button", async () => {
    expect(mounted!.container.querySelector('[data-testid="toolbar-status-dot"]')).toBeNull();
    act(() => {
      useUi.setState({
        sessions: useUi.getState().sessions.map((x) => (x.id === "s1" ? { ...x, staleConfig: true } : x)),
      });
    });
    await flush();
    expect(mounted!.container.querySelector('[data-testid="toolbar-status-dot"]')).not.toBeNull();
    click(overflowButton());
    await flush();
    expect(menuLabels()).toEqual(expect.arrayContaining(["The configuration was changed and takes effect after reconnecting", "Reconnect with the current configuration"]));
  });

  it("keeps the narrow toolbar to one row", async () => {
    const installed = await installCompiledCSS("src/styles.css");
    try {
      const rules = styleRules(installed);
      const narrow = "term (max-width: 560px)";
      expect(declared(rules, ".nx-toolbar.nx-term-toolbar", "flex-wrap", narrow)).toBe("nowrap");
      expect(declared(rules, ".nx-term-toolbar > .nx-toolbar-extra", "display", narrow)).toBe("none");
    } finally {
      installed.remove();
    }
  });

  it("folds the buttons into the menu at any width once the toolbar is collapsed", async () => {
    const toolbar = mounted!.container.querySelector(".nx-term-toolbar")!;
    for (const el of [
      toolbar.querySelector('button[title^="Search terminal content"]'),
      toolbar.querySelector('button[title="Previous command"]'),
      [...toolbar.querySelectorAll("button")].find((b) => b.textContent?.includes("Command list")),
      toolbar.querySelector('button[title^="Session sidebar"]'),
    ]) {
      expect(el?.classList.contains("nx-term-collapsible")).toBe(true);
    }
    const installed = await installCompiledCSS("src/styles.css");
    try {
      const rules = styleRules(installed);
      expect(declared(rules, ".nx-term-toolbar.is-collapsed .nx-term-collapsible", "display")).toBe("none");
      expect(declared(rules, ".nx-term-toolbar.is-collapsed > .nx-toolbar-extra", "display")).toBe("none");
      expect(declared(rules, ".nx-term-toolbar.is-collapsed .nx-term-more-dot", "display")).toBe("inline-block");
    } finally {
      installed.remove();
    }
  });

  it("does not offer the preview link when previews are unavailable", async () => {
    click(overflowButton());
    await flush();
    expect(menuLabels()).not.toContain("Preview link");
  });

  // The guard against a new pointer-only action: whatever the context menu can do must be offered on touch without it.
  it("offers every context menu action on touch without the context menu", async () => {
    const contextMenuOnly = [
      // Offered by the selection bar and the terminal's own link and address menus, which need a target under the finger.
      "Copy", "Paste selected text", "Ask AI about selection", "Search for the first line of the selection",
      // Offered by the pane's tab strip.
      "Split right", "Split down", "Close pane (keep tabs)",
    ];
    stubCoarsePointer();
    try {
      mounted?.unmount();
      mounted = mount(createElement(TerminalPane, { sessionId: "s1", title: "term", storeTabId: "t1" }));
      await flush();
      const terminal = mounted.container.querySelector(".nx-pane .relative.min-h-0.min-w-0.flex-1") ?? mounted.container.querySelector(".h-full.w-full.min-h-0")!;
      act(() => void terminal.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true })));
      await flush();
      const context = menuLabels();
      expect(context).toContain("Paste");
      keyDown(document.querySelector('[role="menu"]')!, "Escape");
      await flush();
      click(overflowButton());
      await flush();
      const overflow = menuLabels();
      const strip = (label: string) => label.replace(/…$/, "");
      const missing = context.map(strip).filter((label) => !overflow.map(strip).includes(label) && !contextMenuOnly.includes(label));
      expect(missing).toEqual([]);
      expect(overflow).toContain("Upload files or photos…");
      expect(overflow).toContain("Disconnect");
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
