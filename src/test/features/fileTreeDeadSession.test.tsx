/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { click, clickButton, deferred, flush, flushUntil, mount, setInputValue, waitForRendered, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  ask: vi.fn(),
  askChoice: vi.fn(),
  promptText: vi.fn(),
  pickLocalFile: vi.fn(),
  pickSavePath: vi.fn(),
  finishSave: vi.fn(),
  discardStaged: vi.fn(),
  roots: vi.fn(),
  list: vi.fn(),
  write: vi.fn(),
  rename: vi.fn(),
  chmod: vi.fn(),
  checksum: vi.fn(),
  mkdir: vi.fn(),
  remove: vi.fn(),
  upload: vi.fn(),
  download: vi.fn(),
  packDownload: vi.fn(),
  extract: vi.fn(),
  termWrite: vi.fn(),
  listLive: vi.fn(async (): Promise<Array<{ tabId: string; shell?: string }>> => []),
  copy: vi.fn(),
  lineExec: vi.fn(),
  connect: vi.fn(),
  connectLocal: vi.fn(),
  connectDevice: vi.fn(),
  knownHostAccept: vi.fn(),
  listenEvent: vi.fn(),
}));

vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return {
    ...actual,
    ask: mocks.ask,
    askChoice: mocks.askChoice,
    promptText: mocks.promptText,
    pickLocalFile: mocks.pickLocalFile,
    pickSavePath: mocks.pickSavePath,
    pickDownloadTarget: mocks.pickSavePath,
    finishSave: mocks.finishSave,
    discardStaged: mocks.discardStaged,
  };
});

vi.mock("../../ipc/commands", async (importOriginal) => {
  const { createCommandsMock } = await import("../helpers/mockCommands");
  return createCommandsMock(await importOriginal<typeof import("../../ipc/commands")>(), {
    fsApi: {
      watch: () => new Promise<never>(() => undefined),
      unwatch: async () => ({}),
      roots: mocks.roots,
      list: mocks.list,
      write: mocks.write,
      rename: mocks.rename,
      chmod: mocks.chmod,
      checksum: mocks.checksum,
      mkdir: mocks.mkdir,
      delete: mocks.remove,
      upload: mocks.upload,
      download: mocks.download,
      packDownload: mocks.packDownload,
      extract: mocks.extract,
    },
    sessionApi: {
      connect: mocks.connect,
      connectLocal: mocks.connectLocal,
      connectDevice: mocks.connectDevice,
      lineExec: mocks.lineExec,
    },
    terminalApi: { write: mocks.termWrite, listLive: mocks.listLive as never },
    assetApi: { knownHostAccept: mocks.knownHostAccept },
  });
});

vi.mock("../../ipc/events", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/events")>();
  return {
    ...actual,
    listenEvent: mocks.listenEvent,
    EVENTS: { ...actual.EVENTS, fsProgress: "fs://progress" },
  };
});

vi.mock("../../ui/clipboard", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/clipboard")>();
  return { ...actual, copyText: mocks.copy };
});

import { FileTree } from "../../features/files/FileTree";
import { resetCwdFollowForTest } from "../../features/files/cwdFollow";
import { registerTerminalBufferProbe } from "../../features/terminal/insertCommand";
import { useAwarenessStore } from "../../app/sessionAwarenessStore";
import { useUi, type AppTab } from "../../app/store";
import type { FileEntryDto } from "../../ipc/types";

const SID = "s1";
const GONE_HINT = "The connection is no longer valid. Reconnect to this host";

const NOT_FOUND = {
  code: "not_found",
  message: "The session does not exist or has been closed; refresh and try again",
  detail: { resource: "session" },
};
const PATH_NOT_FOUND = {
  code: "not_found",
  message: "The directory does not exist",
  detail: { resource: "path" },
};
const LEGACY_NOT_FOUND = { code: "not_found", message: "The resource returned by the old service does not exist" };

const CHANGED_HOST_KEY = {
  code: "host_key_pending",
  message: "SSH host key for 127.0.0.1:22 changed",
  detail: {
    host: "127.0.0.1",
    port: 22,
    keyType: "ssh-ed25519",
    fingerprint: "SHA256:new",
    key: "ZmFrZS1ob3N0LWtleQ==",
    changed: true,
    known: [{ keyType: "ssh-ed25519", fingerprint: "SHA256:old" }],
  },
};

const NEW_SESSION = {
  id: "s2",
  assetId: "asset-1",
  name: "web-01",
  kind: "ssh",
  status: "connected" as const,
  tabs: [],
  createdAt: 1,
};

const NEW_LOCAL_SESSION = {
  id: "s-local",
  assetId: null,
  name: "Local",
  kind: "local",
  status: "connected" as const,
  tabs: [],
  createdAt: 1,
};

const NEW_DEVICE_SESSION = {
  id: "s-dev",
  assetId: "device/d-1",
  name: "build-box",
  kind: "device",
  status: "connected" as const,
  tabs: [],
  createdAt: 1,
};

function entry(name: string, kind: string): FileEntryDto {
  return {
    name,
    path: `~/${name}`,
    kind,
    size: kind === "dir" ? 4096 : 10,
    mode: kind === "dir" ? "755" : "644",
    owner: "u",
    group: "u",
    mtime: 1,
    symlinkTarget: null,
  };
}

const ENTRIES = [entry("a.txt", "file"), entry("sub", "dir")];

let mounted: MountedView | undefined;

