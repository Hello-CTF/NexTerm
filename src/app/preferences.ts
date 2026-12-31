import { useSyncExternalStore } from "react";
import { getResolvedTheme, setThemePreferenceLayers, subscribeTheme, type ThemeMode } from "./theme";
import { DESKTOP, WEB } from "../ipc/env";
import { syncApi } from "../ipc/commands";
import { EVENTS, listenEvent } from "../ipc/events";
import { t } from "../i18n";
import { currentDeviceSignals, isMobileDevice as isMobileUserAgent } from "./device";
import { ACCENT_VARIABLE_NAMES, accentVariables, DEFAULT_ACCENT, parseAccentPreset, type AccentPreset } from "./accentPresets";
import { parseCustomSchemes, SCHEME_ID_PATTERN, type CustomTerminalScheme } from "../features/terminal/terminalSchemes";
import {
  activeTerminalScheme,
  DEFAULT_DARK_SCHEME_ID,
  DEFAULT_LIGHT_SCHEME_ID,
  isDefaultScheme,
} from "../features/terminal/xtermTheme";
import { ownError } from "../ui/errorText";
import type { SyncedPreferenceKey, SyncedPreferenceValues } from "./syncedPreferenceKeys";

const THEME_MODE_PREFERENCE_KEY = "appearance.themeMode";

// Storage interface for account-level preferences; Web goes through /auth/preferences, desktop through sync IPC.
// Keys align one by one with the flat whitelist in internal/account/preferences.go (e.g. input.selectionAutoCopy,
// appearance.terminalFontSize, keybinding.newTerminal); before registration only device-local values exist, no fake account-level overrides.
export interface AccountPreferenceView {
  defaults: Record<string, unknown>;
  overrides: Record<string, unknown>;
  deviceOnly?: boolean;
  /**
   * False while the desktop has not pulled the account's synced state yet: its overrides may lack values other
   * devices saved, so a device value is not imported over them then. Absent means the view is the account's own
   * (browser mode).
   */
  pulled?: boolean;
}

// A desktop account has pulled once when its sync cursor moved or a round succeeded in this session.
export function desktopAccountPulled(status: { seq?: number; head?: string; lastSuccessAt?: string }): boolean {
  if ((status.seq ?? 0) > 0 || (status.head ?? "") !== "") return true;
  const success = Date.parse(status.lastSuccessAt ?? "");
  return Number.isFinite(success) && success > 0;
}

export interface AccountPreferenceStore {
  getView(): Promise<AccountPreferenceView>;
  putOverrides(set: SyncedPreferenceValues): Promise<void>;
  deleteOverrides(keys: SyncedPreferenceKey[]): Promise<void>;
}

// createHttpPreferenceStore is the production account preference store; Web dynamically imports authApi,
// so the static chain keybindings→preferences→authApi does not pull the account module into unrelated tests' env mocks.
export function createHttpPreferenceStore(): AccountPreferenceStore {
  return {
    async getView() {
      if (DESKTOP) {
        const status = await syncApi.status();
        if (status.userId) return { ...(await syncApi.preferencesGet()), pulled: desktopAccountPulled(status) };
        // Before the session is restored the backend still serves the linked account's preferences; without a
        // linked account (or with the vault locked) the read fails and the device copy stays in use.
        if (!status.configured) return { defaults: {}, overrides: {}, deviceOnly: true };
        return syncApi
          .preferencesGet()
          .then((view) => ({ ...view, pulled: false }))
          .catch(() => ({ defaults: {}, overrides: {}, deviceOnly: true }));
      }
      const { preferencesApi } = await import("../ipc/authApi");
      const view = await preferencesApi.get();
      return { defaults: view.defaults, overrides: view.overrides };
    },
    async putOverrides(set) {
      if (DESKTOP) {
        await syncApi.preferencesUpdate({ set });
        return;
      }
      const { preferencesApi } = await import("../ipc/authApi");
      await preferencesApi.put({ set });
    },
    async deleteOverrides(keys) {
      if (DESKTOP) {
        await syncApi.preferencesUpdate({ clear: keys });
        return;
      }
      const { preferencesApi } = await import("../ipc/authApi");
      await preferencesApi.put({ clear: keys });
    },
  };
}

let accountStore: AccountPreferenceStore | null = null;
let accountDefaults: Record<string, unknown> = {};
let accountOverrides: Record<string, unknown> = {};
let deviceOnlyPreferences = false;
let accountViewPulled = false;
let accountViewLoaded = false;
let accountViewLoading: Promise<void> | null = null;
let registerGeneration = 0;
// Orders view reads: a reply applies only when no later-started read was applied, so a slow device-only reply
// from startup cannot hide the account view a sync event already loaded.
let viewRequestSeq = 0;
let appliedViewSeq = 0;
const accountListeners = new Set<() => void>();

function syncThemePreferenceLayers(): void {
  setThemePreferenceLayers(accountDefaults[THEME_MODE_PREFERENCE_KEY], accountOverrides[THEME_MODE_PREFERENCE_KEY]);
}

// registerAccountPreferenceStore registers the account preference store after login/register/init completes, and unregisters on logout/401.
// Async reads carry generation protection: late responses from an old account must not overwrite the new account's loaded state.
export function registerAccountPreferenceStore(store: AccountPreferenceStore | null): void {
  registerGeneration += 1;
  const generation = registerGeneration;
  // Re-registering over an already loaded view (sync round, wake) is a refresh: keep the cached layers until the
  // new view arrives, otherwise theme/appearance briefly fall back to the local layer and flash on every sync event.
  const refresh = store !== null && accountStore !== null && accountViewLoaded;
  accountStore = store;
  if (!refresh) {
    deviceOnlyPreferences = false;
    accountViewPulled = false;
    accountViewLoaded = false;
    accountDefaults = {};
    accountOverrides = {};
    syncThemePreferenceLayers();
    rebuildSnapshots();
    for (const listener of accountListeners) listener();
  }
  if (!store) {
    accountViewLoading = null;
    return;
  }
  const seq = ++viewRequestSeq;
  const loading = store
    .getView()
    .then((view) => {
      if (generation !== registerGeneration || store !== accountStore) return;
      applyAccountView(view, seq);
    })
    .catch(() => undefined)
    .finally(() => {
      if (accountViewLoading === loading) accountViewLoading = null;
    });
  accountViewLoading = loading;
  watchDeviceOnlyView();
  watchWebPreferencesChanged();
}

function applyAccountView(view: AccountPreferenceView, seq: number): void {
  if (seq < appliedViewSeq) return;
  appliedViewSeq = seq;
  accountDefaults = view.defaults;
  accountOverrides = view.overrides;
  deviceOnlyPreferences = view.deviceOnly === true;
  accountViewPulled = view.pulled !== false;
  accountViewLoaded = true;
  if (!deviceOnlyPreferences) adoptGpuAcceleration();
  syncThemePreferenceLayers();
  rebuildSnapshots();
  mirrorAppearanceOverrides();
  for (const listener of accountListeners) listener();
}

