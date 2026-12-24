import { createContext } from "react";

/**
 * Set around a window that belongs to another state of the account than the one it is in now: the state, or "" for an
 * account that is not encrypted, or SIGNED_OUT. Null while the window can go on.
 */
export const AccountMoved = createContext<string | null>(null);

/** This device signed out, which says nothing about the encryption of the account. */
export const SIGNED_OUT = "signed_out";

/** The states in which the actions of a window for an approved device can work. */
export const APPROVED: readonly string[] = ["active"];
/** Getting approved moves the account through these by itself. */
export const JOINING: readonly string[] = ["needs_approval", "removed", "switched_elsewhere", "active"];

/** What to tell a window that works only in these states. */
export const movedFrom = (states: readonly string[], state: string | undefined): string | null => (states.includes(state ?? "") ? null : state ?? "");
