import { useQueryClient } from "@tanstack/react-query";
import { vaultApi } from "../../ipc/commands";
import { promptText } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { useUi } from "../../app/store";
import { t } from "../../i18n";

export function useVaultUnlock(): (reason?: string) => Promise<boolean> {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);

  return async (reason?: string) => {
    let passwordless = false;
    try {
      const st = await qc.fetchQuery({ queryKey: ["vault-status"], queryFn: () => vaultApi.status() });
      passwordless = st.passwordless;
    } catch {
      passwordless = false;
    }
    if (passwordless) {
      try {
        await vaultApi.unlock("");
        void qc.invalidateQueries({ queryKey: ["vault-status"] });
        void qc.invalidateQueries({ queryKey: ["credentials"] });
        pushToast("success", t("Unlocked"));
        return true;
      } catch (e) {
        pushToast("error", t("Unlock failed: {value}", { value: describeError(e) }));
        return false;
      }
    }
    const pwd = await promptText(reason ?? t("Enter the protection password to unlock the credential vault"), "", { secret: true });
    if (pwd === null) return false;
    try {
      await vaultApi.unlock(pwd);
      void qc.invalidateQueries({ queryKey: ["vault-status"] });
      void qc.invalidateQueries({ queryKey: ["credentials"] });
      pushToast("success", t("Unlocked"));
      return true;
    } catch (e) {
      pushToast("error", t("Unlock failed: {value}", { value: describeError(e) }));
      return false;
    }
  };
}

export function useRefreshCredentials(): () => void {
  const qc = useQueryClient();
  return () => {
    void qc.invalidateQueries({ queryKey: ["credentials"] });
    void qc.invalidateQueries({ queryKey: ["vault-status"] });
    void qc.invalidateQueries({ queryKey: ["assets"] });
  };
}
