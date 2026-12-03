// Remote preview (preview links): creates anonymously openable previews of server-hosted terminal tabs; read-only or
// writable is decided by write at creation time (link view permission: "read"|"read_write"). Contract
// aligned with internal/server/preview_http.go: the create response is the only entry carrying the one-time token
// (list/revoke responses carry no token); the token is used only to assemble the public URL on the spot - never logged,
// persisted, or put into web storage. ttl_ms is always sent explicitly and must fall within the server-side
// minShareTTL(1 minute)-maxShareTTL(30 days) bounds.

import { request } from "../../ipc/authApi";
import { apiBase, wsUrl } from "../../ipc/env";

export type PreviewPermission = "read" | "read_write";

export interface PreviewLinkView {
  id: string;
  owner_id: string;
  session_id: string;
  // The WEB server always sends this; the desktop remote relay's link view (RemotePreviewLinkView) lacks the
  // field, and consumers treat missing/unknown values as read-only.
  permission?: PreviewPermission;
  created_at: number;
  expires_at: number;
  revoked_at?: number;
  last_accessed_at?: number;
  // Set on a link to a durable device terminal the server holds itself; session_id is then the durable (tab) id.
  device_id?: string;
}

export interface PreviewLinkCreateResponse extends PreviewLinkView {
  token: string;
}

export function createPreviewLink(input: { sessionId: string; ttlMs: number; write?: boolean }): Promise<PreviewLinkCreateResponse> {
  return request<PreviewLinkCreateResponse>(
    "POST",
    "/share/previews",
    { session_id: input.sessionId, ttl_ms: input.ttlMs, write: input.write ?? false },
    { csrf: true },
  );
}

export function listPreviewLinks(): Promise<{ links: PreviewLinkView[] }> {
  return request<{ links: PreviewLinkView[] }>("GET", "/share/previews");
}

export function revokePreviewLink(id: string): Promise<{ ok: boolean }> {
  return request<{ ok: boolean }>("POST", `/share/previews/${encodeURIComponent(id)}/revoke`, undefined, { csrf: true });
}

// previewPublicUrl assembles the public viewing address: GET /share/preview/{token} is served directly by the server
// as the SPA entry (anonymously openable, token URLs are always no-store). The token is used only for this one URL assembly.
export function previewPublicUrl(token: string): string {
  const base = apiBase() || window.location.origin;
  return `${base}/share/preview/${token}`;
}

export interface PreviewReady {
  sessionId: string;
  // This connection's server-assigned viewer ID.
  viewerId: string;
  permission: PreviewPermission;
  expiresAt: number;
  leaseMs?: number;
  // The PTY size the viewer renders (0 when unknown; the snapshot carries it too).
  cols: number;
  rows: number;
}

// guest: this viewer holds input control; owner: no guest does (the sharer's terminal); busy: another viewer does;
// revoked: the sharer took control back and guests may type again at until; offline (replies only): the input reached
// nobody, because the sharer's desktop relaying the terminal cannot take it now (reason too_large: the input exceeded
// the relay's frame cap).
export type PreviewControlState = "guest" | "owner" | "busy" | "revoked" | "offline";

export interface PreviewViewerEntry {
  id: string;
  name?: string;
  ordinal: number;
  controlling?: boolean;
}

export interface PreviewControl {
  state: PreviewControlState;
  // The server's answer to one input frame (the input was refused unless state is guest); otherwise a pushed change.
  reply?: boolean;
  holder?: PreviewViewerEntry;
  // The PTY follows this viewer's window (state guest only).
  fit?: boolean;
  until?: number;
  leaseUntil?: number;
  reason?: string;
}

// PreviewSnapshot is the first frame of the subscription channel: the current screen's plain text lines and cursor position, without scroll
// history or character attributes.
export interface PreviewSnapshot {
  lines: string[];
  cursorRow: number;
  cursorCol: number;
  cols: number;
  rows: number;
}

// snapshotEscape renders the current screen snapshot into a blank terminal: text lines spread from the top-left, then
// the cursor moves to the snapshot position. The snapshot carries no character attributes (the server screen model stores text only).
export function snapshotEscape(snapshot: PreviewSnapshot): string {
  const text = snapshot.lines.join("\r\n");
  const row = Math.max(0, Math.trunc(snapshot.cursorRow)) + 1;
  const col = Math.max(0, Math.trunc(snapshot.cursorCol)) + 1;
  return `${text}\x1b[${row};${col}H`;
}

export interface PreviewFailure {
  code: string;
  message: string;
}

export interface PreviewCloseInfo {
  code: number;
  reason: string;
  wasClean: boolean;
}

export interface PreviewHandlers {
  onReady: (ready: PreviewReady) => void;
  onSnapshot: (snapshot: PreviewSnapshot) => void;
  onOutput: (bytes: Uint8Array) => void;
  onError: (failure: PreviewFailure) => void;
  onClose: (info: PreviewCloseInfo) => void;
  onControl?: (control: PreviewControl) => void;
  // The PTY size changed; output after this frame is written for the new size.
  onResize?: (size: { cols: number; rows: number }) => void;
  onPresence?: (viewers: PreviewViewerEntry[]) => void;
}

function parseControlState(value: unknown): PreviewControlState | null {
  return value === "guest" || value === "owner" || value === "busy" || value === "revoked" || value === "offline" ? value : null;
}

