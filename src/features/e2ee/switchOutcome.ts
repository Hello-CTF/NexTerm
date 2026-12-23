import type { E2EEProblem, E2EESwitchStatus } from "../../ipc/generated/types";

/** Whether the account is end-to-end encrypted after a command that turns it on or off. */
export type Outcome = "on" | "off" | "unknown";

const ON = new Set(["already_on", "unexpected_objects", "still_encrypted", "not_member"]);
const OFF = new Set(["switched_by_other", "copy_damaged", "not_encrypted", "key_stored", "account_key_needed", "switch_moved", "forbidden_by_operator", "key_not_prepared", "key_not_confirmed"]);

/**
 * What is known after a command failed. A reason that names the result counts most: after "copy_damaged" the status still
 * calls the request unconfirmed. Without a readable status, only a request that may have been `sent` leaves it open.
 */
export function switchOutcome(disable: boolean, problem: E2EEProblem | null, status: E2EESwitchStatus | null, sent: boolean): Outcome {
  const reason = problem?.reason ?? "";
  if (reason === "unconfirmed" || problem?.state === "switching") return "unknown";
  // A disable request of this device can still be open when the server says that the account is encrypted.
  if (OFF.has(reason)) return "off";
  if (status?.unconfirmed || status?.phase === "switching") return "unknown";
  if (ON.has(reason)) return "on";
  if (status?.mode === "ordinary" || status?.mode === "enabling") return "off";
  if (status?.mode === "active" || status?.mode === "disabling") return "on";
  if (!status && sent && (!problem || reason === "offline")) return "unknown";
  return disable ? "on" : "off";
}