function seedWorkspace(options: { assetId?: string; assetKind?: string; title?: string } = {}): void {
  const title = options.title ?? "web-01";
  const kind = options.assetKind ?? (options.assetId ? "ssh" : "local");
  const tab: AppTab = {
    id: "t1",
    kind: "terminal",
    title,
    sessionId: SID,
    closable: true,
  };
  useUi.setState({
    workspaces: [
      {
        id: "ws1",
        kind: "session",
        title,
        sessionId: SID,
        assetId: options.assetId,
        assetKind: kind,
        panes: [{ id: "p1", tabs: [tab], activeTabId: tab.id }],
        activePaneId: "p1",
        closable: true,
      },
    ],
    activeWorkspaceId: "ws1",
    sessions: [
      {
        id: SID,
        assetId: options.assetId ?? null,
        name: title,
        kind,
        status: "connected",
        tabs: [],
        createdAt: 0,
      },
    ],
    leftOpen: true,
    leftWidth: 260,
    toasts: [],
  });
}

function workspaceSessionId(): string | undefined {
  return useUi.getState().workspaces.find((w) => w.id === "ws1")?.sessionId;
}

function TreeFromStore() {
  const sessionId = useUi((s) => s.workspaces.find((w) => w.id === "ws1")?.sessionId ?? null);
  return sessionId ? createElement(FileTree, { sessionId }) : null;
}

function mountTree(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(createElement(QueryClientProvider, { client }, createElement(TreeFromStore)));
}

function button(label: string): HTMLButtonElement | undefined {
  return [...(mounted?.container.querySelectorAll("button") ?? [])].find(
    (b) => b.textContent?.trim() === label,
  );
}

// barMenuItem opens the file bar's ⋯ menu and returns its item for label.
function barMenuItem(label: string): HTMLButtonElement | undefined {
  const more = mounted?.container.querySelector<HTMLButtonElement>('button[aria-label="More file actions"]');
  if (!more) return undefined;
  click(more);
  return [...(mounted?.container.querySelectorAll<HTMLButtonElement>('[role="menuitem"]') ?? [])].find((item) =>
    item.textContent?.startsWith(label),
  );
}

function toolbarButton(ariaLabel: string): HTMLButtonElement | undefined {
  return (
    mounted?.container.querySelector<HTMLButtonElement>(`button[aria-label="${ariaLabel}"]`) ??
    undefined
  );
}

