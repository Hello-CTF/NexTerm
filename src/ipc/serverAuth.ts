// Keep in sync with SESSION_EXPIRED_EVENT in src/ipc/authApi.ts: notify the auth gate to re-login on 401.
import { currentAuthSessionEpoch } from "./authSessionEpoch";
import { isWorkspaceClosed, noteAccountRefusal, workspaceClosedError } from "./encryptedAccount";

const SESSION_EXPIRED_EVENT = "nexterm:session-expired";

function notifySessionExpired(): void {
  window.dispatchEvent(new CustomEvent(SESSION_EXPIRED_EVENT));
}

// The caller reads the response itself, so the refusal is read from a copy.
async function noteRefusal(response: Response): Promise<void> {
  try {
    const body = JSON.parse(await response.text()) as { error?: { code?: string; message?: string } } | null;
    noteAccountRefusal(body?.error);
  } catch {
    // Not a JSON refusal.
  }
}

// authedFetch sends the workspace's own requests (/rpc and staged files); /auth and /admin do not go through it.
export async function authedFetch(input: string, init: RequestInit = {}): Promise<Response> {
  if (isWorkspaceClosed()) throw workspaceClosedError();
  const startedEpoch = currentAuthSessionEpoch();
  const response = await fetch(input, init);
  if (currentAuthSessionEpoch() !== startedEpoch) return response;
  if (response.status === 401) notifySessionExpired();
  else if (response.status === 403 && typeof response.clone === "function") void noteRefusal(response.clone());
  return response;
}
