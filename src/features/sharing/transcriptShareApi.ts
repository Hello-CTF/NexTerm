// Transcript share links: a time-limited public replay of one terminal history. Contract aligned with
// internal/server/transcript_share_http.go. The replay is encrypted on the client (transcriptShareFormat.ts) and only
// the ciphertext is uploaded; the key is placed in the link's fragment, which browsers never send to the server.
// WEB reads the server-side transcript, encrypts it here and uploads it; the desktop (and mobile) app does the same in
// Go through the linked account (remote_share_transcript_*), so the link URL comes back ready to copy.

import { AuthApiError, getCsrfToken, request, SESSION_EXPIRED_EVENT } from "../../ipc/authApi";
import { call, transcriptApi, type TranscriptSummary } from "../../ipc/commands";
import { apiBase, httpUrl, WEB } from "../../ipc/env";
import { t } from "../../i18n";
import { decodeBase64 } from "../terminal/transcriptText";
import { encryptReplay, ShareFormatError, type ShareRecord } from "./transcriptShareFormat";
import { ownError, ownText } from "../../ui/errorText";

export interface TranscriptLinkView {
  id: string;
  transcript_id: string;
  created_at: number;
  expires_at: number;
  revoked_at?: number;
  last_accessed_at?: number;
  size?: number;
}

const READ_PAGE_BYTES = 4 * 1024 * 1024;

export function transcriptReplayUrl(token: string, key: string): string {
  const base = apiBase() || window.location.origin;
  return `${base}/share/replay/${encodeURIComponent(token)}#${key}`;
}

export function shareFormatMessage(error: ShareFormatError): string {
  switch (error.code) {
    case "insecure":
      return t("This page is not on a secure connection (HTTPS), so the browser cannot encrypt the replay. Open it over HTTPS and try again");
    case "too_large":
      return t("The encrypted replay exceeds the 32 MiB limit and cannot be shared");
    default:
      return t("Could not build the shared content");
  }
}

async function readShareChunks(transcriptId: string): Promise<ShareRecord[]> {
  const chunks: ShareRecord[] = [];
  let afterSeq = 0;
  for (;;) {
    const page = await transcriptApi.read(transcriptId, afterSeq, READ_PAGE_BYTES);
    for (const chunk of page.chunks) {
      // Keyboard input never leaves this page; encodePayload drops it as well.
      if (chunk.kind === 1) continue;
      chunks.push({ kind: chunk.kind ?? 0, ts: chunk.ts, data: decodeBase64(chunk.dataBase64) });
    }
    if (page.done || page.chunks.length === 0) break;
    afterSeq = page.nextSeq;
  }
  return chunks;
}

async function uploadWeb(transcriptId: string, ttlMs: number, envelope: Uint8Array): Promise<{ token: string }> {
  const query = new URLSearchParams({ transcript_id: transcriptId, ttl_ms: String(ttlMs) });
  const headers: Record<string, string> = { accept: "application/json", "content-type": "application/octet-stream" };
  const csrf = getCsrfToken();
  if (csrf) headers["X-NexTerm-CSRF"] = csrf;
  let response: Response;
  try {
    response = await fetch(httpUrl(`/share/transcripts?${query.toString()}`), {
      method: "POST",
      headers,
      body: envelope as Uint8Array<ArrayBuffer>,
    });
  } catch (error) {
    throw new AuthApiError("disconnected", ownText(t("Cannot connect to the server: {value}", { value: error instanceof Error ? error.message : String(error) })), 0);
  }
  let payload: unknown = null;
  try {
    payload = await response.json();
  } catch {
    payload = null;
  }
  if (!response.ok) {
    if (response.status === 401) window.dispatchEvent(new CustomEvent(SESSION_EXPIRED_EVENT));
    const failure = payload as { error?: { code?: string; message?: string } } | null;
    throw new AuthApiError(failure?.error?.code ?? "internal", failure?.error?.message ?? ownText(t("The request did not succeed. Try again later.")), response.status);
  }
  return payload as { token: string };
}

// createTranscriptLink returns the public URL of a new link; the token and key appear only in it.
export async function createTranscriptLink(summary: TranscriptSummary, ttlMs: number): Promise<string> {
  if (!WEB) {
    const created = await call("remote_share_transcript_create", { args: { transcriptId: summary.id, ttlMs } });
    if (!created?.url) throw ownError(t("Could not build the shared content"));
    return created.url;
  }
  let encrypted: { envelope: Uint8Array; key: string };
  try {
    const chunks = await readShareChunks(summary.id);
    encrypted = await encryptReplay(
      {
        title: summary.tabTitle || undefined,
        host: summary.assetName || undefined,
        startedAt: summary.startedAt,
        endedAt: summary.endedAt ?? undefined,
      },
      chunks,
    );
  } catch (error) {
    if (error instanceof ShareFormatError) throw new Error(shareFormatMessage(error));
    throw error;
  }
  const created = await uploadWeb(summary.id, ttlMs, encrypted.envelope);
  return transcriptReplayUrl(created.token, encrypted.key);
}

/** The links of one transcript, or of the whole account. */
export async function listTranscriptLinks(transcriptId = ""): Promise<TranscriptLinkView[]> {
  if (!WEB) {
    const result = await call("remote_share_transcript_list", { args: { transcriptId } });
    return result?.links ?? [];
  }
  const result = await request<{ links?: TranscriptLinkView[] }>("GET", `/share/transcripts${transcriptId ? `?${new URLSearchParams({ transcript_id: transcriptId }).toString()}` : ""}`);
  return result.links ?? [];
}

export async function revokeTranscriptLink(id: string): Promise<void> {
  if (!WEB) {
    await call("remote_share_transcript_revoke", { args: { id } });
    return;
  }
  await request<{ ok: boolean }>("POST", `/share/transcripts/${encodeURIComponent(id)}/revoke`, undefined, { csrf: true });
}

export type ReplayFetchFailure = "invalid" | "rate_limited" | "network";

export class ReplayFetchError extends Error {
  constructor(readonly reason: ReplayFetchFailure) {
    super(reason);
    this.name = "ReplayFetchError";
  }
}

// fetchReplayData downloads a link's ciphertext anonymously. 404 (unknown) and 410 (revoked or expired) read the same
// to the viewer: the link no longer works.
export async function fetchReplayData(token: string): Promise<Uint8Array> {
  let response: Response;
  try {
    response = await fetch(httpUrl(`/share/replay/${encodeURIComponent(token)}/data`), { credentials: "omit", cache: "no-store" });
  } catch {
    throw new ReplayFetchError("network");
  }
  if (response.status === 404 || response.status === 410) throw new ReplayFetchError("invalid");
  if (response.status === 429) throw new ReplayFetchError("rate_limited");
  if (!response.ok) throw new ReplayFetchError("network");
  return new Uint8Array(await response.arrayBuffer());
}