function toastTexts(): string {
  return useUi
    .getState()
    .toasts.map((t) => t.text)
    .join("\n");
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  window.localStorage.clear();
  resetCwdFollowForTest();
  // The backend reports the terminals idle, so writing into the current terminal needs no confirmation.
  const idle = { state: "idle" as const, seen: true, notable: false, version: 1 };
  useAwarenessStore.setState({ byTabId: new Map([["k1", idle], ["k2", idle]]) });
  mocks.askChoice.mockResolvedValue(null);
  mocks.roots.mockResolvedValue({
    pathStyle: "unknown",
    roots: [],
    homePath: null,
    supported: false,
  });
  mocks.list.mockRejectedValue(NOT_FOUND);
  mocks.lineExec.mockResolvedValue(undefined);
  mocks.copy.mockResolvedValue(undefined);
  mocks.connect.mockResolvedValue(NEW_SESSION);
  mocks.connectLocal.mockResolvedValue(NEW_LOCAL_SESSION);
  mocks.knownHostAccept.mockResolvedValue(undefined);
  mocks.ask.mockResolvedValue(false);
  mocks.promptText.mockResolvedValue(null);
  mocks.listenEvent.mockReturnValue(Promise.resolve(() => {}));
  useUi.setState({
    workspaces: [],
    activeWorkspaceId: null,
    sessions: [],
    leftOpen: true,
    leftWidth: 260,
    toasts: [],
  });
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("FileTree deleted session", () => {
  it("after automatic reconnect fails, shows the real cause and a manual reconnect action, omits the ineffective retry action, and explains disabled toolbar actions", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.connect.mockRejectedValue(new Error("dial tcp: connection refused"));
    mounted = mountTree();

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("The connection is no longer valid"));
    expect(mounted.container.textContent).not.toContain("refresh and try again");
    expect(button("Reconnect to this host")).toBeDefined();
    expect(button("Retry")).toBeUndefined();
    for (const ariaLabel of ["Refresh file list", "Upload to current directory"]) {
      const btn = toolbarButton(ariaLabel);
      expect(btn?.disabled, ariaLabel).toBe(true);
      expect(btn?.title, ariaLabel).toBe(GONE_HINT);
    }
    for (const label of ["New file", "New folder", "Upload files…"]) {
      const item = barMenuItem(label);
      expect(item?.disabled, label).toBe(true);
      expect(item?.textContent, label).toContain(GONE_HINT);
    }
    expect(barMenuItem("Collapse all directories")?.disabled).toBe(false);
    await waitForRendered(() => expect(mocks.connect).toHaveBeenCalledTimes(1));
    expect(mocks.connect).toHaveBeenCalledWith("asset-1", false);
    await flush();
    expect(mocks.connect).toHaveBeenCalledTimes(1);
  });

  it("automatically reconnects once after detecting a dead session: fresh connect synchronizes the workspace session, reuses and loads the tree, and avoids duplicate workspaces/sessions", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.list.mockImplementation((sid: string) =>
      sid === SID ? Promise.reject(NOT_FOUND) : Promise.resolve(ENTRIES.map((e) => ({ ...e }))),
    );
    mounted = mountTree();

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("a.txt"));
    expect(mocks.connect).toHaveBeenCalledWith("asset-1", false);
    expect(mocks.connect).toHaveBeenCalledTimes(1);
    expect(mocks.list).toHaveBeenCalledWith("s2", "~", expect.any(AbortSignal));
    expect(workspaceSessionId()).toBe("s2");
    const st = useUi.getState();
    expect(st.workspaces).toHaveLength(1);
    expect(st.sessions.filter((s) => s.id === "s2")).toHaveLength(1);
    expect(st.sessions.some((s) => s.id === SID)).toBe(false);
    expect(st.sessions).toHaveLength(1);
    expect(toastTexts()).toContain("Reconnected");
    expect(toolbarButton("Upload to current directory")?.disabled).toBe(false);
  });

  it("accepting a host-key change records it, reconnects automatically, and reloads the tree for the new session", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.connect.mockRejectedValueOnce(CHANGED_HOST_KEY);
    mocks.ask.mockResolvedValue(true);
    mocks.list.mockImplementation((sid: string) =>
      sid === SID ? Promise.reject(NOT_FOUND) : Promise.resolve(ENTRIES.map((e) => ({ ...e }))),
    );
    mounted = mountTree();

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("a.txt"));
    expect(mocks.knownHostAccept).toHaveBeenCalledWith("127.0.0.1", 22, "ssh-ed25519", "SHA256:new", "ZmFrZS1ob3N0LWtleQ==");
    expect(mocks.connect).toHaveBeenCalledTimes(2);
    expect(workspaceSessionId()).toBe("s2");
    expect(useUi.getState().workspaces).toHaveLength(1);
  });

  it("synchronizes only workspaces tracking the old session when updateTab retargets a session", () => {
    const tab: AppTab = { id: "t1", kind: "files", title: "Files", sessionId: SID, closable: true };
    useUi.setState({
      workspaces: [
        {
          id: "ws1",
          kind: "session",
          title: "web-01",
          sessionId: "other",
          panes: [{ id: "p1", tabs: [tab], activeTabId: tab.id }],
          activePaneId: "p1",
          closable: true,
        },
      ],
      sessions: [],
      toasts: [],
    });
    useUi.getState().updateTab("t1", { sessionId: "s2" });
    expect(useUi.getState().workspaces[0]?.sessionId).toBe("other");
    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs[0]?.sessionId).toBe("s2");
  });

  it("reconnects only once more when the new session is also deleted, then stops without looping", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mounted = mountTree();

    await waitForRendered(() => expect(mocks.connect).toHaveBeenCalledTimes(2));
    await flush();
    expect(mocks.connect).toHaveBeenCalledTimes(2);
    expect(workspaceSessionId()).toBe("s2");
    expect(mounted!.container.textContent).toContain("The connection is no longer valid");
    expect(button("Reconnect to this host")).toBeDefined();
  });

  it("shows a reconnecting state and disables the button during automatic reconnect, then restores the manual button after failure", async () => {
    seedWorkspace({ assetId: "asset-1" });
    const pending = deferred<unknown>();
    mocks.connect.mockReturnValue(pending.promise);
    mounted = mountTree();

    await flushUntil(() => button("Reconnecting…") !== undefined);
    expect(button("Reconnecting…")?.disabled).toBe(true);
    expect(mocks.connect).toHaveBeenCalledTimes(1);

    pending.reject(new Error("dial tcp: connection refused"));
    await flushUntil(() => button("Reconnect to this host") !== undefined);
    expect(toastTexts()).toContain("Reconnect failed");
    expect(mocks.connect).toHaveBeenCalledTimes(1);
  });

  it("canceling host-key change confirmation does not trust or retry, preserves the workspace session, and retries only after a manual click", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.connect.mockRejectedValue(CHANGED_HOST_KEY);
    mounted = mountTree();

    await waitForRendered(() => expect(mocks.ask).toHaveBeenCalledTimes(1));
    expect(String(mocks.ask.mock.calls[0]?.[0])).toContain("The key of host 127.0.0.1:22 has changed");
    await waitForRendered(() => expect(toastTexts()).toContain("Reconnect canceled"));
    expect(mocks.knownHostAccept).not.toHaveBeenCalled();
    expect(mocks.connect).toHaveBeenCalledTimes(1);
    expect(workspaceSessionId()).toBe(SID);
    expect(mounted.container.textContent).toContain("The connection is no longer valid");

    clickButton(mounted.container, "Reconnect to this host");

    await waitForRendered(() => expect(mocks.ask).toHaveBeenCalledTimes(2));
    await waitForRendered(() => expect(mocks.connect).toHaveBeenCalledTimes(2));
  });

  it("automatic reconnect failure: reports the real error, preserves the workspace session, and recovers after a successful manual retry", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.connect.mockRejectedValue(new Error("dial tcp 127.0.0.1:22: connect: connection refused"));
    mounted = mountTree();

    await waitForRendered(() => expect(toastTexts()).toContain("Reconnect failed"));
    expect(toastTexts()).toContain("Cannot connect to the target host");
    expect(workspaceSessionId()).toBe(SID);
    expect(mounted.container.textContent).toContain("The connection is no longer valid");
    expect(mocks.connect).toHaveBeenCalledTimes(1);

    clickButton(mounted.container, "Reconnect to this host");

    await waitForRendered(() => expect(mocks.connect).toHaveBeenCalledTimes(2));
    await waitForRendered(() => expect(button("Reconnect to this host")).toBeDefined());

    mocks.connect.mockResolvedValue(NEW_SESSION);
    mocks.list.mockImplementation((sid: string) =>
      sid === SID ? Promise.reject(NOT_FOUND) : Promise.resolve(ENTRIES.map((e) => ({ ...e }))),
    );
    clickButton(mounted.container, "Reconnect to this host");

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("a.txt"));
    expect(mocks.connect).toHaveBeenCalledTimes(3);
    expect(workspaceSessionId()).toBe("s2");
  });

  it("local sessions without assets automatically fall back to connectLocal and synchronize the workspace session", async () => {
    seedWorkspace();
    mocks.list.mockImplementation((sid: string) =>
      sid === SID ? Promise.reject(NOT_FOUND) : Promise.resolve(ENTRIES.map((e) => ({ ...e }))),
    );
    mounted = mountTree();

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("a.txt"));
    expect(mocks.connectLocal).toHaveBeenCalledTimes(1);
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(workspaceSessionId()).toBe("s-local");
  });

  it("dead sessions in device workspaces automatically reconnect through the device connection and synchronize the workspace session", async () => {
    seedWorkspace({ assetId: "device/d-1", assetKind: "device", title: "build-box" });
    mocks.connectDevice.mockResolvedValue(NEW_DEVICE_SESSION);
    mocks.list.mockImplementation((sid: string) =>
      sid === SID ? Promise.reject(NOT_FOUND) : Promise.resolve(ENTRIES.map((e) => ({ ...e }))),
    );
    mounted = mountTree();

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("a.txt"));
    expect(mocks.connectDevice).toHaveBeenCalledWith("d-1", "build-box");
    expect(mocks.connectDevice).toHaveBeenCalledTimes(1);
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(mocks.connectLocal).not.toHaveBeenCalled();
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(workspaceSessionId()).toBe("s-dev");
    expect(useUi.getState().sessions.filter((s) => s.id === "s-dev")).toHaveLength(1);
    expect(toastTexts()).toContain("Reconnected");
  });

  it("reports the real missing-asset error for an ssh asset that no longer exists instead of blindly retrying", async () => {
    seedWorkspace({ assetId: "asset-gone" });
    mocks.connect.mockRejectedValue({ code: "not_found", message: "The asset does not exist" });
    mounted = mountTree();

    await waitForRendered(() => expect(toastTexts()).toContain("Reconnect failed"));
    expect(toastTexts()).toContain("Reconnect failed: The asset does not exist");
    expect(mocks.connect).toHaveBeenCalledWith("asset-gone", false);
    await flush();
    expect(mocks.connect).toHaveBeenCalledTimes(1);
    expect(workspaceSessionId()).toBe(SID);
  });
});

