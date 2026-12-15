import { useEffect, useId, useMemo, useRef, useState } from "react";
import { aiApi, desktopTrayApi } from "../../ipc/commands";
import { useUi } from "../../app/store";
import {
  setTerminalCloseAction,
  setTerminalConfirmTemporaryClose,
  setTerminalDefaultMode,
  setTerminalGpuAcceleration,
  setTerminalLinkActivation,
  setTerminalLinkOpenMode,
  setTerminalConfirmMultilinePaste,
  setTerminalDurableHistoryMiB,
  setTerminalScrollback,
  setTerminalTrzsz,
  setTerminalMacOptionMeta,
  normalizeMultilinePasteConfirm,
  normalizeTerminalScrollback,
  terminalDefaultUsesAccount,
  DEFAULT_DURABLE_HISTORY_MIB,
  TERMINAL_SCROLLBACK_OPTIONS,
  useTerminalPrefs,
  useCtrlVPaste,
  setCtrlVPaste,
  setSelectionAutoCopy,
  useInputPrefs,
  type TerminalCloseAction,
  type TerminalDefaultMode,
  type TerminalGpuAcceleration,
  type TerminalLinkActivation,
  type TerminalLinkOpenMode,
  type TerminalMultilinePasteConfirm,
} from "../../app/preferences";
import { ask } from "../../ui/dialogs";
import { Select } from "../../ui/Select";
import { onSettingsSection } from "./settingsNavigation";
import { SettingsSearch } from "./SettingsSearch";
import {
  SETTINGS_ITEMS,
  SETTINGS_SECTIONS,
  searchSettings,
  type SettingsGroupId,
  type SettingsPanelId,
  type SettingsSearchResult,
} from "./settingsIndex";
import "./settingsLayout.css";
import "./settingsSearch.css";
import { isEditableTarget } from "../../ui/DialogHost";
import { isMac, isWindows } from "../../app/platform";
import { isTouchShell } from "../../app/shell";
import { isMobileShell } from "../../app/shell/shellMode";
import { ModelManager } from "../ai/ModelPanel";
import { PrivacyCard } from "./PrivacyCard";
import { AiRulesCard } from "./AiRulesCard";
import { AiRunSettingsCard } from "./AiRunSettingsCard";
import { VoiceInputCard } from "./VoiceInputCard";
import { McpServerCard } from "./McpServerCard";
import { McpAdminCard } from "./McpAdminCard";
import { VaultCard } from "./VaultCard";
import { AppLockCard } from "./AppLockCard";
import { AppearanceCard } from "./AppearanceCard";
import { LocalHelperSettings } from "./LocalHelperSettings";
import { NotificationSettings } from "../inbox/NotificationSettings";
import { LocalHelperExposureSettings } from "./LocalHelperExposureSettings";
import { KnownHostsCard } from "./KnownHostsCard";
import { MemoryCard } from "./MemoryCard";
import { ProductionSettingsPanel } from "../production/ProductionSettingsPanel";
import { ShortcutsCard } from "./ShortcutsCard";
import { SessionRulesCard } from "./SessionRulesCard";
import { KeywordHighlightCard } from "./KeywordHighlightCard";
import { SkillsCard } from "./SkillsCard";
import { productionSkillsApi } from "./skillsApi";
import { SyncCard } from "./SyncCard";
import { SyncBundleCard } from "./SyncBundleCard";
import { TranscriptCleanupCard } from "./TranscriptCleanupCard";
import { ShareCard } from "./ShareCard";
import { UpdateCard } from "./UpdateCard";
import { DiagnosticsCard } from "./DiagnosticsCard";
import { QuickCommandsEditor } from "../terminal/QuickCommandsEditor";
import { LayoutTemplatesEditor } from "../terminal/LayoutTemplatesEditor";
import { PortDiscoverySetting } from "../forward/ForwardSettingsPanel";
import { SyncScopeBadge } from "./SyncScopeBadge";
import { describeError } from "../../ui/errorText";
import { DESKTOP } from "../../ipc/env";
import {
  IconBell,
  IconCheckCircle,
  IconChevronDown,
  IconChevronLeft,
  IconChevronRight,
  IconCommand,
  IconInfo,
  IconLayers,
  IconLock,
  IconMonitor,
  IconRefresh,
  IconSearch,
  IconServer,
  IconSettings,
  IconSparkles,
  IconTerminal,
  IconXCircle,
  IconZap,
} from "../../ui/icons";
import { formatNumber, getLocale, t } from "../../i18n";

// Settings are split into a few groups shown one at a time; each group lists
// its sections in the navigation. Hidden groups stay mounted, so switching
// groups never drops an open form.
const SETTINGS_GROUPS: readonly { id: SettingsGroupId; label: string; icon: typeof IconMonitor }[] = [
  { id: "appearance", label: t("Appearance"), icon: IconMonitor },
  { id: "terminal", label: t("Terminal"), icon: IconTerminal },
  { id: "notifications", label: t("Notifications"), icon: IconBell },
  { id: "shortcuts", label: t("Shortcuts and quick commands"), icon: IconCommand },
  { id: "ai", label: "AI", icon: IconSparkles },
  { id: "security", label: t("Security"), icon: IconLock },
  { id: "account", label: t("Account and data"), icon: IconServer },
  { id: "app", label: t("About"), icon: IconInfo },
];

const DEFAULT_GROUP: SettingsGroupId = "appearance";

function groupOfSection(id: string): SettingsGroupId {
  return SETTINGS_SECTIONS.find((section) => section.id === id)?.group ?? DEFAULT_GROUP;
}

const GROUP_KEY = "nexterm.settingsGroup.v1";

function loadGroup(): SettingsGroupId {
  try {
    const saved = localStorage.getItem(GROUP_KEY);
    return SETTINGS_GROUPS.some((group) => group.id === saved) ? (saved as SettingsGroupId) : DEFAULT_GROUP;
  } catch {
    return DEFAULT_GROUP;
  }
}

function saveGroup(group: SettingsGroupId): void {
  try {
    localStorage.setItem(GROUP_KEY, group);
  } catch {
    // The group choice is a convenience; failing to remember it is harmless.
  }
}

