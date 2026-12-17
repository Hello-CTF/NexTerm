import { useEffect } from "react";
import { useAuth } from "../auth/store";
import { useUi } from "../../app/store";
import { WEB } from "../../ipc/env";
import { describeError } from "../../ui/errorText";
import type { ForwardRecoverySettings, ForwardRecoverySkip, ForwardSettingsApi } from "./forwardSettingsApi";
import { createForwardSettingsIpcApi } from "./forwardSettingsIpc";
import { t, translateMessage } from "../../i18n";
import { joinClauses } from "../../ui/listText";

export type ForwardStartupRecoveryApi = Pick<ForwardSettingsApi, "getRecoverySettings" | "recoverNow">;

export interface ForwardStartupRecoveryRun {
  done: Promise<void>;
  cancel: () => void;
}

// The backend owns device selection, the four-connection cap, production
// skipping, owner checks, and host-key policy. This consumer only honors the
// persisted opt-in and keeps late completions from crossing a lifecycle
// boundary; it never opens or reconnects workspace tabs itself. A preference
// read failure fails closed without a dial; an explicitly enabled recovery
// failure remains visible to the current account.
export function startForwardStartupRecovery(
  api: ForwardStartupRecoveryApi,
  onError: (error: unknown) => void,
  onSkipped?: (skips: ForwardRecoverySkip[]) => void,
): ForwardStartupRecoveryRun {
  let cancelled = false;
  const done = (async () => {
    let settings: ForwardRecoverySettings;
    try {
      settings = await api.getRecoverySettings();
    } catch {
      return;
    }
    if (cancelled || settings?.enabled !== true) return;
    try {
      const skips = await api.recoverNow();
      if (!cancelled && Array.isArray(skips) && skips.length > 0) onSkipped?.(skips);
    } catch (error) {
      if (!cancelled) onError(error);
    }
  })();
  return {
    done,
    cancel: () => {
      cancelled = true;
    },
  };
}

const defaultApi = createForwardSettingsIpcApi();

export function ForwardStartupRecovery({ api = defaultApi }: { api?: ForwardStartupRecoveryApi }) {
  const accountEpoch = useUi((state) => state.accountEpoch);
  const pushToast = useUi((state) => state.pushToast);
  const authGate = useAuth((state) => state.gate);
  const ready = !WEB || authGate === "ready";

  useEffect(() => {
    if (!ready) return;
    const run = startForwardStartupRecovery(api, (error) => {
      pushToast("error", t("Failed to restore on startup: {value}", { value: describeError(error) }));
    }, (skips) => {
      pushToast(
        "info",
        t("Skipped {count}: {items}", {
          count: skips.length,
          items: joinClauses(skips.map((skip) => `${skip.assetId} — ${translateMessage(skip.reason)}`)),
        }),
      );
    });
    return run.cancel;
  }, [accountEpoch, api, pushToast, ready]);

  return null;
}