describe("FileTree transient file errors", () => {
  it("preserves the real error and retry action, leaves the toolbar enabled, recovers after a successful retry, and does not suggest reconnecting", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.list.mockRejectedValueOnce({ code: "sftp", message: "The host did not respond within the time limit" });
    mocks.list.mockResolvedValue(ENTRIES.map((e) => ({ ...e })));
    mounted = mountTree();

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("The host did not respond within the time limit"));
    expect(button("Retry")).toBeDefined();
    expect(button("Reconnect to this host")).toBeUndefined();
    for (const ariaLabel of ["Refresh file list", "Upload to current directory"]) {
      expect(toolbarButton(ariaLabel)?.disabled, ariaLabel).toBe(false);
    }
    for (const label of ["New file", "New folder"]) {
      expect(barMenuItem(label)?.disabled, label).toBe(false);
    }

    clickButton(mounted.container, "Retry");

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("a.txt"));
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(mocks.connectLocal).not.toHaveBeenCalled();
    await flush();
    expect(button("Retry")).toBeUndefined();
  });
});

const WINDOWS_ROOTS = {
  pathStyle: "windows" as const,
  roots: [
    { path: "C:/", label: "C:" },
    { path: "D:/", label: "D:" },
  ],
  homePath: "C:/Users/test",
  supported: true,
};

function windowsEntry(path: string, kind = "dir"): FileEntryDto {
  const name = path.split("/").filter(Boolean).pop() ?? path;
  return { ...entry(name, kind), path };
}

function treeItem(path: string): HTMLElement | undefined {
  return [...(mounted?.container.querySelectorAll<HTMLElement>('[role="treeitem"]') ?? [])].find(
    (row) => row.getAttribute("title") === path,
  );
}

function pressEnter(element: HTMLInputElement): void {
  act(() => {
    element.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  });
}

function openBlankMenu(): void {
  const tree = mounted?.container.querySelector('[role="tree"]');
  if (!tree) throw new Error("tree not found");
  act(() => {
    tree.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
  });
}

function menuLabels(): string[] {
  return [...(mounted?.container.querySelectorAll('[role="menuitem"]') ?? [])].map(
    (item) => item.textContent ?? "",
  );
}

