import { wakeApi } from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import { useUi } from "../../app/store";
import { t, translateMessage } from "../../i18n";
import { joinSentences } from "../../ui/listText";

export const WAKE_DISCLAIMER = t("The packet was sent, but that does not mean the host has woken up. Wait a moment before connecting. If the host does not respond, check the Wake-on-LAN settings in the BIOS or network adapter, and the network.");

// wakeAsset asks the backend to send the magic packet for a stored asset. The destination is read from the stored
// asset by the backend; only the id travels. Success and failure are both shown to the user.
export async function wakeAsset(assetId: string, name: string): Promise<boolean> {
  const { pushToast } = useUi.getState();
  try {
    const result = await wakeApi.wake(assetId);
    const route = result.route === "device" ? t("Sent through a managed device") : t("Sent from this device");
    const sent = t("Sent a wake packet to \"{name}\" ({mac}), {route}, target {target}.", { name, mac: result.mac, route, target: result.target });
    const parts = result.note ? [sent, t("{note}.", { note: translateMessage(result.note) }), WAKE_DISCLAIMER] : [sent, WAKE_DISCLAIMER];
    pushToast("success", joinSentences(parts));
    return true;
  } catch (error) {
    pushToast("error", t("Failed to wake \"{name}\": {value}", { name, value: describeError(error) }));
    return false;
  }
}
