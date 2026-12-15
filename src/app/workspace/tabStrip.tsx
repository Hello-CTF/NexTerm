import { useEffect, useState, type ReactNode } from "react";
import { hasCustomTitle, useUi, type AppTab } from "../store";
import { useTabUnread } from "../unreadStore";
import {
  awarenessBadge,
  progressLabel,
  useTabAwareness,
  useTabProgress,
  type AwarenessBadge,
  type TerminalProgress,
} from "../sessionAwarenessStore";
import { useTerminalTabTitle } from "../terminalViewStore";
import { fileVisual } from "../../features/files/fileTypes";
import { useAssetProductionClassification } from "../../features/production/productionSettings";
import {
  reshowPersistenceHint,
  usePersistenceFailureMark,
  usePersistenceTabNote,
  type PersistenceTabInfo,
} from "../../features/terminal/persistenceHintStore";
import {
  IconActivity,
  IconBot,
  IconBox,
  IconCheck,
  IconClose,
  IconClock,
  IconCommand,
  IconDatabase,
  IconDesktop,
  IconDrive,
  IconFolderOpen,
  IconGlobe,
  IconShieldCheck,
  IconKey,
  IconList,
  IconMonitor,
  IconNetwork,
  IconServer,
  IconLayers,
  IconSettings,
  IconTerminal,
} from "../../ui/icons";
import { t as tr } from "../../i18n";
import { withNote } from "../../ui/listText";

const TAB_ICON = {
  terminal: IconTerminal,
  files: IconFolderOpen,
  log: IconList,
  mount: IconDrive,
  forward: IconNetwork,
  docker: IconBox,
  db: IconDatabase,
  credentials: IconKey,
  settings: IconSettings,
  audit: IconShieldCheck,
  devices: IconMonitor,
  background: IconActivity,
  history: IconClock,
  hostHistory: IconClock,
  aiWorkbench: IconBot,
  hostAiHistory: IconBot,
  execBatch: IconCommand,
  host: IconServer,
  remote: IconDesktop,
  kube: IconLayers,
  browser: IconGlobe,
} as const;

export function tabIcon(t: AppTab) {
  if ((t.kind === "files" || t.kind === "log") && t.path) return fileVisual(t.path, "file").Icon;
  return TAB_ICON[t.kind] ?? IconTerminal;
}

// tabTooltip prefers what the tab's pane reports about persistence (live) over the reason recorded when the tab
// opened, which only applies until a pane has reported.
export function tabTooltip(
  t: AppTab,
  unread: boolean,
  live: PersistenceTabInfo = {},
  attention: AwarenessBadge | null = null,
  // pathNote is the connection path line of a device workspace's tabs (via relay / direct), absent for other tabs.
  pathNote: string | null = null,
): string {
  const notes: string[] = [];
  if (t.kind === "terminal" && attention) notes.push(attention.label);
  const persistence = t.kind === "terminal" ? live.failureMark ?? live.note : undefined;
  if (persistence) notes.push(persistence);
  else if (t.kind === "terminal" && t.durable === true) notes.push(tr("Persistent terminal: can be taken over from \"Background sessions\" after disconnecting"));
  else if (t.kind === "terminal" && t.regularReason) notes.push(tr("Temporary terminal: {regularReason}", { regularReason: t.regularReason }));
  else if (t.kind === "terminal" && t.durable === false) notes.push(EPHEMERAL_NOTE);
  if (pathNote) notes.push(pathNote);
  if (unread) notes.push(tr("New output"));
  if (t.closeError) notes.push(tr("Last close failed: {closeError}", { closeError: t.closeError }));
  return notes.length > 0 ? withNote(t.title, notes.join(" · ")) : t.title;
}

const EPHEMERAL_NOTE = tr("Temporary terminal: the process ends when the tab is closed or the connection drops");