describe("FileTree Windows roots and navigation", () => {
  it("keeps the computer container virtual and excludes file and terminal operations", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.roots.mockResolvedValue(WINDOWS_ROOTS);
    mocks.list.mockResolvedValue([]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem("C:/")).toBeDefined());
    expect(treeItem("D:/")).toBeDefined();

    mocks.list.mockClear();
    expect(toolbarButton("Upload to current directory")?.disabled).toBe(true);
    for (const label of ["New file", "New folder", "Upload files…", "Upload folder…"]) {
      expect(barMenuItem(label)?.disabled, label).toBe(true);
    }
    openBlankMenu();
    const labels = menuLabels();
    expect(labels.some((label) => label.includes("Refresh"))).toBe(true);
    for (const forbidden of ["Upload", "New", "Delete", "Open in new terminal", "Open in the current terminal"]) {
      expect(labels.some((label) => label.includes(forbidden)), forbidden).toBe(false);
    }
    await flush();
    expect(mocks.list).not.toHaveBeenCalled();
  });

  it("expands drives independently and isolates a missing path to its own drive", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.roots.mockResolvedValue(WINDOWS_ROOTS);
    mocks.list.mockImplementation((_sid: string, path: string) => {
      if (path === "C:/") return Promise.resolve([windowsEntry("C:/Windows")]);
      if (path === "D:/") return Promise.reject(PATH_NOT_FOUND);
      return Promise.resolve([]);
    });
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem("D:/")).toBeDefined());

    click(treeItem("C:/")!);
    await waitForRendered(() => expect(treeItem("C:/Windows")).toBeDefined());
    click(treeItem("D:/")!);
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("The directory does not exist"));

    expect(treeItem("C:/Windows")).toBeDefined();
    expect(treeItem("D:/")).toBeDefined();
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(toolbarButton("Refresh file list")?.disabled).toBe(false);
    expect(button("Reconnect to this host")).toBeUndefined();
    expect(button("Retry")).toBeDefined();

    mocks.list.mockImplementation((_sid: string, path: string) => {
      if (path === "C:/") return Promise.resolve([windowsEntry("C:/Windows")]);
      if (path === "D:/") return Promise.resolve([windowsEntry("D:/Project")]);
      return Promise.resolve([]);
    });
    clickButton(mounted.container, "Retry");
    await waitForRendered(() => expect(treeItem("D:/Project")).toBeDefined());
    expect(treeItem("C:/Windows")).toBeDefined();
  });

  it("normalizes a bare drive and rejects drive-relative input with an absolute-path hint", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.roots.mockResolvedValue(WINDOWS_ROOTS);
    mocks.list.mockResolvedValue([]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem("D:/")).toBeDefined());

    click(toolbarButton("Go to path")!);
    let input = mounted.container.querySelector<HTMLInputElement>(".nx-pathbar input");
    expect(input).not.toBeNull();
    setInputValue(input!, "D:");
    pressEnter(input!);
    await waitForRendered(() => expect(mocks.list).toHaveBeenCalledWith(SID, "D:/", expect.any(AbortSignal)));

    click(toolbarButton("Parent directory This PC")!);
    click(toolbarButton("Go to path")!);
    input = mounted.container.querySelector<HTMLInputElement>(".nx-pathbar input");
    setInputValue(input!, "D:relative");
    pressEnter(input!);
    await waitForRendered(() => expect(toastTexts()).toContain("an absolute path is required"));
    expect(mocks.list.mock.calls.map((call) => call[1])).not.toContain("D:relative");
  });

  it("treats an unclassified not_found as an ordinary error without automatic or manual reconnect", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.list.mockRejectedValue(LEGACY_NOT_FOUND);
    mounted = mountTree();

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("The resource returned by the old service does not exist"));
    await flush();
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(mounted.container.textContent).not.toContain("The connection is no longer valid");
    expect(button("Retry")).toBeDefined();
    expect(button("Reconnect to this host")).toBeUndefined();
    expect(toolbarButton("Refresh file list")?.disabled).toBe(false);
  });

  it("treats a path not_found as a local error without reconnect or global disabling", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.list.mockRejectedValue(PATH_NOT_FOUND);
    mounted = mountTree();

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("The directory does not exist"));
    await flush();
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(button("Retry")).toBeDefined();
    expect(button("Reconnect to this host")).toBeUndefined();
    expect(toolbarButton("Refresh file list")?.disabled).toBe(false);
  });

  it("follows a Windows terminal cwd out of the computer container", async () => {
    seedWorkspace({ assetId: "asset-1" });
    useUi.getState().updateTab("t1", { tabId: "k1" });
    mocks.roots.mockResolvedValue(WINDOWS_ROOTS);
    mocks.list.mockResolvedValue([]);
    let control: ((payload: unknown) => void) | undefined;
    mocks.listenEvent.mockImplementation((topic: string, handler: (payload: unknown) => void) => {
      if (topic === "terminal://control") control = handler;
      return Promise.resolve(() => {});
    });
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem("D:/")).toBeDefined());

    act(() => {
      control?.({ tabId: "k1", version: 1, cwd: "D:/Project" });
    });
    await waitForRendered(() => expect(mocks.list).toHaveBeenCalledWith(SID, "D:/Project"));
    await waitForRendered(() =>
      expect(mounted!.container.querySelector('.nx-path-crumb[title="D:/Project"]')).not.toBeNull(),
    );
  });

  it("keeps a UNC share as the parent boundary before returning to the computer", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.roots.mockResolvedValue(WINDOWS_ROOTS);
    mocks.list.mockResolvedValue([]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem("D:/")).toBeDefined());

    click(toolbarButton("Go to path")!);
    const input = mounted.container.querySelector<HTMLInputElement>(".nx-pathbar input");
    setInputValue(input!, String.raw`\\server\share\dir`);
    pressEnter(input!);
    await waitForRendered(() => expect(mocks.list).toHaveBeenCalledWith(SID, "//server/share/dir", expect.any(AbortSignal)));

    click(toolbarButton("Parent directory //server/share")!);
    await waitForRendered(() => expect(mocks.list).toHaveBeenCalledWith(SID, "//server/share", expect.any(AbortSignal)));
    click(toolbarButton("Parent directory This PC")!);
    await waitForRendered(() => expect(treeItem("D:/")).toBeDefined());
    expect(mocks.list.mock.calls.map((call) => call[1])).not.toContain("//server");
  });

  it.each([
    {
      dir: "D:/Project [x]/child's dir",
      command: "Set-Location -LiteralPath 'D:/Project [x]/child''s dir'",
    },
    {
      dir: "//server/share/Project [x]/child's dir",
      command: "Set-Location -LiteralPath '//server/share/Project [x]/child''s dir'",
    },
  ])("uses ExecLine with a literal PowerShell path for the current WinRM terminal: $dir", async ({ dir, command }) => {
    seedWorkspace({ assetId: "asset-1", assetKind: "winrm", title: "windows" });
    useUi.getState().updateTab("t1", { tabId: "k1" });
    mocks.list.mockResolvedValue([windowsEntry(dir)]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem(dir)).toBeDefined());

    act(() => {
      treeItem(dir)!.dispatchEvent(
        new MouseEvent("contextmenu", { bubbles: true, cancelable: true }),
      );
    });
    await waitForRendered(() => expect(menuLabels().some((label) => label.includes("Open in the current terminal"))).toBe(true));
    const item = [...mounted.container.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
      (candidate) => candidate.textContent?.includes("Open in the current terminal"),
    );
    click(item!);
    await flush();

    expect(mocks.lineExec).toHaveBeenCalledWith("k1", command);
    expect(mocks.termWrite).not.toHaveBeenCalled();
  });
});

