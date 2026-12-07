// The encrypted payload of a shared terminal history replay. This is the TypeScript side of
// internal/transcriptshare/format.go (the format is documented there); both implementations are pinned by
// internal/transcriptshare/testdata/vector_v1.json.
//
// Envelope: "NXRS" | version 1 | nonce[12] | AES-256-GCM(key, nonce, AAD, gzip(payload)) + tag
// Payload:  "NXRP" | version 1 | metaLen u32 BE | meta JSON | (kind u8 | ts f64 BE | len u32 BE | data)*
// Only output (kind 0) and resize (kind 2) records are written: keyboard input can carry passwords.

export const SHARE_VERSION = 1;
export const SHARE_AAD = "nexterm-transcript-share-v1";
export const SHARE_KEY_BYTES = 32;
export const SHARE_NONCE_BYTES = 12;
const TAG_BYTES = 16;
const ENVELOPE_HEADER_BYTES = 4 + 1 + SHARE_NONCE_BYTES;
// Same caps as the Go side: the server refuses a larger upload, and a viewer refuses a larger decompressed payload.
export const SHARE_MAX_ENVELOPE_BYTES = 32 * 1024 * 1024;
export const SHARE_MAX_PAYLOAD_BYTES = 512 * 1024 * 1024;
const MAX_COMPRESSED_BYTES = SHARE_MAX_ENVELOPE_BYTES - ENVELOPE_HEADER_BYTES - TAG_BYTES;
const MAX_META_BYTES = 64 * 1024;
const RECORD_HEADER_BYTES = 1 + 8 + 4;

const KIND_OUTPUT = 0;
const KIND_RESIZE = 2;

const ENVELOPE_MAGIC = [0x4e, 0x58, 0x52, 0x53]; // NXRS
const PAYLOAD_MAGIC = [0x4e, 0x58, 0x52, 0x50]; // NXRP

export interface ShareMeta {
  title?: string;
  host?: string;
  startedAt: number;
  endedAt?: number;
  cols?: number;
  rows?: number;
}

export interface ShareRecord {
  kind: number;
  ts: number;
  data: Uint8Array;
}

// insecure: the page has no WebCrypto (not a secure context); key: the link's key is missing or malformed;
// decrypt: the key does not open the replay or the replay is corrupt; too_large: over the size cap.
export type ShareFormatErrorCode = "insecure" | "key" | "decrypt" | "too_large";

export class ShareFormatError extends Error {
  constructor(readonly code: ShareFormatErrorCode) {
    super(code);
    this.name = "ShareFormatError";
  }
}

function subtle(): SubtleCrypto {
  const value = globalThis.crypto?.subtle;
  if (!value || typeof CompressionStream === "undefined" || typeof DecompressionStream === "undefined") {
    throw new ShareFormatError("insecure");
  }
  return value;
}

// shareCryptoAvailable reports whether this page can build or open a shared replay (WebCrypto needs HTTPS or localhost).
export function shareCryptoAvailable(): boolean {
  try {
    subtle();
    return true;
  } catch {
    return false;
  }
}

function startsWith(bytes: Uint8Array, magic: number[]): boolean {
  return magic.every((value, index) => bytes[index] === value);
}

function concat(parts: Uint8Array[], total: number): Uint8Array {
  const out = new Uint8Array(total);
  let offset = 0;
  for (const part of parts) {
    out.set(part, offset);
    offset += part.byteLength;
  }
  return out;
}

function parseResize(data: Uint8Array): { cols: number; rows: number } | null {
  try {
    const parsed = JSON.parse(new TextDecoder().decode(data)) as { cols?: unknown; rows?: unknown };
    if (Number.isInteger(parsed.cols) && Number.isInteger(parsed.rows) && (parsed.cols as number) > 0 && (parsed.rows as number) > 0) {
      return { cols: parsed.cols as number, rows: parsed.rows as number };
    }
  } catch {
    // Not a size.
  }
  return null;
}

