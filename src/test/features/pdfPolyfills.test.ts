import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

type Newer = { withResolvers?: unknown; toSpliced?: unknown; transferToFixedLength?: unknown };
const owners = [
  [Promise, "withResolvers"],
  [Array.prototype, "toSpliced"],
  [ArrayBuffer.prototype, "transferToFixedLength"],
] as [Newer, keyof Newer][];

// What pdf.js expects of an engine such as Android WebView 105 or the WebKit of iOS 15 and does not bring itself.
describe("the functions pdf.js needs on older engines", () => {
  const present = owners.map(([owner, name]) => Object.getOwnPropertyDescriptor(owner, name));

  beforeEach(async () => {
    for (const [owner, name] of owners) delete owner[name];
    vi.resetModules();
    await import("../../features/files/pdfPolyfills");
  });

  afterEach(() => {
    owners.forEach(([owner, name], index) => {
      delete owner[name];
      if (present[index]) Object.defineProperty(owner, name, present[index]);
    });
  });

  it("settles a promise from outside", async () => {
    const { promise, resolve } = (Promise as unknown as { withResolvers(): { promise: Promise<number>; resolve(value: number): void } }).withResolvers();
    resolve(3);
    await expect(promise).resolves.toBe(3);
  });

  it("splices a copy and leaves the array as it was", () => {
    const list = [1, 2, 3];
    expect((list as unknown as { toSpliced(at: number, count: number): number[] }).toSpliced(1, 1)).toEqual([1, 3]);
    expect(list).toEqual([1, 2, 3]);
  });

  it("copies a buffer to a shorter and a longer one", () => {
    const { buffer } = new Uint8Array([1, 2, 3]) as unknown as { buffer: { transferToFixedLength(length?: number): ArrayBuffer } };
    expect([...new Uint8Array(buffer.transferToFixedLength(2))]).toEqual([1, 2]);
    expect([...new Uint8Array(buffer.transferToFixedLength(4))]).toEqual([1, 2, 3, 0]);
  });
});