describe("FileTree without an answer", () => {
  const setStatus = (status: "connected" | "connecting" | "reconnecting" | "disconnected" | "failed" | undefined) =>
    act(() =>
      useUi.setState((state) => ({
        sessions: status === undefined ? [] : state.sessions.map((session) => ({ ...session, status })),
      })),
    );
  const loading = () => mounted!.container.querySelector('[role="status"][aria-label="Loading"]') !== null;

  it.each(["listing", "roots"] as const)("refresh gives up on a %s the host never answers and reads again", async (hung) => {
    seedWorkspace({ assetId: "asset-1" });
    let signal: AbortSignal | undefined;
    const never = (...args: unknown[]) => {
      signal = args[args.length - 1] as AbortSignal;
      return new Promise(() => undefined);
    };
    mocks.list.mockResolvedValue(ENTRIES);
    (hung === "roots" ? mocks.roots : mocks.list).mockImplementationOnce(never);
    mounted = mountTree();
    await waitForRendered(() => expect(signal).toBeDefined());
    expect(loading()).toBe(true);

    click(toolbarButton("Refresh file list")!);
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("a.txt"));
    expect(signal!.aborted).toBe(true);
    expect(loading()).toBe(false);
  });

  it.each(["disconnected", "failed"] as const)("offers to reconnect a %s session whose roots never loaded, without doing it by itself", async (status) => {
    seedWorkspace({ assetId: "asset-1" });
    setStatus(status);
    mounted = mountTree();
    await flush();
    expect(loading()).toBe(false);
    expect(mounted.container.textContent).toContain("The connection is no longer valid");
    expect(mounted.container.textContent).not.toContain("This directory is empty");
    expect(mocks.connect).not.toHaveBeenCalled();

    mocks.list.mockResolvedValue(ENTRIES);
    click(button("Reconnect to this host")!);
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("a.txt"));
    expect(mocks.connect).toHaveBeenCalledTimes(1);
  });

  it.each([undefined, "connecting", "reconnecting"] as const)("keeps loading while the session is %s", async (status) => {
    seedWorkspace({ assetId: "asset-1" });
    setStatus(status);
    mounted = mountTree();
    await flush();
    expect(loading()).toBe(true);
    expect(button("Reconnect to this host")).toBeUndefined();
  });
});

describe("FileTree roots errors", () => {
  it("waits for the session to be connected before requesting roots", async () => {
    seedWorkspace({ assetId: "asset-1" });
    act(() =>
      useUi.setState((state) => ({
        sessions: state.sessions.map((session) => ({ ...session, status: "connecting" as const })),
      })),
    );
    mocks.roots.mockResolvedValue(WINDOWS_ROOTS);
    mocks.list.mockResolvedValue([]);
    mounted = mountTree();
    await flush();
    expect(mocks.roots).not.toHaveBeenCalled();

    act(() =>
      useUi.setState((state) => ({
        sessions: state.sessions.map((session) => ({ ...session, status: "connected" as const })),
      })),
    );
    await waitForRendered(() => expect(mocks.roots).toHaveBeenCalledTimes(1));
  });

  it("keeps a manual recovery action visible when the roots query loses the session", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.roots.mockRejectedValue(NOT_FOUND);
    mocks.list.mockResolvedValue([]);
    mocks.connect.mockRejectedValue(new Error("dial tcp: connection refused"));
    mounted = mountTree();

    await waitForRendered(() => expect(mocks.connect).toHaveBeenCalledTimes(1));
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("The connection is no longer valid"));
    expect(button("Reconnect to this host")).toBeDefined();
  });

  it("loads Windows roots after the initial roots request fails and manual retry succeeds", async () => {
    seedWorkspace({ assetId: "asset-1" });
    mocks.roots
      .mockRejectedValueOnce({ code: "sftp", message: "Too many directories are watched" })
      .mockResolvedValue(WINDOWS_ROOTS);
    mocks.list.mockResolvedValue([]);
    mounted = mountTree();

    await waitForRendered(() => expect(mounted!.container.textContent).toContain("Too many directories are watched"));
    clickButton(mounted.container, "Retry");

    await waitForRendered(() => expect(treeItem("C:/")).toBeDefined());
    expect(treeItem("D:/")).toBeDefined();
    expect(mocks.roots).toHaveBeenCalledTimes(2);
    expect(mocks.connect).not.toHaveBeenCalled();
    expect(mounted.container.textContent).not.toContain("Too many directories are watched");
  });
});