function parseViewer(value: unknown): PreviewViewerEntry | null {
  if (typeof value !== "object" || value === null) return null;
  const raw = value as Record<string, unknown>;
  if (typeof raw.id !== "string" || !raw.id) return null;
  return {
    id: raw.id,
    ordinal: typeof raw.ordinal === "number" ? raw.ordinal : 0,
    ...(typeof raw.name === "string" && raw.name ? { name: raw.name } : {}),
    ...(raw.controlling === true ? { controlling: true } : {}),
  };
}

function positiveInt(value: unknown): number {
  return typeof value === "number" && Number.isInteger(value) && value > 0 ? value : 0;
}

export function previewWsUrl(token: string): string {
  return wsUrl(`/share/preview/${encodeURIComponent(token)}`);
}

// Input direction is allowed only for explicit read_write; any other value in the contract is treated as read-only.
function parsePermission(value: unknown): PreviewPermission {
  return value === "read_write" ? "read_write" : "read";
}

// PreviewConnection is the preview WS client: downstream carries ready/snapshot/resize/control/presence/error text frames
// and output binary frames; upstream input is binary frames (sendInput) and requests are text frames (setName, fitMe,
// fitHost); whether input is allowed is decided by ready's permission and the server's control frames.
export class PreviewConnection {
  private readonly socket: WebSocket;

  constructor(token: string, private readonly handlers: PreviewHandlers) {
    const socket = new WebSocket(previewWsUrl(token));
    socket.binaryType = "arraybuffer";
    socket.addEventListener("message", (event) => {
      if (typeof event.data === "string") {
        this.dispatchText(event.data);
      } else {
        this.handlers.onOutput(new Uint8Array(event.data as ArrayBuffer));
      }
    });
    socket.addEventListener("close", (event) => {
      this.handlers.onClose({ code: event.code, reason: event.reason, wasClean: event.wasClean });
    });
    this.socket = socket;
  }

  sendInput(data: string | Uint8Array): void {
    if (this.socket.readyState !== WebSocket.OPEN) return;
    this.socket.send(typeof data === "string" ? new TextEncoder().encode(data) : (data as Uint8Array<ArrayBuffer>));
  }

  // Requests are text frames: the display name (any link), and on writable links asking the PTY to follow this
  // viewer's window or the sharer's again (honoured only while this viewer holds control).
  setName(name: string): void {
    this.sendRequest({ type: "name", name });
  }

  fitMe(cols: number, rows: number): void {
    this.sendRequest({ type: "fit_me", cols, rows });
  }

  fitHost(): void {
    this.sendRequest({ type: "fit_host" });
  }

  private sendRequest(request: Record<string, unknown>): void {
    if (this.socket.readyState !== WebSocket.OPEN) return;
    this.socket.send(JSON.stringify(request));
  }

  close(): void {
    try {
      this.socket.close();
    } catch {
    }
  }

  private dispatchText(payload: string): void {
    let frame: unknown;
    try {
      frame = JSON.parse(payload);
    } catch {
      return;
    }
    if (typeof frame !== "object" || frame === null) return;
    const raw = frame as Record<string, unknown>;
    if (raw.type === "ready") {
      this.handlers.onReady({
        sessionId: typeof raw.session_id === "string" ? raw.session_id : "",
        viewerId: typeof raw.viewer_id === "string" ? raw.viewer_id : "",
        permission: parsePermission(raw.permission),
        expiresAt: typeof raw.expires_at === "number" ? raw.expires_at : 0,
        ...(typeof raw.lease_ms === "number" ? { leaseMs: raw.lease_ms } : {}),
        cols: positiveInt(raw.cols),
        rows: positiveInt(raw.rows),
      });
    } else if (raw.type === "snapshot") {
      this.handlers.onSnapshot({
        lines: Array.isArray(raw.lines) ? raw.lines.filter((line): line is string => typeof line === "string") : [],
        cursorRow: typeof raw.cursor_row === "number" ? raw.cursor_row : 0,
        cursorCol: typeof raw.cursor_col === "number" ? raw.cursor_col : 0,
        cols: typeof raw.cols === "number" ? raw.cols : 0,
        rows: typeof raw.rows === "number" ? raw.rows : 0,
      });
    } else if (raw.type === "control") {
      // An unknown state is dropped rather than read as control this viewer does not have.
      const state = parseControlState(raw.state);
      if (!state) return;
      const holder = parseViewer(raw.holder);
      this.handlers.onControl?.({
        state,
        ...(raw.reply === true ? { reply: true } : {}),
        ...(holder ? { holder } : {}),
        ...(raw.fit === true ? { fit: true } : {}),
        ...(typeof raw.until === "number" ? { until: raw.until } : {}),
        ...(typeof raw.lease_until === "number" ? { leaseUntil: raw.lease_until } : {}),
        ...(typeof raw.reason === "string" && raw.reason ? { reason: raw.reason } : {}),
      });
    } else if (raw.type === "resize") {
      const cols = positiveInt(raw.cols);
      const rows = positiveInt(raw.rows);
      if (cols > 0 && rows > 0) this.handlers.onResize?.({ cols, rows });
    } else if (raw.type === "presence") {
      const viewers = Array.isArray(raw.viewers) ? raw.viewers.map(parseViewer).filter((viewer) => viewer !== null) : [];
      this.handlers.onPresence?.(viewers);
    } else if (raw.type === "error") {
      this.handlers.onError({
        code: typeof raw.code === "string" ? raw.code : "internal",
        message: typeof raw.message === "string" ? raw.message : "",
      });
    }
  }
}
