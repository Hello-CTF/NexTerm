// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const script = readFileSync("build/android/app/src/main/res/raw/wails_bridge.js", "utf8");

interface Native {
  postMessage: ReturnType<typeof vi.fn<(message: string) => void>>;
  onmessage?: (event: { data: string }) => void;
}

interface Bridge {
  invokeAsync: (id: string, payload: string) => void;
  foldPosture: () => Promise<string>;
  takeDeepLinks: () => Promise<string[]>;
  scanQr: (labels: Record<string, string>) => Promise<unknown>;
  shareFile: (path: string, mime: string) => Promise<boolean>;
}

type Page = Record<string, unknown> & { top?: unknown; wails?: Bridge };

function run(page: Page): void {
  // The WebView runs the file as a classic script of the page.
  new Function("window", script)(page);
}

function page(native?: Native): Page {
  const value: Page = native ? { nextermNative: native } : {};
  value.top = value;
  return value;
}

function sent(native: Native, index: number): { method: string; id: string; payload: string } {
  const [method, id, ...rest] = native.postMessage.mock.calls[index][0].split("\n");
  return { method, id, payload: rest.join("\n") };
}

let native: Native;
beforeEach(() => {
  native = { postMessage: vi.fn<(message: string) => void>() };
});

describe("window.wails on Android", () => {
  it("is absent in a child frame and without the native object", () => {
    const child = page(native);
    child.top = {};
    run(child);
    expect(child.wails).toBeUndefined();
    const plain = page();
    run(plain);
    expect(plain.wails).toBeUndefined();
  });

  it("answers each request by its id, in any order", async () => {
    const app = page(native);
    run(app);
    const fold = app.wails!.foldPosture();
    const share = app.wails!.shareFile("/d/a\nb.txt", "text/plain");
    expect(sent(native, 1)).toMatchObject({ method: "shareFile", payload: JSON.stringify(["/d/a\nb.txt", "text/plain"]) });
    native.onmessage!({ data: `value\n${sent(native, 1).id}\ntrue` });
    native.onmessage!({ data: `value\n${sent(native, 0).id}\n${JSON.stringify('{"a":\n1}')}` });
    await expect(share).resolves.toBe(true);
    await expect(fold).resolves.toBe('{"a":\n1}');
  });

  it("opens the scanner with the texts of the page and hands its answer to the caller", async () => {
    const app = page(native);
    run(app);
    const scan = app.wails!.scanQr({ hint: "Point", cancel: "Cancel" });
    expect(sent(native, 0)).toMatchObject({ method: "scanQr", payload: '[{"hint":"Point","cancel":"Cancel"}]' });
    native.onmessage!({ data: `value\n${sent(native, 0).id}\n{"kind":"scanned","text":"a\\nb"}` });
    await expect(scan).resolves.toEqual({ kind: "scanned", text: "a\nb" });
  });

  it("takes the waiting links", async () => {
    const app = page(native);
    run(app);
    const links = app.wails!.takeDeepLinks();
    expect(sent(native, 0)).toMatchObject({ method: "takeDeepLinks", payload: "[]" });
    native.onmessage!({ data: `value\n${sent(native, 0).id}\n["nexterm://connect/a-1"]` });
    await expect(links).resolves.toEqual(["nexterm://connect/a-1"]);
  });

  it("hands runtime answers to the runtime callback with line breaks intact", () => {
    const app = page(native);
    const callback = vi.fn();
    run(app);
    app.wails!.invokeAsync("id1", "line 1\nline 2");
    expect(sent(native, 0)).toEqual({ method: "invokeAsync", id: "id1", payload: "line 1\nline 2" });
    native.onmessage!({ data: "result\nid1\nearly" });
    app._wailsAndroidCallback = callback;
    native.onmessage!({ data: "result\nid1\na\nb" });
    native.onmessage!({ data: "error\nid2\nfailed" });
    expect(callback.mock.calls).toEqual([["id1", "a\nb", null], ["id2", null, "failed"]]);
  });
});

describe("with the Wails runtime", () => {
  const app = window as unknown as Page;

  afterEach(() => {
    for (const key of ["wails", "nextermNative", "_wails", "_wailsAndroidCallback"]) delete app[key];
    vi.unstubAllGlobals();
    vi.resetModules();
  });

  it("carries the ready message and a runtime call with its answer", async () => {
    vi.stubGlobal("fetch", vi.fn(() => Promise.reject(new Error("no asset server"))));
    app.nextermNative = native;
    run(app);
    vi.resetModules();
    const { System } = await import("@wailsio/runtime");
    expect(sent(native, 0)).toEqual({ method: "invoke", id: "", payload: "wails:runtime:ready" });

    const dark = System.IsDarkMode();
    const call = sent(native, 1);
    expect(call.method).toBe("invokeAsync");
    expect(JSON.parse(call.payload)).toMatchObject({ object: 8, method: 0 });
    native.onmessage!({ data: `result\n${call.id}\n{"ok":true,"data":true}` });
    await expect(dark).resolves.toBe(true);

    const failing = System.IsDarkMode();
    native.onmessage!({ data: `result\n${sent(native, 2).id}\n{"ok":false,"error":"nope"}` });
    await expect(failing).rejects.toThrow("nope");
  });
});