function jumpToSection(id: string): void {
  document.getElementById(id)?.scrollIntoView?.({ behavior: "smooth", block: "start" });
}

const NAV_OPEN_KEY = "nexterm.settingsNav.v1";

const CLOSE_ACTION_OPTIONS: { value: TerminalCloseAction; label: string }[] = [
  { value: "ask", label: t("Ask every time") },
  { value: "kill", label: t("Close directly") },
  { value: "detach", label: t("Move to background") },
  { value: "detach-disconnect", label: t("Background and disconnect") },
];

const GPU_ACCELERATION_OPTIONS: { value: TerminalGpuAcceleration; label: string }[] = [
  { value: "auto", label: t("Auto") },
  { value: "on", label: t("Turn on") },
  { value: "off", label: t("Close") },
];

const DURABLE_HISTORY_OPTIONS_MIB = [4, 8, 16, 32, 64, 128, 256];

// Chinese counts large numbers in 万; other languages group the digits their own way. count chooses the plural form.
function formatScrollbackLines(lines: number): string {
  if (lines >= 10_000 && getLocale().startsWith("zh")) return t("{value} × 10,000 lines", { value: lines / 10_000 });
  return t("{lines} lines", { lines: formatNumber(lines), count: lines });
}

const LINK_ACTIVATION_OPTIONS: { value: TerminalLinkActivation; label: string }[] = [
  { value: "modifier", label: t("Ctrl/Cmd+click") },
  { value: "click", label: t("Click") },
];

const LINK_OPEN_MODE_OPTIONS: { value: TerminalLinkOpenMode; label: string }[] = [
  { value: "system", label: t("System browser (default)") },
  { value: "app", label: t("Inside NexTerm") },
  { value: "ask", label: t("Ask every time") },
];

const MULTILINE_PASTE_OPTIONS: { value: TerminalMultilinePasteConfirm; label: string }[] = [
  { value: "unbracketed", label: t("Confirm when the program has not enabled bracketed paste") },
  { value: "always", label: t("Confirm every time") },
  { value: "never", label: t("Never confirm") },
];

const CLOSE_ACTION_HINTS: Record<TerminalCloseAction, string> = {
  ask: t("Ask before closing whether to move to the background or end the process."),
  kill: t("End the process directly."),
  detach: t("The process moves to the background; you can take it over in \"Background sessions\"."),
  "detach-disconnect": t("The process moves to the background; take it over from \"Background sessions\". Closing the workspace also disconnects hosts, and these terminals' status and alerts stay frozen until you reconnect."),
};

const GPU_ACCELERATION_HINTS: Record<TerminalGpuAcceleration, string> = {
  auto: t("Use compatibility rendering when software rendering is detected (for example in a virtual machine or remote desktop)."),
  on: t("Also try WebGL in software-rendering environments, and fall back if it repeatedly fails."),
  off: t("Always use compatibility rendering and do not use the GPU."),
};

const OSC52_CONFIRM =
  t("Allow remote hosts to write to the clipboard directly?\nYou will no longer be asked each time, and a malicious host could overwrite the clipboard. Enable only for trusted hosts and networks.");

function Subsection({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="mt-4 border-t border-neutral-800/60 pt-3.5">
      <h3 className="mb-2.5 text-[11.5px] font-medium text-neutral-500">{title}</h3>
      <div className="flex flex-col gap-3.5">{children}</div>
    </div>
  );
}

const DEFAULT_MODE_OPTIONS: { value: TerminalDefaultMode; label: string }[] = [
  { value: "durable", label: t("Persistent terminal (recommended)") },
  { value: "regular", label: t("Temporary terminal") },
];

function loadNavOpen(): boolean {
  try {
    return localStorage.getItem(NAV_OPEN_KEY) !== "collapsed";
  } catch {
    return true;
  }
}

function saveNavOpen(open: boolean): void {
  try {
    localStorage.setItem(NAV_OPEN_KEY, open ? "open" : "collapsed");
  } catch {
  }
}

