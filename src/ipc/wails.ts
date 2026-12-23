import { currentDeviceSignals, isAndroidDevice, isMobileDevice } from "../app/device";
import { installAndroidStreams } from "./androidStreams";
import { clientId, DESKTOP } from "./env";
import { pageEpoch, takeReloadReason } from "./pageEpoch";
import { t } from "../i18n";
import { decodeBase64 } from "../ui/base64";
import { appError } from "../ui/errorText";

const CHANNEL_TOPIC_PREFIX = "channel://";
const DESKTOP_BINARY_TYPE = "nexterm.desktop-binary";

function decodeChannelData(raw: unknown): unknown {
  if (typeof raw !== "object" || raw === null) return raw;
  const payload = raw as { type?: unknown; data?: unknown };
  if (payload.type !== DESKTOP_BINARY_TYPE || typeof payload.data !== "string") return raw;
  return decodeBase64(payload.data);
}

type WailsRuntime = typeof import("@wailsio/runtime");
type WailsService = typeof import("./bindings/github.com/Hello-CTF/NexTerm/cmd/nexterm-desktop/service");
type Unlisten = () => void;

interface WailsResponse {
  ok?: boolean;
  data?: unknown;
  error?: unknown;
}

let runtimePromise: Promise<WailsRuntime> | null = null;
let bindingsPromise: Promise<WailsService> | null = null;

function runtime(): Promise<WailsRuntime> {
  runtimePromise ??= import("@wailsio/runtime");
  return runtimePromise;
}

function bindings(): Promise<WailsService> {
  bindingsPromise ??= import("./bindings/github.com/Hello-CTF/NexTerm/cmd/nexterm-desktop/service");
  return bindingsPromise;
}

const PAGE_START_TIMEOUT_MS = 5000;

let pageStart: Promise<void> | null = null;

// startPage tells the backend once that this page took over the window, which ends what the page before a reload left
// open. Channels and remote desktop streams wait for it, but a failure or a missing answer must not keep the app from
// working.
export function startPage(): Promise<void> {
  pageStart ??= (async () => {
    const { StartPage } = await bindings();
    const answer = Promise.resolve(StartPage(pageEpoch(), takeReloadReason()));
    let timer: ReturnType<typeof setTimeout> | undefined;
    const timeout = new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error("no answer")), PAGE_START_TIMEOUT_MS);
    });
    await Promise.race([answer, timeout]).finally(() => clearTimeout(timer));
  })().catch((error) => console.warn("page start failed", error));
  return pageStart;
}

function request(cmd: string, args?: Record<string, unknown>) {
  if (!args) return { cmd, args: null };
  const { channel, clientId: stableClientId, ...body } = args;
  return {
    cmd,
    args: body,
    ...(channel === undefined ? {} : { channel }),
    ...(typeof stableClientId === "string" ? { clientId: stableClientId } : {}),
  };
}

export async function callDesktop<T>(cmd: string, args?: Record<string, unknown>, signal?: AbortSignal): Promise<T> {
  // The gate exists so a channel is subscribed before the backend can push on it; only the channel this call
  // hands over needs it, so unrelated calls no longer wait on other channels' subscription.
  const target = args?.channel;
  if (target instanceof WailsChannel) await target.ready;
  const { Call } = await bindings();
  const pending = Call(request(cmd, args)) as Promise<unknown> & { cancel?: () => unknown };
  // Ends the backend's request context as well.
  const cancel = () => void pending.cancel?.();
  if (signal?.aborted) cancel();
  signal?.addEventListener("abort", cancel, { once: true });
  let response: WailsResponse | null;
  try {
    response = (await pending) as WailsResponse | null;
  } finally {
    signal?.removeEventListener("abort", cancel);
  }
  if (!response || response.ok !== true) {
    throw response?.error ?? appError("internal", t("The app returned an invalid response"));
  }
  return response.data as T;
}

export async function listenWailsEvent<T>(
  event: string,
  handler: (payload: T) => void,
): Promise<Unlisten> {
  const { Events } = await runtime();
  return Events.On(event, (message) => handler(message.data as T));
}

export async function consumeDeepLinks(): Promise<string[]> {
  const { ConsumeDeepLinks } = await bindings();
  const links = await ConsumeDeepLinks();
  return links ?? [];
}

interface AndroidHost {
  openExternal?: (url: string) => Promise<boolean>;
}

// The methods the Android shell adds to window.wails (build/android res/raw/wails_bridge.js).
function androidHost(): Required<AndroidHost> | null {
  const host = (window as unknown as { wails?: AndroidHost }).wails;
  return typeof host?.openExternal === "function" ? (host as Required<AndroidHost>) : null;
}

// The iPhone and iPad app; its WebView may report a Mac.
function iosHost(): boolean {
  const signals = currentDeviceSignals();
  return isMobileDevice(signals) && !isAndroidDevice(signals) && DESKTOP;
}

