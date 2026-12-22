import { EVENTS, listenEvent } from "../ipc/events";
import { consumeDeepLinks, listenWailsEvent } from "../ipc/wails";
import { isAppLocked, subscribeAppLock } from "./appLockState";
import { openDeepLink } from "./deepLink";

// Links wait on this side only while NexTerm is locked; more than this many are not worth opening afterwards.
const MAX_WAITING_LINKS = 8;

// Tells that window.wails.takeDeepLinks has something (build/android WailsDeepLinks.java); it carries no link.
export const ANDROID_DEEP_LINK_EVENT = "common:deepLink";

interface AndroidLinks {
  takeDeepLinks?: () => Promise<unknown>;
}

let waiting: string[] = [];

// A link opens hosts, so it must not act behind the lock screen, where the user would not see it.
function receiveDeepLink(url: string): void {
  if (!isAppLocked()) {
    void openDeepLink(url);
    return;
  }
  if (waiting.length < MAX_WAITING_LINKS) waiting.push(url);
}

/** Opens the nexterm:// links that started the app and the ones that arrive later. Returns the uninstall function. */
export function installDeepLinks(): () => void {
  let disposed = false;
  const disposers: (() => void)[] = [];
  const keep = (listener: Promise<() => void>) =>
    listener.then((off) => {
      if (disposed) off();
      else disposers.push(off);
    });

  disposers.push(
    subscribeAppLock(() => {
      if (isAppLocked()) return;
      const links = waiting;
      waiting = [];
      for (const url of links) void openDeepLink(url);
    }),
  );

  const android = (window as unknown as { wails?: AndroidLinks }).wails;
  if (android?.takeDeepLinks) {
    const take = async () => {
      const links = await android.takeDeepLinks!();
      if (!Array.isArray(links)) return;
      for (const url of links) if (typeof url === "string") receiveDeepLink(url);
    };
    // Listening comes first, so a link that arrives in between is not left behind.
    void keep(listenWailsEvent<unknown>(ANDROID_DEEP_LINK_EVENT, () => void take())).then(take);
  } else {
    void keep(listenEvent<string>(EVENTS.deepLink, receiveDeepLink));
    void consumeDeepLinks().then((urls) => urls.forEach(receiveDeepLink));
  }
  return () => {
    disposed = true;
    waiting = [];
    for (const off of disposers) off();
  };
}