// On desktop the sync session (and with it the account user id) only exists after the first round logs in, which
// happens after the first view read at startup: that read comes back device-only and the synced appearance would stay
// hidden until a round happens to apply remote changes. Retry the read on every sync status event until the account
// view is real.
let deviceOnlyWatcher = false;
function watchDeviceOnlyView(): void {
  if (!DESKTOP || deviceOnlyWatcher) return;
  deviceOnlyWatcher = true;
  void listenEvent("sync://status", () => {
    const store = accountStore;
    if (!store || (accountViewLoaded && !deviceOnlyPreferences)) return;
    const generation = registerGeneration;
    const seq = ++viewRequestSeq;
    void store
      .getView()
      .then((view) => {
        if (generation !== registerGeneration || store !== accountStore || view.deviceOnly === true) return;
        applyAccountView(view, seq);
      })
      .catch(() => undefined);
  }).catch(() => {
    deviceOnlyWatcher = false;
  });
}

// In browser mode, another tab writing /auth/preferences emits preferences://changed on the
// account's event WebSocket (independent of E2EE/dek). Refresh immediately so cross-tab changes
// apply without waiting for a sync poll.
let webPreferencesWatcher = false;
function watchWebPreferencesChanged(): void {
  if (!WEB || webPreferencesWatcher) return;
  webPreferencesWatcher = true;
  void listenEvent(EVENTS.preferencesChanged, () => {
    if (!accountStore) return;
    registerAccountPreferenceStore(createHttpPreferenceStore());
  }).catch(() => {
    webPreferencesWatcher = false;
  });
}

// accountViewRequestSeq numbers the newest account view read started; appliedAccountViewSeq the one shown. A view whose
// number is at most the request number taken when a write settled may predate that write.
export function accountViewRequestSeq(): number {
  return viewRequestSeq;
}

export function appliedAccountViewSeq(): number {
  return appliedViewSeq;
}

// waitAccountPreferences waits briefly for an in-flight account preference load so
// decisions such as the default terminal mode do not read empty account layers.
export function waitAccountPreferences(timeoutMs = 3000): Promise<void> | null {
  if (!accountViewLoading) return null;
  return Promise.race([accountViewLoading, new Promise<void>((resolve) => setTimeout(resolve, timeoutMs))]);
}

// accountPreferencesReady is true once the signed-in account's preferences have loaded: account values can be
// read and an absent key really is absent. A device-only store (desktop without a sync account) never becomes ready.
export function accountPreferencesReady(): boolean {
  return accountStore !== null && accountViewLoaded && !deviceOnlyPreferences;
}

// accountPreferencesPulled reports whether the loaded account view includes what other devices synced.
export function accountPreferencesPulled(): boolean {
  return accountPreferencesReady() && accountViewPulled;
}

export function getAccountPreferenceStore(): AccountPreferenceStore | null {
  return accountStore;
}

// getAccountOverrides returns the account override record of wire flat keys (e.g. keybinding.newTerminal).
export function getAccountOverrides(): Record<string, unknown> {
  return accountOverrides;
}

// getAccountDefaults returns the server global default record of wire flat keys (superadmin /admin/preferences).
export function getAccountDefaults(): Record<string, unknown> {
  return accountDefaults;
}

// patchAccountOverrideCache syncs the local cache after write-back/clear, without waiting for the next full load.
export function patchAccountOverrideCache(set: Record<string, unknown>, clear: string[]): void {
  for (const key of clear) delete accountOverrides[key];
  Object.assign(accountOverrides, set);
  syncThemePreferenceLayers();
}

export function saveThemeModePreference(mode: ThemeMode): void {
  if (!accountStore) return;
  patchAccountOverrideCache({ [THEME_MODE_PREFERENCE_KEY]: mode }, []);
  void accountStore.putOverrides({ [THEME_MODE_PREFERENCE_KEY]: mode }).catch(() => undefined);
}

export function subscribeAccountOverrides(listener: () => void): () => void {
  accountListeners.add(listener);
  return () => {
    accountListeners.delete(listener);
  };
}

// mergeWithDefaults merges the safe global defaults with overrides: account overrides take precedence over device-local values.
export function mergeWithDefaults<T extends object>(defaults: T, ...layers: (Partial<T> | undefined)[]): T {
  const out = { ...defaults };
  for (const layer of layers) {
    if (layer) Object.assign(out, layer);
  }
  return out;
}

// preferenceValue resolves a single flat key in the order builtin default < server global default < device local < account override.
function preferenceValue<T>(key: string, local: T | undefined, builtin: T): T {
  if (key in accountOverrides) return accountOverrides[key] as T;
  if (local !== undefined) return local;
  if (key in accountDefaults) return accountDefaults[key] as T;
  return builtin;
}

// rebuildSnapshots rebuilds the input/appearance/terminal snapshots from merged values after account overrides load/clear, and applies appearance.
function rebuildSnapshots(): void {
  prefs = load();
  appearance = loadAppearance();
  terminalPrefs = loadTerminal();
  applyAppearance();
  for (const listener of listeners) listener();
  for (const listener of appearanceListeners) listener();
  for (const listener of terminalListeners) listener();
}

export interface InputPrefs {
  selectionAutoCopy: boolean;
}

const STORAGE_KEY = "nexterm.inputPrefs.v1";
const INPUT_DEFAULTS: InputPrefs = { selectionAutoCopy: false };
const INPUT_SELECTION_AUTO_COPY_KEY = "input.selectionAutoCopy";

function load(): InputPrefs {
  let local: Partial<InputPrefs> = {};
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    local = raw ? (JSON.parse(raw) as Partial<InputPrefs>) : {};
  } catch {
    local = {};
  }
  const value = preferenceValue<unknown>(INPUT_SELECTION_AUTO_COPY_KEY, local.selectionAutoCopy, INPUT_DEFAULTS.selectionAutoCopy);
  return { selectionAutoCopy: value === true };
}

let prefs: InputPrefs = load();
const listeners = new Set<() => void>();

export function getInputPrefs(): InputPrefs {
  return prefs;
}

export function setSelectionAutoCopy(value: boolean): void {
  if (prefs.selectionAutoCopy === value) return;
  prefs = { ...prefs, selectionAutoCopy: value };
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(prefs));
  } catch {
  }
  // Account-level override: after registration, written to the user_setting backend (M140) for cross-device sync
  if (accountStore) {
    void accountStore.putOverrides({ [INPUT_SELECTION_AUTO_COPY_KEY]: value }).catch(() => undefined);
    patchAccountOverrideCache({ [INPUT_SELECTION_AUTO_COPY_KEY]: value }, []);
  }
  for (const listener of listeners) listener();
}

