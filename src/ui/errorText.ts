import { knownMessage, operationLabel, t, translateMessage } from "../i18n";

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
  connection_unconfirmed: t("Connect to this target once by hand; after that NexTerm may connect to it on its own"),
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
// (written through internal/msg, so it is in the server catalog), one the interface wrote itself (ownText, ownError,
// appError), or the Chinese text of an older backend, and free of raw HTTP leftovers. Library and system errors
// ("SQLITE_BUSY: database is locked", "open /x: permission denied") are in no catalog, so they give way to the plain
// text of the error code and stay under "Details".
function readable(message: string): boolean {
  const text = stripHttp(message);
  if (RAW_HTTP.test(text)) return false;
  return ownMessages.has(text) || knownMessage(text) || LEGACY_SENTENCE.test(text.replace(LEGACY_LABEL, ""));
}

// plain is the text shown for an error object, in this order:
//  1. a readable message (see readable) as it is;
//  2. raw HTTP leftovers, a failed fetch or a failed dial as the sentence for that kind of failure;
//  3. a rejected input or an unsupported request as the text of its code with the reason the user needs to correct it;
//  4. a backend label naming the operation that failed, with a raw error after it ("Failed to listen on the
//     forwarding port: bind: address already in use"), as that label with the text of the code in place of the raw
//     error, so the user still learns what failed;
//  5. otherwise the text of the code, or a generic sentence for an unknown code.
// The raw message stays under "Details" in every case.
function plain(code: string, message: string): string {
  if (message && readable(message)) return stripHttp(message);
  if (RAW_HTTP.test(message)) return BAD_RESPONSE;
  if (NETWORK_ERROR.test(message)) return NETWORK_FAILURE;
  if (DIAL_ERROR.test(message)) return operationLabel(message, DIAL_FAILURE) ?? DIAL_FAILURE;
  const text = ERROR_CODE_TEXT[code] ?? GENERIC_FAILURE;
  if (REASON_CODES.has(code) && shortReason(message)) return t("{text} (reason: {trim})", { text, trim: translateMessage(message.trim()) });
  return operationLabel(message, LABEL_CODES.has(code) ? text : GENERIC_FAILURE) ?? text;
}

const REASON_CODES = new Set(["bad_param", "unsupported"]);
// Codes whose text still holds after a label that names the operation; for the catch-all codes the label is followed
// by the generic sentence, since "an internal error" would misstate a failure the label already describes.
const LABEL_CODES = new Set(Object.keys(ERROR_CODE_TEXT).filter((code) => code !== "internal"));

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

// errorSearchText is the untranslated text of an error, for code that recognizes an error by its wording: the English
// source of the shown text and the raw message behind it. What describeError shows is translated, and a message in
// no loaded catalog may show only as the plain text of its code, so wording checks read this instead; it holds the
// message whatever the language and whether or not a catalog loaded.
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

// ownError builds an Error whose message the interface wrote for the user (see ownText).
export function ownError(text: string, options?: ErrorOptions): Error {
  return new Error(markOwn(text), options);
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

// ownDescription reports whether describeError vouches for the text: a readable message, or a sentence it wrote in
// place of the raw one. A raw message it passes through ("Response body terminated", "boom") stays unrecognized, so
// the same text arriving later as a backend error is still treated as raw.
function ownDescription(e: unknown, described: string): boolean {
  return readable(described) || described !== rawMessage(e);
}

// messageText is the message an error carries, in the interface language where a catalog knows it, for a sentence
// that quotes the original text in full ("... ({raw})"); describeError may show only the plain text of its code.
export function messageText(e: unknown): string {
  return translateMessage(rawMessage(e));
}

function rawMessage(e: unknown): string {
  if (typeof e === "string") return e;
  if (typeof e === "number" || typeof e === "boolean") return String(e);
  if (e instanceof Error) return stripHttp(e.message);
  if (typeof e === "object" && e !== null) {
    const message = (e as { message?: unknown }).message;
    return typeof message === "string" ? message : "";
  }
  return "";
}

function quotesPluginOutput(e: object): boolean {
  const detail = (e as { detail?: unknown }).detail;
  return typeof detail === "object" && detail !== null && (detail as { kind?: unknown }).kind === "kube_exec_plugin_failure";
}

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
    // A credential plugin's message quotes what the program printed, which may read like a raw HTTP failure.
    if (quotesPluginOutput(e) && knownMessage(message)) return message;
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

// isConnectionUnconfirmed reports the refusal of work nobody asked for on a target the user has not connected to here
// with its present settings.
export function isConnectionUnconfirmed(e: unknown): boolean {
  return (e as { code?: unknown } | null)?.code === "connection_unconfirmed";
}
