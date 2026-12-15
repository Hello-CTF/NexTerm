import { useEffect, useState, useSyncExternalStore } from "react";
import { FOCUS_MIN_GAP_MS } from "../../app/usePolling";
import { onPrivacyStatus, privacyApi, privacyBroken, type PrivacyStatus } from "../../ipc/privacy";
import { useUi } from "../../app/store";
import { modelApi, type ModelProfilesView } from "../../ipc/commands";
import type { ModelPrivacyOverride } from "../../ipc/types";
import { useChatModelChoice } from "./chatModelChoice";
import { setChatPrivacyChoice, useChatPrivacyChoice } from "./chatPrivacyChoice";
import { IconAlert, IconShield, IconShieldCheck } from "../../ui/icons";
import { showSettingsSection } from "../settings/settingsNavigation";
import { t } from "../../i18n";

export interface PrivacyGuardState { enabled: boolean; broken: boolean }
const OFF: PrivacyGuardState = { enabled: false, broken: false };

/** The guard a request really gets: an override (the chat's, else the profile's) wins over the global switch. */
export function privacyGuardFor(status: PrivacyStatus | null, override: ModelPrivacyOverride = ""): PrivacyGuardState {
  if (!status || override === "off") return OFF;
  if (override !== "on") return { enabled: status.config.enabled, broken: privacyBroken(status) };
  // Forced on while the global switch is off: a request is blocked unless a local model is chosen and usable.
  return { enabled: true, broken: !privacyUsable(status) };
}

/** Whether redaction can run at all: a chosen local model that is available. */
export function privacyUsable(status: PrivacyStatus): boolean {
  return Boolean(status.config.revision) && status.selection?.available !== false;
}

// Every indicator shares one privacy status: one fetch when the first one mounts, and one focus listener that refetches
// at most once per FOCUS_MIN_GAP_MS, however many chats and settings views show the guard.
let privacyStatus: PrivacyStatus | null = null;
let privacyLoadedAt = Number.NEGATIVE_INFINITY;
const privacySubscribers = new Set<() => void>();
let stopPrivacyFollow: (() => void) | null = null;

function loadPrivacyStatus(): void {
  privacyLoadedAt = Date.now();
  Promise.resolve().then(() => privacyApi.status()).catch(() => undefined);
}

function subscribePrivacyStatus(listener: () => void): () => void {
  privacySubscribers.add(listener);
  if (!stopPrivacyFollow) {
    const unsubscribe = onPrivacyStatus((next) => {
      privacyStatus = next;
      for (const notify of [...privacySubscribers]) notify();
    });
    const onFocus = () => {
      if (Date.now() - privacyLoadedAt >= FOCUS_MIN_GAP_MS) loadPrivacyStatus();
    };
    window.addEventListener("focus", onFocus);
    stopPrivacyFollow = () => {
      unsubscribe();
      window.removeEventListener("focus", onFocus);
    };
    loadPrivacyStatus();
  }
  return () => {
    privacySubscribers.delete(listener);
    if (privacySubscribers.size > 0 || !stopPrivacyFollow) return;
    stopPrivacyFollow();
    stopPrivacyFollow = null;
    // The next first indicator fetches afresh instead of showing a status from another session or account.
    privacyStatus = null;
    privacyLoadedAt = Number.NEGATIVE_INFINITY;
  };
}

const getPrivacyStatus = () => privacyStatus;

/** Follows the privacy status IPC; null until the first status arrives. */
export function usePrivacyStatus(): PrivacyStatus | null {
  return useSyncExternalStore(subscribePrivacyStatus, getPrivacyStatus);
}

/** Follows the privacy guard through the status IPC; unknown state counts as off. */
export function usePrivacyGuard(override: ModelPrivacyOverride = ""): PrivacyGuardState {
  return privacyGuardFor(usePrivacyStatus(), override);
}

/** The redaction override of the profile an AI chat tab uses: its own choice, else the default profile. */
export function useChatProfilePrivacy(tabKey: string): ModelPrivacyOverride {
  const revision = useUi((s) => s.modelProfilesRevision);
  const choice = useChatModelChoice(tabKey);
  const [view, setView] = useState<ModelProfilesView | null>(null);
  useEffect(() => {
    let active = true;
    Promise.resolve()
      .then(() => modelApi.overview())
      .then((next) => { if (active) setView(next); }, () => undefined);
    return () => { active = false; };
  }, [revision]);
  const id = choice ?? view?.activeId ?? undefined;
  return view?.profiles.find((profile) => profile.id === id)?.privacy ?? "";
}

