import type { SyncEncryptionState } from "../../ipc/types";
import type { E2EEProblem } from "../../ipc/generated/types";
import { currentDeviceSignals, isAndroidDevice, isMobileDevice } from "../../app/device";
import { t, translateMessage } from "../../i18n";

export interface EncryptionStateText {
  badge: string;
  tone: "green" | "amber" | "red";
  /** What happened. */
  text: string;
  /** What the user can do now. */
  next: string;
  /** This device can ask to be approved: at once, or only after the user confirmed the change of the account. */
  join?: "yes" | "ask";
}

const KEPT = t("The data on this device is kept.");

const STATES: Record<SyncEncryptionState, EncryptionStateText> = {
  active: {
    badge: t("On"),
    tone: "green",
    text: t("Your data is encrypted before it leaves this device. Only the devices listed here can read it; the server cannot."),
    next: "",
  },
  needs_approval: {
    badge: t("Approval needed"),
    tone: "amber",
    text: t("This account is end-to-end encrypted, and this device cannot read its data yet. Sync has not started."),
    next: t("Have another device that already syncs approve this one, or type the account key."),
    join: "yes",
  },
  removed: {
    badge: t("Removed"),
    tone: "red",
    text: t("This device was removed from the encrypted account, so it no longer syncs."),
    next: t("If you still want to use it here, have it approved again. If you did not remove it, check the device list on another device."),
    join: "yes",
  },
  switched_elsewhere: {
    badge: t("Sync stopped"),
    tone: "red",
    text: t("The server shows this account as encrypted with the keys of another device. Sync has stopped."),
    next: t("Did you turn on encryption on another device? If not, the server may be wrong: keep the keys on this device and ask whoever runs the server."),
    join: "ask",
  },
  rollback: {
    badge: t("Sync stopped"),
    tone: "red",
    text: t("The server sent data that your devices did not write. NexTerm did not use it and stopped syncing."),
    next: t("Ask whoever runs the server what changed. Do not type your account key until this is explained. Sync continues when the server shows the right data again."),
  },
  restored: {
    badge: t("Sync stopped"),
    tone: "amber",
    text: t("The server shows an older or different copy of your data. A restored backup looks like this, but so does tampering."),
    next: t("Ask whoever runs the server. If no backup was restored, change your sign-in password and stop using this server."),
  },
  downgraded: {
    badge: t("Sync stopped"),
    tone: "red",
    text: t("This account is encrypted, but the server says that it is not. NexTerm sent nothing and stopped syncing."),
    next: t("Ask whoever runs the server what changed. If it cannot be explained, do not trust this server."),
  },
  disabled: {
    badge: t("Turned off elsewhere"),
    tone: "amber",
    text: t("Encryption was turned off for this account on another device. This device stopped syncing, because the server could read its data from now on."),
    next: t("Check that you turned it off yourself. If you did not, change your sign-in password now and check your other devices."),
  },
  switching: {
    badge: t("Not finished"),
    tone: "amber",
    text: t("Turning on encryption was interrupted, and it is not known whether the server finished it. Sync waits until this is settled."),
    next: t("Check the connection to the server and leave NexTerm open."),
  },
  other_account: {
    badge: t("Different account"),
    tone: "red",
    text: t("This device has keys for this sign-in, but the server shows a different account under the same name. Sync has stopped."),
    next: t("Check the server address and the username. If the account was deleted and created again, ask whoever runs the server."),
  },
  unconfirmed_ordinary: {
    badge: t("Not encrypted"),
    tone: "amber",
    text: t("This device has the keys of an encrypted account, but this account is not encrypted. Nothing was sent, because the server could read it."),
    next: t("If you expected the encrypted account, sign out and check the server address and the username."),
  },
  unreadable_keys: {
    badge: t("Keys damaged"),
    tone: "red",
    text: t("The keys of this account on this device are damaged or incomplete, so it cannot sync."),
    next: t("Keep using your other devices. If you have a backup of the NexTerm data of this device, restore it."),
  },
};

const UNKNOWN_STATE: EncryptionStateText = {
  badge: t("Sync stopped"),
  tone: "amber",
  text: t("Encrypted sync has stopped on this device for a reason this version does not know."),
  next: t("Update NexTerm on this device."),
};

/** What a state of the encrypted account means. Every state but "active" keeps the local data, which the text says. */
export function encryptionStateText(state: string): EncryptionStateText {
  const known = Object.hasOwn(STATES, state) ? STATES[state as SyncEncryptionState] : UNKNOWN_STATE;
  return state === "active" ? known : { ...known, text: t("{first} {second}", { first: known.text, second: KEPT }) };
}

