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
        <p>{t("The server holds objects of this account that are not end-to-end encrypted: {n}. That happens when the server ran an older version of NexTerm for a while and an older app synced with it.", { n: count })}</p>
        <p className="mt-1">{t("Whoever runs the server can read them. Your devices do not use them, so a change made at that time may be missing here: make it again.")}</p>
        <p className="mt-1">{t("Update NexTerm on the server and on all your devices, so that no more are added. Only turning encryption off deletes these objects: as soon as it begins, after you agreed, and also if you cancel it later. Once encryption is off, the server can read all your synced data. If you do not want that, you can leave them there, but change the passwords and keys that you saved at that time.")}</p>
      </Notice>
    </div>
  );
}