// encodePayload lays out the uncompressed payload. Input and unknown kinds are dropped; a resize before the first
// output fixes the initial size when meta has none, as on the Go side.
export function encodePayload(meta: ShareMeta, chunks: readonly ShareRecord[]): Uint8Array {
  const records = chunks.filter((chunk) => chunk.kind === KIND_OUTPUT || chunk.kind === KIND_RESIZE);
  const header: ShareMeta = { ...meta };
  if (!(header.cols && header.rows && header.cols > 0 && header.rows > 0)) {
    for (const record of records) {
      if (record.kind === KIND_OUTPUT) break;
      const size = parseResize(record.data);
      if (size) {
        header.cols = size.cols;
        header.rows = size.rows;
        break;
      }
    }
  }
  // Field names and omissions follow the Go encoder.
  const metaJson = new TextEncoder().encode(
    JSON.stringify({
      ...(header.title ? { title: header.title } : {}),
      ...(header.host ? { host: header.host } : {}),
      startedAt: header.startedAt,
      ...(header.endedAt ? { endedAt: header.endedAt } : {}),
      ...(header.cols ? { cols: header.cols } : {}),
      ...(header.rows ? { rows: header.rows } : {}),
    }),
  );
  let total = 9 + metaJson.byteLength;
  for (const record of records) total += RECORD_HEADER_BYTES + record.data.byteLength;
  const out = new Uint8Array(total);
  const view = new DataView(out.buffer);
  out.set(PAYLOAD_MAGIC, 0);
  out[4] = SHARE_VERSION;
  view.setUint32(5, metaJson.byteLength);
  out.set(metaJson, 9);
  let offset = 9 + metaJson.byteLength;
  for (const record of records) {
    out[offset] = record.kind;
    view.setFloat64(offset + 1, record.ts);
    view.setUint32(offset + 9, record.data.byteLength);
    out.set(record.data, offset + RECORD_HEADER_BYTES);
    offset += RECORD_HEADER_BYTES + record.data.byteLength;
  }
  return out;
}

export function decodePayload(payload: Uint8Array): { meta: ShareMeta; records: ShareRecord[] } {
  if (payload.byteLength < 9 || !startsWith(payload, PAYLOAD_MAGIC) || payload[4] !== SHARE_VERSION) {
    throw new ShareFormatError("decrypt");
  }
  const view = new DataView(payload.buffer, payload.byteOffset, payload.byteLength);
  const metaLen = view.getUint32(5);
  if (metaLen > MAX_META_BYTES || 9 + metaLen > payload.byteLength) throw new ShareFormatError("decrypt");
  let meta: ShareMeta;
  try {
    meta = JSON.parse(new TextDecoder().decode(payload.subarray(9, 9 + metaLen))) as ShareMeta;
  } catch {
    throw new ShareFormatError("decrypt");
  }
  if (!meta || typeof meta !== "object" || typeof meta.startedAt !== "number") throw new ShareFormatError("decrypt");
  const records: ShareRecord[] = [];
  let offset = 9 + metaLen;
  while (offset < payload.byteLength) {
    if (payload.byteLength - offset < RECORD_HEADER_BYTES) throw new ShareFormatError("decrypt");
    const kind = payload[offset];
    const ts = view.getFloat64(offset + 1);
    const size = view.getUint32(offset + 9);
    const start = offset + RECORD_HEADER_BYTES;
    if (size > payload.byteLength - start || !Number.isFinite(ts)) throw new ShareFormatError("decrypt");
    records.push({ kind, ts, data: payload.subarray(start, start + size) });
    offset = start + size;
  }
  return { meta, records };
}

async function pipe(data: Uint8Array, transform: CompressionStream | DecompressionStream, limit: number): Promise<Uint8Array> {
  const input = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(data);
      controller.close();
    },
  });
  const reader = input.pipeThrough(transform as unknown as ReadableWritablePair<Uint8Array, Uint8Array>).getReader();
  const parts: Uint8Array[] = [];
  let total = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    total += value.byteLength;
    if (total > limit) {
      await reader.cancel();
      throw new ShareFormatError("too_large");
    }
    parts.push(value);
  }
  return concat(parts, total);
}

export function compress(payload: Uint8Array): Promise<Uint8Array> {
  subtle();
  return pipe(payload, new CompressionStream("gzip"), MAX_COMPRESSED_BYTES);
}