export interface ChatPrivacy {
  /** The guard the tab's next message gets. */
  guard: PrivacyGuardState;
  /** Whether the tab's own temporary choice decides the guard. */
  temporary: boolean;
  /** Whether redaction can run, so turning it on would not block every request. */
  usable: boolean;
  known: boolean;
  /** Turns redaction on or off for the tab's next messages; a choice equal to the profile and global one is cleared. */
  toggle: () => void;
}

/** The redaction an AI chat tab's messages get, and the temporary switch for it. */
export function useChatPrivacy(tabKey: string): ChatPrivacy {
  const status = usePrivacyStatus();
  const profile = useChatProfilePrivacy(tabKey);
  const choice = useChatPrivacyChoice(tabKey);
  const guard = privacyGuardFor(status, choice ?? profile);
  const usable = status ? privacyUsable(status) : false;
  const toggle = () => {
    if (!status) return;
    const next = !guard.enabled;
    if (next && !usable) {
      openPrivacySettings();
      return;
    }
    const inherited = privacyGuardFor(status, profile).enabled;
    setChatPrivacyChoice(tabKey, next === inherited ? null : next ? "on" : "off");
    useUi.getState().pushToast("info", next ? t("Masking is on for this chat from the next message") : t("Masking is off for this chat from the next message"));
  };
  return { guard, temporary: choice !== undefined, usable, known: status !== null, toggle };
}

function openPrivacySettings(): void {
  useUi.getState().addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true });
  showSettingsSection("settings-ai-privacy");
}

// The guard shows as a lone shield next to the usage ring; its wording lives in the tooltip and the accessible name.
// With a chat switch it is a toggle button for the tab's next messages; without one it only reports the guard.
export function PrivacyIndicator({ guard, chat }: { guard: PrivacyGuardState; chat?: ChatPrivacy }) {
  if (!chat) {
    if (!guard.enabled) return null;
    if (!guard.broken) {
      return (
        <span
          className="nx-cbar-icon nx-privacy-icon is-on"
          role="status"
          title={t("Masking on: sensitive text is replaced with placeholders before sending; images are not masked")}
          aria-label={t("Masking on")}
        >
          <IconShieldCheck size={14} />
        </span>
      );
    }
    return (
      <button
        type="button"
        className="nx-cbar-icon nx-privacy-icon is-error"
        aria-label={t("Masking unavailable")}
        title={t("Masking unavailable: the local model is unavailable, so AI requests are blocked. Click to open Settings.")}
        onClick={openPrivacySettings}
      >
        <IconAlert size={14} />
      </button>
    );
  }
  if (!chat.known) return null;
  const source = chat.temporary ? t(" (temporary for this chat)") : "";
  if (guard.enabled && guard.broken) {
    return (
      <button
        type="button"
        className="nx-cbar-icon nx-privacy-icon is-error"
        aria-label={t("Masking unavailable")}
        aria-pressed={true}
        title={`${t("Masking unavailable: the local model is unavailable, so AI requests are blocked.")}${source}\n${t("Click to turn masking off for this chat; fix the local model in Settings")}`}
        onClick={chat.toggle}
      >
        <IconAlert size={14} />
      </button>
    );
  }
  if (guard.enabled) {
    return (
      <button
        type="button"
        className="nx-cbar-icon nx-privacy-icon is-on"
        aria-label={t("Masking on")}
        aria-pressed={true}
        title={`${t("Masking on: sensitive text is replaced with placeholders before sending; images are not masked")}${source}\n${t("Click to turn masking off for this chat")}`}
        onClick={chat.toggle}
      >
        <IconShieldCheck size={14} />
      </button>
    );
  }
  return (
    <button
      type="button"
      className="nx-cbar-icon nx-privacy-icon is-off"
      aria-label={t("Masking off")}
      aria-pressed={false}
      title={
        chat.usable
          ? `${t("Masking off: messages go to the AI service as written")}${source}\n${t("Click to turn masking on for this chat")}`
          : t("Masking not set up: click to download a model in Settings")
      }
      onClick={chat.toggle}
    >
      <IconShield size={14} />
    </button>
  );
}