export function subscribeInputPrefs(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useInputPrefs(): InputPrefs {
  return useSyncExternalStore(subscribeInputPrefs, getInputPrefs);
}

// detach-disconnect moves running terminals to the background like detach and, when a workspace closes, also ends
// the host connection instead of keeping it to monitor them.
export type TerminalCloseAction = "ask" | "kill" | "detach" | "detach-disconnect";
export type TerminalDefaultMode = "durable" | "regular";
// auto loads WebGL unless the GPU is a software renderer; on always tries it; off keeps the DOM renderer.
export type TerminalGpuAcceleration = "auto" | "on" | "off";
// modifier opens terminal links with Ctrl+click (Cmd+click on macOS); click opens them with a plain click.
export type TerminalLinkActivation = "modifier" | "click";
// Where http/https terminal links open: the system browser, a NexTerm browser tab, or ask each time.
export type TerminalLinkOpenMode = "system" | "app" | "ask";
// on polls the host for listening ports while a terminal is open; it runs a command on the host, so it defaults to off.
export type TerminalPortDiscovery = "off" | "on";
// on samples the host's CPU, memory, network and disks while the session sidebar is open; it runs a command on the
// host every few seconds, so it defaults to off.
export type TerminalHostMonitor = "off" | "on";
// When a multi-line paste is confirmed first: unbracketed asks only when the program in the terminal has not turned on
// bracketed paste (a bracketed paste reaches the shell as one paste instead of running line by line); always asks for
// every multi-line paste; never does not ask.
export type TerminalMultilinePasteConfirm = "unbracketed" | "always" | "never";
// Lines each terminal keeps in its own scrollback. Older output of a durable terminal stays on the host and is
// loaded on demand from the top of the scrollback. The right size depends on the device's memory, so it is a device
// setting and never synced.
export const TERMINAL_SCROLLBACK_OPTIONS = [5_000, 10_000, 25_000, 50_000, 100_000] as const;
export type TerminalScrollback = (typeof TERMINAL_SCROLLBACK_OPTIONS)[number];

export interface TerminalPrefs {
  closeAction: TerminalCloseAction;
  defaultMode: TerminalDefaultMode;
  gpuAcceleration: TerminalGpuAcceleration;
  linkActivation: TerminalLinkActivation;
  linkOpenMode: TerminalLinkOpenMode;
  portDiscovery: TerminalPortDiscovery;
  hostMonitor: TerminalHostMonitor;
  confirmMultilinePaste: TerminalMultilinePasteConfirm;
  scrollback: TerminalScrollback;
  // MiB of output the host keeps per new durable terminal; null keeps the helper default.
  durableHistoryMiB: number | null;
  // Answers trz / tsz (trzsz) transfer requests in live output; every transfer is still confirmed. A device
  // setting: it decides what this device's file system takes part in, so it is never synced.
  trzsz: boolean;
  // Which macOS Option key sends Meta (ESC + key) in the terminal; the other types the layout's characters. A device
  // setting: it follows this machine's keyboard, so it is never synced.
  macOptionMeta: TerminalMacOptionMeta;
  // Asks before closing a running temporary terminal (its process always ends with the tab). Turned off from the close dialog's
  // Don't ask again; a close started by a key chord still asks. A device setting, never synced.
  confirmTemporaryClose: boolean;
}

export type TerminalMacOptionMeta = "left" | "both" | "off";

const TERMINAL_CLOSE_STORAGE_KEY = "nexterm.terminalClose.v1";
const TERMINAL_CLOSE_ACTION_KEY = "terminal.closeAction";
const TERMINAL_DEFAULT_MODE_KEY = "terminal.defaultMode";
const TERMINAL_GPU_ACCELERATION_KEY = "terminal.gpuAcceleration";
const TERMINAL_LINK_ACTIVATION_KEY = "terminal.linkActivation";
const TERMINAL_LINK_OPEN_MODE_KEY = "terminal.linkOpenMode";
const TERMINAL_PORT_DISCOVERY_KEY = "terminal.portDiscovery";
const TERMINAL_HOST_MONITOR_KEY = "terminal.hostMonitor";
const TERMINAL_CONFIRM_MULTILINE_PASTE_KEY = "terminal.confirmMultilinePaste";
const TERMINAL_DURABLE_HISTORY_KEY = "terminal.durableHistoryMiB";
// The helper's own history limit per durable terminal when the account sets none.
export const DEFAULT_DURABLE_HISTORY_MIB = 8;
export const TERMINAL_DEFAULTS: Readonly<TerminalPrefs> = {
  closeAction: "ask",
  defaultMode: "durable",
  gpuAcceleration: "auto",
  linkActivation: "modifier",
  linkOpenMode: "system",
  portDiscovery: "off",
  hostMonitor: "off",
  confirmMultilinePaste: "unbracketed",
  scrollback: 10_000,
  durableHistoryMiB: null,
  trzsz: true,
  macOptionMeta: "left",
  confirmTemporaryClose: true,
};

// Any value that is not one of the options, including a missing one, is the default.
export function normalizeTerminalScrollback(value: unknown): TerminalScrollback {
  return (TERMINAL_SCROLLBACK_OPTIONS as readonly unknown[]).includes(value)
    ? (value as TerminalScrollback)
    : TERMINAL_DEFAULTS.scrollback;
}

function normalizeDurableHistoryMiB(value: unknown): number | null {
  return typeof value === "number" && Number.isInteger(value) && value >= 1 && value <= 1024 ? value : null;
}

// Any value that is not one of the modes, including a missing one, is the default.
export function normalizeMultilinePasteConfirm(value: unknown): TerminalMultilinePasteConfirm {
  if (value === "unbracketed" || value === "always" || value === "never") return value;
  return TERMINAL_DEFAULTS.confirmMultilinePaste;
}

// gpuAccelerationOwn is set once this device holds its own GPU choice: earlier versions synced it.
type StoredTerminalPrefs = Partial<TerminalPrefs> & { gpuAccelerationOwn?: boolean };

// Takes over the GPU choice the account last held for this device, once.
function adoptGpuAcceleration(): void {
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as StoredTerminalPrefs : {};
    if (local.gpuAccelerationOwn) return;
    const held = accountOverrides[TERMINAL_GPU_ACCELERATION_KEY];
    if (held !== undefined) local.gpuAcceleration = held as TerminalGpuAcceleration;
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, gpuAccelerationOwn: true }));
  } catch {
  }
}