describe("FileTree new WinRM terminal navigation", () => {
  it("uses ExecLine after the new line tab attaches instead of pending terminal input", async () => {
    seedWorkspace({ assetId: "asset-1", assetKind: "winrm", title: "windows" });
    useUi.getState().updateTab("t1", { tabId: "k1" });
    mocks.list.mockResolvedValue([windowsEntry("D:/Project")]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem("D:/Project")).toBeDefined());

    act(() => {
      treeItem("D:/Project")!.dispatchEvent(
        new MouseEvent("contextmenu", { bubbles: true, cancelable: true }),
      );
    });
    await waitForRendered(() => expect(menuLabels().some((label) => label.includes("Open in new terminal"))).toBe(true));
    const item = [...mounted.container.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
      (candidate) => candidate.textContent?.includes("Open in new terminal"),
    );
    click(item!);

    await waitForRendered(() =>
      expect(
        useUi.getState().workspaces[0]?.panes[0]?.tabs.filter((tab) => tab.kind === "terminal"),
      ).toHaveLength(2),
    );
    const newTab = useUi
      .getState()
      .workspaces[0]?.panes[0]?.tabs.find((tab) => tab.kind === "terminal" && tab.id !== "t1");
    expect(newTab?.pendingDirectory).toBeUndefined();
    act(() => {
      useUi.getState().updateTab(newTab!.id, { tabId: "k2" });
    });

    await waitForRendered(() =>
      expect(mocks.lineExec).toHaveBeenCalledWith("k2", "Set-Location -LiteralPath 'D:/Project'"),
    );
    expect(mocks.termWrite).not.toHaveBeenCalled();
  });
});

describe("FileTree shell-aware terminal navigation", () => {
  beforeEach(() => mocks.termWrite.mockResolvedValue(undefined));

  async function openCurrentAt(path: string): Promise<void> {
    act(() => {
      treeItem(path)!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
    });
    await waitForRendered(() => expect(menuLabels().some((label) => label.includes("Open in the current terminal"))).toBe(true));
    const item = [...mounted!.container.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
      (candidate) => candidate.textContent?.includes("Open in the current terminal"),
    );
    click(item!);
    await flush();
  }

  it.each([
    { shell: "powershell" as const, dir: "D:/Project [x]/child's dir", command: "Set-Location -LiteralPath 'D:/Project [x]/child''s dir'\n" },
    { shell: "posix" as const, dir: "/tmp/child's [x]", command: String.raw`cd '/tmp/child'\''s [x]'` + "\n" },
    { shell: "cmd" as const, dir: "D:/Project [x]/a & b", command: 'cd /d "D:\\Project [x]\\a & b"\n' },
  ])("uses the existing terminal's $shell command", async ({ shell, dir, command }) => {
    seedWorkspace({ assetId: "asset-1" });
    useUi.getState().updateTab("t1", { tabId: "k1", shell });
    mocks.list.mockResolvedValue([windowsEntry(dir)]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem(dir)).toBeDefined());
    await openCurrentAt(dir);
    expect(mocks.termWrite).toHaveBeenCalledTimes(1);
    expect(new TextDecoder().decode(mocks.termWrite.mock.calls[0][1])).toBe(command);
    expect(mocks.lineExec).not.toHaveBeenCalled();
  });

  it.each([
    { shell: "cmd" as const, dir: "C:/100%" },
    { shell: "cmd" as const, dir: "//server/share/Project [x]" },
    { shell: "unknown" as const, dir: "D:/Project [x]" },
  ])("does not inject $dir into a $shell terminal it cannot address safely", async ({ shell, dir }) => {
    seedWorkspace({ assetId: "asset-1" });
    useUi.getState().updateTab("t1", { tabId: "k1", shell });
    mocks.list.mockResolvedValue([windowsEntry(dir)]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem(dir)).toBeDefined());
    await openCurrentAt(dir);
    expect(mocks.termWrite).not.toHaveBeenCalled();
    expect(mocks.copy).toHaveBeenCalledWith(dir);
    await waitForRendered(() => expect(toastTexts()).toContain("the path was copied"));
  });

  it("asks the backend for the shell an SSH terminal learned after it opened", async () => {
    const dir = "C:/Users/alice";
    seedWorkspace({ assetId: "asset-1" });
    useUi.getState().updateTab("t1", { tabId: "k1", shell: "unknown" });
    mocks.listLive.mockResolvedValueOnce([{ tabId: "k1", shell: "cmd" }]);
    mocks.list.mockResolvedValue([windowsEntry(dir)]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem(dir)).toBeDefined());
    await openCurrentAt(dir);
    await waitForRendered(() => expect(mocks.termWrite).toHaveBeenCalledTimes(1));
    expect(new TextDecoder().decode(mocks.termWrite.mock.calls[0][1])).toBe('cd /d "C:\\Users\\alice"\n');
    expect(useUi.getState().workspaces[0]?.panes[0]?.tabs.find((tab) => tab.id === "t1")?.shell).toBe("cmd");
  });

  it("surfaces a copy failure without injecting into the terminal", async () => {
    const dir = "D:/Project [x]";
    seedWorkspace({ assetId: "asset-1" });
    useUi.getState().updateTab("t1", { tabId: "k1", shell: "unknown" });
    mocks.list.mockResolvedValue([windowsEntry(dir)]);
    mocks.copy.mockRejectedValueOnce(new Error("clipboard denied"));
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem(dir)).toBeDefined());
    await openCurrentAt(dir);

    expect(mocks.termWrite).not.toHaveBeenCalled();
    expect(mocks.copy).toHaveBeenCalledWith(dir);
    await waitForRendered(() => {
      expect(toastTexts()).toContain("failed to copy the path");
      expect(toastTexts()).toContain("clipboard denied");
    });
  });

  it("stores a new terminal's directory as runtime pending state instead of a precomputed command", async () => {
    const dir = "D:/Project [x]/child's dir";
    seedWorkspace({ assetId: "asset-1" });
    mocks.list.mockResolvedValue([windowsEntry(dir)]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem(dir)).toBeDefined());
    act(() => {
      treeItem(dir)!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
    });
    const item = [...mounted.container.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
      (candidate) => candidate.textContent?.includes("Open in new terminal"),
    );
    click(item!);
    await waitForRendered(() =>
      expect(useUi.getState().workspaces[0]?.panes[0]?.tabs.filter((tab) => tab.kind === "terminal")).toHaveLength(2),
    );
    const newTab = useUi.getState().workspaces[0]?.panes[0]?.tabs.find((tab) => tab.kind === "terminal" && tab.id !== "t1");
    expect(newTab?.pendingDirectory).toBe(dir);
    expect(mocks.termWrite).not.toHaveBeenCalled();
  });
});

