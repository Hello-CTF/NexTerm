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

/** Recognizes a text without keeping it: 53 bits of a hash say nothing useful about a key. */
function mark(text: string): string {
  let a = 0xdeadbeef;
  let b = 0x41c6ce57;
  for (let i = 0; i < text.length; i += 1) {
    const unit = text.charCodeAt(i);
    a = Math.imul(a ^ unit, 2654435761);
    b = Math.imul(b ^ unit, 1597334677);
  }
  a = Math.imul(a ^ (a >>> 16), 2246822507) ^ Math.imul(b ^ (b >>> 13), 3266489909);
  b = Math.imul(b ^ (b >>> 16), 2246822507) ^ Math.imul(a ^ (a >>> 13), 3266489909);
  return `${text.length}:${4294967296 * (2097151 & b) + (a >>> 0)}`;
}

/**
 * Copies a secret and clears the clipboard a minute later if it still holds it. The timer keeps a hash, not the text.
 * Android lets only the app in front read the clipboard, so a hidden app does it when it returns. A clipboard history
 * and a clipboard shared with other devices are out of reach.
 */
export async function copySecretText(text: string): Promise<void> {
  await copyText(text);
  if (!clearsSecretCopies()) return;
  const copied = mark(text);
  const clear = async () => {
    if (document.hidden) return;
    document.removeEventListener("visibilitychange", onVisible);
    try {
      if (mark(await readText()) === copied) await copyText("");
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
