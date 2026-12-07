/** @vitest-environment jsdom */
// PublicReplayApp decrypts a shared replay with the key from the URL fragment and plays it with the history panel's
// player. The ciphertext and key are the Go-built fixture of internal/transcriptshare/testdata/vector_v1.json, so this
// also checks that the browser opens what the desktop encrypts.
import { readFileSync } from "node:fs";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { flush, mount, setInputValue, waitForRendered, type MountedView } from "./reactTestUtils";

const terminals = vi.hoisted(() => [] as { content: string; resizes: { cols: number; rows: number }[] }[]);

vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    content = "";
    resizes: { cols: number; rows: number }[] = [];
    constructor(options?: { disableStdin?: boolean }) {
      if (options?.disableStdin) terminals.push(this);
    }
    open() {}
    loadAddon() {}
    write(data: Uint8Array | string, callback?: () => void) {
      this.content += typeof data === "string" ? data : new TextDecoder().decode(data);
      callback?.();
    }
    resize(cols: number, rows: number) {
      this.resizes.push({ cols, rows });
    }
    reset() {
      this.content = "";
    }
    dispose() {}
  },
}));
vi.mock("@xterm/addon-serialize", () => ({
  SerializeAddon: class {
    serialize() {
      return "";
    }
  },
}));

import { PublicReplayApp } from "../../features/sharing/PublicReplayApp";

const vector = JSON.parse(readFileSync("internal/transcriptshare/testdata/vector_v1.json", "utf8")) as {
  key: string;
  fixture: { envelope: string };
};
const envelope = Uint8Array.from(atob(vector.fixture.envelope), (char) => char.charCodeAt(0));

let mounted: MountedView | undefined;
const fetchMock = vi.fn();

function openAt(hash: string) {
  window.history.replaceState({}, "", `/share/replay/tok-1${hash}`);
  mounted = mount(createElement(PublicReplayApp, { token: "tok-1" }));
}

const errorKind = () => mounted!.container.querySelector("[data-replay-error]")?.getAttribute("data-replay-error");

beforeEach(() => {
  terminals.length = 0;
  fetchMock.mockImplementation(async () => new Response(envelope, { status: 200 }));
  vi.stubGlobal("fetch", fetchMock);
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});

describe("PublicReplayApp", () => {
  it("decrypts the shared replay and plays it to the end", async () => {
    openAt(`#${vector.key}`);
    await waitForRendered(() => {
      expect(errorKind()).toBeUndefined();
      expect(mounted!.container.querySelector('[data-testid="transcript-replay"]')).not.toBeNull();
    }, 3000);
    expect(fetchMock).toHaveBeenCalledWith(expect.stringContaining("/share/replay/tok-1/data"), expect.objectContaining({ credentials: "omit" }));
    expect(String(fetchMock.mock.calls[0][0])).not.toContain(vector.key);
    expect(mounted!.container.textContent).toContain("web-1 · build");
    const seek = mounted!.container.querySelector<HTMLInputElement>('[data-testid="replay-seek"]')!;
    await waitForRendered(() => expect(seek.disabled).toBe(false), 3000);
    await act(async () => {
      setInputValue(seek, seek.max);
      await flush();
    });
    await waitForRendered(() => expect(terminals[0]?.content).toContain("done"), 3000);
    expect(terminals[0].content).toContain("hello");
    expect(terminals[0].content).not.toContain("hunter2");
    expect(terminals[0].resizes).toContainEqual({ cols: 100, rows: 30 });
  });

  it("reports a wrong key", async () => {
    openAt(`#${"A".repeat(43)}`);
    await waitForRendered(() => expect(errorKind()).toBeDefined(), 3000);
    expect(errorKind()).toBe("bad_key");
    expect(mounted!.container.querySelector('[data-testid="transcript-replay"]')).toBeNull();
  });

  it("reports a link without its key and does not fetch", async () => {
    openAt("");
    await waitForRendered(() => expect(errorKind()).toBeDefined(), 3000);
    expect(errorKind()).toBe("missing_key");
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("reports a revoked or expired link", async () => {
    fetchMock.mockImplementation(async () => new Response("{}", { status: 410 }));
    openAt(`#${vector.key}`);
    await waitForRendered(() => expect(errorKind()).toBeDefined(), 3000);
    expect(errorKind()).toBe("invalid");
  });
});