// Durable terminals (the common case) show no mark, only a tooltip note. A terminal known to be non-durable
// (durable === false, still alive) carries a small neutral "Temporary" tag before its title, readable at a glance
// without a warning colour; unknown durability, a tab
// that is still connecting and non-terminal tabs carry none. A failure
// hint the user dismissed while it still applies leaves a red dot that names it and shows the hint again; its hit
// area extends past the dot without taking layout space. The tab bar renders the icon before the title and the
// dot on the trailing side (part), away from the attention badge; the plain dot is reserved for this mark.
export function TabPersistenceMark({ tab, part = "all" }: { tab: AppTab; part?: "all" | "icon" | "failure" }) {
  const failure = usePersistenceFailureMark(tab.id);
  if (tab.kind !== "terminal") return null;
  return (
    <>
      {part !== "failure" && tab.durable === false && !tab.dead && !tab.exited && (
        <span
          className="shrink-0 rounded-[3px] border border-[var(--nx-border-strong)] bg-[var(--nx-bg-raised)] px-1 text-[10px] leading-[14px] font-medium text-[var(--nx-fg-soft)]"
          role="img"
          aria-label={EPHEMERAL_NOTE}
          title={EPHEMERAL_NOTE}
        >
          {tr("Temporary")}
        </span>
      )}
      {part !== "icon" && failure && (
        <button
          type="button"
          className="relative h-1.5 w-1.5 shrink-0 rounded-full bg-red-500 p-0 before:absolute before:-inset-2 before:content-['']"
          aria-label={tr("Show the notice again: {failure}", { failure })}
          title={failure}
          onClick={() => reshowPersistenceHint(tab.id)}
        />
      )}
    </>
  );
}

// The attention badge sits before the title at the persistence icon's scale, and each state has its own shape so
// it never depends on colour: "!" in a disc for needs_me, a check for a just_finished command that succeeded (a slate cross when it failed; red stays for the persistence failure dot), a turning ring while a
// background tab runs (no longer shown) and "?" when the state cannot be known. A tab the user is on shows no running badge, and a needs_me or
// just_finished state seen on any device shows nothing.
export function TabAttentionBadge({ badge }: { badge: AwarenessBadge | null }) {
  if (!badge) return null;
  const common = {
    role: "img",
    "aria-label": badge.label,
    title: badge.label,
    "data-attention": badge.kind,
  } as const;
  switch (badge.kind) {
    case "needs_me":
      return (
        <span
          {...common}
          className="flex h-3 w-3 shrink-0 items-center justify-center rounded-full bg-amber-400 text-[9px] font-bold leading-none text-slate-900"
        >
          !
        </span>
      );
    case "just_finished":
      return (
        <span
          {...common}
          data-outcome={badge.outcome}
          className={`flex shrink-0 items-center ${badge.outcome === "failed" ? "text-slate-400" : "text-green-500"}`}
        >
          {badge.outcome === "failed" ? <IconClose size={11} /> : <IconCheck size={11} />}
        </span>
      );
    case "running":
      // Static: only list views (never the tab strip, see useCalmAttention) draw it, and it never animates.
      return <span {...common} className="h-2 w-2 shrink-0 rounded-full border border-slate-400" />;
    case "unknown":
      return (
        <span {...common} className="shrink-0 text-[10px] font-semibold leading-none text-slate-500">
          ?
        </span>
      );
  }
}

const PROGRESS_RADIUS = 4.5;
const PROGRESS_CIRCUMFERENCE = 2 * Math.PI * PROGRESS_RADIUS;
const PROGRESS_COLOR: Record<TerminalProgress["state"], string> = {
  normal: "text-sky-500",
  indeterminate: "text-sky-500",
  paused: "text-amber-500",
  error: "text-red-400",
};

// ProgressRing draws a program's OSC 9;4 progress as a ring the size of the attention badge: filled to the value, a
// quarter arc that turns while the progress is unknown (still under prefers-reduced-motion), amber when paused and
// red on error. It shows on the active tab too, as other terminals show it.
export function ProgressRing({ progress }: { progress: TerminalProgress | undefined }) {
  if (!progress) return null;
  const label = progressLabel(progress);
  const indeterminate = progress.state === "indeterminate";
  const fraction = indeterminate ? 0.25 : (progress.value ?? 0) / 100;
  return (
    <span
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={indeterminate || progress.value === undefined ? undefined : progress.value}
      title={label}
      data-progress={progress.state}
      className={`flex shrink-0 items-center ${PROGRESS_COLOR[progress.state]}`}
    >
      <svg
        width="12"
        height="12"
        viewBox="0 0 12 12"
        aria-hidden="true"
        className={indeterminate ? "motion-safe:animate-spin" : undefined}
      >
        <circle cx="6" cy="6" r={PROGRESS_RADIUS} fill="none" stroke="currentColor" strokeOpacity="0.25" strokeWidth="1.75" />
        <circle
          cx="6"
          cy="6"
          r={PROGRESS_RADIUS}
          fill="none"
          stroke="currentColor"
          strokeWidth="1.75"
          strokeLinecap="round"
          strokeDasharray={`${fraction * PROGRESS_CIRCUMFERENCE} ${PROGRESS_CIRCUMFERENCE}`}
          transform="rotate(-90 6 6)"
        />
      </svg>
    </span>
  );
}

