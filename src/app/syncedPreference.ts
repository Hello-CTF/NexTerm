import {
  accountPreferencesPulled,
  accountPreferencesReady,
  accountViewRequestSeq,
  appliedAccountViewSeq,
  getAccountDefaults,
  getAccountOverrides,
  getAccountPreferenceStore,
  patchAccountOverrideCache,
  subscribeAccountOverrides,
  type AccountPreferenceStore,
} from "./preferences";
import type { SyncedPreferenceKey } from "./syncedPreferenceKeys";

export interface SyncedPreferenceOptions<T> {
  /** The account preference key, declared in internal/account/preferences.go. */
  key: SyncedPreferenceKey;
  /** The device-local storage key used without a signed-in account. */
  localKey: string;
  /** Returns the value, or null when the stored value is not usable. */
  parse: (value: unknown) => T | null;
  fallback: () => T;
  /**
   * Opt-in for values that must not vanish while the account view is not loaded (a locked vault, a desktop whose
   * sync session is not restored yet). The last value the account confirmed is kept on the device and shown in that
   * window, and a value saved in that window is reconciled with the account view once it loads:
   * reconcile(account, saved, base) gets the account value, the value saved on this device, and the confirmed value
   * the device showed when it was saved (null for a device value from before the account), and returns the value to
   * store.
   */
  reconcile?: (account: T, saved: T, base: T | null) => T;
}

export interface SyncedPreference<T> {
  get(): T;
  /** Saves to the account when one is signed in, otherwise on this device. Rejects when the account write fails. */
  set(value: T): Promise<void>;
  /** Returns to the default: on the device the stored value is removed; an account stores the server default (or the builtin fallback) explicitly. */
  reset(): Promise<void>;
  /**
   * Applies change to the newest value: with an account it reads the account's current value first, so an edit made
   * on another device since the last refresh is kept. Updates run one after another.
   */
  update(change: (current: T) => T): Promise<void>;
  subscribe(listener: () => void): () => void;
}

/**
 * A structured preference that follows the account when one is signed in and stays on the device otherwise.
 * Resolution order: account override > device value > server default > builtin fallback.
 *
 * A device value saved before the account had one is imported once: after the account preferences load, include what
 * other devices synced (a desktop has pulled once), and the account has no value for the key, the device value is
 * written to the account and the device copy is removed only after that write succeeded. A device value equal to the
 * builtin fallback is not imported, so an untouched device never outvotes a choice made elsewhere. A failed import
 * keeps the device value (still shown) and is retried on the next account load.
 */
