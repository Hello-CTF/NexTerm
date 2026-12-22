import { bytesToBase64 } from "../ui/base64";
import { localFileApi } from "./commands";

// One message to the backend holds at most this much: a file near the 128 MiB cap sent as one base64 string would
// need several times its size in the page, in the bridge and in the backend at once.
export const LOCAL_WRITE_PART_BYTES = 4 << 20;

// writeLocalBytes saves bytes under a local path; an existing entry is reported (exists) and left alone.
export async function writeLocalBytes(path: string, bytes: Uint8Array): Promise<{ exists: boolean }> {
  if (bytes.length <= LOCAL_WRITE_PART_BYTES) return localFileApi.write(path, bytesToBase64(bytes));
  const part = Array.from(crypto.getRandomValues(new Uint8Array(12)), (byte) => byte.toString(16).padStart(2, "0")).join("");
  try {
    for (let offset = 0; ; offset += LOCAL_WRITE_PART_BYTES) {
      const end = offset + LOCAL_WRITE_PART_BYTES;
      const last = end >= bytes.length;
      const result = await localFileApi.writePart({ path, part, offset, contentBase64: bytesToBase64(bytes.subarray(offset, end)), last });
      if (last || result.exists) return result;
    }
  } catch (error) {
    await localFileApi.writePart({ path, part, offset: 0, contentBase64: "", last: false, abort: true }).catch(() => undefined);
    throw error;
  }
}
