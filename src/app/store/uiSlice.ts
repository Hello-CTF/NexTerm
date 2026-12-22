import {
  getResolvedTheme,
  getThemeMode,
  setThemeMode as persistThemeMode,
} from "../theme";
import { saveThemeModePreference } from "../preferences";
import { t as tr, translateMessage } from "../../i18n";
import {
  clampWidth,
  initialLayout,
  initialTerminalPrefs,
  LEFT_MAX,
  LEFT_MIN,
  RIGHT_MAX,
  RIGHT_MIN,
  saveTerminalPrefs,
} from "./persistence";
import { detailForText } from "../../ui/errorText";
import { withNote } from "../../ui/listText";
import type { ToastItem, UiGet, UiSet, UiState } from "./types";

let toastSeq = 1;

const TOAST_LIMIT = 4;
interface ToastTimer {
  handle: number | undefined;
  remaining: number;
  startedAt: number;
  onExpire: () => void;
}
const toastTimers = new Map<number, ToastTimer>();

function clearToastTimer(id: number): void {
  const timer = toastTimers.get(id);
  if (timer?.handle !== undefined) window.clearTimeout(timer.handle);
  toastTimers.delete(id);
}

// Keeps at most TOAST_LIMIT toasts by dropping the oldest timed ones other than the one just pushed. Persistent toasts
// leave only when dismissed; there is at most one per group, so they can exceed the limit only by the number of groups.
function limitToasts(toasts: ToastItem[], pushedId: number): ToastItem[] {
  let excess = toasts.length - TOAST_LIMIT;
  if (excess <= 0) return toasts;
  return toasts.filter((toast) => {
    if (excess <= 0 || toast.persistent || toast.id === pushedId) return true;
    excess--;
    return false;
  });
}

function startToastTimer(id: number, ms: number, onExpire: () => void): void {
  const handle = window.setTimeout(onExpire, ms);
  toastTimers.set(id, { handle, remaining: ms, startedAt: Date.now(), onExpire });
}

export function createUiSlice(set: UiSet, get: UiGet) {
  return {
    leftOpen: true,
    leftMode: "assets",
    rightOpen: initialLayout.rightOpen,
    workspaceDocks: {},
    themeMode: getThemeMode(),
    resolvedTheme: getResolvedTheme(),
    setThemeMode: (m) => {
      persistThemeMode(m);
      saveThemeModePreference(m);
      set({ themeMode: m, resolvedTheme: getResolvedTheme() });
    },
    leftWidth: initialLayout.leftWidth,
    rightWidth: initialLayout.rightWidth,
    connectFocusRevision: 0,
    bumpConnectFocusRevision: () =>
      set((state) => ({ connectFocusRevision: state.connectFocusRevision + 1 })),
    toasts: [],
    textPrompt: null,
    openTextPrompt: (s) => set({ textPrompt: s }),
    closeTextPrompt: (v) => {
      const cur = get().textPrompt;
      cur?.resolve(v);
      set({ textPrompt: null });
    },
    cancelAccountDialogs: () => {
      // Settle, don't just clear: an account switch must resolve pending ask/choice/prompt
      // promises with a cancel result so their callers never mutate across the boundary.
      get().closeTextPrompt(null);
      get().closeAppDialog(false);
      get().closeAppChoice(null);
    },
    appDialog: null,
    openAppDialog: (d) => set({ appDialog: d }),
    closeAppDialog: (v) => {
      const cur = get().appDialog;
      cur?.resolve(v);
      set({ appDialog: null });
    },
    appChoice: null,
    openAppChoice: (c) => set({ appChoice: c }),
    closeAppChoice: (v) => {
      const cur = get().appChoice;
      cur?.resolve(v, false);
      set({ appChoice: null });
    },

    lastDocked: "right",
    setLeftOpen: (v) => set(v ? { leftOpen: true, lastDocked: "left" } : { leftOpen: false }),
    setLeftMode: (m) => set({ leftMode: m }),
    leftOverride: null,
    setLeftOverride: (m) => set({ leftOverride: m }),
    setRightOpen: (v) => set(v ? { rightOpen: true, lastDocked: "right" } : { rightOpen: false }),
    setLeftWidth: (w) => {
      const next = clampWidth(w, LEFT_MIN, LEFT_MAX);
      set({ leftWidth: next });
    },
    setRightWidth: (w) => {
      const next = clampWidth(w, RIGHT_MIN, RIGHT_MAX);
      set({ rightWidth: next });
    },

    terminalOsc52: initialTerminalPrefs.osc52,
    setTerminalOsc52: (v) => {
      set({ terminalOsc52: v });
      saveTerminalPrefs({ osc52: v });
    },
    pushToast: (kind, rawText, action, options) => {
      // Toasts often carry a backend message as is; it shows in the interface language when a catalog has it.
      const text = translateMessage(rawText);
      const group = options?.persistent ? (options.group ?? text) : undefined;
      // Read before the duplicate is dismissed, so a repeated persistent notice keeps its count.
      const previous = group === undefined ? undefined : get().toasts.find((t) => t.persistent && t.group === group);
      const existing = get().toasts.find((t) => t.kind === kind && t.text === text);
      if (existing) get().dismissToast(existing.id);
      const id = toastSeq++;
      const detail = kind === "error" ? detailForText(text) ?? undefined : undefined;
      if (group !== undefined) {
        const repeat = (previous?.repeat ?? (previous ? 1 : 0)) + 1;
        const shown = repeat > 1 ? withNote(text, tr("{count} similar notifications", { count: repeat })) : text;
        set((st) => ({
          toasts: limitToasts(
            [...st.toasts.filter((toast) => toast.id !== previous?.id), { id, kind, text: shown, action, detail, persistent: true, group, repeat }],
            id,
          ),
        }));
        return;
      }
      // An error or a toast with a button needs time to read or act on; a warning sits in between.
      const duration = kind === "error" || action ? 8000 : kind === "warning" ? 6000 : 3500;
      set((st) => ({ toasts: limitToasts([...st.toasts, { id, kind, text, action, detail, duration, remaining: duration }], id) }));
      for (const key of [...toastTimers.keys()]) {
        if (!get().toasts.some((t) => t.id === key)) clearToastTimer(key);
      }
      startToastTimer(id, duration, () => get().dismissToast(id));
    },
    dismissToast: (id) => {
      clearToastTimer(id);
      set((st) => ({ toasts: st.toasts.filter((t) => t.id !== id) }));
    },
    holdToast: (id) => {
      const timer = toastTimers.get(id);
      if (!timer || timer.handle === undefined) return;
      window.clearTimeout(timer.handle);
      timer.handle = undefined;
      timer.remaining = Math.max(1500, timer.remaining - (Date.now() - timer.startedAt));
      const remaining = timer.remaining;
      set((st) => ({ toasts: st.toasts.map((t) => (t.id === id ? { ...t, held: true, remaining } : t)) }));
    },
    releaseToast: (id) => {
      const timer = toastTimers.get(id);
      if (!timer || timer.handle !== undefined) return;
      startToastTimer(id, timer.remaining, timer.onExpire);
      set((st) => ({ toasts: st.toasts.map((t) => (t.id === id ? { ...t, held: false } : t)) }));
    },
  } satisfies Partial<UiState>;
}