// TabProgress follows one backend terminal's progress; it subscribes to the progress alone, so a tab re-renders only
// when its own progress changes.
export function TabProgress({ tabId }: { tabId: string | undefined | null }) {
  return <ProgressRing progress={useTabProgress(tabId ?? undefined)} />;
}

// ATTENTION_HOLD_MS: a needs_me or just_finished badge appears only after the state held this long, so a state that
// flips during normal output never flashes. Hiding is immediate.
export const ATTENTION_HOLD_MS = 1800;

// useCalmAttention decides the badge a tab strip item shows. Running never shows (it flaps with output and is not
// actionable). The tab the user is on shows no needs_me / just_finished badge either: it is already seen, and the
// round trip that marks it seen would flash the badge. Other tabs show it, after the hold, without animation.
export function useCalmAttention(badge: AwarenessBadge | null, active: boolean): AwarenessBadge | null {
  const actionable = !active && badge && (badge.kind === "needs_me" || badge.kind === "just_finished");
  const candidate = actionable ? badge : badge?.kind === "unknown" && !active ? badge : null;
  const key = candidate ? `${candidate.kind}|${candidate.outcome ?? ""}` : "";
  const [shownKey, setShownKey] = useState("");
  useEffect(() => {
    if (!key) {
      setShownKey("");
      return;
    }
    if (key === shownKey) return;
    const timer = setTimeout(() => setShownKey(key), ATTENTION_HOLD_MS);
    return () => clearTimeout(timer);
  }, [key, shownKey]);
  return candidate && shownKey === key ? candidate : null;
}

export function TabStripItem({
  tab,
  active = false,
  children,
}: {
  tab: AppTab;
  active?: boolean;
  children: (unread: boolean, persistence: PersistenceTabInfo, attention: AwarenessBadge | null) => ReactNode;
}) {
  const unread = useTabUnread(tab.id);
  const note = usePersistenceTabNote(tab.id);
  const failureMark = usePersistenceFailureMark(tab.id);
  const awareness = useTabAwareness(tab.kind === "terminal" && !tab.exited ? tab.tabId : undefined);
  const attention = useCalmAttention(awarenessBadge(awareness), active);
  return children(unread, { note, failureMark }, attention);
}

// A terminal tab's label prefers the OSC-derived remote title from the per-tab view
// store (narrow subscription: only this tab's label re-renders on a title change);
// renames clear that entry, so the authoritative workspace tab title shows instead.
export function TabStripTitle({ tab }: { tab: AppTab }) {
  const remoteTitle = useTerminalTabTitle(tab.id);
  return (
    // A custom title always rules the strip, even when an OSC view title is still cached
    // (a rename synced from another device, a restored layout, or a reattach).
    <span className="truncate">
      {tab.kind === "terminal" && !hasCustomTitle(tab) && remoteTitle ? remoteTitle : tab.title}
    </span>
  );
}

// R-01 workspace-scope warning: a terminal tab whose backend-classified asset
// environment is production carries an amber badge; the environment name is in
// the tooltip, the tab strip stays compact.
export function TabProductionBadge({ sessionId }: { sessionId?: string }) {
  const assetId = useUi((s) => (sessionId ? s.sessions.find((x) => x.id === sessionId)?.assetId : undefined));
  const classification = useAssetProductionClassification(assetId);
  if (!classification?.production) return null;
  return (
    <span className="nx-badge nx-badge-amber nx-tab-production-badge shrink-0" title={tr("Production environment: {environment}", { environment: classification.environment })}>
      {tr("Production")}
    </span>
  );
}