function loadTerminal(): TerminalPrefs {
  let local: StoredTerminalPrefs = {};
  try {
    const raw = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    local = raw ? (JSON.parse(raw) as StoredTerminalPrefs) : {};
  } catch {
    local = {};
  }
  const value = preferenceValue<unknown>(TERMINAL_CLOSE_ACTION_KEY, local.closeAction, TERMINAL_DEFAULTS.closeAction);
  // Account defaults must match the server's terminal creation policy. They apply only once the account view has
  // loaded; until then (including a re-registration on wake) and without a sync account the device value applies.
  const defaultMode = terminalDefaultUsesAccount()
    ? accountOverrides[TERMINAL_DEFAULT_MODE_KEY] ?? accountDefaults[TERMINAL_DEFAULT_MODE_KEY]
    : local.defaultMode;
  const gpu = local.gpuAccelerationOwn
    ? local.gpuAcceleration ?? accountDefaults[TERMINAL_GPU_ACCELERATION_KEY]
    : preferenceValue<unknown>(TERMINAL_GPU_ACCELERATION_KEY, local.gpuAcceleration, TERMINAL_DEFAULTS.gpuAcceleration);
  const links = preferenceValue<unknown>(TERMINAL_LINK_ACTIVATION_KEY, local.linkActivation, TERMINAL_DEFAULTS.linkActivation);
  const openMode = preferenceValue<unknown>(TERMINAL_LINK_OPEN_MODE_KEY, local.linkOpenMode, TERMINAL_DEFAULTS.linkOpenMode);
  const portDiscovery = preferenceValue<unknown>(TERMINAL_PORT_DISCOVERY_KEY, local.portDiscovery, TERMINAL_DEFAULTS.portDiscovery);
  const hostMonitor = preferenceValue<unknown>(TERMINAL_HOST_MONITOR_KEY, local.hostMonitor, TERMINAL_DEFAULTS.hostMonitor);
  // A signed-in account reads only its own layers (override, then server default) once they have loaded: a device
  // value saved by another account in this browser must not decide whether this account is asked before pasting.
  // Until then, including on desktop where the store is registered before it is known whether a sync account exists
  // (and again on wake), and on a desktop without a sync account, the device value applies.
  const confirmPaste: unknown = accountPreferencesReady()
    ? accountOverrides[TERMINAL_CONFIRM_MULTILINE_PASTE_KEY] ?? accountDefaults[TERMINAL_CONFIRM_MULTILINE_PASTE_KEY]
    : local.confirmMultilinePaste;
  // The server applies the history limit when it creates a durable terminal, so only the account layers count.
  const durableHistory: unknown = terminalDefaultUsesAccount()
    ? accountOverrides[TERMINAL_DURABLE_HISTORY_KEY] ?? accountDefaults[TERMINAL_DURABLE_HISTORY_KEY]
    : undefined;
  return {
    closeAction: value === "kill" || value === "detach" || value === "detach-disconnect" ? value : TERMINAL_DEFAULTS.closeAction,
    defaultMode: defaultMode === "regular" ? "regular" : TERMINAL_DEFAULTS.defaultMode,
    gpuAcceleration: gpu === "on" || gpu === "off" ? gpu : TERMINAL_DEFAULTS.gpuAcceleration,
    linkActivation: links === "click" ? "click" : TERMINAL_DEFAULTS.linkActivation,
    linkOpenMode: openMode === "app" || openMode === "ask" ? openMode : TERMINAL_DEFAULTS.linkOpenMode,
    portDiscovery: portDiscovery === "on" ? "on" : TERMINAL_DEFAULTS.portDiscovery,
    hostMonitor: hostMonitor === "on" ? "on" : TERMINAL_DEFAULTS.hostMonitor,
    confirmMultilinePaste: normalizeMultilinePasteConfirm(confirmPaste),
    scrollback: normalizeTerminalScrollback(local.scrollback),
    durableHistoryMiB: normalizeDurableHistoryMiB(durableHistory),
    trzsz: local.trzsz !== false,
    macOptionMeta: local.macOptionMeta === "both" || local.macOptionMeta === "off" ? local.macOptionMeta : TERMINAL_DEFAULTS.macOptionMeta,
    confirmTemporaryClose: local.confirmTemporaryClose !== false,
  };
}

let terminalPrefs: TerminalPrefs = loadTerminal();
const terminalListeners = new Set<() => void>();

export function getTerminalPrefs(): TerminalPrefs {
  return terminalPrefs;
}

export function terminalDefaultUsesAccount(): boolean {
  return accountPreferencesReady();
}

// A choice made while the account view is still loading waits for it, so it lands where it will be read: the account
// once it turns out to have one, otherwise the device. An account switch in the meantime drops it.
export async function setTerminalDefaultMode(value: TerminalDefaultMode): Promise<void> {
  const generation = registerGeneration;
  const loading = waitAccountPreferences();
  if (loading) {
    await loading;
    if (generation !== registerGeneration) return;
  }
  const store = terminalDefaultUsesAccount() ? accountStore : null;
  if (store) {
    await store.putOverrides({ [TERMINAL_DEFAULT_MODE_KEY]: value });
    if (generation !== registerGeneration || accountStore !== store) return;
    patchAccountOverrideCache({ [TERMINAL_DEFAULT_MODE_KEY]: value }, []);
  } else {
    const local = { ...terminalPrefs, defaultMode: value };
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify(local));
  }
  terminalPrefs = { ...terminalPrefs, defaultMode: value };
  for (const listener of terminalListeners) listener();
}

export function setTerminalCloseAction(value: TerminalCloseAction): void {
  if (terminalPrefs.closeAction === value) return;
  terminalPrefs = { ...terminalPrefs, closeAction: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, closeAction: value }));
  } catch {
  }
  // Account-level override: after registration, written to the user_setting backend for cross-device sync
  if (accountStore) {
    void accountStore.putOverrides({ [TERMINAL_CLOSE_ACTION_KEY]: value }).catch(() => undefined);
    patchAccountOverrideCache({ [TERMINAL_CLOSE_ACTION_KEY]: value }, []);
  }
  for (const listener of terminalListeners) listener();
}

export function setTerminalGpuAcceleration(value: TerminalGpuAcceleration): void {
  if (terminalPrefs.gpuAcceleration === value) return;
  terminalPrefs = { ...terminalPrefs, gpuAcceleration: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, gpuAcceleration: value, gpuAccelerationOwn: true }));
  } catch {
  }
  for (const listener of terminalListeners) listener();
}

export function setTerminalLinkActivation(value: TerminalLinkActivation): void {
  if (terminalPrefs.linkActivation === value) return;
  terminalPrefs = { ...terminalPrefs, linkActivation: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, linkActivation: value }));
  } catch {
  }
  if (accountStore) {
    void accountStore.putOverrides({ [TERMINAL_LINK_ACTIVATION_KEY]: value }).catch(() => undefined);
    patchAccountOverrideCache({ [TERMINAL_LINK_ACTIVATION_KEY]: value }, []);
  }
  for (const listener of terminalListeners) listener();
}

export function setTerminalLinkOpenMode(value: TerminalLinkOpenMode): void {
  if (terminalPrefs.linkOpenMode === value) return;
  terminalPrefs = { ...terminalPrefs, linkOpenMode: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, linkOpenMode: value }));
  } catch {
  }
  if (accountStore) {
    void accountStore.putOverrides({ [TERMINAL_LINK_OPEN_MODE_KEY]: value }).catch(() => undefined);
    patchAccountOverrideCache({ [TERMINAL_LINK_OPEN_MODE_KEY]: value }, []);
  }
  for (const listener of terminalListeners) listener();
}

export function setTerminalPortDiscovery(value: TerminalPortDiscovery): void {
  if (terminalPrefs.portDiscovery === value) return;
  terminalPrefs = { ...terminalPrefs, portDiscovery: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, portDiscovery: value }));
  } catch {
  }
  if (accountStore) {
    void accountStore.putOverrides({ [TERMINAL_PORT_DISCOVERY_KEY]: value }).catch(() => undefined);
    patchAccountOverrideCache({ [TERMINAL_PORT_DISCOVERY_KEY]: value }, []);
  }
  for (const listener of terminalListeners) listener();
}

