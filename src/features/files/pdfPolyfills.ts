// The build of pdf.js for older browsers brings most newer functions itself, but expects these.

interface Resolvers<T> {
  promise: Promise<T>;
  resolve: (value: T | PromiseLike<T>) => void;
  reject: (reason?: unknown) => void;
}

export {};

// Chromium 119, WebKit 17.4
(Promise as unknown as { withResolvers?: unknown }).withResolvers ??= function withResolvers<T>(this: PromiseConstructor): Resolvers<T> {
  let resolve!: Resolvers<T>["resolve"];
  let reject!: Resolvers<T>["reject"];
  const promise = new this<T>((yes, no) => {
    resolve = yes;
    reject = no;
  });
  return { promise, resolve, reject };
};

function addMethod(prototype: object, name: string, value: (...args: never[]) => unknown): void {
  if (!(name in prototype)) Object.defineProperty(prototype, name, { configurable: true, writable: true, value });
}

// Chromium 110, WebKit 16
addMethod(Array.prototype, "toSpliced", function toSpliced(this: unknown[], ...args: Parameters<unknown[]["splice"]>) {
  const copy = this.slice();
  copy.splice(...args);
  return copy;
});

// Chromium 114, WebKit 17.4. The old buffer stays usable, which only costs its memory for a while.
addMethod(ArrayBuffer.prototype, "transferToFixedLength", function transferToFixedLength(this: ArrayBuffer, length = this.byteLength) {
  const copy = new Uint8Array(length);
  copy.set(new Uint8Array(this, 0, Math.min(length, this.byteLength)));
  return copy.buffer;
});
