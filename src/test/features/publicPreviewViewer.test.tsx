/** @vitest-environment jsdom */

import { act, createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { mount, flush, click, clickButton, setInputValue, type MountedView } from "./reactTestUtils";
import { PublicPreviewApp } from "../../features/sharing/PublicPreviewApp";

const harness = vi.hoisted(() => ({
  terminals: [] as Array<{
    writes: unknown[];
    resets: number;
    dataCallbacks: Array<(data: string) => void>;
    selectionCallbacks: Array<() => void>;
    selection: string;
    disposed: boolean;
    options: Record<string, unknown>;
    textarea: HTMLTextAreaElement | undefined;
    // Every write and resize in order, as the terminal applied them.
    log: string[];
    resizes: Array<[number, number]>;
  }>,
}));

// The window's terminal geometry: 800x400 px at 8x16 px cells fits 100x25 at the normal font size.
vi.mock("../../features/terminal/terminalGeometry", () => ({
  measureTerminalGeometry: () => ({
    viewport: { widthPx: 800, heightPx: 400 },
    metrics: { widthPx: 8, heightPx: 16 },
    grid: { cols: 100, rows: 25 },
  }),
}));

vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    cols = 80;
    rows = 24;
    options: Record<string, unknown>;
    private readonly state: {
      writes: unknown[];
      resets: number;
      dataCallbacks: Array<(data: string) => void>;
      selectionCallbacks: Array<() => void>;
      selection: string;
      disposed: boolean;
      options: Record<string, unknown>;
      textarea: HTMLTextAreaElement | undefined;
      log: string[];
      resizes: Array<[number, number]>;
    };
    textarea: HTMLTextAreaElement | undefined;

    constructor(options: Record<string, unknown>) {
      this.options = options;
      this.state = {
        writes: [],
        resets: 0,
        dataCallbacks: [],
        selectionCallbacks: [],
        selection: "",
        disposed: false,
        options,
        textarea: undefined,
        log: [],
        resizes: [],
      };
      harness.terminals.push(this.state);
    }

    open(element: HTMLElement) {
      const viewport = document.createElement("div");
      viewport.className = "xterm-viewport";
      element.append(viewport);
      this.textarea = document.createElement("textarea");
      this.textarea.className = "xterm-helper-textarea";
      element.append(this.textarea);
      this.state.textarea = this.textarea;
    }

    loadAddon() {}
    // Writes apply in order; a callback runs once its data is written (empty writes only sequence callbacks).
    write(data: unknown, callback?: () => void) {
      if (!(data instanceof Uint8Array && data.length === 0)) {
        this.state.writes.push(data);
        this.state.log.push(`write:${typeof data === "string" ? data : new TextDecoder().decode(data as Uint8Array)}`);
      }
      callback?.();
    }
    resize(cols: number, rows: number) {
      this.cols = cols;
      this.rows = rows;
      this.state.resizes.push([cols, rows]);
      this.state.log.push(`resize:${cols}x${rows}`);
    }
    writeln(data: unknown) {
      this.state.writes.push(data);
    }
    reset() {
      this.state.resets += 1;
    }
    onData(callback: (data: string) => void) {
      this.state.dataCallbacks.push((data) => act(() => callback(data)));
      return { dispose: () => {} };
    }
    onSelectionChange(callback: () => void) {
      this.state.selectionCallbacks.push(() => act(() => callback()));
      return { dispose: () => {} };
    }
    getSelection() {
      return this.state.selection;
    }
    focus() {}
    dispose() {
      this.state.disposed = true;
    }
  },
}));

type Listener = (event: { data: unknown } | { code: number; reason: string; wasClean: boolean }) => void;

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  static readonly OPEN = 1;

  readonly url: string;
  binaryType = "blob";
  readyState = FakeWebSocket.OPEN;
  sent: unknown[] = [];
  private listeners = new Map<string, Set<Listener>>();

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
  }

  addEventListener(type: string, listener: Listener): void {
    if (!this.listeners.has(type)) this.listeners.set(type, new Set());
    this.listeners.get(type)!.add(listener);
  }

  send(data: unknown): void {
    this.sent.push(data);
  }

  close(): void {
    this.readyState = 3;
  }

  emitText(frame: unknown): void {
    act(() => {
      for (const listener of this.listeners.get("message") ?? []) {
        listener({ data: JSON.stringify(frame) });
      }
    });
  }

  emitBinary(bytes: Uint8Array): void {
    act(() => {
      for (const listener of this.listeners.get("message") ?? []) {
        listener({ data: bytes.buffer.slice(0) });
      }
    });
  }

  emitClose(code: number, reason: string, wasClean: boolean): void {
    this.readyState = 3;
    act(() => {
      for (const listener of this.listeners.get("close") ?? []) {
        listener({ code, reason, wasClean });
      }
    });
  }
}

