import { vi } from "vitest";

// stubCoarsePointer makes media queries answer as a touch screen does; vi.unstubAllGlobals() undoes it.
export function stubCoarsePointer(): void {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: query === "(pointer: coarse)",
    media: query,
    onchange: null,
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
    addListener: () => undefined,
    removeListener: () => undefined,
    dispatchEvent: () => false,
  }));
}
