// The IndexedDB databases the app opens; indexedDB.databases() is preferred when the webview offers it.
// Keep in sync with src/features/terminal/transcriptKeyframeCache.ts.
export const APP_INDEXED_DATABASES = ["nexterm-replay-keyframes"];

function deleteDatabase(name: string): Promise<boolean> {
  return new Promise((resolve) => {
    try {
      const request = indexedDB.deleteDatabase(name);
      request.onsuccess = () => resolve(true);
      request.onerror = () => resolve(false);
      // Blocked by an open connection: the delete completes once it closes, at the latest when the app quits.
      request.onblocked = () => resolve(true);
    } catch {
      resolve(false);
    }
  });
}

// eraseWebviewStorage clears what the interface keeps in the webview: local and session storage, the app's
// IndexedDB databases and Cache Storage. The desktop webview origin belongs to the app alone, so everything
// in it is cleared, not only keys with the nexterm prefix. It returns the stores that could not be cleared.
export async function eraseWebviewStorage(): Promise<string[]> {
  const failed: string[] = [];
  try {
    window.localStorage.clear();
  } catch {
    failed.push("localStorage");
  }
  try {
    window.sessionStorage.clear();
  } catch {
    failed.push("sessionStorage");
  }
  if (typeof indexedDB !== "undefined") {
    const names = new Set(APP_INDEXED_DATABASES);
    try {
      const listed = typeof indexedDB.databases === "function" ? await indexedDB.databases() : [];
      for (const database of listed) if (database.name) names.add(database.name);
    } catch {
      // The listing is optional; the known databases are still deleted.
    }
    for (const name of names) {
      if (!(await deleteDatabase(name))) failed.push(`IndexedDB ${name}`);
    }
  }
  if (typeof caches !== "undefined") {
    try {
      for (const key of await caches.keys()) await caches.delete(key);
    } catch {
      failed.push("Cache Storage");
    }
  }
  return failed;
}
