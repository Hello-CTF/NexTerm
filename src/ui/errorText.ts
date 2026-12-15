import { knownMessage, t, translateMessage } from "../i18n";

// Plain-language text per error code: what failed and what to do next. The raw technical text stays available through
// describeErrorDetail for a "Details" disclosure.
const ERROR_CODE_TEXT: Record<string, string> = {
  internal: t("An internal app error occurred. Try again later; if it still fails, check the details"),
  bad_param: t("The input is not valid. Check it and try again."),
  io: t("Reading or writing the file failed. Check disk space and file permissions, then try again."),
  db: t("Reading or writing local data failed. Try again; if it still fails, restart the app."),
  db_migrate: t("Failed to upgrade local data; restart the app and try again"),
  crypto: t("Encryption failed; try again"),
  decrypt: t("Cannot decrypt the saved credential. Check the protection password, or enter the credential again."),
  bad_master_password: t("The protection password is incorrect; enter it again"),
  vault_locked: t("The credential vault is locked; unlock it first"),
  vault_not_init: t("The credential vault is not initialized yet; turn it on first in \"Settings > Credential protection\""),
  vault_already_init: t("The credential vault is already initialized; no need to repeat this"),
  host_key_pending: t("Confirm the host fingerprint first, and choose to trust it only after checking that it matches"),
  not_found: t("The content was not found. It may have been deleted."),
  unsupported: t("This environment does not support this action"),
  disconnected: t("The connection was lost. Reconnect and try again."),
  timeout: t("Timed out waiting. Check your network and try again"),
  forbidden: t("You do not have permission to perform this action"),
  conflict: t("The content was changed by another operation; refresh and try again"),
  metadata_conflict: t("The name was changed by another operation. Refresh and try again"),
  mfa_enrollment_required: t("Two-factor authentication must be set up first. Finish setting it up in account settings, then continue."),
  cancelled: t("Operation canceled"),
  needs_confirm: t("This action needs confirmation before it can continue"),
  ssh: t("The SSH connection or operation failed. Check the host address, account, and network and try again."),
  sftp: t("File transfer failed. Check the connection and path permissions, then try again."),
  winrm: t("The Windows remote connection failed. Check the host address, account, and WinRM settings and try again."),
  docker_not_installed: t("Docker is not installed on the target host"),
  docker_unavailable: t("Cannot reach Docker. Make sure the Docker service is running."),
  docker_forbidden: t("This account has no Docker permission. Use an account with permission or add it to the docker group"),
};

const GENERIC_FAILURE = t("The operation did not succeed. Try again later; if it still fails, check the details");
const BAD_RESPONSE = t("The service did not return a valid result. Try again later. If this keeps happening, check the service version or network proxy.");
const DIAL_FAILURE = t("Cannot connect to the target host. Check the address, port and network, then try again.");
const NETWORK_FAILURE = t("The network request failed. Check your network connection and try again.");

// Older agents and servers wrote their messages in Chinese; such text is a sentence for a person, not a raw error.
const LEGACY_SENTENCE = /\p{Script=Han}/u;
// A leading legacy "数据库错误: " label of an older backend is not itself an explanation.
const LEGACY_LABEL = /^[^:：]{1,12}(?:错误|失败)[:：]\s*/;
const RAW_HTTP = /HTTP\s*\d{3}|non-JSON|非\s*JSON|<!doctype|<html/i;
const DIAL_ERROR = /connection refused|ECONNREFUSED|no such host|i\/o timeout|dial tcp|network is unreachable|ETIMEDOUT/i;
const NETWORK_ERROR = /^(?:TypeError:\s*)?(?:Failed to fetch|NetworkError|Load failed)/i;

function stripHttp(message: string): string {
  return message.replace(/\s*[（(]\s*HTTP\s*\d{3}\s*[)）]/g, "");
}

// readable reports whether a message is already a sentence a user can act on: one of the backend's own messages
// (written through internal/msg, so it is in the server catalog), one the interface wrote itself (markOwn), or the
// Chinese text of an older backend, and free of
// raw HTTP leftovers. Library and system errors ("SQLITE_BUSY: database is locked", "open /x: permission denied")
// are in no catalog, so they give way to the plain text of the error code and stay under "Details".
function readable(message: string): boolean {
  const text = stripHttp(message);
  if (RAW_HTTP.test(text)) return false;
  return ownMessages.has(text) || knownMessage(text) || LEGACY_SENTENCE.test(text.replace(LEGACY_LABEL, ""));
}

function plain(code: string, message: string): string {
  if (message && readable(message)) return stripHttp(message);
  if (RAW_HTTP.test(message)) return BAD_RESPONSE;
  if (NETWORK_ERROR.test(message)) return NETWORK_FAILURE;
  if (DIAL_ERROR.test(message)) return DIAL_FAILURE;
  const text = ERROR_CODE_TEXT[code] ?? GENERIC_FAILURE;
  // A rejected input or an unsupported request carries the reason the user needs to correct it; keep it visible.
  if (REASON_CODES.has(code) && shortReason(message)) return t("{text} (reason: {trim})", { text, trim: message.trim() });
  return text;
}

const REASON_CODES = new Set(["bad_param", "unsupported"]);

function shortReason(message: string): boolean {
  const trimmed = message.trim();
  return trimmed !== "" && trimmed.length <= 160 && !RAW_HTTP.test(trimmed) && !/\n/.test(trimmed);
}

