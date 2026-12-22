
import { WEB, httpUrl } from "./env";
import { authedFetch } from "./serverAuth";
import { t, translateMessage } from "../i18n";
import { ownError } from "../ui/errorText";

export interface StagedRef {
  id: string;
  path: string;
}

const stagedIds = new Map<string, string>();

const saveHandles = new Map<string, FileHandleLike>();

const CSRF_HEADER = "X-NexTerm-CSRF";

// With auth=on, the server enforces the CSRF header on POST/DELETE of cookie sessions;
// the rejection shape is always 403 + { code:"forbidden", message contains "CSRF" } (same convention as commands.ts).
function isCsrfRejection(status: number, text: string): boolean {
  if (status !== 403) return false;
  try {
    const body = JSON.parse(text) as { error?: { code?: string; message?: string } } | null;
    return (
      body?.error?.code === "forbidden" &&
      typeof body.error.message === "string" &&
      body.error.message.includes("CSRF")
    );
  } catch {
    return false;
  }
}

// csrfFetch carries the account session CSRF header on top of authedFetch; on an exact CSRF 403 it refreshes
// via /auth/me and retries the same request once. CSRF rejection happens in the requireAuth middleware before
// the blob handler, so the retry does not duplicate stage/reserve/delete; other 403s are returned as-is, no retry.
async function csrfFetch(url: string, init: RequestInit = {}): Promise<Response> {
  // Lazily load authApi: webFiles and authApi reference each other; dynamic import avoids a static cycle.
  const { authApi, getCsrfToken } = await import("./authApi");
  const send = (csrf: string | null): Promise<Response> =>
    authedFetch(url, {
      ...init,
      headers: {
        ...(init.headers as Record<string, string> | undefined),
        ...(csrf ? { [CSRF_HEADER]: csrf } : {}),
      },
    });
  const res = await send(getCsrfToken());
  if (res.status !== 403) return res;
  const text = await res.clone().text().catch(() => "");
  if (!isCsrfRejection(res.status, text)) return res;
  await authApi.me();
  return send(getCsrfToken());
}

export function isStagedPath(path: string): boolean {
  return stagedIds.has(path);
}

export function browserFilesAvailable(): boolean {
  return WEB;
}

export function pickBrowserFile(accept?: string): Promise<File | null> {
  if (!WEB || typeof document === "undefined") return Promise.resolve(null);
  return new Promise((resolve) => {
    const input = document.createElement("input");
    input.type = "file";
    if (accept) input.accept = accept;
    input.style.position = "fixed";
    input.style.left = "-9999px";
    input.style.width = "1px";
    input.style.height = "1px";
    document.body.appendChild(input);

    let settled = false;
    const finish = (file: File | null) => {
      if (settled) return;
      settled = true;
      window.removeEventListener("focus", onFocus);
      input.remove();
      resolve(file);
    };

    input.addEventListener("change", () => finish(input.files?.[0] ?? null));

    const onFocus = () => {
      window.setTimeout(() => {
        if (!input.files || input.files.length === 0) finish(null);
      }, 800);
    };
    window.addEventListener("focus", onFocus);

    input.click();
  });
}

// The blob routes reply to a refusal (quota, disk threshold, size limit) with a plain-text reason; JSON bodies
// come from the shared auth middleware and keep the status-only message.
async function refusalReason(res: Response): Promise<string> {
  const text = (await res.text().catch(() => "")).trim();
  if (!text || text.startsWith("{") || text.startsWith("<")) return "";
  return translateMessage(text);
}

async function readStagedRef(res: Response, what: string): Promise<StagedRef> {
  if (!res.ok) {
    const reason = await refusalReason(res);
    if (reason) throw ownError(t("{what} failed (HTTP {status}): {reason}", { what, status: res.status, reason }));
    throw ownError(t("{what} failed (HTTP {status})", { what, status: res.status }));
  }
  const body = (await res.json()) as { data?: Partial<StagedRef> };
  const id = body.data?.id;
  const path = body.data?.path;
  if (!id || !path) throw ownError(t("{what} failed: the service returned incomplete data. Try again.", { what }));
  return { id, path };
}

export async function stageFile(
  file: File,
  opts: { persist?: boolean; signal?: AbortSignal } = {},
): Promise<StagedRef> {
  const q = new URLSearchParams({ name: file.name || "upload.bin" });
  if (opts.persist) q.set("persist", "1");
  const res = await csrfFetch(httpUrl(`/files/blob?${q.toString()}`), {
    method: "POST",
    body: file,
    ...(opts.signal ? { signal: opts.signal } : {}),
  });
  const ref = await readStagedRef(res, t("Staging"));
  if (!opts.persist) stagedIds.set(ref.path, ref.id);
  return ref;
}