export function setTerminalHostMonitor(value: TerminalHostMonitor): void {
  if (terminalPrefs.hostMonitor === value) return;
  terminalPrefs = { ...terminalPrefs, hostMonitor: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, hostMonitor: value }));
  } catch {
  }
  if (accountStore) {
    void accountStore.putOverrides({ [TERMINAL_HOST_MONITOR_KEY]: value }).catch(() => undefined);
    patchAccountOverrideCache({ [TERMINAL_HOST_MONITOR_KEY]: value }, []);
  }
  for (const listener of terminalListeners) listener();
}

export function setTerminalScrollback(value: TerminalScrollback): void {
  if (terminalPrefs.scrollback === value) return;
  terminalPrefs = { ...terminalPrefs, scrollback: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, scrollback: value }));
  } catch {
  }
  for (const listener of terminalListeners) listener();
}

export function setTerminalTrzsz(value: boolean): void {
  if (terminalPrefs.trzsz === value) return;
  terminalPrefs = { ...terminalPrefs, trzsz: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, trzsz: value }));
  } catch {
  }
  for (const listener of terminalListeners) listener();
}

export function setTerminalConfirmTemporaryClose(value: boolean): void {
  if (terminalPrefs.confirmTemporaryClose === value) return;
  terminalPrefs = { ...terminalPrefs, confirmTemporaryClose: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, confirmTemporaryClose: value }));
  } catch {
  }
  for (const listener of terminalListeners) listener();
}

export function setTerminalMacOptionMeta(value: TerminalMacOptionMeta): void {
  if (terminalPrefs.macOptionMeta === value) return;
  terminalPrefs = { ...terminalPrefs, macOptionMeta: value };
  try {
    const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
    const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
    localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, macOptionMeta: value }));
  } catch {
  }
  for (const listener of terminalListeners) listener();
}

// setTerminalDurableHistoryMiB saves the account's history limit for new durable terminals; null returns to the
// helper default. The server reads it from the account, so without one there is nowhere to save it.
export async function setTerminalDurableHistoryMiB(value: number | null): Promise<void> {
  const store = terminalDefaultUsesAccount() ? accountStore : null;
  if (!store) throw ownError(t("The persistent terminal history limit is stored in the account, and no account is available"));
  const generation = registerGeneration;
  if (value === null) {
    await store.deleteOverrides([TERMINAL_DURABLE_HISTORY_KEY]);
    if (generation !== registerGeneration || accountStore !== store) return;
    patchAccountOverrideCache({}, [TERMINAL_DURABLE_HISTORY_KEY]);
  } else {
    await store.putOverrides({ [TERMINAL_DURABLE_HISTORY_KEY]: value });
    if (generation !== registerGeneration || accountStore !== store) return;
    patchAccountOverrideCache({ [TERMINAL_DURABLE_HISTORY_KEY]: value }, []);
  }
  terminalPrefs = loadTerminal();
  for (const listener of terminalListeners) listener();
}

// setTerminalConfirmMultilinePaste writes a signed-in account's choice only as that account's override, which reaches
// its other devices through preference sync; without an account it is kept on this device only.
// A choice made while the account view is still loading waits for it, so it lands where it will be read: the account
// once it turns out to have one, otherwise the device. An account switch in the meantime drops it.
export function setTerminalConfirmMultilinePaste(value: TerminalMultilinePasteConfirm): void {
  if (terminalPrefs.confirmMultilinePaste === value) return;
  const apply = () => {
    const store = accountPreferencesReady() ? accountStore : null;
    if (store) {
      void store.putOverrides({ [TERMINAL_CONFIRM_MULTILINE_PASTE_KEY]: value }).catch(() => undefined);
      patchAccountOverrideCache({ [TERMINAL_CONFIRM_MULTILINE_PASTE_KEY]: value }, []);
    } else {
      try {
        const stored = localStorage.getItem(TERMINAL_CLOSE_STORAGE_KEY);
        const local = stored ? JSON.parse(stored) as Partial<TerminalPrefs> : {};
        localStorage.setItem(TERMINAL_CLOSE_STORAGE_KEY, JSON.stringify({ ...local, confirmMultilinePaste: value }));
      } catch {
      }
    }
    terminalPrefs = { ...terminalPrefs, confirmMultilinePaste: value };
    for (const listener of terminalListeners) listener();
  };
  const loading = waitAccountPreferences();
  if (!loading) {
    apply();
    return;
  }
  const generation = registerGeneration;
  terminalPrefs = { ...terminalPrefs, confirmMultilinePaste: value };
  for (const listener of terminalListeners) listener();
  void loading.then(() => {
    if (generation === registerGeneration) apply();
  });
}

export function subscribeTerminalPrefs(listener: () => void): () => void {
  terminalListeners.add(listener);
  return () => {
    terminalListeners.delete(listener);
  };
}

export function useTerminalPrefs(): TerminalPrefs {
  return useSyncExternalStore(subscribeTerminalPrefs, getTerminalPrefs);
}

// The workspace tab bar is a per-device layout choice (a small window may want the room), so it is kept in this
// browser's storage only and never written to the account.
export const WORKSPACE_TAB_BAR_STORAGE_KEY = "nexterm.workspaceTabBar.v1";

function loadWorkspaceTabBar(): boolean {
  try {
    const raw = localStorage.getItem(WORKSPACE_TAB_BAR_STORAGE_KEY);
    const stored = raw ? (JSON.parse(raw) as { show?: unknown }) : {};
    if (typeof stored.show === "boolean") return stored.show;
    // Phones already have the header workspace switcher; hide the duplicate workspace strip by default to keep vertical room.
    return !isMobileDevice();
  } catch {
    return !isMobileDevice();
  }
}

let workspaceTabBar = loadWorkspaceTabBar();
const workspaceTabBarListeners = new Set<() => void>();

export function getShowWorkspaceTabBar(): boolean {
  return workspaceTabBar;
}

export function setShowWorkspaceTabBar(value: boolean): void {
  if (workspaceTabBar === value) return;
  workspaceTabBar = value;
  try {
    localStorage.setItem(WORKSPACE_TAB_BAR_STORAGE_KEY, JSON.stringify({ show: value }));
  } catch {
  }
  for (const listener of workspaceTabBarListeners) listener();
}

function subscribeWorkspaceTabBar(listener: () => void): () => void {
  workspaceTabBarListeners.add(listener);
  return () => {
    workspaceTabBarListeners.delete(listener);
  };
}

export function useShowWorkspaceTabBar(): boolean {
  return useSyncExternalStore(subscribeWorkspaceTabBar, getShowWorkspaceTabBar);
}

export function reloadWorkspaceTabBarForTest(): void {
  workspaceTabBar = loadWorkspaceTabBar();
  for (const listener of workspaceTabBarListeners) listener();
}

export type UiFontPreset = number;
export type TerminalFontFamily = "cascadia" | "system" | "jetbrains-mono" | "fira-code" | "source-code-pro" | "menlo" | "consolas";
export type TerminalThemePref = "dark" | "light" | "interface";
export type TerminalContrast = "standard" | "high" | "maximum";
export type ResolvedTerminalTheme = "dark" | "light";

