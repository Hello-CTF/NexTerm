import { beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ write: vi.fn(), writePart: vi.fn() }));
vi.mock("../ipc/commands", () => ({ localFileApi: api }));

import { LOCAL_WRITE_PART_BYTES, writeLocalBytes } from "../ipc/localFileWrite";
import { decodeBase64 } from "../ui/base64";

beforeEach(() => vi.resetAllMocks());

describe("writeLocalBytes", () => {
  it("sends a small file at once", async () => {
    api.write.mockResolvedValue({ exists: false });
    await writeLocalBytes("/d/a", new Uint8Array([97]));
    expect(api.write).toHaveBeenCalledWith("/d/a", "YQ==");
    expect(api.writePart).not.toHaveBeenCalled();
  });

  it("sends a large file in bounded parts that add up to it", async () => {
    api.writePart.mockResolvedValue({ exists: false });
    const bytes = new Uint8Array(LOCAL_WRITE_PART_BYTES * 2 + 1).fill(7);
    bytes[LOCAL_WRITE_PART_BYTES] = 9;
    await writeLocalBytes("/d/a", bytes);
    const parts = api.writePart.mock.calls.map(([part]) => part);
    expect(parts.map(({ offset, last }) => [offset, last])).toEqual([[0, false], [LOCAL_WRITE_PART_BYTES, false], [LOCAL_WRITE_PART_BYTES * 2, true]]);
    expect(new Set(parts.map(({ part }) => part)).size).toBe(1);
    const joined = new Uint8Array(bytes.length);
    for (const { offset, contentBase64 } of parts) joined.set(decodeBase64(contentBase64), offset);
    expect(joined.every((byte, index) => byte === bytes[index])).toBe(true);
  });

  it("stops at a taken name and drops the parts after a failure", async () => {
    const bytes = new Uint8Array(LOCAL_WRITE_PART_BYTES + 1);
    api.writePart.mockResolvedValueOnce({ exists: true });
    await expect(writeLocalBytes("/d/a", bytes)).resolves.toEqual({ exists: true });
    expect(api.writePart).toHaveBeenCalledTimes(1);
    api.writePart.mockRejectedValueOnce(new Error("disk full")).mockResolvedValue({ exists: false });
    await expect(writeLocalBytes("/d/a", bytes)).rejects.toThrow("disk full");
    expect(api.writePart).toHaveBeenLastCalledWith(expect.objectContaining({ abort: true }));
  });
});