export function createSyncedPreference<T>(options: SyncedPreferenceOptions<T>): SyncedPreference<T> {
  const { key, localKey, parse, fallback, reconcile } = options;
  // The account-confirmed copy, kept apart from localKey so it is never imported as a device value.
  const mirrorKey = `${localKey}.account`;
  const listeners = new Set<() => void>();
  let snapshot: T | undefined;
  let snapshotSignature = "";
  let importStore: AccountPreferenceStore | null = null;
  let writeSeq = 0;
  let pendingWrites = 0;
  let confirmedSeq = 0;
  let confirmed: { value: unknown } | null = null;
  let latestFailed = false;
  // The newest write. A sync round may register a fresh store and load a view requested before the write landed; the
  // value is laid over such a view again, until a view requested after the write settled arrives. refreshedBase keeps
  // what a refreshed view held, shown again when the write fails.
  let written: {
    seq: number;
    value: T;
    // Set once the account stored the value: views with a higher request number were read after it.
    settledAt?: number;
    refreshedBase?: { value: unknown } | null;
  } | null = null;

  const readLocal = (): T | null => {
    try {
      const raw = localStorage.getItem(localKey);
      return raw === null ? null : parse(JSON.parse(raw));
    } catch {
      return null;
    }
  };

  const readMirror = (): T | null => {
    if (!reconcile) return null;
    try {
      const raw = localStorage.getItem(mirrorKey);
      return raw === null ? null : parse(JSON.parse(raw));
    } catch {
      return null;
    }
  };

  const writeMirror = (value: unknown | undefined) => {
    if (!reconcile) return;
    try {
      if (value === undefined) localStorage.removeItem(mirrorKey);
      else localStorage.setItem(mirrorKey, JSON.stringify(value));
    } catch {
    }
  };

  const removeLocal = () => {
    try {
      localStorage.removeItem(localKey);
    } catch {
    }
  };

  const compute = (): T => {
    if (accountPreferencesReady()) {
      const overrides = getAccountOverrides();
      if (key in overrides) {
        const value = parse(overrides[key]);
        if (value !== null) return value;
      }
    }
    const local = readLocal();
    if (local !== null) return local;
    if (getAccountPreferenceStore() && !accountPreferencesReady()) {
      const mirrored = readMirror();
      if (mirrored !== null) return mirrored;
    }
    const defaults = getAccountDefaults();
    if (key in defaults) {
      const value = parse(defaults[key]);
      if (value !== null) return value;
    }
    return fallback();
  };

  // The device layer can change without an event (another pane, tests), so every read recomputes and the
  // previous object is returned while the value is unchanged, which keeps useSyncExternalStore stable.
  const get = (): T => {
    const next = compute();
    const signature = JSON.stringify(next);
    if (snapshot === undefined || signature !== snapshotSignature) {
      snapshot = next;
      snapshotSignature = signature;
    }
    return snapshot;
  };

  const notify = () => {
    get();
    for (const listener of listeners) listener();
  };

  const maybeImport = () => {
    const store = getAccountPreferenceStore();
    if (!store || !accountPreferencesReady() || importStore === store) return;
    if (key in getAccountOverrides()) {
      maybeReconcile(store);
      return;
    }
    // Before the first pull the account may lack a value another device saved; the import waits for it.
    if (!accountPreferencesPulled()) return;
    const local = readLocal();
    if (local === null) return;
    // A device copy of the builtin default is not imported (it would outvote a choice made elsewhere) and is dropped,
    // so the account's server default applies again.
    if (JSON.stringify(local) === JSON.stringify(fallback())) {
      removeLocal();
      notify();
      return;
    }
    importStore = store;
    store.putOverrides({ [key]: local }).then(
      () => {
        if (getAccountPreferenceStore() !== store) return;
        if (!(key in getAccountOverrides())) patchAccountOverrideCache({ [key]: local }, []);
        removeLocal();
        writeMirror(local);
        notify();
      },
      () => {
        // The device value stays in place and in use; the next account load tries again.
        if (importStore === store) importStore = null;
      },
    );
  };

  // A value saved while the account view was not loaded meets the account value here; the device copy goes once the
  // reconciled value is stored, and stays (still shown, retried on the next load) when that write fails.
  const maybeReconcile = (store: AccountPreferenceStore) => {
    if (!reconcile) return;
    const saved = readLocal();
    if (saved === null) return;
    const account = parse(getAccountOverrides()[key]);
    if (account === null) return;
    const next = reconcile(account, saved, readMirror());
    if (JSON.stringify(next) === JSON.stringify(account)) {
      removeLocal();
      writeMirror(account);
      notify();
      return;
    }
    importStore = store;
    const settled = () => {
      if (importStore === store) importStore = null;
    };
    set(next).then(settled, settled);
  };

  // The mirror follows the confirmed account value: never a value still being written, never while a device value
  // waits to be reconciled (the mirror is its base then).
  const syncMirror = () => {
    if (!reconcile) return;
    const store = getAccountPreferenceStore();
    if (!store) {
      // Signed out: the copy belonged to that account.
      if (lastStore !== null) writeMirror(undefined);
      lastStore = null;
      return;
    }
    lastStore = store;
    if (!accountPreferencesReady() || pendingWrites > 0 || readLocal() !== null) return;
    const overrides = getAccountOverrides();
    writeMirror(key in overrides && parse(overrides[key]) !== null ? overrides[key] : undefined);
  };
  let lastStore: AccountPreferenceStore | null = getAccountPreferenceStore();

  const set = async (value: T): Promise<void> => {
    const store = getAccountPreferenceStore();
    if (!store || !accountPreferencesReady()) {
      try {
        localStorage.setItem(localKey, JSON.stringify(value));
      } catch {
      }
      notify();
      return;
    }
    // Writes may overlap (A then B before A settles). A failure only rolls the cache back when it is the latest
    // write, and then to the newest value the account confirmed, so an older failure never undoes a newer write.
    const seq = ++writeSeq;
    if (pendingWrites === 0) {
      const overrides = getAccountOverrides();
      confirmed = key in overrides ? { value: overrides[key] } : null;
      confirmedSeq = seq - 1;
    }
    pendingWrites += 1;
    latestFailed = false;
    written = { seq, value };
    patchAccountOverrideCache({ [key]: value }, []);
    notify();
    const showConfirmed = () => {
      if (confirmed) patchAccountOverrideCache({ [key]: confirmed.value }, []);
      else patchAccountOverrideCache({}, [key]);
      notify();
    };
    try {
      await store.putOverrides({ [key]: value });
    } catch (error) {
      pendingWrites -= 1;
      const failed = written?.seq === seq ? written : null;
      if (failed) written = null;
      if (seq === writeSeq && getAccountPreferenceStore() === store) {
        latestFailed = true;
        showConfirmed();
      } else if (failed?.refreshedBase !== undefined && getAccountPreferenceStore()) {
        // A refreshed view of the same account was showing this value: it shows what the account holds again.
        if (failed.refreshedBase) patchAccountOverrideCache({ [key]: failed.refreshedBase.value }, []);
        else patchAccountOverrideCache({}, [key]);
        notify();
      }
      throw error;
    }
    pendingWrites -= 1;
    if (written?.seq === seq) written.settledAt = accountViewRequestSeq();
    if (getAccountPreferenceStore() !== store) return;
    if (seq > confirmedSeq) {
      confirmedSeq = seq;
      confirmed = { value };
    }
    // The latest write failed earlier and showed an older value; this later-confirmed one is now the newest.
    if (latestFailed && seq === confirmedSeq) showConfirmed();
    // The account now holds the value, so a device copy left from before the account is no longer needed.
    removeLocal();
    if (pendingWrites === 0 && !latestFailed) writeMirror(value);
  };

  let updates: Promise<unknown> = Promise.resolve();
  const update = (change: (current: T) => T): Promise<void> => {
    const run = async () => {
      const store = getAccountPreferenceStore();
      if (!store || !accountPreferencesReady()) return set(change(get()));
      let current = get();
      try {
        const view = await store.getView();
        if (view.deviceOnly !== true && getAccountPreferenceStore() === store && key in view.overrides) {
          current = parse(view.overrides[key]) ?? current;
        }
      } catch {
        // The cached value is the best known one; the write itself reports a store that cannot be reached.
      }
      return set(change(current));
    };
    const next = updates.then(run, run);
    updates = next.catch(() => undefined);
    return next;
  };

  // Resetting an account saves the effective default explicitly (so an unimported device copy elsewhere cannot
  // replace it): the server default when one is set and usable, otherwise the builtin fallback. Without an account
  // the device value is removed.
  const reset = async (): Promise<void> => {
    if (getAccountPreferenceStore() && accountPreferencesReady()) {
      const defaults = getAccountDefaults();
      const serverDefault = key in defaults ? parse(defaults[key]) : null;
      await set(serverDefault ?? fallback());
      return;
    }
    removeLocal();
    notify();
  };

  const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
    };
  };

  // A new account view arrived: after a sign-out the write no longer concerns the cache; a refreshed view of the same
  // account that was requested before the write settled gets the value laid over it again.
  const keepWritten = () => {
    if (!written) return;
    if (!getAccountPreferenceStore()) {
      written = null;
      return;
    }
    if (!accountPreferencesReady()) return;
    if (written.settledAt !== undefined && appliedAccountViewSeq() > written.settledAt) {
      written = null;
      return;
    }
    const overrides = getAccountOverrides();
    if (key in overrides && JSON.stringify(overrides[key]) === JSON.stringify(written.value)) return;
    written.refreshedBase = key in overrides ? { value: overrides[key] } : null;
    patchAccountOverrideCache({ [key]: written.value }, []);
  };

  subscribeAccountOverrides(() => {
    keepWritten();
    notify();
    maybeImport();
    syncMirror();
  });
  if (typeof window !== "undefined") {
    window.addEventListener("storage", (event: StorageEvent) => {
      if (event.key !== null && event.key !== localKey) return;
      if (accountPreferencesReady()) return;
      notify();
    });
  }
  maybeImport();

  return {
    get,
    set,
    reset,
    update,
    subscribe,
  };
}