// Most callers show describeError(e) in a toast without a detail argument. The raw text of recent errors is remembered
// by the plain text it produced so the toast can still offer it under "Details".
const recentDetails = new Map<string, string>();

function remember(text: string, e: unknown): string {
  const detail = describeErrorDetail(e);
  if (detail && text.length >= 6) {
    recentDetails.delete(text);
    recentDetails.set(text, detail);
    if (recentDetails.size > 24) recentDetails.delete(recentDetails.keys().next().value as string);
  }
  return text;
}

/** detailForText finds the raw text behind a message built from describeError (the message may carry a prefix). */
export function detailForText(text: string): string | null {
  for (const [key, detail] of [...recentDetails.entries()].reverse()) {
    if (text.includes(key)) return detail;
  }
  return null;
}

// describeErrorSource is the message before translation, for code that recognizes a backend message by its
// English source text; what the user sees comes from describeError.
export function describeErrorSource(e: unknown): string {
  return describeErrorText(e);
}

// errorSearchText is the untranslated text of an error, for code that recognizes an error by patterns in its message:
// the English source of the shown text and the raw message behind it. What describeError shows is translated, and a
// raw message ("bind: address already in use") may show only as the plain text of its code.
export function errorSearchText(e: unknown): string {
  const detail = describeErrorDetail(e);
  const source = describeErrorText(e);
  return detail ? `${source}\n${detail}` : source;
}

export function describeError(e: unknown): string {
  // Backend messages arrive in English, the source language; they show in the interface language when the server
  // catalog has them.
  const described = describeErrorText(e);
  const text = translateMessage(described);
  if (ownDescription(e, described)) markOwn(text);
  return remember(text, e);
}

// Messages the interface wrote itself: what describeError produced and the errors appError builds. Text that comes
// back as the message of an error object (toAppError(e) wraps describeError(e)) is then still shown as it is. The set
// is bounded; an old entry that falls out only loses that recognition.
const ownMessages = new Set<string>();
const OWN_MESSAGE_LIMIT = 256;

function markOwn(text: string): string {
  if (!text) return text;
  ownMessages.delete(text);
  ownMessages.add(text);
  if (ownMessages.size > OWN_MESSAGE_LIMIT) ownMessages.delete(ownMessages.values().next().value as string);
  return text;
}

// ownText records text the interface wrote for the user, such as the message of an Error it throws, so it is shown as
// it is wherever it comes back as an error message.
export function ownText(text: string): string {
  return markOwn(text);
}

// readableMessage reports whether an error message is a sentence for the user (see readable) rather than raw
// technical text.
export function readableMessage(text: string): boolean {
  return readable(text);
}

// appError builds an error the interface reports itself, with a message already written for the user.
export function appError(code: string, message: string, detail?: Record<string, unknown>): { code: string; message: string; detail?: Record<string, unknown> } {
  markOwn(message);
  return detail === undefined ? { code, message } : { code, message, detail };
}

// ownDescription reports whether describeError wrote the text, rather than passing a raw message through: a raw
// string, or the message of a built-in runtime error ("Response body terminated"), stays unrecognized.
function ownDescription(e: unknown, described: string): boolean {
  if (typeof e === "string") return readable(e);
  if (e instanceof Error) return described !== e.message || !RUNTIME_ERRORS.some((type) => e instanceof type);
  return typeof e === "object" || e == null;
}

const RUNTIME_ERRORS: Array<abstract new (...args: never[]) => Error> = [TypeError, SyntaxError, RangeError, ReferenceError];

function describeErrorText(e: unknown): string {
  if (e == null) return t("Unknown error");
  if (typeof e === "string") return e;
  if (typeof e === "number" || typeof e === "boolean") return String(e);
  if (e instanceof Error) {
    if (NETWORK_ERROR.test(e.message)) return NETWORK_FAILURE;
    if (readable(e.message)) return stripHttp(e.message);
    const stripped = stripHttp(e.message);
    if (RAW_HTTP.test(stripped)) return BAD_RESPONSE;
    if (DIAL_ERROR.test(stripped)) return DIAL_FAILURE;
    return stripped || e.name;
  }

  if (typeof e === "object") {
    const o = e as { code?: unknown; message?: unknown };
    const code = typeof o.code === "string" ? o.code : "";
    const message = typeof o.message === "string" ? o.message : "";
    if (code || message) return plain(code, message);
    return GENERIC_FAILURE;
  }

  return String(e);
}

// describeErrorDetail returns the raw technical text for a "Details" disclosure, or null when it adds nothing beyond
// what describeError already shows.
export function describeErrorDetail(e: unknown): string | null {
  let raw = "";
  if (e instanceof Error) {
    raw = e.message;
  } else if (typeof e === "object" && e !== null) {
    const o = e as { code?: unknown; message?: unknown; detail?: unknown };
    const parts: string[] = [];
    if (typeof o.code === "string" && o.code) parts.push(`code=${o.code}`);
    if (typeof o.message === "string" && o.message) parts.push(o.message);
    if (typeof o.detail === "string") parts.push(o.detail);
    else if (o.detail !== undefined && o.detail !== null) {
      try {
        parts.push(JSON.stringify(o.detail));
      } catch {
        // ignore unserialisable detail
      }
    }
    raw = parts.join(" | ");
  } else if (typeof e === "string") {
    raw = e;
  }
  raw = raw.trim();
  if (!raw || raw === describeErrorText(e)) return null;
  return raw;
}
