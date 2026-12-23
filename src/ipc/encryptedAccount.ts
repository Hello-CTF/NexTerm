// The server closes the workspace to the browser session of an end-to-end encrypted account. While one is signed in,
// nothing in this page may ask for the workspace: a page that still has it mounted is about to reload.
import type { AppError } from "./commands";

let workspaceClosed = false;

export function setWorkspaceClosed(closed: boolean): void {
  workspaceClosed = closed;
}

export function isWorkspaceClosed(): boolean {
  return workspaceClosed;
}

/** The refusal the server itself would send, for a request that is not sent. */
export function workspaceClosedError(): AppError {
  return { code: "forbidden", message: "This feature is not available on the server for an end-to-end encrypted account. Use the NexTerm app instead." };
}

// Raised when the server refused a request because the account is encrypted, which this page did not know. The refusal
// is only a hint: the listener asks /auth/me for the mode.
export const ACCOUNT_ENCRYPTED_EVENT = "nexterm:account-encrypted";

/**
 * Recognizes the server's refusals for encrypted accounts by the words both of their texts contain; see
 * ErrE2EEAccount and ErrE2EEServerClosed in internal/account.
 */
export function isEncryptedAccountRefusal(error: { code?: string; message?: string } | null | undefined): boolean {
  return error?.code === "forbidden" && typeof error.message === "string" && error.message.includes("end-to-end encrypted");
}

export function noteAccountRefusal(error: { code?: string; message?: string } | null | undefined): void {
  if (isEncryptedAccountRefusal(error)) window.dispatchEvent(new CustomEvent(ACCOUNT_ENCRYPTED_EVENT));
}