const TOKEN = "test-preview-token";

function readyFrame(permission: "read" | "read_write" = "read") {
  return { type: "ready", session_id: "tab-1", viewer_id: "me", permission, expires_at: Date.now() + 90 * 60_000 - 30_000, cols: 80, rows: 24 };
}

function snapshotFrame() {
  return {
    type: "snapshot",
    lines: ["alpha-line", "prompt$", "", ""],
    cursor_row: 1,
    cursor_col: 7,
    cols: 80,
    rows: 24,
  };
}

let mounted: MountedView | undefined;

async function mountViewer(): Promise<MountedView> {
  mounted = mount(createElement(PublicPreviewApp, { token: TOKEN }));
  await flush();
  return mounted;
}

function lastSocket(): FakeWebSocket {
  const socket = FakeWebSocket.instances[FakeWebSocket.instances.length - 1];
  if (!socket) throw new Error("no WebSocket instance");
  return socket;
}

function lastTerminal() {
  const terminal = harness.terminals[harness.terminals.length - 1];
  if (!terminal) throw new Error("no Terminal instance");
  return terminal;
}

async function goLive(permission: "read" | "read_write" = "read"): Promise<FakeWebSocket> {
  const socket = lastSocket();
  socket.emitText(readyFrame(permission));
  socket.emitText(snapshotFrame());
  await flush();
  return socket;
}

function badgeText(view: MountedView): string | null | undefined {
  return view.container.querySelector("header [data-preview-control]")?.textContent;
}

function decodeWrite(write: unknown): string {
  return new TextDecoder().decode(write as Uint8Array);
}

function sentRequests(socket: FakeWebSocket): Array<Record<string, unknown>> {
  return socket.sent.filter((data): data is string => typeof data === "string").map((data) => JSON.parse(data) as Record<string, unknown>);
}

function fitToggle(view: MountedView): HTMLElement | null {
  return view.container.querySelector<HTMLElement>("[data-preview-fit-toggle]");
}

function fitOption(view: MountedView, option: "host" | "me"): HTMLButtonElement {
  return view.container.querySelector<HTMLButtonElement>(`[data-preview-fit="${option}"]`)!;
}

beforeEach(() => {
  window.localStorage.clear();
  FakeWebSocket.instances = [];
  harness.terminals = [];
  vi.stubGlobal("WebSocket", FakeWebSocket);
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    disconnect() {}
  });
});

afterEach(() => {
  if (mounted?.container.isConnected) mounted.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
});