export interface AppearancePrefs {
  uiFontPreset: UiFontPreset;
  terminalFontSize: number;
  terminalFontFamily: TerminalFontFamily;
  terminalTheme: TerminalThemePref;
  terminalContrast: TerminalContrast;
  terminalSchemeDark: string;
  terminalSchemeLight: string;
  terminalCustomSchemes: CustomTerminalScheme[];
  accent: AccentPreset;
}

export const UI_FONT_PRESETS: readonly UiFontPreset[] = [12, 13, 14.5, 16, 18, 20];
export const UI_FONT_SIZE_MIN = 8;
export const UI_FONT_SIZE_MAX = 32;
export const TERMINAL_FONT_SIZE_MIN = 8;
export const TERMINAL_FONT_SIZE_MAX = 32;
export const TERMINAL_FONT_FAMILIES: readonly TerminalFontFamily[] = [
  "cascadia",
  "system",
  "jetbrains-mono",
  "fira-code",
  "source-code-pro",
  "menlo",
  "consolas",
];
const APPEARANCE_KEY = "nexterm.appearance.v1";
const DEFAULT_APPEARANCE: AppearancePrefs = {
  uiFontPreset: 13,
  terminalFontSize: 13,
  terminalFontFamily: "cascadia",
  terminalTheme: "dark",
  terminalContrast: "standard",
  terminalSchemeDark: DEFAULT_DARK_SCHEME_ID,
  terminalSchemeLight: DEFAULT_LIGHT_SCHEME_ID,
  terminalCustomSchemes: [],
  accent: DEFAULT_ACCENT,
};

const MOBILE_DEFAULT_TERMINAL_FONT_SIZE = 12;

// Same detection as isMobile in platform.ts; platform is not imported because several terminal tests partially mock platform without exporting isMobile.
function isMobileDevice(): boolean {
  return typeof navigator !== "undefined" && isMobileUserAgent(currentDeviceSignals());
}

// builtinAppearance returns the builtin default of a field; the mobile terminal default font size is one step smaller than desktop.
function builtinAppearance(field: keyof AppearancePrefs): unknown {
  if (field === "terminalFontSize" && isMobileDevice()) return MOBILE_DEFAULT_TERMINAL_FONT_SIZE;
  return DEFAULT_APPEARANCE[field];
}

const APPEARANCE_PREF_KEYS: Record<keyof AppearancePrefs, SyncedPreferenceKey> = {
  uiFontPreset: "appearance.uiFontPreset",
  terminalFontSize: "appearance.terminalFontSize",
  terminalFontFamily: "appearance.terminalFontFamily",
  terminalTheme: "appearance.terminalTheme",
  terminalContrast: "appearance.terminalContrast",
  terminalSchemeDark: "appearance.terminalSchemeDark",
  terminalSchemeLight: "appearance.terminalSchemeLight",
  terminalCustomSchemes: "appearance.terminalCustomSchemes",
  accent: "appearance.accent",
};

// Imported schemes are content, not a look: resetting the appearance keeps them.
const APPEARANCE_RESET_FIELDS = (Object.keys(APPEARANCE_PREF_KEYS) as (keyof AppearancePrefs)[]).filter(
  (field) => field !== "terminalCustomSchemes",
);

// Phones and tablets sync their terminal font size under a separate key, so tuning it for a small screen never changes the desktop value and vice versa.
function appearanceKey(field: keyof AppearancePrefs): SyncedPreferenceKey {
  return field === "terminalFontSize" && isMobileDevice()
    ? "appearance.mobileTerminalFontSize"
    : APPEARANCE_PREF_KEYS[field];
}

function parsePreset(value: unknown): UiFontPreset {
  if (typeof value !== "number" || !Number.isFinite(value)) {
    return DEFAULT_APPEARANCE.uiFontPreset;
  }
  const clamped = Math.min(UI_FONT_SIZE_MAX, Math.max(UI_FONT_SIZE_MIN, value));
  return Math.round(clamped * 2) / 2;
}

function parseTerminalFontSize(value: unknown): number {
  if (typeof value !== "number" || !Number.isFinite(value)) {
    return DEFAULT_APPEARANCE.terminalFontSize;
  }
  return Math.min(
    TERMINAL_FONT_SIZE_MAX,
    Math.max(TERMINAL_FONT_SIZE_MIN, Math.round(value)),
  );
}

function parseTerminalFontFamily(value: unknown): TerminalFontFamily {
  return typeof value === "string" && (TERMINAL_FONT_FAMILIES as readonly string[]).includes(value)
    ? value as TerminalFontFamily
    : DEFAULT_APPEARANCE.terminalFontFamily;
}

function parseTerminalTheme(value: unknown): TerminalThemePref {
  return value === "dark" || value === "light" || value === "interface"
    ? value
    : DEFAULT_APPEARANCE.terminalTheme;
}

function parseTerminalContrast(value: unknown): TerminalContrast {
  return value === "standard" || value === "high" || value === "maximum"
    ? value
    : DEFAULT_APPEARANCE.terminalContrast;
}

// A scheme id is kept as stored, even one this client does not know, so a scheme picked on a newer client
// survives here; resolveTerminalScheme falls back to the NexTerm default while it cannot be found.
function parseSchemeId(value: unknown, fallback: string): string {
  return typeof value === "string" && SCHEME_ID_PATTERN.test(value) ? value : fallback;
}

function loadAppearance(): AppearancePrefs {
  let local: Record<string, unknown> = {};
  try {
    const raw = localStorage.getItem(APPEARANCE_KEY);
    local = raw ? (JSON.parse(raw) as Record<string, unknown>) : {};
  } catch {
    local = {};
  }
  const merged = {} as Record<keyof AppearancePrefs, unknown>;
  for (const field of Object.keys(APPEARANCE_PREF_KEYS) as (keyof AppearancePrefs)[]) {
    merged[field] = preferenceValue(appearanceKey(field), local[field], builtinAppearance(field));
  }
  return {
    uiFontPreset: parsePreset(merged.uiFontPreset),
    terminalFontSize: parseTerminalFontSize(merged.terminalFontSize),
    terminalFontFamily: parseTerminalFontFamily(merged.terminalFontFamily),
    terminalTheme: parseTerminalTheme(merged.terminalTheme),
    terminalContrast: parseTerminalContrast(merged.terminalContrast),
    terminalSchemeDark: parseSchemeId(merged.terminalSchemeDark, DEFAULT_DARK_SCHEME_ID),
    terminalSchemeLight: parseSchemeId(merged.terminalSchemeLight, DEFAULT_LIGHT_SCHEME_ID),
    terminalCustomSchemes: parseCustomSchemes(merged.terminalCustomSchemes),
    accent: parseAccentPreset(merged.accent),
  };
}

let appearance: AppearancePrefs = loadAppearance();
const appearanceListeners = new Set<() => void>();

export function getAppearancePrefs(): AppearancePrefs {
  return appearance;
}

export function getResolvedTerminalTheme(): ResolvedTerminalTheme {
  return appearance.terminalTheme === "interface"
    ? getResolvedTheme()
    : appearance.terminalTheme;
}

