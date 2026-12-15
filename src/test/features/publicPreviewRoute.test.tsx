/** @vitest-environment jsdom */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { flush, flushUntil } from "./reactTestUtils";

const mountedRoots = vi.hoisted(() => [] as Array<{ unmount: () => void }>);

// The route decision under test is appMain.tsx's token parsing and branch selection; the full
// App bundle (xterm and every feature) is a heavy leaf no case's assertions touch, so it is
// layered out — cold transform per case drops from ~21s to a few seconds without changing
// any route behavior.
vi.mock("../../app/App", () => ({ default: () => null }));

// The share/preview viewers mount the xterm-backed terminal, which dominates the per-case
// mount cost; the overlay chrome each case asserts on is rendered by the viewers themselves,
// so the terminal is layered out the same way. The viewers tolerate a missing terminal
// (terminalRef stays null and writes are optional-chained no-ops).
vi.mock("../../features/sharing/PublicShareTerminal", () => ({ PublicShareTerminal: () => null }));

vi.mock("react-dom/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react-dom/client")>();
  return {
    ...actual,
    default: {
      createRoot: (container: Parameters<typeof actual.createRoot>[0]) => {
        const root = actual.createRoot(container);
        mountedRoots.push(root);
        return root;
      },
    },
  };
});

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  static readonly OPEN = 1;

  readonly url: string;
  binaryType = "blob";
  readyState = FakeWebSocket.OPEN;

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
  }

  addEventListener() {}
  send() {}
  close() {
    this.readyState = 3;
  }
}

async function importMainAt(pathname: string): Promise<void> {
  window.history.replaceState({}, "", pathname);
  document.body.innerHTML = '<div id="root"></div>';
  vi.resetModules();
  await act(async () => {
    await import("../../appMain");
    await flush();
  });
}

// The preview app is a React.lazy panel behind appMain.tsx. A cold import transforms the module
// in real time, which no tick budget bounds under machine load, so warm them before flushUntil counts ticks.
beforeAll(async () => {
  await import("../../features/sharing/PublicPreviewApp");
  await import("../../features/sharing/PublicReplayApp");
});

describe("appMain.tsx public preview route", () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.stubGlobal("WebSocket", FakeWebSocket);
    vi.stubGlobal("ResizeObserver", class {
      observe() {}
      unobserve() {}
      disconnect() {}
    });
  });

  afterEach(async () => {
    await act(async () => {
      for (const root of mountedRoots.splice(0)) root.unmount();
    });
    vi.unstubAllGlobals();
    document.body.innerHTML = "";
  });

  it("mounts the anonymous preview at /share/preview/{token} without dialing any account channel", async () => {
    await importMainAt("/share/preview/route-token-1");
    await flushUntil(() => document.body.textContent?.includes("NexTerm preview") === true);
    expect(document.body.textContent).toContain("NexTerm preview");
    expect(document.body.textContent).toContain("Connecting to preview terminal");
    expect(FakeWebSocket.instances.length).toBeGreaterThan(0);
    for (const socket of FakeWebSocket.instances) {
      expect(socket.url).toContain("/share/preview/route-token-1");
    }
    expect(document.body.textContent).not.toContain("route-token-1");
  }, 15000);

  it("mounts the shared replay page at /share/replay/{token} and reports a link without its key", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    await importMainAt("/share/replay/route-token-2");
    await flushUntil(() => document.body.textContent?.includes("NexTerm Replay") === true);
    await flushUntil(() => document.querySelector('[data-replay-error="missing_key"]') !== null);
    expect(fetchMock).not.toHaveBeenCalled();
    expect(FakeWebSocket.instances).toHaveLength(0);
  }, 15000);

  it("ignores malformed preview paths and falls through to the app branch", async () => {
    FakeWebSocket.instances = [];
    await importMainAt("/share/preview/");
    expect(FakeWebSocket.instances.some((socket) => socket.url.includes("/share/preview/"))).toBe(false);
  }, 15000);

  it("no longer mounts a viewer for the removed /share/public/{token} routes", async () => {
    for (const path of ["/share/public/legacy-session-token", "/share/public/device/retired-device-token"]) {
      FakeWebSocket.instances = [];
      await importMainAt(path);
      expect(document.body.textContent).not.toContain("NexTerm public share");
      expect(FakeWebSocket.instances.some((socket) => socket.url.includes("/share/public/"))).toBe(false);
    }
  }, 15000);
});
