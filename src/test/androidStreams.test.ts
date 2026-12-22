// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { installAndroidStreams, resetAndroidStreamsForTest } from "../ipc/androidStreams";
import { bytesToBase64, decodeBase64 } from "../ui/base64";

type StreamCall = Parameters<typeof installAndroidStreams>[0];
type Request = Parameters<StreamCall>[0];

const native = vi.fn<typeof fetch>(() => Promise.reject(new Error("no asset server")));

// Frames as the Go side encodes them: "WS1\0", flags, count, then connection id, kind, length and payload of each.
function frames(...list: Array<{ conn: number; kind: number; data?: number[] }>): string {
  const bytes = [0x57, 0x53, 0x31, 0, 0, 0, 0, 0, list.length];
  for (const { conn, kind, data = [] } of list) bytes.push(0, 0, 0, conn, kind, 0, 0, 0, data.length, ...data);
  return bytesToBase64(new Uint8Array(bytes));
}

beforeEach(() => {
  resetAndroidStreamsForTest();
  native.mockClear();
  window.fetch = native;
});

afterEach(() => {
  vi.resetModules();
});

it("carries a whole Wails stream over runtime calls", async () => {
  const sent: Request[] = [];
  const cancelled = vi.fn();
  let conn = 0;
  let deliver: ((body: string) => void) | null = null;
  const queue: string[] = [];
  const push = (body: string) => {
    if (deliver) deliver(body);
    else queue.push(body);
  };
  installAndroidStreams((request) => {
    if (request.path === "/wails/stream/poll") {
      const answer = new Promise<{ status: number; headers: null; body: string }>((resolve) => {
        const settle = (body: string) => {
          deliver = null;
          resolve({ status: 200, headers: null, body });
        };
        const next = queue.shift();
        if (next === undefined) deliver = settle;
        else settle(next);
      });
      return Object.assign(answer, { cancel: cancelled });
    }
    sent.push(request);
    const kind = Number(request.headers["x-wails-stream-kind"]);
    conn = Number(request.headers["x-wails-stream-conn"]);
    if (kind === 1) push(frames({ conn, kind: 1 }));
    return Promise.resolve({ status: 204, headers: null, body: null });
  });

  const { Stream } = await import("@wailsio/runtime");
  const socket = Stream("remotedesktop");
  await new Promise((resolve) => socket.addEventListener("open", resolve));
  expect(sent[0]).toMatchObject({ path: "/wails/stream/send", method: "POST", body: "" });
  expect(sent[0].headers["x-wails-stream-name"]).toBe("remotedesktop");

  socket.send(new Uint8Array([1, 0, 255]));
  await vi.waitFor(() => expect(sent).toHaveLength(2));
  expect([...decodeBase64(sent[1].body)]).toEqual([1, 0, 255]);

  const message = new Promise<MessageEvent>((resolve) => socket.addEventListener("message", (event) => resolve(event as MessageEvent)));
  push(frames({ conn, kind: 0, data: [9, 128] }));
  expect([...new Uint8Array((await message).data as ArrayBuffer)]).toEqual([9, 128]);

  socket.close();
  await vi.waitFor(() => expect(sent.at(-1)?.headers["x-wails-stream-kind"]).toBe("2"));
  expect(native.mock.calls.filter(([input]) => String(input).includes("/wails/stream/"))).toEqual([]);
});

it("reports status and headers, aborts the held call and leaves other requests alone", async () => {
  const cancel = vi.fn();
  const call = vi.fn<StreamCall>()
    .mockResolvedValueOnce({ status: 429, headers: { "X-Wails-Stream-Batch": "3" }, body: bytesToBase64(new TextEncoder().encode("full")) })
    .mockReturnValueOnce(Object.assign(new Promise<never>(() => undefined), { cancel }));
  installAndroidStreams(call);
  const url = `${window.location.origin}/wails/stream/poll`;
  const full = await window.fetch(url, { headers: { "x-wails-stream-session": "s" } });
  expect([full.status, full.headers.get("x-wails-stream-batch"), await full.text()]).toEqual([429, "3", "full"]);

  const controller = new AbortController();
  const held = window.fetch(url, { signal: controller.signal });
  controller.abort();
  await expect(held).rejects.toMatchObject({ name: "AbortError" });
  expect(cancel).toHaveBeenCalledOnce();

  await expect(window.fetch("/assets/a.js")).rejects.toThrow("no asset server");
  expect(call).toHaveBeenCalledTimes(2);
});