describe("FileTree open in the current terminal", () => {
  const dir = "/srv/app";

  beforeEach(() => mocks.termWrite.mockResolvedValue(undefined));
  afterEach(() => useAwarenessStore.setState({ byTabId: new Map() }));

  function seedTwoPanes(activePaneId: "p1" | "p2", patch: Partial<AppTab> = {}): void {
    seedWorkspace({ assetId: "asset-1" });
    const left: AppTab = { id: "t1", kind: "terminal", title: "left", sessionId: SID, tabId: "k1", shell: "posix", closable: true, ...patch };
    const right: AppTab = { id: "t2", kind: "terminal", title: "right", sessionId: SID, tabId: "k2", shell: "posix", closable: true };
    useUi.setState((state) => ({
      workspaces: state.workspaces.map((workspace) => ({
        ...workspace,
        panes: [
          { id: "p1", tabs: [left], activeTabId: "t1" },
          { id: "p2", tabs: [right], activeTabId: "t2" },
        ],
        activePaneId,
      })),
    }));
  }

  async function openCurrent(): Promise<void> {
    mocks.list.mockResolvedValue([{ ...entry("app", "dir"), path: dir }]);
    mounted = mountTree();
    await waitForRendered(() => expect(treeItem(dir)).toBeDefined());
    act(() => {
      treeItem(dir)!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
    });
    const item = [...mounted.container.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(
      (candidate) => candidate.textContent?.includes("Open in the current terminal"),
    );
    click(item!);
    await flush();
  }

  function written(): string[] {
    return mocks.termWrite.mock.calls.map((call) => `${String(call[0])}:${new TextDecoder().decode(call[1] as Uint8Array)}`);
  }

  it("writes to the terminal of the focused pane, not the first one in order", async () => {
    seedTwoPanes("p2");
    await openCurrent();
    await waitForRendered(() => expect(written()).toEqual(["k2:cd '/srv/app'\n"]));
    const ws = useUi.getState().workspaces[0];
    expect(ws?.activePaneId).toBe("p2");
    expect(ws?.panes.find((pane) => pane.id === "p2")?.activeTabId).toBe("t2");
  });

  it("skips a followed terminal that has exited and shows the live one it uses", async () => {
    seedTwoPanes("p1", { exited: true });
    await openCurrent();
    await waitForRendered(() => expect(written()).toEqual(["k2:cd '/srv/app'\n"]));
    expect(useUi.getState().workspaces[0]?.activePaneId).toBe("p2");
  });

  it("refuses while a full-screen program owns the terminal and offers a new terminal", async () => {
    seedTwoPanes("p1");
    const unregister = registerTerminalBufferProbe("k1", () => "alternate");
    try {
      await openCurrent();
    } finally {
      unregister();
    }
    expect(mocks.termWrite).not.toHaveBeenCalled();
    const toast = useUi.getState().toasts.at(-1);
    expect(toast?.text).toContain("full-screen program");
    expect(toast?.action?.label).toBe("Open in new terminal");
  });

  it("refuses while shell integration reports a running command", async () => {
    seedTwoPanes("p1");
    useAwarenessStore.setState({
      byTabId: new Map([["k1", { state: "running", reason: "command_start", seen: true, notable: false, version: 1 }]]),
    });
    await openCurrent();
    expect(mocks.termWrite).not.toHaveBeenCalled();
    expect(toastTexts()).toContain("A command is running");
  });

  it("still writes when the terminal only reported output", async () => {
    seedTwoPanes("p1");
    useAwarenessStore.setState({
      byTabId: new Map([["k1", { state: "running", reason: "output", seen: true, notable: false, version: 1 }]]),
    });
    await openCurrent();
    await waitForRendered(() => expect(written()).toEqual(["k1:cd '/srv/app'\n"]));
  });

  it.each([
    { answer: "current", writes: ["k1:cd '/srv/app'\n"], opened: 0 },
    { answer: "new", writes: [], opened: 1 },
    { answer: null, writes: [], opened: 0 },
  ])("lets the user decide when a remote terminal's state is unknown: $answer", async ({ answer, writes, opened }) => {
    seedTwoPanes("p1");
    useAwarenessStore.setState({ byTabId: new Map() });
    mocks.askChoice.mockResolvedValue(answer);
    await openCurrent();
    await flush();
    expect(mocks.askChoice).toHaveBeenCalledTimes(1);
    expect(written()).toEqual(writes);
    const terminals = useUi.getState().workspaces[0]?.panes.flatMap((pane) => pane.tabs).filter((tab) => tab.kind === "terminal");
    expect(terminals).toHaveLength(2 + opened);
  });
});
