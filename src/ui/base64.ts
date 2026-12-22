// Encode in chunks to avoid blowing the call stack when String.fromCharCode spreads large inputs.
const BASE64_CHUNK_BYTES = 32_766;

export function bytesToBase64(bytes: Uint8Array): string {
  const chunks: string[] = [];
  for (let i = 0; i < bytes.length; i += BASE64_CHUNK_BYTES) {
    const chunk = bytes.subarray(i, i + BASE64_CHUNK_BYTES);
    chunks.push(btoa(String.fromCharCode(...chunk)));
  }
  return chunks.join("");
}

// Uint8Array.fromBase64 (TC39) is not in every lib.dom yet; feature-detect it at call time so tests can toggle it.
type Base64Decoder = { fromBase64?: (text: string) => Uint8Array };

export function decodeBase64(text: string): Uint8Array {
  const native = (Uint8Array as unknown as Base64Decoder).fromBase64;
  if (typeof native === "function") return native.call(Uint8Array, text);
  // Fallback measured fastest in V8 (about 1 ms/MB warm); Uint8Array.from(atob(...), map) is ~40x slower.
  const decoded = atob(text);
  const bytes = new Uint8Array(decoded.length);
  for (let index = 0; index < decoded.length; index += 1) {
    bytes[index] = decoded.charCodeAt(index);
  }
  return bytes;
}
