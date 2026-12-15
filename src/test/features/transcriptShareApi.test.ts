/** @vitest-environment jsdom */
// Browser-mode transcript sharing: the transcript is read through transcriptApi, encrypted in the page and only the
// ciphertext is uploaded; the key appears only in the returned URL's fragment. The desktop path goes to the Go command.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TranscriptSummary } from "../../ipc/commands";

const mocks = vi.hoisted(() => ({ web: true, read: vi.fn(), call: vi.fn() }));

vi.mock("../../ipc/commands", () => ({ transcriptApi: { read: mocks.read }, call: mocks.call }));
vi.mock("../../ipc/env", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ipc/env")>()),
  get WEB() {
    return mocks.web;
  },
}));

import { createTranscriptLink, fetchReplayData, ReplayFetchError } from "../../features/sharing/transcriptShareApi";
import { decryptReplay } from "../../features/sharing/transcriptShareFormat";

const b64 = (text: string) => btoa(text);
const summary = { id: "tr-1", assetName: "web-1", tabTitle: "deploy", startedAt: 1000, endedAt: 5000 } as TranscriptSummary;

beforeEach(() => {
  mocks.web = true;
  mocks.read.mockResolvedValue({
    chunks: [
      { seq: 0, tabId: "t", ts: 1000, kind: 2, dataBase64: b64('{"cols":80,"rows":24}') },
      { seq: 1, tabId: "t", ts: 1100, kind: 1, dataBase64: b64("p4ssw0rd\r") },
      { seq: 2, tabId: "t", ts: 1200, kind: 0, dataBase64: b64("visible output\r\n") },
    ],
    nextSeq: 3,
    done: true,
    totalBytes: 40,
  });
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});

describe("transcript share API", () => {
  it("uploads only ciphertext and keeps the key in the URL fragment", async () => {
    let uploaded: Uint8Array | null = null;
    let uploadUrl = "";
    const fetchMock = vi.fn(async (url: string, init: RequestInit) => {
      uploadUrl = url;
      uploaded = init.body as Uint8Array;
      return new Response(JSON.stringify({ id: "l-1", token: "tok-1", expires_at: 1 }), { status: 200, headers: { "content-type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);

    const url = await createTranscriptLink(summary, 3_600_000);
    expect(url.startsWith(`${window.location.origin}/share/replay/tok-1#`)).toBe(true);
    const key = url.split("#")[1];
    expect(uploadUrl).toContain("/share/transcripts?");
    expect(uploadUrl).toContain("transcript_id=tr-1");
    expect(uploadUrl).toContain("ttl_ms=3600000");
    expect(uploadUrl).not.toContain(key);
    const body = uploaded!;
    const raw = new TextDecoder().decode(body);
    expect(raw.includes("visible output") || raw.includes("p4ssw0rd")).toBe(false);
    const { meta, records } = await decryptReplay(body, key);
    expect(meta).toMatchObject({ title: "deploy", host: "web-1", cols: 80, rows: 24 });
    expect(records.map((record) => record.kind)).toEqual([2, 0]);
    expect(records.some((record) => new TextDecoder().decode(record.data).includes("p4ssw0rd"))).toBe(false);
  });

  it("surfaces the server's oversize message", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify({ ok: false, error: { code: "bad_param", message: "The encrypted replay exceeds the 32 MiB limit and cannot be shared" } }), { status: 413 })),
    );
    await expect(createTranscriptLink(summary, 60_000)).rejects.toThrow("32 MiB");
  });

  it("uses the desktop command outside the browser", async () => {
    mocks.web = false;
    mocks.call.mockResolvedValue({ id: "l-1", url: "https://srv/share/replay/t#k" });
    await expect(createTranscriptLink(summary, 60_000)).resolves.toBe("https://srv/share/replay/t#k");
    expect(mocks.call).toHaveBeenCalledWith("remote_share_transcript_create", { args: { transcriptId: "tr-1", ttlMs: 60_000 } });
    expect(mocks.read).not.toHaveBeenCalled();
  });

  it("reads revoked, expired and unknown links alike", async () => {
    for (const status of [404, 410]) {
      vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status })));
      await expect(fetchReplayData("tok")).rejects.toMatchObject({ reason: "invalid" });
    }
    vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 429 })));
    await expect(fetchReplayData("tok")).rejects.toBeInstanceOf(ReplayFetchError);
  });
});
