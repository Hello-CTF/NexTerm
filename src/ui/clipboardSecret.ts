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

let stopPending: (() => void) | undefined;

/**
 * Copies a secret and clears the clipboard a minute later if it still holds it. The timer keeps a hash, not the text.
 * Android and some desktops let only the app in front read the clipboard, so a failed attempt is repeated when the app
 * returns to the front. A clipboard history and a clipboard shared with other devices are out of reach.
 */
export async function copySecretText(text: string): Promise<void> {
  await copyText(text);
  stopPending?.(); // A new copy has its own minute.
  if (!clearsSecretCopies()) return;
  const copied = mark(text);
  const stop = () => {
    clearTimeout(timer);
    window.removeEventListener("focus", attempt);
    document.removeEventListener("visibilitychange", attempt);
    if (stopPending === stop) stopPending = undefined;
  };
  const clear = async () => {
    if (document.hidden) return;
    let now: string;
    try {
      now = await readText();
    } catch {
      return; // Tried again when the app comes to the front.
    }
    if (stopPending !== stop) return;
    if (mark(now) === copied) {
      try {
        await copyText("");
      } catch {
        return;
      }
    }
    stop();
  };
  const attempt = () => void clear();
  const timer = setTimeout(() => {
    window.addEventListener("focus", attempt);
    document.addEventListener("visibilitychange", attempt);
    attempt();
  }, CLEAR_AFTER_MS);
  stopPending = stop;
}