export function SettingsView({ active = true }: { active?: boolean }) {
  const inputPrefs = useInputPrefs();
  const showLinkOpenMode = !isMobileShell();
  const terminalAdvancedId = useId();
  const [terminalAdvancedOpen, setTerminalAdvancedOpen] = useState(false);
  const pushToast = useUi((s) => s.pushToast);
  const terminalOsc52 = useUi((s) => s.terminalOsc52);
  const ctrlVPaste = useCtrlVPaste();
  const setTerminalOsc52 = useUi((s) => s.setTerminalOsc52);
  const terminalPrefs = useTerminalPrefs();
  const multilinePasteSelectId = useId();
  const [terminalModeSaving, setTerminalModeSaving] = useState(false);
  const saveTerminalMode = async (value: TerminalDefaultMode) => {
    if (terminalModeSaving) return;
    setTerminalModeSaving(true);
    try {
      await setTerminalDefaultMode(value);
    } catch (error) {
      pushToast("error", t("Failed to save the default terminal mode: {value}", { value: describeError(error) }));
    } finally {
      setTerminalModeSaving(false);
    }
  };
  const scrollbackSelectId = useId();
  const durableHistorySelectId = useId();
  const [durableHistorySaving, setDurableHistorySaving] = useState(false);
  const durableHistoryAccount = terminalDefaultUsesAccount();
  const saveDurableHistory = async (value: number | null) => {
    if (durableHistorySaving) return;
    setDurableHistorySaving(true);
    try {
      await setTerminalDurableHistoryMiB(value);
    } catch (error) {
      pushToast("error", t("Failed to save the persistent terminal history limit: {value}", { value: describeError(error) }));
    } finally {
      setDurableHistorySaving(false);
    }
  };
  const showCloseToTray = DESKTOP && isWindows();
  const [closeToTray, setCloseToTray] = useState(false);
  const [closeToTrayLoading, setCloseToTrayLoading] = useState(showCloseToTray);
  const [closeToTraySaving, setCloseToTraySaving] = useState(false);
  useEffect(() => {
    if (!showCloseToTray) return;
    let cancelled = false;
    desktopTrayApi
      .get()
      .then((dto) => {
        if (!cancelled) setCloseToTray(dto.enabled);
      })
      .catch((error) => {
        if (!cancelled) pushToast("error", describeError(error));
      })
      .finally(() => {
        if (!cancelled) setCloseToTrayLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [showCloseToTray, pushToast]);
  const changeCloseToTray = (enabled: boolean) => {
    if (closeToTraySaving) return;
    const previous = closeToTray;
    setCloseToTray(enabled);
    setCloseToTraySaving(true);
    desktopTrayApi.set(enabled).catch((e) => {
      setCloseToTray(previous);
      pushToast("error", describeError(e));
    }).finally(() => setCloseToTraySaving(false));
  };

  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<{
    modelsOk: boolean;
    chatOk: boolean;
    modelsError?: string | null;
    chatError?: string | null;
    fatal?: string;
  } | null>(null);
  const connTestPanelId = useId();
  const [connTestOpen, setConnTestOpen] = useState(false);

  const [navOpen, setNavOpenState] = useState(loadNavOpen);
  const setNavOpen = (open: boolean) => {
    setNavOpenState(open);
    saveNavOpen(open);
  };
  const [group, setGroupState] = useState<SettingsGroupId>(() =>
    !DESKTOP && window.location.hash === "#settings-account" ? "account" : loadGroup(),
  );
  const groupSections = SETTINGS_SECTIONS.filter((section) => section.group === group);
  const [activeSection, setActiveSection] = useState<string>(groupSections[0]?.id ?? SETTINGS_SECTIONS[0].id);
  // A section picked in the TOC, a search result or a link stays highlighted until the user scrolls
  // by hand: the scroll it starts may not bring it to the top (a short last section, or a neighbour
  // in the same row).
  const jumpedSectionRef = useRef<string | null>(null);
  const openGroup = (next: SettingsGroupId) => {
    jumpedSectionRef.current = null;
    setGroupState(next);
    saveGroup(next);
    setActiveSection(SETTINGS_SECTIONS.find((section) => section.group === next)?.id ?? SETTINGS_SECTIONS[0].id);
    contentRef.current?.scrollTo?.({ top: 0 });
  };
  const jump = (id: string) => {
    const target = groupOfSection(id);
    if (target !== group) {
      setGroupState(target);
      saveGroup(target);
      // The section only gets a layout once its group is shown.
      requestAnimationFrame(() => jumpToSection(id));
    } else {
      jumpToSection(id);
    }
    jumpedSectionRef.current = id;
    setActiveSection(id);
  };

  // Search: results span all groups; picking one opens its group, scrolls to
  // the setting (or its section when the setting is not rendered, e.g. inside a
  // collapsed panel) and flashes it.
  const [searchQuery, setSearchQuery] = useState("");
  const searchInputRef = useRef<HTMLInputElement>(null);
  const flashTimer = useRef<number | undefined>(undefined);
  useEffect(() => () => window.clearTimeout(flashTimer.current), []);
  const searching = searchQuery.trim() !== "";
  const searchResults = useMemo(() => searchSettings(searchQuery, SETTINGS_SECTIONS), [searchQuery]);
  const [reveal, setReveal] = useState<{ panel: SettingsPanelId; n: number } | null>(null);
  const [focusRequest, setFocusRequest] = useState<{ result: SettingsSearchResult; n: number } | null>(null);
  const selectSearchResult = (result: SettingsSearchResult) => {
    setSearchQuery("");
    const target = groupOfSection(result.sectionId);
    if (target !== group) {
      setGroupState(target);
      saveGroup(target);
    }
    jumpedSectionRef.current = result.sectionId;
    setActiveSection(result.sectionId);
    const n = Date.now() + Math.random();
    if (result.kind === "item" && result.panel) setReveal({ panel: result.panel, n });
    if (result.kind === "item" && result.panel === "terminal-advanced") setTerminalAdvancedOpen(true);
    setFocusRequest({ result, n });
  };
  // Runs after the group is shown and any collapsed panel holding the setting
  // has opened, which both need a frame of layout.
  useEffect(() => {
    if (!focusRequest) return;
    const { result } = focusRequest;
    const frame = requestAnimationFrame(() => {
      const root = contentRef.current;
      const el =
        (result.kind === "item"
          ? root?.querySelector<HTMLElement>(`[data-setting="${result.itemId}"]`)
          : null) ?? document.getElementById(result.sectionId);
      if (!el) return;
      el.scrollIntoView?.({ behavior: "smooth", block: "center" });
      if (!el.hasAttribute("tabindex")) el.setAttribute("tabindex", "-1");
      el.focus({ preventScroll: true });
      el.classList.add("nx-setting-flash");
      window.clearTimeout(flashTimer.current);
      flashTimer.current = window.setTimeout(() => el.classList.remove("nx-setting-flash"), 2000);
    });
    return () => cancelAnimationFrame(frame);
  }, [focusRequest]);
  const focusSearch = () => {
    // Expand without persisting: focusing search should not change the saved nav preference.
    setNavOpenState(true);
    requestAnimationFrame(() => searchInputRef.current?.focus());
  };
  // The active settings pane opens with the search box focused so typing
  // searches right away. Inactive (kept-mounted) panes must not steal focus,
  // and touch layouts skip it to avoid raising the on-screen keyboard.
  useEffect(() => {
    if (active && !isTouchShell()) searchInputRef.current?.focus();
  }, [active]);
  const onViewKeyDown = (e: React.KeyboardEvent) => {
    if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey) return;
    if (isEditableTarget(e.target)) return;
    e.preventDefault();
    focusSearch();
  };

  // Links from elsewhere in the app open the section's group, then scroll.
  const jumpRef = useRef(jump);
  jumpRef.current = jump;
  const revealRef = useRef(selectSearchResult);
  revealRef.current = selectSearchResult;
  useEffect(
    () =>
      onSettingsSection((id, itemId) => {
        const item = itemId ? SETTINGS_ITEMS.find((entry) => entry.id === itemId && entry.section === id) : undefined;
        if (!item) {
          jumpRef.current(id);
          return;
        }
        revealRef.current({
          kind: "item",
          key: `${item.section}:${item.id}`,
          sectionId: item.section,
          itemId: item.id,
          panel: item.panel,
          label: item.label,
          detail: "",
        });
      }),
    [],
  );

  useEffect(() => {
    if (DESKTOP || window.location.hash !== "#settings-account") return;
    // The initial group is already "account" for this link; only scroll.
    const frame = requestAnimationFrame(() => {
      jumpedSectionRef.current = "settings-account";
      setActiveSection("settings-account");
      jumpToSection("settings-account");
    });
    return () => cancelAnimationFrame(frame);
  }, []);

  // The TOC highlight follows the right-side content scroll: the current section is the last one whose top crossed the threshold inside the scroll container.
  // The optimistic highlight from click-to-jump and the scroll settle on the same section; jump and collapse behavior is unchanged.
  const contentRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const el = contentRef.current;
    if (!el) return;
    let frame: number | null = null;
    const update = () => {
      frame = null;
      const top = el.getBoundingClientRect().top;
      const visible = SETTINGS_SECTIONS.filter((section) => section.group === group);
      const rows: { top: number; ids: string[] }[] = [];
      for (const s of visible) {
        const node = el.querySelector<HTMLElement>(`#${s.id}`);
        if (!node) continue;
        const nodeTop = node.getBoundingClientRect().top - top;
        const row = rows[rows.length - 1];
        // Sections laid out side by side on wide screens share a row.
        if (row && Math.abs(row.top - nodeTop) <= 1) row.ids.push(s.id);
        else rows.push({ top: nodeTop, ids: [s.id] });
      }
      let currentRow = rows.filter((row) => row.top <= 64).at(-1)?.ids;
      // Short last sections can never reach the top; at the bottom, the last row is current.
      if (el.scrollHeight > el.clientHeight && el.scrollTop + el.clientHeight >= el.scrollHeight - 2) {
        currentRow = rows.at(-1)?.ids ?? currentRow;
      }
      const fallback: string = visible[0]?.id ?? SETTINGS_SECTIONS[0].id;
      const jumped = jumpedSectionRef.current;
      // Within a row keep the section already highlighted, else take its first.
      setActiveSection((prev) => {
        if (jumped !== null && visible.some((s) => s.id === jumped)) return jumped;
        if (!currentRow) return fallback;
        if (currentRow.includes(prev)) return prev;
        return currentRow[0];
      });
    };
    const onScroll = () => {
      if (frame !== null) return;
      frame = requestAnimationFrame(update);
    };
    const releaseJump = () => {
      jumpedSectionRef.current = null;
    };
    const manualScrollEvents = ["wheel", "touchstart", "pointerdown", "keydown"] as const;
    update();
    el.addEventListener("scroll", onScroll, { passive: true });
    for (const type of manualScrollEvents) el.addEventListener(type, releaseJump, { passive: true });
    return () => {
      el.removeEventListener("scroll", onScroll);
      for (const type of manualScrollEvents) el.removeEventListener(type, releaseJump);
      if (frame !== null) cancelAnimationFrame(frame);
    };
  }, [group]);

  const test = async () => {
    setTesting(true);
    setTestResult(null);
    try {
      const r = await aiApi.testProvider();
      setTestResult({
        modelsOk: r.modelsOk,
        chatOk: r.chatOk,
        modelsError: r.modelsError,
        chatError: r.chatError,
      });
    } catch (e) {
      setTestResult({ modelsOk: false, chatOk: false, fatal: describeError(e) });
    } finally {
      setTesting(false);
    }
  };

  const testPassed = !!testResult && testResult.modelsOk && testResult.chatOk;
  const testDetail = testResult
    ? testResult.fatal
      ? t("Call failed: {fatal}", { fatal: testResult.fatal })
      : [
          t("Model list: {value}", { value: testResult.modelsOk ? t("Available") : t("Failed ({value})", { value: testResult.modelsError ?? t("Cause not identified") }) }),
          t("Actual conversation: {value}", { value: testResult.chatOk ? t("Available") : t("Failed ({value})", { value: testResult.chatError ?? t("Cause not identified") }) }),
        ].join("\n")
    : "";

  return (
    <div className="nx-pane nx-settings-view h-full" onKeyDown={onViewKeyDown}>
      <div className="nx-toolbar">
        <IconSettings size={14} className="text-neutral-500" />
        <span className="nx-toolbar-title">{t("Settings")}</span>
        <div className="nx-spacer" />
      </div>

      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        <nav
          aria-label={t("Settings sections")}
          className={`z-10 flex shrink-0 flex-col md:overflow-y-auto ${
            navOpen ? "md:w-52" : "md:w-14"
          }`}
        >
          <div className={navOpen ? "" : "md:hidden"}>
            <SettingsSearch
              query={searchQuery}
              onQueryChange={setSearchQuery}
              results={searchResults}
              onSelect={selectSearchResult}
              inputRef={searchInputRef}
            />
          </div>
          <div
            hidden={searching}
            className="flex gap-1.5 overflow-x-auto px-3 py-2 sm:px-5 md:hidden"
            data-testid="settings-nav-chips"
          >
            {SETTINGS_GROUPS.map((g) => (
              <button
                key={g.id}
                type="button"
                className={`nx-chip shrink-0 ${g.id === group ? "is-active" : ""}`}
                aria-pressed={g.id === group}
                onClick={() => openGroup(g.id)}
              >
                {g.label}
              </button>
            ))}
          </div>
          <div
            className={`hidden md:flex md:flex-col md:gap-0.5 md:p-2 ${searching ? "md:!hidden" : ""}`}
            data-testid="settings-nav-toc"
          >
            <button
              type="button"
              className="nx-icon-btn nx-icon-btn-sm self-end"
              aria-label={navOpen ? t("Collapse settings index") : t("Expand settings index")}
              aria-expanded={navOpen}
              title={navOpen ? t("Collapse contents") : t("Expand contents")}
              onClick={() => setNavOpen(!navOpen)}
            >
              {navOpen ? <IconChevronLeft size={13} /> : <IconChevronRight size={13} />}
            </button>
            {navOpen
              ? SETTINGS_GROUPS.map((g) => (
                  <div key={g.id} className="flex flex-col">
                    <button
                      type="button"
                      className={`flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-[13px] font-medium whitespace-nowrap transition-colors ${
                        g.id === group ? "text-neutral-100" : "text-neutral-400 hover:bg-neutral-800/45 hover:text-neutral-200"
                      }`}
                      aria-expanded={g.id === group}
                      onClick={() => openGroup(g.id)}
                    >
                      <g.icon size={13} />
                      {g.label}
                    </button>
                    {g.id === group &&
                      groupSections.length > 1 &&
                      groupSections.map((section) => (
                        <button
                          key={section.id}
                          type="button"
                          className={`w-full rounded-md py-1 pl-7 pr-2 text-left text-[12.5px] whitespace-nowrap transition-colors ${
                            section.id === activeSection
                              ? "bg-neutral-800/70 text-neutral-100"
                              : "text-neutral-400 hover:bg-neutral-800/45 hover:text-neutral-200"
                          }`}
                          aria-current={section.id === activeSection ? "true" : undefined}
                          onClick={() => jump(section.id)}
                        >
                          {section.label}
                        </button>
                      ))}
                  </div>
                ))
              : [
                  <button
                    key="search"
                    type="button"
                    className="nx-icon-btn self-center"
                    title={t("Search settings")}
                    aria-label={t("Search settings")}
                    onClick={focusSearch}
                  >
                    <IconSearch size={14} />
                  </button>,
                  ...SETTINGS_GROUPS.map((g) => (
                  <button
                    key={g.id}
                    type="button"
                    className={`nx-icon-btn self-center${g.id === group ? " is-active" : ""}`}
                    title={g.label}
                    aria-label={g.label}
                    aria-current={g.id === group ? "true" : undefined}
                    onClick={() => openGroup(g.id)}
                  >
                    <g.icon size={14} />
                  </button>
                  )),
                ]}
          </div>
        </nav>

        <div className="@container/settings min-w-0 flex-1 overflow-y-auto" ref={contentRef}>
          <div className="nx-settings-column mx-auto flex w-full max-w-[720px] flex-col gap-3 p-3 sm:gap-4 sm:p-5">
        <div className="nx-settings-group flex flex-col gap-4" hidden={group !== "appearance"} data-settings-group="appearance">
        <div id="settings-appearance" className="scroll-mt-12">
          <AppearanceCard reveal={reveal} />
        </div>
        </div>

        <div className="nx-settings-group flex flex-col gap-4" hidden={group !== "terminal"} data-settings-group="terminal">
        <section id="settings-terminal" className="nx-card scroll-mt-12">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <IconTerminal size={15} className="text-neutral-400" />
            <span className="nx-card-title">{t("Terminal")}</span>
          </div>

          <div className="nx-settings-subsections">
          <Subsection title={t("New terminal")}>
            <div>
              <div className="nx-setting-label mb-1.5 flex items-center gap-2" data-setting="default-terminal-mode">
                {t("Default terminal mode")}
                <SyncScopeBadge scope={durableHistoryAccount ? "sync" : "local"} />
              </div>
              <div className="nx-segment" role="group" aria-label={t("Default terminal mode")} aria-busy={terminalModeSaving}>
                {DEFAULT_MODE_OPTIONS.map((option) => (
                  <button
                    key={option.value}
                    type="button"
                    className={`nx-segment-item ${terminalPrefs.defaultMode === option.value ? "is-active" : ""}`}
                    aria-pressed={terminalPrefs.defaultMode === option.value}
                    disabled={terminalModeSaving}
                    onClick={() => void saveTerminalMode(option.value)}
                  >
                    {option.label}
                  </button>
                ))}
              </div>
              <p className="nx-hint mt-1.5">
                {t("Keeps running after disconnection and can be taken over from \"Background sessions\". Terminals created before the persistent terminal component is ready are temporary terminals. Only affects new terminals; asset settings take precedence.")}
              </p>
            </div>
            <LocalHelperSettings />
          </Subsection>

          <Subsection title={t("Close")}>
            <div>
              <div className="nx-setting-label mb-1.5 flex items-center gap-2" data-setting="close-action">
                {t("When closing a tab with a running terminal")}
                <SyncScopeBadge scope="sync" />
              </div>
              <div className="nx-segment" role="group" aria-label={t("When closing a tab with a running terminal")}>
                {CLOSE_ACTION_OPTIONS.map((option) => (
                  <button
                    key={option.value}
                    type="button"
                    className={`nx-segment-item ${terminalPrefs.closeAction === option.value ? "is-active" : ""}`}
                    aria-pressed={terminalPrefs.closeAction === option.value}
                    onClick={() => setTerminalCloseAction(option.value)}
                  >
                    {option.label}
                  </button>
                ))}
              </div>
              <p className="nx-hint mt-1.5">{CLOSE_ACTION_HINTS[terminalPrefs.closeAction]}</p>
            </div>
            <label className="flex cursor-pointer items-start gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 text-[12.5px] text-neutral-200" data-setting="confirm-temporary-close">
                  {t("Confirm before closing a running temporary terminal")}
                  <SyncScopeBadge scope="local" />
                </div>
                <p className="nx-hint mt-0.5">{t("A temporary terminal's processes end with its tab. Closing with a shortcut always asks for confirmation.")}</p>
              </div>
              <input
                type="checkbox"
                className="mt-0.5 h-4 w-4 shrink-0"
                aria-label={t("Confirm before closing a running temporary terminal")}
                checked={terminalPrefs.confirmTemporaryClose}
                onChange={(e) => setTerminalConfirmTemporaryClose(e.target.checked)}
              />
            </label>
            {showCloseToTray && (
              <label className="flex cursor-pointer items-start gap-3">
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2 text-[12.5px] text-neutral-200" data-setting="close-to-tray">
                    {t("Minimize to tray when closing the window")}
                    <SyncScopeBadge scope="local" />
                  </div>
                  <p className="nx-hint mt-0.5">{t("Closing the window keeps the app in the tray and sessions stay connected; right-click the tray icon to quit.")}</p>
                </div>
                <input
                  type="checkbox"
                  className="mt-0.5 h-4 w-4 shrink-0"
                  checked={closeToTray}
                  disabled={closeToTrayLoading || closeToTraySaving}
                  onChange={(e) => changeCloseToTray(e.target.checked)}
                />
              </label>
            )}
          </Subsection>

          <Subsection title={t("Clipboard and paste")}>
            <label className="flex cursor-pointer items-start gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 text-[12.5px] text-neutral-200" data-setting="osc52">
                  {t("Allow the remote host to write to the clipboard (OSC 52)")}
                  <SyncScopeBadge scope="local" />
                </div>
                <p className="nx-hint mt-0.5">{t("No more per-write prompts. Enable only for trusted hosts.")}</p>
              </div>
              <input
                type="checkbox"
                className="mt-0.5 h-4 w-4 shrink-0"
                checked={terminalOsc52}
                onChange={(e) => {
                  const enable = e.target.checked;
                  if (!enable) {
                    setTerminalOsc52(false);
                    return;
                  }
                  void ask(OSC52_CONFIRM, {
                    title: t("Turn on clipboard writing"),
                    kind: "warning",
                  }).then((ok) => {
                    if (ok) setTerminalOsc52(true);
                  });
                }}
              />
            </label>
            {isWindows() && (
              <label className="flex cursor-pointer items-start gap-3">
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2 text-[12.5px] text-neutral-200" data-setting="ctrl-v-paste">
                    {t("Ctrl+V pastes")}
                    <SyncScopeBadge scope="local" />
                  </div>
                  <p className="nx-hint mt-0.5">{t("When off, Ctrl+V sends ^V; Ctrl+Shift+V can always paste.")}</p>
                </div>
                <input
                  type="checkbox"
                  aria-label={t("Ctrl+V pastes")}
                  className="mt-0.5 h-4 w-4 shrink-0"
                  checked={ctrlVPaste}
                  onChange={(e) => setCtrlVPaste(e.target.checked)}
                />
              </label>
            )}
            <div>
              <label className="nx-setting-label mb-1.5 flex items-center gap-2" htmlFor={multilinePasteSelectId} data-setting="terminal-confirm-multiline-paste">
                {t("Multiline paste confirmation")}
                <SyncScopeBadge scope="sync" />
              </label>
              <Select
                id={multilinePasteSelectId}
                ariaLabel={t("Multiline paste confirmation")}
                className="w-full sm:w-auto"
                value={terminalPrefs.confirmMultilinePaste}
                options={MULTILINE_PASTE_OPTIONS}
                onChange={(value) => setTerminalConfirmMultilinePaste(normalizeMultilinePasteConfirm(value))}
              />
              <p className="nx-hint mt-1.5">{t("Prevents multi-line content from being run line by line by the shell.")}</p>
            </div>
            <label className="flex cursor-pointer items-start gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 text-[12.5px] text-neutral-200" data-setting="copy-on-select">
                  {t("Copy on select")}
                  <SyncScopeBadge scope="sync" />
                </div>
                <p className="nx-hint mt-0.5">{t("Copy selected text to the clipboard immediately in the terminal.")}</p>
              </div>
              <input
                type="checkbox"
                className="mt-0.5 h-4 w-4 shrink-0"
                aria-label={t("Copy on select")}
                checked={inputPrefs.selectionAutoCopy}
                onChange={(event) => setSelectionAutoCopy(event.target.checked)}
              />
            </label>
          </Subsection>

          <Subsection title={t("Links")}>
            <div>
              <div className="nx-setting-label mb-1.5 flex items-center gap-2" data-setting="terminal-link-activation">
                {t("How links open")}
                <SyncScopeBadge scope="sync" />
              </div>
              <div className="nx-segment" role="group" aria-label={t("How links open")}>
                {LINK_ACTIVATION_OPTIONS.map((option) => (
                  <button
                    key={option.value}
                    type="button"
                    className={`nx-segment-item ${terminalPrefs.linkActivation === option.value ? "is-active" : ""}`}
                    aria-pressed={terminalPrefs.linkActivation === option.value}
                    onClick={() => setTerminalLinkActivation(option.value)}
                  >
                    {option.label}
                  </button>
                ))}
              </div>
              <p className="nx-hint mt-1.5">{t("When a terminal program captures the mouse, hold Shift, or right-click and choose \"Open link\".")}</p>
            </div>
            {showLinkOpenMode && (
              <div>
                <div className="nx-setting-label mb-1.5 flex items-center gap-2" data-setting="terminal-link-open-mode">
                  {t("Where links open")}
                  <SyncScopeBadge scope="sync" />
                </div>
                <div className="nx-segment" role="group" aria-label={t("Where links open")}>
                  {LINK_OPEN_MODE_OPTIONS.map((option) => (
                    <button
                      key={option.value}
                      type="button"
                      className={`nx-segment-item ${terminalPrefs.linkOpenMode === option.value ? "is-active" : ""}`}
                      aria-pressed={terminalPrefs.linkOpenMode === option.value}
                      onClick={() => setTerminalLinkOpenMode(option.value)}
                    >
                      {option.label}
                    </button>
                  ))}
                </div>
                <p className="nx-hint mt-1.5">{t("Affects only http/https links; if embedding is not possible, the system browser is used instead.")}</p>
              </div>
            )}
          </Subsection>

          {isMac() && (
            <Subsection title={t("Keyboard")}>
              <div>
                <div className="nx-setting-label mb-1.5 flex items-center gap-2" data-setting="terminal-option-meta">
                  {t("Use Option as Meta")}
                  <SyncScopeBadge scope="local" />
                </div>
                <div className="nx-segment" role="group" aria-label={t("Use Option as Meta")}>
                  {([
                    ["left", t("Left Option")],
                    ["both", t("Both Option keys")],
                    ["off", t("Close")],
                  ] as const).map(([value, label]) => (
                    <button
                      key={value}
                      type="button"
                      className={`nx-segment-item ${terminalPrefs.macOptionMeta === value ? "is-active" : ""}`}
                      aria-pressed={terminalPrefs.macOptionMeta === value}
                      onClick={() => setTerminalMacOptionMeta(value)}
                    >
                      {label}
                    </button>
                  ))}
                </div>
                <p className="nx-hint mt-1.5">{t("An Option key set as Meta sends an ESC prefix (Option+S sends ESC s) for tmux, Emacs and similar; other Option keys still type special characters.")}</p>
              </div>
            </Subsection>
          )}

          <Subsection title={t("File transfer")}>
            <label className="flex cursor-pointer items-start gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 text-[12.5px] text-neutral-200" data-setting="terminal-trzsz">
                  {t("trzsz file transfer")}
                  <SyncScopeBadge scope="local" />
                </div>
                <p className="nx-hint mt-0.5">{t("Run trz on the remote to upload and tsz to download; works through tmux and jump hosts. Each transfer needs local confirmation; replayed history never triggers one.")}</p>
              </div>
              <input
                type="checkbox"
                className="mt-0.5 h-4 w-4 shrink-0"
                aria-label={t("trzsz file transfer")}
                checked={terminalPrefs.trzsz}
                onChange={(event) => setTerminalTrzsz(event.target.checked)}
              />
            </label>
          </Subsection>

          <Subsection title={t("Port forwarding")}>
            <PortDiscoverySetting />
          </Subsection>
          </div>

          <div className="mt-4 border-t border-neutral-800/60 pt-3.5">
            <button
              type="button"
              className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
              aria-expanded={terminalAdvancedOpen}
              aria-controls={terminalAdvancedId}
              onClick={() => setTerminalAdvancedOpen((open) => !open)}
            >
              {terminalAdvancedOpen ? <IconChevronDown size={12} className="shrink-0" /> : <IconChevronRight size={12} className="shrink-0" />}
              {t("Advanced settings")}
            </button>
            {terminalAdvancedOpen && (
              <div id={terminalAdvancedId} className="mt-3 flex flex-col gap-3.5">
                <div>
                  <div className="nx-setting-label mb-1.5 flex items-center gap-2" data-setting="terminal-gpu-acceleration">
                    {t("Terminal GPU acceleration")}
                    <SyncScopeBadge scope="sync" />
                  </div>
                  <div className="nx-segment" role="group" aria-label={t("Terminal GPU acceleration")}>
                    {GPU_ACCELERATION_OPTIONS.map((option) => (
                      <button
                        key={option.value}
                        type="button"
                        className={`nx-segment-item ${terminalPrefs.gpuAcceleration === option.value ? "is-active" : ""}`}
                        aria-pressed={terminalPrefs.gpuAcceleration === option.value}
                        onClick={() => setTerminalGpuAcceleration(option.value)}
                      >
                        {option.label}
                      </button>
                    ))}
                  </div>
                  <p className="nx-hint mt-1.5">{GPU_ACCELERATION_HINTS[terminalPrefs.gpuAcceleration]}</p>
                </div>
                <div>
                  <label className="nx-setting-label mb-1.5 flex items-center gap-2" htmlFor={scrollbackSelectId} data-setting="terminal-scrollback">
                    {t("Scrollback history lines")}
                    <SyncScopeBadge scope="local" />
                  </label>
                  <Select
                    id={scrollbackSelectId}
                    ariaLabel={t("Scrollback history lines")}
                    className="w-full sm:w-auto"
                    value={terminalPrefs.scrollback.toString()}
                    options={TERMINAL_SCROLLBACK_OPTIONS.map((lines) => ({
                      value: lines.toString(),
                      label: `${formatScrollbackLines(lines)}${lines === 10_000 ? t("(default)") : ""}`,
                    }))}
                    onChange={(value) => setTerminalScrollback(normalizeTerminalScrollback(Number(value)))}
                  />
                  <p className="nx-hint mt-1.5">{t("When reduced, the oldest lines are discarded.")}</p>
                </div>
                {durableHistoryAccount && (
                  <div>
                    <label className="nx-setting-label mb-1.5 flex items-center gap-2" htmlFor={durableHistorySelectId} data-setting="terminal-durable-history">
                      {t("Persistent terminal history limit")}
                      <SyncScopeBadge scope="sync" />
                    </label>
                    <div aria-busy={durableHistorySaving}>
                      <Select
                        id={durableHistorySelectId}
                        ariaLabel={t("Persistent terminal history limit")}
                        className="w-full sm:w-auto"
                        value={terminalPrefs.durableHistoryMiB?.toString() ?? ""}
                        disabled={durableHistorySaving}
                        options={[
                          { value: "", label: t("Default ({DEFAULT_DURABLE_HISTORY_MIB} MB)", { DEFAULT_DURABLE_HISTORY_MIB }) },
                          ...(terminalPrefs.durableHistoryMiB !== null && !DURABLE_HISTORY_OPTIONS_MIB.includes(terminalPrefs.durableHistoryMiB)
                            ? [{ value: terminalPrefs.durableHistoryMiB.toString(), label: `${terminalPrefs.durableHistoryMiB} MB` }]
                            : []),
                          ...DURABLE_HISTORY_OPTIONS_MIB.map((mib) => ({ value: mib.toString(), label: `${mib} MB` })),
                        ]}
                        onChange={(value) => void saveDurableHistory(value === "" ? null : Number(value))}
                      />
                    </div>
                    <p className="nx-hint mt-1.5">{t("Beyond this, the oldest output is discarded. Only newly opened persistent terminals are affected.")}</p>
                  </div>
                )}
              </div>
            )}
          </div>
        </section>

        <div id="settings-state-rules" className="nx-settings-half scroll-mt-12">
          <SessionRulesCard />
        </div>

        <div className="nx-settings-half">
          <KeywordHighlightCard />
        </div>

        <section id="settings-layout-templates" className="nx-card scroll-mt-12">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <IconLayers size={15} className="text-neutral-400" />
            <span className="nx-card-title" data-setting="layout-templates">{t("Layout templates")}</span>
            <SyncScopeBadge scope="sync" />
          </div>
          <p className="nx-hint mb-2">{t("Open a host with a saved split layout: one terminal per pane, optionally running a startup snippet once the terminal is ready.")}</p>
          <LayoutTemplatesEditor />
        </section>
        </div>

        <div className="nx-settings-group flex flex-col gap-4" hidden={group !== "notifications"} data-settings-group="notifications">
        <section id="settings-notifications" className="nx-card scroll-mt-12">
          <div className="mb-3 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <IconBell size={15} className="text-neutral-400" />
            <span className="nx-card-title">{t("Notifications")}</span>
            <SyncScopeBadge scope="local" />
          </div>
          <NotificationSettings />
        </section>
        </div>

        <div className="nx-settings-group flex flex-col gap-4" hidden={group !== "shortcuts"} data-settings-group="shortcuts">
        <div id="settings-shortcuts" className="scroll-mt-12">
          <ShortcutsCard />
        </div>

        <section id="settings-quick-commands" className="nx-card scroll-mt-12">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <IconCommand size={15} className="text-neutral-400" />
            <span className="nx-card-title" data-setting="quick-commands">{t("Quick commands")}</span>
            <SyncScopeBadge scope="sync" />
          </div>
          <p className="nx-hint mb-2">{t("Sent from \"Commands\" in the terminal key bar.")}</p>
          <QuickCommandsEditor />
        </section>
        </div>

        <div className="nx-settings-group flex flex-col gap-4" hidden={group !== "app"} data-settings-group="app">
        {DESKTOP && (
          <div id="settings-update" className="nx-settings-half scroll-mt-12">
            <UpdateCard />
          </div>
        )}

        <div id="settings-diagnostics" className={`${DESKTOP ? "nx-settings-half " : ""}scroll-mt-12`}>
          <DiagnosticsCard />
        </div>
        </div>
        <div className="nx-settings-group flex flex-col gap-4" hidden={group !== "ai"} data-settings-group="ai">
        <section id="settings-ai-model" className="nx-card scroll-mt-12">
          <div className="mb-1 flex flex-wrap items-center gap-2">
            <IconSparkles size={15} className="text-blue-300" />
            <span className="nx-card-title">{t("AI model")}</span>
            <span className="nx-badge">{t("OpenAI-compatible protocol · Bring your own key")}</span>
          </div>
          <p className="nx-hint mb-3.5">
            {t("Configure an OpenAI-compatible endpoint: cloud models or local Ollama, LM Studio, vLLM. Keys are stored encrypted on this instance and synced (encrypted) only when profile sync is on and the credential vault is unlocked.")}
          </p>

          <ModelManager />

          <div className="mt-4 border-t border-neutral-800/60 pt-3.5">
            <button
              type="button"
              className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
              aria-expanded={connTestOpen}
              aria-controls={connTestPanelId}
              onClick={() => setConnTestOpen((v) => !v)}
            >
              {connTestOpen ? (
                <IconChevronDown size={12} className="shrink-0" />
              ) : (
                <IconChevronRight size={12} className="shrink-0" />
              )}
              {t("Connectivity test")}
            </button>
            {connTestOpen && (
              <div id={connTestPanelId}>
                <div className="mt-2 flex flex-wrap items-center gap-2">
                  <button
                    className="nx-btn nx-btn-outline h-auto min-h-7 shrink py-1 text-left whitespace-normal"
                    disabled={testing}
                    onClick={() => void test()}
                  >
                    {testing ? (
                      <IconRefresh size={13} className="shrink-0 animate-spin" />
                    ) : (
                      <IconZap size={13} className="shrink-0" />
                    )}
                    {testing ? t("Testing…") : t("Test connectivity")}
                  </button>
                  <span className="nx-hint">
                    {t("Tests only the active model. To check unsaved changes, use \"Refresh model list\" above.")}
                  </span>
                </div>

                {testResult && (
                  <div
                    className={`mt-3.5 nx-alert ${
                      testPassed
                        ? "nx-alert-success"
                        : "nx-alert-danger"
                    }`}
                  >
                    <div className="mb-1 flex items-center gap-1.5 font-semibold">
                      {testPassed ? <IconCheckCircle size={13} /> : <IconXCircle size={13} />}
                      {t("Test result")}
                    </div>
                    <pre className="whitespace-pre-wrap font-mono text-[11px]">{testDetail}</pre>
                  </div>
                )}
              </div>
            )}
          </div>
        </section>

        <div className="nx-settings-half">
          <PrivacyCard />
        </div>

        <div className="nx-settings-half">
          <AiRulesCard />
        </div>

        <div className="nx-settings-half">
          <AiRunSettingsCard />
        </div>

        <div className="nx-settings-half">
          <VoiceInputCard />
        </div>

        {DESKTOP && <McpServerCard />}

        <div id="settings-ai-skills" className="nx-settings-half scroll-mt-12">
          <SkillsCard api={productionSkillsApi} />
        </div>

        <div id="settings-memory" className="scroll-mt-12">
          <MemoryCard />
        </div>
        </div>
        <div className="nx-settings-group flex flex-col gap-4" hidden={group !== "security"} data-settings-group="security">
        <div className="nx-settings-half">
          <VaultCard />
        </div>

        <div className="nx-settings-half">
          <AppLockCard />
        </div>

        <div id="settings-known-hosts" className="scroll-mt-12">
          <KnownHostsCard />
        </div>

        <ProductionSettingsPanel />
        </div>
        <div className="nx-settings-group flex flex-col gap-4" hidden={group !== "account"} data-settings-group="account">
        <div id="settings-account" className="flex scroll-mt-12 flex-col gap-4">
          <SyncCard />
          <LocalHelperExposureSettings />
          {!DESKTOP && <McpServerCard />}
          {!DESKTOP && <McpAdminCard />}
        </div>

        <div id="settings-history" className="nx-settings-half scroll-mt-12">
          <TranscriptCleanupCard />
        </div>

        <div id="settings-bundle" className="nx-settings-half scroll-mt-12">
          <SyncBundleCard />
        </div>

        <div id="settings-share" className="scroll-mt-12">
          <ShareCard />
        </div>
        </div>
          </div>
        </div>
      </div>
    </div>
  );
}
