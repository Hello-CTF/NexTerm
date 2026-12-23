// Closing a terminal tab ends its stream, which looks the same as a lost one. Views ask here before they attach again.

// The stream's end can arrive a moment after the answer to the close.
const SETTLE_MS = 10_000;
// A close that is not answered for this long no longer explains a lost stream.
const MAX_CLOSE_MS = 60_000;

interface Closing {
  // What to do about streams that ended meanwhile, should the tab stay open after all.
  onFailed: Set<() => void>;
}

const closing = new Map<string, Closing>();

export function forgetTabClosing(tabId: string): void {
  closing.delete(tabId);
}

// stayedOpen attaches the streams that ended meanwhile, or leaves that to a newer close of the same tab.
function stayedOpen(tabId: string, entry: Closing): void {
  const current = closing.get(tabId);
  if (current && current !== entry) {
    entry.onFailed.forEach((retry) => current.onFailed.add(retry));
    return;
  }
  forgetTabClosing(tabId);
  const retries = [...entry.onFailed];
  entry.onFailed.clear();
  retries.forEach((retry) => retry());
}

// whileClosingTab marks the tab as closing while close runs and shortly after it succeeded; a failed close undoes it.
export async function whileClosingTab<T>(tabId: string, close: () => Promise<T>): Promise<T> {
  const entry: Closing = { onFailed: closing.get(tabId)?.onFailed ?? new Set() };
  closing.set(tabId, entry);
  const overdue = setTimeout(() => stayedOpen(tabId, entry), MAX_CLOSE_MS);
  try {
    const result = await close();
    clearTimeout(overdue);
    setTimeout(() => {
      if (closing.get(tabId) === entry) forgetTabClosing(tabId);
    }, SETTLE_MS);
    return result;
  } catch (error) {
    // The caller may close the tab in another way, or drop it because it is gone; only then is the stream wanted back.
    // Another view may have attached the tab meanwhile, which removes the mark but does not bring this stream back.
    clearTimeout(overdue);
    setTimeout(() => stayedOpen(tabId, entry), 0);
    throw error;
  }
}

// tabIsClosing reports whether the tab is being closed; retry then runs if that close fails.
export function tabIsClosing(tabId: string, retry: () => void): boolean {
  const entry = closing.get(tabId);
  entry?.onFailed.add(retry);
  return entry !== undefined;
}