export async function openExternalURL(url: string): Promise<void> {
  const android = androidHost();
  if (android) {
    // The Wails browser call starts xdg-open there, which does not exist.
    if (!(await android.openExternal(url))) throw appError("internal", t("No app on this device can open this link"));
    return;
  }
  if (iosHost()) {
    // The Wails browser call starts a program there, which iOS does not allow.
    await callDesktop("open_external_url", { url });
    return;
  }
  const { Browser } = await runtime();
  await Browser.OpenURL(url);
}

// openWailsStreams returns the constructor of Wails streams, with a transport that works on this platform.
export async function openWailsStreams(): Promise<WailsRuntime["Stream"]> {
  await startPage();
  const { Stream } = await runtime();
  if (androidHost()) {
    const { StreamRequest } = await bindings();
    installAndroidStreams(StreamRequest);
  }
  return Stream;
}

export class WailsChannel {
  readonly id: string;
  onmessage: (message: unknown) => void = () => {};
  readonly ready: Promise<void>;
  private disposed = false;
  private off: Unlisten | null = null;

  constructor(id: string) {
    this.id = id;
    this.ready = this.listen();
  }

  toJSON(): string {
    return this.id;
  }

  dispose(): void {
    if (this.disposed) return;
    this.disposed = true;
    this.off?.();
    this.off = null;
  }

  private async listen(): Promise<void> {
    await startPage();
    const { Events } = await runtime();
    if (this.disposed) return;
    this.off = Events.On(`${CHANNEL_TOPIC_PREFIX}${this.id}`, (message) => {
      if (!this.disposed) this.onmessage(decodeChannelData(message.data));
    });
  }
}

let channelSequence = 0;

export function newWailsChannel(): WailsChannel {
  channelSequence += 1;
  const random = Math.random().toString(36).slice(2, 10);
  const id = `page-${pageEpoch()}-${clientId()}-c${channelSequence}-${random}`;
  const channel = new WailsChannel(id);
  void channel.ready.catch(() => disposeWailsChannel(channel));
  return channel;
}

export function disposeWailsChannel(channel: WailsChannel): void {
  channel.dispose();
}

export async function askWails(
  message: string,
  options: { title?: string; kind?: "info" | "warning" | "error" } = {},
): Promise<boolean> {
  const { Dialogs } = await runtime();
  const dialog =
    options.kind === "warning"
      ? Dialogs.Warning
      : options.kind === "error"
        ? Dialogs.Error
        : options.kind === "info"
          ? Dialogs.Info
          : Dialogs.Question;
  // The native dialog answers with the label of the button pressed.
  const ok = t("OK");
  const selected = await dialog({
    Title: options.title,
    Message: message,
    Buttons: [
      { Label: t("Cancel"), IsCancel: true },
      { Label: ok, IsDefault: true },
    ],
  });
  return selected === ok;
}

export async function messageWails(message: string): Promise<void> {
  const { Dialogs } = await runtime();
  await Dialogs.Info({ Message: message, Buttons: [{ Label: t("OK"), IsDefault: true }] });
}

export async function openWailsFile(
  filters: { name: string; extensions: string[] }[] = [],
): Promise<string | null> {
  const { Dialogs } = await runtime();
  const nativeFilters = filters.map((filter) => ({
    DisplayName: filter.name,
    Pattern: filter.extensions
      .map((extension) => (extension === "*" ? "*" : `*.${extension}`))
      .join(";"),
  }));
  const selected = await Dialogs.OpenFile({
    AllowsMultipleSelection: false,
    CanChooseFiles: true,
    CanChooseDirectories: false,
    ...(nativeFilters.length > 0 ? { Filters: nativeFilters } : {}),
  });
  return selected || null;
}

export async function openWailsFiles(): Promise<string[]> {
  const { Dialogs } = await runtime();
  const selected = await Dialogs.OpenFile({
    AllowsMultipleSelection: true,
    CanChooseFiles: true,
    CanChooseDirectories: false,
  });
  return Array.isArray(selected) ? selected.filter((path) => typeof path === "string" && path !== "") : [];
}

export async function openWailsFolder(): Promise<string | null> {
  const { Dialogs } = await runtime();
  const selected = await Dialogs.OpenFile({
    AllowsMultipleSelection: false,
    CanChooseFiles: false,
    CanChooseDirectories: true,
  });
  return typeof selected === "string" && selected ? selected : null;
}

export async function saveWailsFile(defaultName: string): Promise<string | null> {
  const { Dialogs } = await runtime();
  const selected = await Dialogs.SaveFile({ Filename: defaultName });
  return selected || null;
}

export async function minimiseWindow(): Promise<void> {
  const { Window } = await runtime();
  await Window.Minimise();
}

export async function toggleMaximiseWindow(): Promise<void> {
  const { Window } = await runtime();
  await Window.ToggleMaximise();
}

export async function isWindowFullscreen(): Promise<boolean> {
  const { Window } = await runtime();
  return Window.IsFullscreen();
}

export async function closeWindow(): Promise<void> {
  const { Window } = await runtime();
  await Window.Close();
}
