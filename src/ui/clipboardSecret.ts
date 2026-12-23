import { currentDeviceSignals, isAndroidDevice, isMobileDevice } from "../app/device";
import { copyText, readText } from "./clipboard";

const CLEAR_AFTER_MS = 60_000;

/**
 * Whether the clipboard can be cleared later. iOS asks the user for permission when an app reads what another app
 * copied, and finding out whether the secret is still there needs reading.
 */
export function clearsSecretCopies(): boolean {
  const signals = currentDeviceSignals();
  return !isMobileDevice(signals) || isAndroidDevice(signals);
}

/**
 * Copies a secret and clears the clipboard a minute later if it still holds it. Until then this timer keeps the text.
 * Android lets only the app in front read the clipboard, so a hidden app does it when it returns. A clipboard history
 * and a clipboard shared with other devices are out of reach.
 */
export async function copySecretText(text: string): Promise<void> {
  await copyText(text);
  if (!clearsSecretCopies()) return;
  const clear = async () => {
    if (document.hidden) return;
    document.removeEventListener("visibilitychange", onVisible);
    try {
      if ((await readText()) === text) await copyText("");
    } catch {
      // Nothing more can be done; the text next to the copy button tells the user about it.
    }
  };
  const onVisible = () => void clear();
  setTimeout(() => {
    document.addEventListener("visibilitychange", onVisible);
    void clear();
  }, CLEAR_AFTER_MS);
}
