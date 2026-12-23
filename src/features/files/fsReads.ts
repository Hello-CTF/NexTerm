// The reads the file tree waits for, by session and directory, so a refresh can give up on one the host never answered.
const running = new Map<string, Set<AbortController>>();

const keyOf = (sessionId: string, dir: string) => `${sessionId}\u0000${dir}`;

// ROOTS stands in for a directory where the read is the one of the session's roots.
export const ROOTS = "";

// abortableRead runs a read that abortReads can end. The query's own signal is not used: with it, React Query would
// also end the read when the tree unmounts, and listings are meant to finish then.
export async function abortableRead<T>(sessionId: string, dir: string, read: (signal: AbortSignal) => Promise<T>): Promise<T> {
  const key = keyOf(sessionId, dir);
  const controller = new AbortController();
  const reads = running.get(key) ?? new Set();
  running.set(key, reads.add(controller));
  try {
    return await read(controller.signal);
  } finally {
    reads.delete(controller);
    if (reads.size === 0 && running.get(key) === reads) running.delete(key);
  }
}

export function abortReads(sessionId: string, dirs: readonly string[]): void {
  for (const dir of dirs) running.get(keyOf(sessionId, dir))?.forEach((controller) => controller.abort());
}
