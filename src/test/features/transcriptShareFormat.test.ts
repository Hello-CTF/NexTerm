import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  decodeKey,
  decodePayload,
  decompress,
  decryptReplay,
  encryptReplay,
  open,
  seal,
  SHARE_AAD,
  ShareFormatError,
} from "../../features/sharing/transcriptShareFormat";

// Written by internal/transcriptshare/format_test.go (-update-transcriptshare-vector).
interface Vector {
  aad: string;
  key: string;
  nonce: string;
  plaintext: string;
  envelope: string;
  fixture: {
    envelope: string;
    meta: Record<string, unknown>;
    records: { kind: number; ts: number; data: string }[];
  };
}

const vector = JSON.parse(readFileSync("internal/transcriptshare/testdata/vector_v1.json", "utf8")) as Vector;

const hex = (text: string) => Uint8Array.from(text.match(/../g)!.map((byte) => parseInt(byte, 16)));
const toHex = (bytes: Uint8Array) => Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
const base64 = (text: string) => Uint8Array.from(atob(text), (char) => char.charCodeAt(0));
const text = (value: string) => new TextEncoder().encode(value);

describe("transcript share format", () => {
  it("seals the shared vector byte for byte like the Go implementation", async () => {
    expect(vector.aad).toBe(SHARE_AAD);
    const envelope = await seal(decodeKey(vector.key), hex(vector.nonce), hex(vector.plaintext));
    expect(toHex(envelope)).toBe(vector.envelope);
    expect(toHex(await open(decodeKey(vector.key), envelope))).toBe(vector.plaintext);
  });

  it("decodes the Go-built fixture", async () => {
    const { meta, records } = await decryptReplay(base64(vector.fixture.envelope), vector.key);
    expect(meta).toEqual(vector.fixture.meta);
    expect(records.map((record) => ({ kind: record.kind, ts: record.ts, data: btoa(String.fromCharCode(...record.data)) }))).toEqual(
      vector.fixture.records,
    );
  });

  it("round-trips a replay and never includes keyboard input", async () => {
    const chunks = [
      { kind: 2, ts: 1000, data: text('{"cols":80,"rows":24}') },
      { kind: 1, ts: 1100, data: text("secret-password\r") },
      { kind: 0, ts: 1200, data: text("hello\r\n") },
    ];
    const { envelope, key } = await encryptReplay({ title: "t", startedAt: 1000 }, chunks);
    expect(new TextDecoder().decode(envelope).includes("hello")).toBe(false);
    const compressed = await open(decodeKey(key), envelope);
    const payload = await decompress(compressed);
    expect(new TextDecoder().decode(payload).includes("secret-password")).toBe(false);
    const { meta, records } = decodePayload(payload);
    expect(meta).toMatchObject({ title: "t", cols: 80, rows: 24 });
    expect(records.map((record) => record.kind)).toEqual([2, 0]);
  });

  it("rejects a wrong or malformed key", async () => {
    const otherKey = "A".repeat(43);
    await expect(decryptReplay(base64(vector.fixture.envelope), otherKey)).rejects.toMatchObject({ code: "decrypt" });
    await expect(decryptReplay(base64(vector.fixture.envelope), "short")).rejects.toBeInstanceOf(ShareFormatError);
    await expect(decryptReplay(base64(vector.fixture.envelope), "short")).rejects.toMatchObject({ code: "key" });
  });
});
