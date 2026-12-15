import { create } from "zustand";
import type { TerminalAttentionEvent } from "../ipc/events";
import { t } from "../i18n";
import { isSessionMuted, subscribeMutedSessions } from "./mutedSessions";

// The attention state of a terminal tab, as the backend reports it. Helper tabs carry the helper's state; other tabs
// a state the backend derived from their output (source "observed"). "unknown" is never a guess: the tab is not
// connected or its helper reports nothing.
export type AwarenessState = "running" | "needs_me" | "just_finished" | "idle" | "exited" | "unknown";

export interface SessionAwareness {
  state: AwarenessState;
  source?: string;
  reason?: string;
  since?: string;
  seen: boolean;
  notable: boolean;
  exitCode?: number | null;
  // The text of the notification behind a needs_me state with reason notify.
  title?: string;
  body?: string;
  // The progress the program reports with OSC 9;4, independent of the state.
  progress?: TerminalProgress;
  // The user muted the session: its needs_me and just_finished states ask for nobody (see mutedSessions).
  muted?: boolean;
  version: number;
}

export type TerminalProgressState = "normal" | "error" | "indeterminate" | "paused";

export interface TerminalProgress {
  state: TerminalProgressState;
  // The percentage (0-100); absent when unknown, always for indeterminate.
  value?: number;
}

const PROGRESS_STATES: ReadonlySet<string> = new Set(["normal", "error", "indeterminate", "paused"]);

// toProgress drops a progress state this client does not know rather than guessing how to draw it.
function toProgress(progress: TerminalAttentionEvent["progress"]): TerminalProgress | undefined {
  if (!progress || !PROGRESS_STATES.has(progress.state)) return undefined;
  const state = progress.state as TerminalProgressState;
  const value = progress.value;
  if (state === "indeterminate" || typeof value !== "number" || !Number.isFinite(value)) return { state };
  return { state, value: Math.min(100, Math.max(0, Math.round(value))) };
}

const STATES: ReadonlySet<string> = new Set(["running", "needs_me", "just_finished", "idle", "exited", "unknown"]);

interface AwarenessStoreState {
  // Keyed by the backend terminal tab id.
  byTabId: ReadonlyMap<string, SessionAwareness>;
}

// A store of its own: attention changes arrive often and must not re-render the UI store's subscribers.
export const useAwarenessStore = create<AwarenessStoreState>(() => ({ byTabId: new Map() }));

// Only an explicit signal (bell, a program notification) or a user state rule asks for the user. A helper started
// before screen-shape guessing was removed can still report a guessed needs_me (reason "prompt", confidence
// "heuristic"); it is shown as running, here at the single point where every client path ingests a state.
function isGuessedAttention(event: TerminalAttentionEvent): boolean {
  if (event.state !== "needs_me" && event.state !== "just_finished") return false;
  if (event.reason === "prompt") return true;
  return event.confidence !== undefined && event.confidence !== "" && event.confidence !== "signal" && event.confidence !== "rule";
}

export function toAwareness(event: TerminalAttentionEvent): SessionAwareness {
  const awareness = toRawAwareness(event);
  return isSessionMuted(event.tabId) ? { ...awareness, muted: true } : awareness;
}

function toRawAwareness(event: TerminalAttentionEvent): SessionAwareness {
  if (isGuessedAttention(event)) {
    return {
      state: "running",
      source: event.source,
      since: event.since,
      seen: true,
      notable: false,
      progress: toProgress(event.progress),
      version: event.version,
    };
  }
  return {
    // A state this client does not know is shown as unknown rather than guessed.
    state: STATES.has(event.state) ? (event.state as AwarenessState) : "unknown",
    source: event.source,
    reason: event.reason,
    since: event.since,
    seen: event.seen === true,
    notable: event.notable === true,
    exitCode: event.exitCode,
    title: event.title || undefined,
    body: event.body || undefined,
    progress: toProgress(event.progress),
    version: event.version,
  };
}

// applyAwareness keeps, per tab, the event with the highest version: events and list replies may arrive out of order.
// A list entry without a version (a tab whose state was never published) only fills a tab nothing is known about.
// Versions restart with the backend process, so a full reload starts from an empty store (resetAwarenessStore).
export function applyAwareness(events: readonly TerminalAttentionEvent[]): void {
  if (events.length === 0) return;
  useAwarenessStore.setState((current) => {
    let next: Map<string, SessionAwareness> | undefined;
    for (const event of events) {
      if (!event.tabId) continue;
      const known = (next ?? current.byTabId).get(event.tabId);
      if (known && (event.version < known.version || (event.version === known.version && event.version > 0))) continue;
      next ??= new Map(current.byTabId);
      next.set(event.tabId, toAwareness(event));
    }
    return next ? { byTabId: next } : current;
  });
}

// markAwarenessSeenLocally marks a state seen on this device only, for a helper that cannot share the mark. The next
// state the backend reports replaces it.
export function markAwarenessSeenLocally(tabId: string, since: string): void {
  useAwarenessStore.setState((current) => {
    const known = current.byTabId.get(tabId);
    if (!known || known.seen || known.since !== since) return current;
    const next = new Map(current.byTabId);
    next.set(tabId, { ...known, seen: true });
    return { byTabId: next };
  });
}

