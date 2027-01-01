import { t } from "../../i18n";
import { Notice } from "./parts";

/**
 * Objects that an older server took for this account although it is encrypted. The server deletes them only when
 * turning encryption off begins (beginDisable in internal/sync/e2ee_disable_store.go), and a cancel does not bring them back, so there is no button for them here.
 */
export function UnexpectedObjects({ count }: { count: number }) {
  if (count <= 0) return null;
  return (
    <div className="mt-3" data-testid="unexpected-objects">
      <Notice tone="warning">
        <p>{t("The server holds {n} unencrypted objects from an older version. The server operator can read them, and your devices ignore them.", { n: count })}</p>
        <p className="mt-1">{t("Update NexTerm everywhere so no more are added. Turning encryption off deletes these objects immediately (even if canceled later); otherwise leave them and rotate any affected passwords or keys.")}</p>
      </Notice>
    </div>
  );
}
