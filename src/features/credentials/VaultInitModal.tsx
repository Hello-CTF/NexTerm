import { useId, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { vaultApi } from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import { useUi } from "../../app/store";
import { Modal } from "../../ui/Modal";
import { t } from "../../i18n";

export function VaultInitModal({
  onClose,
  onInitialized,
}: {
  onClose: () => void;
  onInitialized: () => void;
}) {
  const pushToast = useUi((s) => s.pushToast);
  const [password, setPassword] = useState("");
  const [submitting, setSubmitting] = useState(false);

  const inputRef = useRef<HTMLInputElement>(null);
  const titleId = useId();
  const passwordId = useId();
  const qc = useQueryClient();

  const submit = async () => {
    setSubmitting(true);
    try {
      await vaultApi.initMaster(password);
      void qc.invalidateQueries({ queryKey: ["vault-status"] });
      void qc.invalidateQueries({ queryKey: ["credentials"] });
      pushToast("success", password === "" ? t("Initialization complete, no password set") : t("Password protection turned on"));
      onInitialized();
    } catch (e) {
      pushToast("error", describeError(e));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Modal className="flex nx-modal-sm flex-col" aria-labelledby={titleId} onClose={onClose} initialFocus={() => inputRef.current}>
      <div className="nx-modal-header shrink-0">
        <span id={titleId} className="text-[13px] font-semibold text-neutral-100">{t("Initialize credential protection")}</span>
      </div>
      <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
        <div className="nx-form-row">
          <label className="nx-label" htmlFor={passwordId}>{t("Protection password")}</label>
          <input
            id={passwordId}
            ref={inputRef}
            type="password"
            className="nx-input"
            placeholder={t("Set a protection password (leave empty to skip)")}
            value={password}
            autoComplete="off"
            onChange={(e) => setPassword(e.target.value)}
          />
          <div className="nx-hint mt-1.5">{t("Used on this machine only and cannot be recovered if forgotten. You can leave it empty and still save credentials, but anyone with the data directory can decrypt them.")}</div>
        </div>
      </div>
      <div className="nx-modal-footer shrink-0">
        <button className="nx-btn nx-btn-ghost" onClick={onClose} disabled={submitting}>
          {t("Cancel")}
        </button>
        <button
          className="nx-btn nx-btn-primary"
          disabled={(password.length > 0 && password.length < 8) || submitting}
          onClick={() => void submit()}
        >
          {submitting ? t("Enabling…") : t("Enable protection")}
        </button>
      </div>
    </Modal>
  );
}