// Muting or unmuting (here or on another device) restyles the states already known.
subscribeMutedSessions(() => {
  useAwarenessStore.setState((current) => {
    let next: Map<string, SessionAwareness> | undefined;
    for (const [tabId, known] of current.byTabId) {
      const muted = isSessionMuted(tabId);
      if ((known.muted === true) === muted) continue;
      next ??= new Map(current.byTabId);
      next.set(tabId, { ...known, muted: muted || undefined });
    }
    return next ? { byTabId: next } : current;
  });
});

export function resetAwarenessStore(): void {
  useAwarenessStore.setState((current) => (current.byTabId.size === 0 ? current : { byTabId: new Map() }));
}

export function useTabAwareness(tabId: string | undefined): SessionAwareness | undefined {
  return useAwarenessStore((state) => (tabId ? state.byTabId.get(tabId) : undefined));
}

export function tabAwareness(tabId: string): SessionAwareness | undefined {
  return useAwarenessStore.getState().byTabId.get(tabId);
}

export function useTabProgress(tabId: string | undefined): TerminalProgress | undefined {
  return useAwarenessStore((state) => (tabId ? state.byTabId.get(tabId)?.progress : undefined));
}

// progressLabel names a progress for screen readers and tooltips.
export function progressLabel(progress: TerminalProgress): string {
  const value = progress.value;
  switch (progress.state) {
    case "normal":
      return t("Progress {value}%", { value: value ?? 0 });
    case "error":
      return value === undefined ? t("Progress error") : t("Progress error ({value}%)", { value });
    case "paused":
      return value === undefined ? t("Progress paused") : t("Progress paused ({value}%)", { value });
    case "indeterminate":
      return t("In progress, amount unknown");
  }
}

// needsAttention: the user has not yet seen a state that asks for them, and did not mute the session.
export function needsAttention(awareness: SessionAwareness | undefined): boolean {
  return (
    awareness !== undefined &&
    !awareness.seen &&
    !awareness.muted &&
    (awareness.state === "needs_me" || awareness.state === "just_finished")
  );
}

export type AwarenessBadgeKind = "needs_me" | "just_finished" | "running" | "unknown";

export interface AwarenessBadge {
  kind: AwarenessBadgeKind;
  label: string;
  // outcome is set on just_finished only: "failed" for a nonzero exit code, "ok" for exit 0 or an unknown code.
  outcome?: "ok" | "failed";
}

// awarenessBadge decides what a tab shows. Idle and exited tabs show nothing (an exited tab is marked already), and a
// needs_me or just_finished state that was seen on any device, or belongs to a muted session, shows nothing either.
export function awarenessBadge(awareness: SessionAwareness | undefined): AwarenessBadge | null {
  if (!awareness) return null;
  if (awareness.muted && (awareness.state === "needs_me" || awareness.state === "just_finished")) return null;
  switch (awareness.state) {
    case "needs_me":
      if (awareness.seen) return null;
      return { kind: "needs_me", label: t("Needs attention") };
    case "just_finished": {
      if (awareness.seen) return null;
      const code = awareness.exitCode;
      const result = typeof code === "number" ? (code === 0 ? t(", succeeded") : t(", exit code {code}", { code })) : "";
      const outcome = typeof code === "number" && code !== 0 ? "failed" : "ok";
      return { kind: "just_finished", label: t("Command just finished{result}", { result }), outcome };
    }
    case "running":
      return { kind: "running", label: t("Running") };
    case "unknown":
      return { kind: "unknown", label: t("Status unknown: not connected or unavailable") };
    default:
      return null;
  }
}

const aggregateBadges = new Map<string, AwarenessBadge>();

function canonicalBadge(badge: AwarenessBadge): AwarenessBadge {
  const key = `${badge.kind}|${badge.outcome ?? ""}`;
  let known = aggregateBadges.get(key);
  if (!known) {
    known = badge;
    aggregateBadges.set(key, known);
  }
  return known;
}

// aggregateAttention picks the highest-priority unseen state across tabs: needs_me over just_finished, a failed finish over a successful one. Running and unknown never aggregate: a workspace
// shows only what asks for the user.
export function aggregateAttention(
  byTabId: ReadonlyMap<string, SessionAwareness>,
  tabIds: readonly string[],
): AwarenessBadge | null {
  let best: AwarenessBadge | null = null;
  let bestRank = -1;
  for (const id of tabIds) {
    const badge = awarenessBadge(byTabId.get(id));
    if (!badge || (badge.kind !== "needs_me" && badge.kind !== "just_finished")) continue;
    const rank =
      (badge.kind === "needs_me" ? 2 : 0) + (badge.outcome === "failed" ? 1 : 0);
    if (rank > bestRank) {
      best = badge;
      bestRank = rank;
    }
  }
  return best && canonicalBadge(best);
}

// useWorkspaceAttention subscribes to the aggregate only; the result is one of a few shared badge objects, so a
// workspace re-renders when its own aggregate changes and not on other tabs' updates.
export function useWorkspaceAttention(tabIds: readonly string[]): AwarenessBadge | null {
  return useAwarenessStore((state) => aggregateAttention(state.byTabId, tabIds));
}