export async function decompress(compressed: Uint8Array): Promise<Uint8Array> {
  subtle();
  try {
    return await pipe(compressed, new DecompressionStream("gzip"), SHARE_MAX_PAYLOAD_BYTES);
  } catch (error) {
    if (error instanceof ShareFormatError) throw error;
    throw new ShareFormatError("decrypt");
  }
}

async function importKey(key: Uint8Array, usage: KeyUsage): Promise<CryptoKey> {
  if (key.byteLength !== SHARE_KEY_BYTES) throw new ShareFormatError("key");
  return subtle().importKey("raw", key as Uint8Array<ArrayBuffer>, "AES-GCM", false, [usage]);
}

// seal builds the envelope with the given nonce; encryptReplay draws a fresh key and nonce.
export async function seal(key: Uint8Array, nonce: Uint8Array, compressed: Uint8Array): Promise<Uint8Array> {
  if (nonce.byteLength !== SHARE_NONCE_BYTES) throw new ShareFormatError("key");
  if (compressed.byteLength > MAX_COMPRESSED_BYTES) throw new ShareFormatError("too_large");
  const cryptoKey = await importKey(key, "encrypt");
  const sealed = new Uint8Array(
    await subtle().encrypt(
      { name: "AES-GCM", iv: nonce as Uint8Array<ArrayBuffer>, additionalData: new TextEncoder().encode(SHARE_AAD) },
      cryptoKey,
      compressed as Uint8Array<ArrayBuffer>,
    ),
  );
  const envelope = new Uint8Array(ENVELOPE_HEADER_BYTES + sealed.byteLength);
  envelope.set(ENVELOPE_MAGIC, 0);
  envelope[4] = SHARE_VERSION;
  envelope.set(nonce, 5);
  envelope.set(sealed, ENVELOPE_HEADER_BYTES);
  return envelope;
}

export async function open(key: Uint8Array, envelope: Uint8Array): Promise<Uint8Array> {
  if (envelope.byteLength < ENVELOPE_HEADER_BYTES + TAG_BYTES || !startsWith(envelope, ENVELOPE_MAGIC) || envelope[4] !== SHARE_VERSION) {
    throw new ShareFormatError("decrypt");
  }
  const cryptoKey = await importKey(key, "decrypt");
  try {
    return new Uint8Array(
      await subtle().decrypt(
        {
          name: "AES-GCM",
          iv: envelope.slice(5, ENVELOPE_HEADER_BYTES),
          additionalData: new TextEncoder().encode(SHARE_AAD),
        },
        cryptoKey,
        envelope.slice(ENVELOPE_HEADER_BYTES),
      ),
    );
  } catch {
    throw new ShareFormatError("decrypt");
  }
}

export function encodeKey(key: Uint8Array): string {
  let binary = "";
  for (const byte of key) binary += String.fromCharCode(byte);
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

export function decodeKey(text: string): Uint8Array {
  if (!/^[A-Za-z0-9_-]{43}$/.test(text)) throw new ShareFormatError("key");
  const binary = atob(text.replace(/-/g, "+").replace(/_/g, "/") + "=");
  const key = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) key[i] = binary.charCodeAt(i);
  if (key.byteLength !== SHARE_KEY_BYTES) throw new ShareFormatError("key");
  return key;
}

// encryptReplay builds, compresses and encrypts a replay under a fresh key; the key goes only into the link fragment.
export async function encryptReplay(meta: ShareMeta, chunks: readonly ShareRecord[]): Promise<{ envelope: Uint8Array; key: string }> {
  const compressed = await compress(encodePayload(meta, chunks));
  const key = crypto.getRandomValues(new Uint8Array(SHARE_KEY_BYTES));
  const nonce = crypto.getRandomValues(new Uint8Array(SHARE_NONCE_BYTES));
  return { envelope: await seal(key, nonce, compressed), key: encodeKey(key) };
}

export async function decryptReplay(envelope: Uint8Array, keyText: string): Promise<{ meta: ShareMeta; records: ShareRecord[] }> {
  const key = decodeKey(keyText);
  return decodePayload(await decompress(await open(key, envelope)));
}