export function uiFontSize(prefs: AppearancePrefs = appearance): number {
  return prefs.uiFontPreset;
}

export function uiTextFactor(prefs: AppearancePrefs = appearance): number {
  return uiFontSize(prefs) / 13;
}

// mirrorAppearanceOverrides overwrites this device's appearance values with the synced account overrides: the device
// cache is the only layer index.html and the first render can read before the account view loads. Server defaults are
// not mirrored, so a later change of a default still applies.
function mirrorAppearanceOverrides(): void {
  try {
    const raw = localStorage.getItem(APPEARANCE_KEY);
    const local = (raw ? JSON.parse(raw) : {}) as Record<string, unknown>;
    let changed = false;
    for (const field of Object.keys(APPEARANCE_PREF_KEYS) as (keyof AppearancePrefs)[]) {
      if (appearanceKey(field) in accountOverrides && !fieldEquals(field, local[field], appearance[field])) {
        local[field] = appearance[field];
        changed = true;
      }
    }
    if (changed) localStorage.setItem(APPEARANCE_KEY, JSON.stringify(local));
  } catch {
  }
}

// ACCENT_STORAGE_KEY mirrors the applied accent variables for the index.html bootstrap, so the first paint
// already uses the synced accent.
const ACCENT_STORAGE_KEY = "nexterm.accent.v1";

// Engines without color-mix() add alpha to the channels of a color (scripts/lib/vite-older-engines.mjs).
function applyAccentChannels(root: HTMLElement, vars: Record<string, string>): void {
  if (typeof CSS === "undefined" || CSS.supports?.("color", "color-mix(in lab, red, red)") !== false) return;
  for (const name of ACCENT_VARIABLE_NAMES) {
    const hex = vars[name];
    if (hex) root.style.setProperty(`${name}-rgb`, [1, 3, 5].map((at) => Number.parseInt(hex.slice(at, at + 2), 16)).join(" "));
    else root.style.removeProperty(`${name}-rgb`);
  }
}

function applyAccent(root: HTMLElement): void {
  const vars = accentVariables(appearance.accent);
  const names = Object.keys(vars);
  for (const name of ACCENT_VARIABLE_NAMES) {
    if (!(name in vars)) root.style.removeProperty(name);
  }
  for (const name of names) root.style.setProperty(name, vars[name]);
  applyAccentChannels(root, vars);
  if (names.length > 0) root.dataset.nxAccent = appearance.accent;
  else delete root.dataset.nxAccent;
  try {
    if (names.length > 0) localStorage.setItem(ACCENT_STORAGE_KEY, JSON.stringify(vars));
    else localStorage.removeItem(ACCENT_STORAGE_KEY);
  } catch {
  }
}

function applyTerminalScheme(root: HTMLElement, resolved: ResolvedTerminalTheme): void {
  const scheme = activeTerminalScheme(resolved, appearance);
  if (isDefaultScheme(scheme.id)) {
    delete root.dataset.nxTermScheme;
    root.style.removeProperty("--nx-term-scheme-bg");
    root.style.removeProperty("--nx-term-scheme-fg");
    return;
  }
  root.dataset.nxTermScheme = scheme.id;
  root.style.setProperty("--nx-term-scheme-bg", scheme.palette.background);
  root.style.setProperty("--nx-term-scheme-fg", scheme.palette.foreground);
}

function applyAppearance(): void {
  if (typeof document === "undefined") return;
  const root = document.documentElement;
  const resolved = getResolvedTerminalTheme();
  root.style.setProperty("--nx-ui-text-factor", String(uiTextFactor()));
  root.dataset.nxTermTheme = resolved;
  applyTerminalScheme(root, resolved);
  applyAccent(root);
}

function notifyAppearance(): void {
  for (const listener of appearanceListeners) listener();
}

function fieldEquals(field: keyof AppearancePrefs, a: unknown, b: unknown): boolean {
  return field === "terminalCustomSchemes" ? JSON.stringify(a) === JSON.stringify(b) : a === b;
}

function appearanceEquals(a: AppearancePrefs, b: AppearancePrefs): boolean {
  return (Object.keys(APPEARANCE_PREF_KEYS) as (keyof AppearancePrefs)[]).every((field) => fieldEquals(field, a[field], b[field]));
}

// deferAccountWrite updates the account override cache at once but leaves the request to the caller.
function commitAppearance(next: AppearancePrefs, options: { deferAccountWrite?: boolean } = {}): void {
  const changedFields = (Object.keys(APPEARANCE_PREF_KEYS) as (keyof AppearancePrefs)[]).filter(
    (field) => !fieldEquals(field, next[field], appearance[field]),
  );
  appearance = next;
  try {
    localStorage.setItem(APPEARANCE_KEY, JSON.stringify(next));
  } catch {
  }
  // Account-level override: after registration, written to the user_setting backend (M140) for cross-device sync
  if (accountStore && changedFields.length > 0) {
    const set: SyncedPreferenceValues = {};
    for (const field of changedFields) set[appearanceKey(field)] = next[field];
    if (!options.deferAccountWrite) void accountStore.putOverrides(set).catch(() => undefined);
    patchAccountOverrideCache(set, []);
  }
  applyAppearance();
  if (changedFields.length > 0) notifyAppearance();
}

// A held zoom key steps the size many times a second; the account write waits until the steps settle.
const FONT_STEP_SYNC_DELAY_MS = 400;
let fontStepSync: ReturnType<typeof setTimeout> | null = null;

function cancelFontStepSync(): void {
  if (fontStepSync === null) return;
  clearTimeout(fontStepSync);
  fontStepSync = null;
}

/**
 * Changes the terminal font size by `delta` within its limits. The size applies at once; with an account it syncs
 * as one override write after the steps pause, so holding the zoom key sends a single request.
 */
export function stepTerminalFontSize(delta: number): void {
  const next = parseTerminalFontSize(appearance.terminalFontSize + delta);
  if (appearance.terminalFontSize === next) return;
  commitAppearance({ ...appearance, terminalFontSize: next }, { deferAccountWrite: true });
  if (!accountStore) return;
  cancelFontStepSync();
  fontStepSync = setTimeout(() => {
    fontStepSync = null;
    const store = accountStore;
    if (store) void store.putOverrides({ [appearanceKey("terminalFontSize")]: appearance.terminalFontSize }).catch(() => undefined);
  }, FONT_STEP_SYNC_DELAY_MS);
}

/** Drops this device's and the account's terminal font size, so the size follows the server or builtin default again. */
export function resetTerminalFontSize(): void {
  cancelFontStepSync();
  try {
    const raw = localStorage.getItem(APPEARANCE_KEY);
    const local = raw ? (JSON.parse(raw) as Record<string, unknown>) : null;
    if (local && "terminalFontSize" in local) {
      delete local.terminalFontSize;
      localStorage.setItem(APPEARANCE_KEY, JSON.stringify(local));
    }
  } catch {
  }
  const key = appearanceKey("terminalFontSize");
  if (accountStore) void accountStore.deleteOverrides([key]).catch(() => undefined);
  patchAccountOverrideCache({}, [key]);
  const next = loadAppearance();
  const changed = !appearanceEquals(appearance, next);
  appearance = next;
  applyAppearance();
  if (changed) notifyAppearance();
}