describe("PublicPreviewApp", () => {
  it("shows connecting copy before the ready frame", async () => {
    const view = await mountViewer();
    expect(view.container.textContent).toContain("Connecting to preview terminal");
    expect(lastSocket().url).toContain("/share/preview/test-preview-token");
  });

  it("shows the read-only badge and expiry once ready", async () => {
    const view = await mountViewer();
    await goLive();
    expect(badgeText(view)).toBe("Read-only");
    expect(view.container.querySelector("header [data-preview-control]")?.getAttribute("title")).toBe("Read-only");
    const expiry = view.container.querySelector("[data-preview-expiry]");
    expect(expiry?.textContent).toBe("Expires in 90 minutes");
    expect(expiry?.getAttribute("title")).toBeTruthy();
  });

  it("counts the time left on the link down as it passes", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "setTimeout", "clearTimeout", "Date"] });
    try {
      const view = await mountViewer();
      const socket = lastSocket();
      socket.emitText({ ...readyFrame(), expires_at: Date.now() + 3 * 60_000 });
      await flush();
      const expiry = () => view.container.querySelector("[data-preview-expiry]")?.textContent;
      expect(expiry()).toBe("Expires in 3 minutes");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2 * 60_000 + 30_000);
      });
      expect(expiry()).toBe("Expires in less than a minute");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(40_000);
      });
      expect(expiry()).toBe("Expired");
    } finally {
      vi.useRealTimers();
    }
  });

  it("renders the snapshot into a fresh terminal and places the cursor", async () => {
    await mountViewer();
    await goLive();
    const terminal = lastTerminal();
    expect(terminal.resets).toBe(1);
    expect(terminal.writes).toHaveLength(1);
    expect(decodeWrite(terminal.writes[0])).toBe("alpha-line\r\nprompt$\r\n\r\n\x1b[2;8H");
  });

  it("writes binary output into the terminal after the snapshot", async () => {
    await mountViewer();
    const socket = await goLive();
    const terminal = lastTerminal();
    socket.emitBinary(new TextEncoder().encode("live-output"));
    await flush();
    expect(terminal.writes).toHaveLength(2);
    expect(decodeWrite(terminal.writes[1])).toBe("live-output");
  });

  it("read permission: keystrokes never reach the socket", async () => {
    await mountViewer();
    await goLive();
    const terminal = lastTerminal();
    terminal.dataCallbacks.forEach((callback) => callback("ls\r"));
    await flush();
    expect(lastSocket().sent).toEqual([]);
  });

  it("read permission: the terminal takes no input, does not blink and does not raise the soft keyboard", async () => {
    await mountViewer();
    await goLive();
    const terminal = lastTerminal();
    expect(terminal.options.disableStdin).toBe(true);
    expect(terminal.options.cursorBlink).toBe(false);
    expect(terminal.textarea?.getAttribute("inputmode")).toBe("none");
  });

  it("read_write: the terminal accepts input once the ready frame grants it", async () => {
    await mountViewer();
    const terminal = lastTerminal();
    expect(terminal.options.disableStdin).toBe(true);
    await goLive("read_write");
    expect(terminal.options.disableStdin).toBe(false);
    expect(terminal.options.cursorBlink).toBe(true);
    expect(terminal.textarea?.hasAttribute("inputmode")).toBe(false);
  });

  it("read_write shows who controls and sends keystrokes as binary frames", async () => {
    const view = await mountViewer();
    const socket = await goLive("read_write");
    expect(badgeText(view)).toBe("Sharer is in control");
    lastTerminal().dataCallbacks.forEach((callback) => callback("ls\r"));
    await flush();
    expect(socket.sent).toHaveLength(1);
    expect(typeof socket.sent[0]).not.toBe("string");
    expect(new TextDecoder().decode(socket.sent[0] as Uint8Array)).toBe("ls\r");
    socket.emitText({ type: "control", state: "guest" });
    await flush();
    expect(badgeText(view)).toBe("You are in control");
  });

  it("explains a refused input while the sharer types and keeps forwarding input", async () => {
    const view = await mountViewer();
    const socket = await goLive("read_write");
    socket.emitText({ type: "control", state: "owner", reply: true });
    await flush();
    expect(badgeText(view)).toBe("Sharer is in control");
    expect(view.container.textContent).toContain("The sharer is typing; try again in a moment");
    lastTerminal().dataCallbacks.forEach((callback) => callback("ls\r"));
    await flush();
    expect(socket.sent).toHaveLength(1);
  });

  it("names the guest in control and still forwards input", async () => {
    const view = await mountViewer();
    const socket = await goLive("read_write");
    socket.emitText({ type: "control", state: "busy", holder: { id: "other", ordinal: 2 } });
    await flush();
    expect(badgeText(view)).toBe("Guest 2 is in control");
    expect(view.container.querySelector("[data-preview-banner]")?.textContent).toBe("You can take over once they stop typing");
    lastTerminal().dataCallbacks.forEach((callback) => callback("ls\r"));
    await flush();
    expect(socket.sent).toHaveLength(1);
  });

  it("keeps forwarding input after busy and shows control once this viewer holds it", async () => {
    const view = await mountViewer();
    const socket = await goLive("read_write");
    socket.emitText({ type: "control", state: "busy", holder: { id: "other", name: "Bob", ordinal: 2 } });
    await flush();
    expect(badgeText(view)).toBe("Bob is in control");
    lastTerminal().dataCallbacks.forEach((callback) => callback("a"));
    await flush();
    expect(socket.sent).toHaveLength(1);
    socket.emitText({ type: "control", state: "guest", holder: { id: "me", ordinal: 1, controlling: true } });
    await flush();
    expect(badgeText(view)).toBe("You are in control");
    expect(view.container.querySelector("[data-preview-banner]")).toBeNull();
    lastTerminal().dataCallbacks.forEach((callback) => callback("b"));
    await flush();
    expect(socket.sent).toHaveLength(2);
  });

  it("shows a take-back and never reads an unknown control state as control", async () => {
    const view = await mountViewer();
    const socket = await goLive("read_write");
    socket.emitText({ type: "control", state: "revoked", until: Date.now() + 60_000 });
    await flush();
    expect(badgeText(view)).toBe("The sharer took control back");
    expect(view.container.querySelector("[data-preview-banner]")?.textContent).toBe("You can type again shortly");
    socket.emitText({ type: "control", state: "mystery" });
    await flush();
    expect(badgeText(view)).toBe("The sharer took control back");
    expect(fitToggle(view)).toBeNull();
  });

  it("ends a take-back at its cooldown even after a refused input repeats it without until", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    try {
      const view = await mountViewer();
      const socket = await goLive("read_write");
      socket.emitText({ type: "control", state: "revoked", until: Date.now() + 30_000 });
      await flush();
      // The write reply carries the state only; the session never announces the end of the cooldown.
      socket.emitText({ type: "control", state: "revoked", reply: true });
      await flush();
      expect(badgeText(view)).toBe("The sharer took control back");
      await act(async () => {
        await vi.advanceTimersByTimeAsync(30_001);
      });
      expect(badgeText(view)).toBe("Sharer is in control");
      expect(view.container.querySelector("[data-preview-banner]")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("explains input the sharer's desktop could not take without changing who controls", async () => {
    const view = await mountViewer();
    const socket = await goLive("read_write");
    socket.emitText({ type: "control", state: "busy", holder: { id: "other", name: "Bob", ordinal: 2 } });
    await flush();
    socket.emitText({ type: "control", state: "offline", reply: true });
    await flush();
    expect(view.container.textContent).toContain("The sharer's desktop cannot take input right now. Try again later");
    expect(badgeText(view)).toBe("Bob is in control");
    socket.emitText({ type: "control", state: "offline", reply: true, reason: "too_large" });
    await flush();
    expect(view.container.textContent).toContain("The input is too large and was not sent to the sharer");
    expect(badgeText(view)).toBe("Bob is in control");
  });

  it("renders the host's PTY size instead of fitting the window, and follows resize frames after earlier output", async () => {
    await mountViewer();
    const socket = lastSocket();
    socket.emitText({ ...readyFrame(), cols: 120, rows: 40 });
    socket.emitText({ ...snapshotFrame(), cols: 120, rows: 40 });
    await flush();
    const terminal = lastTerminal();
    expect(terminal.resizes).toEqual([[120, 40]]);
    socket.emitBinary(new TextEncoder().encode("wide-output"));
    socket.emitText({ type: "resize", cols: 90, rows: 30 });
    socket.emitBinary(new TextEncoder().encode("narrow-output"));
    await flush();
    expect(terminal.log.slice(-3)).toEqual(["write:wide-output", "resize:90x30", "write:narrow-output"]);
  });

  it("offers the window-size toggle only while this viewer controls", async () => {
    const view = await mountViewer();
    const socket = await goLive("read_write");
    expect(fitToggle(view)).toBeNull();
    socket.emitText({ type: "control", state: "guest" });
    await flush();
    expect(fitToggle(view)?.getAttribute("data-preview-fit-toggle")).toBe("host");
    expect(fitOption(view, "host").getAttribute("aria-pressed")).toBe("true");
    expect(fitOption(view, "me").getAttribute("aria-pressed")).toBe("false");
    // Choosing the size already in effect sends nothing.
    click(fitOption(view, "host"));
    await flush();
    expect(sentRequests(socket)).toEqual([]);
    click(fitOption(view, "me"));
    await flush();
    expect(sentRequests(socket)).toContainEqual({ type: "fit_me", cols: 100, rows: 25 });

    socket.emitText({ type: "control", state: "guest", fit: true });
    await flush();
    expect(fitOption(view, "me").getAttribute("aria-pressed")).toBe("true");
    expect(fitOption(view, "host").getAttribute("aria-pressed")).toBe("false");
    click(fitOption(view, "host"));
    await flush();
    expect(sentRequests(socket)).toContainEqual({ type: "fit_host" });

    socket.emitText({ type: "control", state: "owner" });
    await flush();
    expect(fitToggle(view)).toBeNull();
  });

  it("read permission: never offers the window-size toggle", async () => {
    const view = await mountViewer();
    const socket = await goLive("read");
    socket.emitText({ type: "control", state: "guest" });
    await flush();
    expect(fitToggle(view)).toBeNull();
  });

  it("shows who watches and keeps the chosen name for the next visit", async () => {
    const view = await mountViewer();
    const socket = await goLive();
    socket.emitText({ type: "presence", viewers: [{ id: "me", ordinal: 1 }, { id: "other", name: "Bob", ordinal: 2 }] });
    await flush();
    const presence = view.container.querySelector<HTMLButtonElement>("[data-preview-presence]")!;
    expect(presence.textContent).toBe("2 watching");
    expect(presence.getAttribute("aria-expanded")).toBe("false");
    click(presence);
    await flush();
    const rows = () => [...view.container.querySelectorAll("[data-preview-viewer]")].map((row) => row.textContent);
    expect(rows()).toEqual(["Guest 1 (you)", "Bob"]);
    expect(view.container.querySelector("[data-preview-presence-panel]")?.textContent).toContain("names are not verified");

    // The name is edited explicitly and only sent on save.
    expect(view.container.querySelector("[data-preview-name]")).toBeNull();
    click(view.container.querySelector("[data-preview-name-edit]")!);
    await flush();
    const input = view.container.querySelector<HTMLInputElement>("[data-preview-name]")!;
    setInputValue(input, "  Alice ");
    await flush();
    expect(sentRequests(socket)).toEqual([]);
    click(view.container.querySelector("[data-preview-name-save]")!);
    await flush();
    expect(sentRequests(socket)).toContainEqual({ type: "name", name: "Alice" });
    expect(window.localStorage.getItem("nexterm.preview.viewerName")).toBe("Alice");
    expect(view.container.querySelector("[data-preview-name-value]")?.textContent).toBe("Alice");
    expect(view.container.querySelector("[data-preview-name-saved]")?.textContent).toBe("Saved");
    expect(document.activeElement).toBe(view.container.querySelector("[data-preview-name-edit]"));

    // Escape with focus in the panel closes it and hands focus back to the toggle.
    act(() => {
      document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(view.container.querySelector("[data-preview-presence-panel]")).toBeNull();
    expect(document.activeElement).toBe(presence);
    click(presence);
    await flush();

    socket.emitText({ type: "presence", viewers: [{ id: "me", name: "Alice", ordinal: 1 }, { id: "other", name: "Bob", ordinal: 2, controlling: true }] });
    await flush();
    expect(rows()).toEqual(["Alice (you)", "BobIn control"]);

    socket.emitClose(1006, "", false);
    await flush();
    clickButton(view.container, "Reconnect");
    await flush();
    const next = lastSocket();
    next.emitText(readyFrame());
    await flush();
    expect(sentRequests(next)).toContainEqual({ type: "name", name: "Alice" });
  });

  it("read permission: one status names the guest in control, with no banner", async () => {
    const view = await mountViewer();
    const socket = await goLive("read");
    socket.emitText({ type: "control", state: "busy", holder: { id: "other", name: "Bob", ordinal: 2 } });
    await flush();
    expect(badgeText(view)).toBe("Read-only; Bob is in control");
    expect(view.container.querySelector("header")?.textContent?.match(/Bob/g)).toHaveLength(1);
    expect(view.container.querySelector("[data-preview-banner]")).toBeNull();
  });

  it("cancelling a name edit sends nothing and keeps the saved name", async () => {
    window.localStorage.setItem("nexterm.preview.viewerName", "Carol");
    const view = await mountViewer();
    const socket = await goLive();
    click(view.container.querySelector("[data-preview-presence]")!);
    await flush();
    expect(view.container.querySelector("[data-preview-name-value]")?.textContent).toBe("Carol");
    const before = sentRequests(socket).length;
    click(view.container.querySelector("[data-preview-name-edit]")!);
    await flush();
    setInputValue(view.container.querySelector<HTMLInputElement>("[data-preview-name]")!, "Mallory");
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    });
    await flush();
    expect(view.container.querySelector("[data-preview-name]")).toBeNull();
    expect(document.activeElement).toBe(view.container.querySelector("[data-preview-name-edit]"));
    expect(view.container.querySelector("[data-preview-name-value]")?.textContent).toBe("Carol");
    expect(sentRequests(socket)).toHaveLength(before);
  });

  it("maps a kicked error frame to plain copy without retry", async () => {
    const view = await mountViewer();
    await goLive();
    lastSocket().emitText({ type: "error", code: "kicked", message: "kicked" });
    await flush();
    expect(view.container.textContent).toContain("You were removed from the preview");
    expect(view.container.querySelector("main button")).toBeNull();
  });

  it("shows a one-shot warning for read_only errors without leaving live", async () => {
    const view = await mountViewer();
    const socket = await goLive("read_write");
    socket.emitText({ type: "error", code: "read_only", message: "control is currently unavailable" });
    await flush();
    expect(view.container.textContent).toContain("control is currently unavailable");
    expect(badgeText(view)).toBe("Sharer is in control");
    const terminal = lastTerminal();
    socket.emitBinary(new TextEncoder().encode("still-live"));
    await flush();
    expect(decodeWrite(terminal.writes[terminal.writes.length - 1])).toBe("still-live");
    socket.emitText({ type: "error", code: "read_only", message: "try again" });
    await flush();
    expect(view.container.textContent).not.toContain("try again");
    socket.emitText({ type: "control", state: "guest" });
    await flush();
    socket.emitText({ type: "error", code: "read_only", message: "control is unavailable again" });
    await flush();
    expect(view.container.textContent).toContain("control is unavailable again");
  });

  it("maps an expired error frame to plain copy without retry", async () => {
    const view = await mountViewer();
    lastSocket().emitText({ type: "error", code: "expired", message: "share link expired" });
    await flush();
    expect(view.container.textContent).toContain("The preview link has expired");
    expect(view.container.querySelector("button")).toBeNull();
  });

  it("maps a revoked error frame to plain copy", async () => {
    const view = await mountViewer();
    lastSocket().emitText({ type: "error", code: "revoked", message: "share link revoked" });
    await flush();
    expect(view.container.textContent).toContain("The preview link was revoked");
  });

  it("maps an offline error frame to retryable copy", async () => {
    const view = await mountViewer();
    await goLive();
    lastSocket().emitText({ type: "error", code: "offline", message: "The device is unreachable right now. Try again later" });
    await flush();
    expect(view.container.textContent).toContain("Device temporarily unreachable");
    expect(view.container.textContent).toContain("The device hosting this terminal can’t be reached right now. Please try again later.");
    clickButton(view.container, "Reconnect");
    await flush();
    expect(FakeWebSocket.instances).toHaveLength(2);
  });

  it("maps an ended error frame to ended copy", async () => {
    const view = await mountViewer();
    await goLive();
    lastSocket().emitText({ type: "error", code: "ended", message: "share ended" });
    await flush();
    expect(view.container.textContent).toContain("The preview has ended");
  });

  it("treats a close before ready as a failed connect with retry", async () => {
    const view = await mountViewer();
    lastSocket().emitClose(1006, "", false);
    await flush();
    expect(view.container.textContent).toContain("Cannot connect to the preview terminal");
    clickButton(view.container, "Reconnect");
    await flush();
    expect(FakeWebSocket.instances).toHaveLength(2);
  });

  it("shows disconnected copy with retry after an abnormal close", async () => {
    const view = await mountViewer();
    const socket = await goLive();
    socket.emitClose(1006, "", false);
    await flush();
    expect(view.container.textContent).toContain("Disconnected");
    clickButton(view.container, "Reconnect");
    await flush();
    expect(FakeWebSocket.instances).toHaveLength(2);
  });

  it("never renders or persists the token", async () => {
    const view = await mountViewer();
    await goLive();
    expect(view.container.textContent).not.toContain(TOKEN);
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);
  });

  it("closes the socket on unmount", async () => {
    const view = await mountViewer();
    const socket = lastSocket();
    view.unmount();
    await flush();
    expect(socket.readyState).toBe(3);
    expect(lastTerminal().disposed).toBe(true);
  });
});
