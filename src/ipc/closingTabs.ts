// Closing a terminal tab ends its stream, which looks the same as a lost one. Views ask here before they attach again.

// The stream's end can arrive a moment after the answer to the close.
const SETTLE_MS = 10_000;

interface Closing {
  timer?: ReturnType<typeof setTimeout>;
  // What to do about streams that ended meanwhile, should the tab stay open after all.
  onFailed: Set<() => void>;
}

const closing = new Map<string, Closing>();

export function forgetTabClosing(tabId: string): void {
  clearTimeout(closing.get(tabId)?.timer);
  closing.delete(tabId);
}

// whileClosingTab marks the tab as closing while close runs and shortly after it succeeded; a failed close undoes it.
export async function whileClosingTab<T>(tabId: string, close: () => Promise<T>): Promise<T> {
  const entry: Closing = { onFailed: closing.get(tabId)?.onFailed ?? new Set() };
  forgetTabClosing(tabId);
  closing.set(tabId, entry);
  try {
    const result = await close();
    if (closing.get(tabId) === entry) entry.timer = setTimeout(() => forgetTabClosing(tabId), SETTLE_MS);
    return result;
  } catch (error) {
    // The caller may close the tab in another way, or drop it because it is gone; only then is the stream wanted back.
    entry.timer = setTimeout(() => {
      if (closing.get(tabId) !== entry) return;
      forgetTabClosing(tabId);
      entry.onFailed.forEach((retry) => retry());
    }, 0);
    throw error;
  }
}

// tabIsClosing reports whether the tab is being closed; retry then runs if that close fails.
export function tabIsClosing(tabId: string, retry: () => void): boolean {
  const entry = closing.get(tabId);
  entry?.onFailed.add(retry);
  return entry !== undefined;
}