export function setUiFontSize(value: number): void {
  const next = parsePreset(value);
  if (appearance.uiFontPreset === next) return;
  commitAppearance({ ...appearance, uiFontPreset: next });
}

export function setTerminalFontSize(value: number): void {
  const next = parseTerminalFontSize(value);
  if (appearance.terminalFontSize === next) return;
  commitAppearance({ ...appearance, terminalFontSize: next });
}

export function setTerminalFontFamily(value: TerminalFontFamily): void {
  const next = parseTerminalFontFamily(value);
  if (appearance.terminalFontFamily === next) return;
  commitAppearance({ ...appearance, terminalFontFamily: next });
}

export function setTerminalTheme(value: TerminalThemePref): void {
  if (appearance.terminalTheme === value) return;
  commitAppearance({ ...appearance, terminalTheme: value });
}

export function setTerminalContrast(value: TerminalContrast): void {
  const next = parseTerminalContrast(value);
  if (appearance.terminalContrast === next) return;
  commitAppearance({ ...appearance, terminalContrast: next });
}

export function setTerminalScheme(kind: ResolvedTerminalTheme, id: string): void {
  if (!SCHEME_ID_PATTERN.test(id)) return;
  const field = kind === "dark" ? "terminalSchemeDark" : "terminalSchemeLight";
  if (appearance[field] === id) return;
  commitAppearance({ ...appearance, [field]: id });
}

export function setAccent(value: AccentPreset): void {
  const next = parseAccentPreset(value);
  if (appearance.accent === next) return;
  commitAppearance({ ...appearance, accent: next });
}

// setTerminalCustomSchemes stores the imported scheme list after the same validation the server applies; a
// selection that pointed at a removed scheme returns to the NexTerm default of its kind.
export function setTerminalCustomSchemes(list: CustomTerminalScheme[]): void {
  const next = parseCustomSchemes(list);
  const ids = new Set(next.map((item) => item.id));
  const removed = (id: string) => id.startsWith("custom-") && !ids.has(id);
  const updated: AppearancePrefs = {
    ...appearance,
    terminalCustomSchemes: next,
    terminalSchemeDark: removed(appearance.terminalSchemeDark) ? DEFAULT_DARK_SCHEME_ID : appearance.terminalSchemeDark,
    terminalSchemeLight: removed(appearance.terminalSchemeLight) ? DEFAULT_LIGHT_SCHEME_ID : appearance.terminalSchemeLight,
  };
  if (appearanceEquals(appearance, updated)) return;
  commitAppearance(updated);
}

// resetAppearancePrefs clears device-local values and removes account appearance overrides, falling back to builtin/server global defaults.
// Imported color schemes are kept.
export function resetAppearancePrefs(): void {
  cancelFontStepSync();
  try {
    const kept = appearance.terminalCustomSchemes;
    if (kept.length > 0) localStorage.setItem(APPEARANCE_KEY, JSON.stringify({ terminalCustomSchemes: kept }));
    else localStorage.removeItem(APPEARANCE_KEY);
  } catch {
  }
  const keys: SyncedPreferenceKey[] = [...APPEARANCE_RESET_FIELDS.map(appearanceKey), THEME_MODE_PREFERENCE_KEY];
  if (accountStore) {
    void accountStore.deleteOverrides(keys).catch(() => undefined);
  }
  patchAccountOverrideCache({}, keys);
  const next = loadAppearance();
  const changed = !appearanceEquals(appearance, next);
  appearance = next;
  applyAppearance();
  if (changed) notifyAppearance();
}

export function subscribeAppearancePrefs(listener: () => void): () => void {
  appearanceListeners.add(listener);
  return () => {
    appearanceListeners.delete(listener);
  };
}

export function useAppearancePrefs(): AppearancePrefs {
  return useSyncExternalStore(subscribeAppearancePrefs, getAppearancePrefs);
}

export function useResolvedTerminalTheme(): ResolvedTerminalTheme {
  return useSyncExternalStore(subscribeAppearancePrefs, getResolvedTerminalTheme);
}

applyAppearance();
subscribeTheme(() => {
  if (appearance.terminalTheme !== "interface") return;
  applyAppearance();
  notifyAppearance();
});

// Session sidebar open state is a per-device preference: it is never written to the account store.
export const SESSION_SIDEBAR_STORAGE_KEY = "nexterm.sessionSidebar.v1";
const sessionSidebarListeners = new Set<() => void>();
// Holds the value of a write that localStorage rejected, so the toggle still works for the current page.
let sessionSidebarMemory = false;
let sessionSidebarMemoryValid = false;

export function getSessionSidebarOpen(): boolean {
  if (sessionSidebarMemoryValid) return sessionSidebarMemory;
  try {
    return localStorage.getItem(SESSION_SIDEBAR_STORAGE_KEY) === "1";
  } catch {
    return false;
  }
}

export function setSessionSidebarOpen(open: boolean): void {
  try {
    localStorage.setItem(SESSION_SIDEBAR_STORAGE_KEY, open ? "1" : "0");
    sessionSidebarMemoryValid = false;
  } catch {
    sessionSidebarMemory = open;
    sessionSidebarMemoryValid = true;
  }
  for (const listener of sessionSidebarListeners) listener();
}

export function subscribeSessionSidebar(listener: () => void): () => void {
  sessionSidebarListeners.add(listener);
  return () => {
    sessionSidebarListeners.delete(listener);
  };
}

export function useSessionSidebarOpen(): boolean {
  return useSyncExternalStore(subscribeSessionSidebar, getSessionSidebarOpen, () => false);
}

// Whether Ctrl+V pastes in the terminal on Windows (Windows Terminal convention). Per-device: it depends on the
// platform, so it is never written to the account store.
export const CTRL_V_PASTE_STORAGE_KEY = "nexterm.terminal.ctrlVPaste.v1";
const ctrlVPasteListeners = new Set<() => void>();
let ctrlVPasteMemory = true;
let ctrlVPasteMemoryValid = false;

export function getCtrlVPaste(): boolean {
  if (ctrlVPasteMemoryValid) return ctrlVPasteMemory;
  try {
    return localStorage.getItem(CTRL_V_PASTE_STORAGE_KEY) !== "0";
  } catch {
    return true;
  }
}

export function setCtrlVPaste(enabled: boolean): void {
  try {
    localStorage.setItem(CTRL_V_PASTE_STORAGE_KEY, enabled ? "1" : "0");
    ctrlVPasteMemoryValid = false;
  } catch {
    ctrlVPasteMemory = enabled;
    ctrlVPasteMemoryValid = true;
  }
  for (const listener of ctrlVPasteListeners) listener();
}

export function subscribeCtrlVPaste(listener: () => void): () => void {
  ctrlVPasteListeners.add(listener);
  return () => {
    ctrlVPasteListeners.delete(listener);
  };
}

export function useCtrlVPaste(): boolean {
  return useSyncExternalStore(subscribeCtrlVPaste, getCtrlVPaste, () => true);
}
