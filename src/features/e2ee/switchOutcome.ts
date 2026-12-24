import type { E2EEProblem, E2EESwitchStatus } from "../../ipc/generated/types";

/** Whether the account is end-to-end encrypted after a command that turns it on or off. */
export type Outcome = "on" | "off" | "unknown";

const ON = new Set(["already_on", "unexpected_objects", "still_encrypted", "not_member"]);
const OFF = new Set(["switched_by_other", "copy_damaged", "not_encrypted"]);
/** Turning encryption on was refused, so it is still off. The server also refuses to turn it off with "switch_moved": it is still on then. */
const STILL_OFF = new Set(["key_stored", "account_key_needed", "switch_moved", "forbidden_by_operator", "key_not_prepared", "key_not_confirmed", "sign_in_again"]);
/**
 * Turning encryption off was refused, so it is still on. With "sign_in_again" the server refused the old session before it
 * looked at the request; only an earlier request can still leave the outcome open.
 */
const STILL_ON = new Set(["sign_in_again"]);
/** States of a stopped sync that the key log of the account proves. */
const ON_STATES = new Set(["needs_approval", "removed", "switched_elsewhere"]);

/**
 * What is known after a command failed. A reason that names the result counts most: after "copy_damaged" the status still
 * calls the request unconfirmed. Without a readable status, only a request that may have been `sent` leaves it open.
 */
export function switchOutcome(disable: boolean, problem: E2EEProblem | null, status: E2EESwitchStatus | null, sent: boolean): Outcome {
  const reason = problem?.reason ?? "";
  if (reason === "unconfirmed" || problem?.state === "switching") return "unknown";
  if (problem?.state === "disabled") return "off";
  if (ON_STATES.has(problem?.state ?? "")) return "on";
  // An open request to turn encryption off says nothing about turning it on.
  const open = (!!status?.unconfirmed && status.disable === disable) || status?.phase === "switching";
  // The server can refuse a request to turn encryption on with a clear reason while the phase is still open: this device
  // sends nothing then, and only "switch_moved" ends the phase.
  if (open && !disable) return "unknown";
  if (OFF.has(reason) || (!disable && STILL_OFF.has(reason))) return "off";
  if (open) return "unknown";
  if (ON.has(reason) || (disable && STILL_ON.has(reason))) return "on";
  if (status?.mode === "ordinary" || status?.mode === "enabling") return "off";
  if (status?.mode === "active" || status?.mode === "disabling") return "on";
  if (!status && sent && (!problem || reason === "offline")) return "unknown";
  return disable ? "on" : "off";
}