async function reserveTarget(name: string): Promise<StagedRef> {
  const q = new URLSearchParams({ name });
  const res = await csrfFetch(httpUrl(`/files/blob/reserve?${q.toString()}`), { method: "POST" });
  const ref = await readStagedRef(res, t("reserved drop location"));
  stagedIds.set(ref.path, ref.id);
  return ref;
}

async function askSaveHandle(
  name: string,
): Promise<{ handle: FileHandleLike } | "cancelled" | "unavailable"> {
  const win = window as unknown as {
    showSaveFilePicker?: (o: SavePickerOptionsLike) => Promise<FileHandleLike>;
  };
  if (typeof win.showSaveFilePicker !== "function") return "unavailable";
  try {
    return { handle: await win.showSaveFilePicker({ suggestedName: name }) };
  } catch (e) {
    if (isUserCancel(e)) return "cancelled";
    console.warn("[files] showSaveFilePicker failed during delivery; falling back to anchor download", e);
    return "unavailable";
  }
}

export async function requestSaveTarget(name: string): Promise<string | null> {
  const reserved = await reserveTarget(name);
  const picked = await askSaveHandle(name);
  if (picked === "cancelled") {
    await dropStaged(reserved.path);
    return null;
  }
  if (picked !== "unavailable") saveHandles.set(reserved.path, picked.handle);
  return reserved.path;
}

// The Android document picker hands out a copy of the chosen file (internal/platform/picked_files.go).
const ANDROID_PICKED = /\/cache\/wails-picker\/p?\d+\/[^/]+$/;

// dropStaged deletes the copy behind a chosen file once it is no longer needed; a path of the user is left alone.
export async function dropStaged(path: string): Promise<void> {
  if (!WEB && ANDROID_PICKED.test(path)) {
    const { localFileApi } = await import("./commands");
    await localFileApi.discardPicked(path);
    return;
  }
  const id = stagedIds.get(path);
  if (!id) return;
  stagedIds.delete(path);
  saveHandles.delete(path);
  await deleteBlob(id);
}

export async function deliverStaged(
  path: string,
  name?: string,
): Promise<"delivered" | "cancelled" | "not-staged"> {
  const id = stagedIds.get(path);
  if (!id) return "not-staged";
  stagedIds.delete(path);
  const handle = saveHandles.get(path);
  saveHandles.delete(path);
  let cleanup = false;
  try {
    const res = await authedFetch(httpUrl(`/files/blob?id=${encodeURIComponent(id)}`));
    if (!res.ok) throw ownError(t("Failed to read back the staged content (HTTP {status})", { status: res.status }));
    if (handle && res.body && typeof res.body.pipeTo === "function") {
      // The file goes to disk as it arrives; a large one would not fit in memory.
      await res.body.pipeTo((await handle.createWritable()) as unknown as WritableStream<Uint8Array>);
      cleanup = true;
      return "delivered";
    }
    const blob = await res.blob();
    if (handle) {
      const writable = await handle.createWritable();
      await writable.write(blob);
      await writable.close();
    } else {
      const saved = await saveBrowserBlob(name ?? baseName(path), blob);
      cleanup = true;
      if (!saved) return "cancelled";
    }
    cleanup = true;
    return "delivered";
  } finally {
    if (cleanup) await deleteBlob(id);
  }
}

async function deleteBlob(id: string): Promise<void> {
  await csrfFetch(httpUrl(`/files/blob?id=${encodeURIComponent(id)}`), { method: "DELETE" }).catch(
    () => undefined,
  );
}

interface WritableLike {
  write(data: Blob): Promise<void>;
  close(): Promise<void>;
}
interface FileHandleLike {
  createWritable(): Promise<WritableLike>;
}
interface SavePickerOptionsLike {
  suggestedName?: string;
}

function isUserCancel(e: unknown): boolean {
  return (e as { name?: string } | null)?.name === "AbortError";
}

export async function saveBrowserBlob(name: string, data: Blob): Promise<boolean> {
  const win = window as unknown as {
    showSaveFilePicker?: (o: SavePickerOptionsLike) => Promise<FileHandleLike>;
  };
  if (typeof win.showSaveFilePicker === "function") {
    try {
      const handle = await win.showSaveFilePicker({ suggestedName: name });
      const writable = await handle.createWritable();
      await writable.write(data);
      await writable.close();
      return true;
    } catch (e) {
      if (isUserCancel(e)) return false;
      console.warn("[files] showSaveFilePicker failed; falling back to anchor download", e);
    }
  }
  anchorDownload(name, data);
  return true;
}

function anchorDownload(name: string, data: Blob): void {
  const url = URL.createObjectURL(data);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.style.display = "none";
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 30_000);
}

export function baseName(path: string): string {
  const idx = Math.max(path.lastIndexOf("/"), path.lastIndexOf("\\"));
  return idx < 0 ? path : path.slice(idx + 1);
}