/** "disabled" while a request of this device is open: it may have been another one, and nobody has read the copy back. */
export function uncheckedStateText(): EncryptionStateText {
  return {
    badge: t("Turned off"),
    tone: "amber",
    text: t("Encryption is off. This device had asked for that, but it has not checked yet whether its own request did it and whether the server has all the data. Sync waits until then."),
    next: t("Ask the server again. Until then keep this device, the account key and the new recovery key."),
  };
}

/** "active" is only the last thing this device knows while its own request to turn encryption off has no answer. */
export function unknownStateText(): EncryptionStateText {
  return {
    badge: t("Not known"),
    tone: "amber",
    text: t("It is not known whether encryption is off: the answer of the server was lost. Keep the recovery key and the account key."),
    next: "",
  };
}

// Where the interface knows better than the backend what the user should do next. Every other reason shows the
// backend's own message, which is written for the user as well.
const REASONS: Record<string, string> = {
  busy: t("Another approval is still open on this device. Finish it or cancel it first."),
  key_not_prepared: t("The new account key is no longer valid here, because it was not used in time or belongs to another change. Use \"Check an account key\" to see which of your saved keys is valid, or start again."),
  members_changed: t("The devices of this account have changed in the meantime. Nothing was done. Look at the new list and decide again."),
  sign_in_again: t("This device signed in before the server was updated. It goes on syncing with that sign-in, but the server does not accept it for this step, and the saved password alone could not renew it. Sign in again, then repeat the step."),
  no_request: t("This approval is no longer open. Start again."),
  workspace_open: t("Some data on the server has no decision yet. Copy it, save it or give it up. Nothing was deleted."),
  workspace_unexpected: t("The server sent something that does not belong to the data NexTerm asked for. NexTerm copied nothing from this answer. If NexTerm is older than the server, update it first. Otherwise the server can be faulty or manipulated. If it happens again, stop, ask whoever runs the server, and delete nothing there until it is explained."),
  wrong_key: t("This is not the current account key. If you have replaced it, use the newest one."),
};

// Codes of errors that say the change was refused before it was made.
const REFUSALS = new Set(["bad_param", "forbidden", "not_found", "unsupported", "needs_confirm", "vault_locked", "vault_not_init", "decrypt", "crypto"]);

/** Whether a change may have been made although its command failed: everything but a clear refusal leaves that open. */
export function outcomeUnknown(cause: unknown): boolean {
  const code = (cause as { code?: unknown } | null)?.code;
  return typeof code !== "string" || !REFUSALS.has(code.toLowerCase());
}

/** A helpful sentence for an expected failure. It never contains what the user typed. */
export function problemText(problem: E2EEProblem): string {
  if (problem.reason === "stopped" && problem.state) {
    const { text, next } = encryptionStateText(problem.state);
    return next ? t("{first} {second}", { first: text, second: next }) : text;
  }
  // The backend's text speaks of two account keys, which only a change of the key has; its windows say so themselves.
  if (problem.reason === "unconfirmed" && !problem.memberId) {
    return t("The answer of the server was lost, so it is not known whether the change took effect. Try again to find out.");
  }
  const own = Object.hasOwn(REASONS, problem.reason) ? REASONS[problem.reason] : "";
  return own || translateMessage(problem.message) || t("This did not work. Try again in a moment.");
}

/** Names that read the same, so that the list can point at the check characters. */
export function sameNames(labels: readonly string[]): Set<string> {
  const key = (label: string) => label.normalize("NFKC").toLowerCase().replace(/\s+/g, "");
  const seen = new Map<string, number>();
  for (const label of labels) seen.set(key(label), (seen.get(key(label)) ?? 0) + 1);
  return new Set(labels.filter((label) => (seen.get(key(label)) ?? 0) > 1));
}

/**
 * A name to start from. A phone's host name says nothing ("localhost"), so the model is offered instead; a computer
 * returns "", which stands for its host name.
 */
export function suggestedDeviceName(): string {
  const signals = currentDeviceSignals();
  if (!isMobileDevice(signals)) return "";
  if (isAndroidDevice(signals)) {
    const model = /Android [^;)]+; ([^;)]+?)(?: Build\/[^;)]*)?[;)]/.exec(signals.userAgent)?.[1]?.trim();
    return model && model !== "K" && model !== "wv" ? model : t("Android device");
  }
  return /iPhone|iPod/.test(signals.userAgent) ? "iPhone" : "iPad";
}

/** Whether the user has to give the name: only a computer has a host name worth showing. */
export function deviceNameRequired(): boolean {
  return isMobileDevice(currentDeviceSignals());
}
