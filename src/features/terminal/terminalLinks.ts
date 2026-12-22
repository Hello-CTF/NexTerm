import type { ILinkHandler } from "@xterm/xterm";
import type { DetectedTarget } from "./terminalLinkProvider";
import { t } from "../../i18n";

// One link policy for URLs detected in the text (terminalLinkProvider) and OSC 8
// hyperlinks (xterm's linkHandler). Links open with Ctrl+click (Cmd+click on
// macOS) unless the user chose plain click; the target, not the link text, is
// what gets shown and opened. While a program tracks the mouse (tmux, htop,
// vim with mouse=a) a click is the program's input, so a link additionally
// needs Shift, which xterm already treats as "bypass mouse tracking".

export type TerminalLinkActivation = "modifier" | "click";

// C0/C1 controls, zero-width and bidirectional formatting characters: never
// displayed, and a link containing them is not opened.
const UNSAFE_CHARS = /[\u0000-\u001f\u007f-\u009f\u200b-\u200f\u202a-\u202e\u2060-\u2064\u2066-\u2069\ufeff]/g;
const DANGEROUS_SCHEMES = new Set(["javascript:", "data:", "vbscript:"]);
// OS protocol handlers that have been used to run code, change system state or
// leak credentials from a single click: refused rather than confirmed.
const DENIED_HANDLER_SCHEMES = new Set([
  "ms-msdt:",
  "search-ms:",
  "search:",
  "ms-search:",
  "ms-settings:",
  "ms-officecmd:",
  "ms-word:",
  "ms-excel:",
  "ms-powerpoint:",
  "ms-access:",
  "ms-appinstaller:",
  "ms-cxh:",
  "ms-cxh-full:",
  "ms-help:",
  "ms-its:",
  "mk:",
  "its:",
  "hcp:",
  "shell:",
  "smb:",
  "jar:",
]);
// mailto fields kept when opening; attach= and other client-specific fields
// are dropped.
const MAILTO_FIELDS = new Set(["subject", "body", "cc"]);
const DISPLAY_LIMIT = 1000;

export type TerminalLinkPlan =
  | { kind: "external"; url: string }
  | { kind: "file"; host: string; path: string }
  | { kind: "confirm"; url: string; scheme: string }
  | { kind: "blocked"; reason: string };

export function isMacPlatform(): boolean {
  if (typeof navigator === "undefined") return false;
  return /Mac|iPhone|iPad/i.test(navigator.platform ?? "") || /Macintosh/.test(navigator.userAgent);
}

export function linkModifierLabel(mac = isMacPlatform()): string {
  return mac ? "⌘" : "Ctrl";
}

export interface LinkModifierState {
  ctrlKey: boolean;
  metaKey: boolean;
  shiftKey?: boolean;
}

export function linkModifierHeld(event: LinkModifierState, mac = isMacPlatform()): boolean {
  return mac ? event.metaKey : event.ctrlKey;
}

export function shouldOpenLink(
  event: LinkModifierState,
  activation: TerminalLinkActivation,
  mac = isMacPlatform(),
  mouseTracking = false,
): boolean {
  if (mouseTracking && !event.shiftKey) return false;
  return activation === "click" || linkModifierHeld(event, mac);
}

export function linkOpenHint(activation: TerminalLinkActivation, mac = isMacPlatform(), mouseTracking = false): string {
  const keys = [...(activation === "modifier" ? [linkModifierLabel(mac)] : []), ...(mouseTracking ? ["Shift"] : [])];
  return keys.length ? t("{join}+click to open", { join: keys.join("+") }) : t("Click to open");
}

// linkClickGesture names the click that opens a link, without the words "to open".
function linkClickGesture(activation: TerminalLinkActivation, mac: boolean, mouseTracking: boolean): string {
  const keys = [...(activation === "modifier" ? [linkModifierLabel(mac)] : []), ...(mouseTracking ? ["Shift"] : [])];
  return [...keys, t("Click")].join("+");
}

function mailtoForOpening(url: URL): string {
  // RFC 6068 percent-encoding: "+" would not read as a space in a mail client.
  const query = [...url.searchParams]
    .filter(([key]) => MAILTO_FIELDS.has(key.toLowerCase()))
    .map(([key, value]) => `${encodeURIComponent(key)}=${encodeURIComponent(value)}`)
    .join("&");
  return `mailto:${url.pathname}${query ? `?${query}` : ""}`;
}

function safeDecode(value: string): string | null {
  try {
    return decodeURIComponent(value);
  } catch {
    return null;
  }
}

// cleanTerminalLink is the target without control or invisible characters,
// for copying.
export function cleanTerminalLink(uri: string): string {
  return uri.replace(UNSAFE_CHARS, "");
}

// displayTerminalLink renders a link target for people: control and
// invisible characters removed, IDN hosts in punycode (URL.href) so look-alike
// hosts stay distinguishable, file paths decoded, and long targets shortened.
export function displayTerminalLink(uri: string): string {
  const clean = uri.replace(UNSAFE_CHARS, "");
  let shown = clean;
  try {
    const url = new URL(clean);
    if (url.protocol === "file:") {
      const path = safeDecode(url.pathname)?.replace(UNSAFE_CHARS, "") ?? url.pathname;
      shown = `file://${url.host}${path}`;
    } else {
      shown = url.href;
    }
  } catch {
    shown = clean;
  }
  return shown.length > DISPLAY_LIMIT ? `${shown.slice(0, DISPLAY_LIMIT)}…` : shown;
}

export function planTerminalLink(uri: string): TerminalLinkPlan {
  if (new RegExp(UNSAFE_CHARS.source).test(uri)) return { kind: "blocked", reason: t("The link contains control characters") };
  let url: URL;
  try {
    url = new URL(uri);
  } catch {
    return { kind: "blocked", reason: t("Not a valid link") };
  }
  const scheme = url.protocol.toLowerCase();
  if (DANGEROUS_SCHEMES.has(scheme) || DENIED_HANDLER_SCHEMES.has(scheme)) {
    return { kind: "blocked", reason: t("Opening {scheme} links is not allowed", { scheme }) };
  }
  if (scheme === "http:" || scheme === "https:") {
    return url.hostname ? { kind: "external", url: url.href } : { kind: "blocked", reason: t("The link has no host name") };
  }
  if (scheme === "mailto:") return { kind: "external", url: mailtoForOpening(url) };
  if (scheme === "file:") {
    const decoded = safeDecode(url.pathname);
    if (decoded === null || new RegExp(UNSAFE_CHARS.source).test(decoded)) {
      return { kind: "blocked", reason: t("Invalid file path") };
    }
    // file:///C:/dir is a Windows drive path.
    const path = /^\/[A-Za-z]:(\/|$)/.test(decoded) ? decoded.slice(1) : decoded;
    return { kind: "file", host: url.hostname, path: path || "/" };
  }
  return { kind: "confirm", url: url.href, scheme: scheme.slice(0, -1) };
}

// fileLinkHostMatches compares a file:// link's host with the host the
// session's shell reported (OSC 7). An empty host or localhost names the
// machine the emitting program runs on, which is the session's host.
// Returns null when the session host is unknown.
export function fileLinkHostMatches(linkHost: string, sessionHost: string | null): boolean | null {
  const link = linkHost.toLowerCase();
  if (link === "" || link === "localhost") return true;
  if (!sessionHost) return null;
  const session = sessionHost.toLowerCase();
  if (link === session) return true;
  // `hostname` may report a short name on one side and an FQDN on the other.
  const isName = (host: string) => /^[a-z0-9-]+(\.[a-z0-9-]+)*$/.test(host) && !/^\d+(\.\d+)*$/.test(host);
  if (isName(link) && isName(session) && (!link.includes(".") || !session.includes("."))) {
    return link.split(".")[0] === session.split(".")[0];
  }
  return false;
}

export interface TerminalLinkEntry {
  name: string;
  path: string;
  kind: string;
  // targetKind is what a symlink resolves to; a link to a directory opens as one.
  targetKind?: string;
}

export interface TerminalLinkDeps {
  sessionId: string;
  // Terminals inside a container see the container's filesystem, which the
  // session's file service cannot open.
  containerId?: string;
  // The session host's name, or null when unknown.
  sessionHost: () => string | null | Promise<string | null>;
  openExternal: (url: string) => void | Promise<void>;
  confirm: (message: string, title: string) => Promise<boolean>;
  notify: (kind: "info" | "error", text: string) => void;
  listDirectory: (sessionId: string, dir: string) => Promise<TerminalLinkEntry[]>;
  canOpenFile: (name: string) => boolean;
  openFile: (sessionId: string, path: string) => void;
  openDirectory: (sessionId: string, path: string) => void;
  describeError: (error: unknown) => string;
  // Where http/https links open. Without these (or without openInApp) links always go to the system browser.
  linkOpenMode?: () => "system" | "app" | "ask";
  openInApp?: (url: string) => void;
  // Resolves the user's choice for "ask", or null when cancelled.
  chooseLinkTarget?: () => Promise<"system" | "app" | null>;
}

function parentDirectory(path: string): string | null {
  if (path === "/" || /^[A-Za-z]:\/?$/.test(path)) return null;
  const trimmed = path.replace(/\/+$/, "");
  const index = trimmed.lastIndexOf("/");
  if (index < 0) return null;
  if (index === 0) return "/";
  const parent = trimmed.slice(0, index);
  return /^[A-Za-z]:$/.test(parent) ? `${parent}/` : parent;
}

async function openFileLink(path: string, deps: TerminalLinkDeps): Promise<void> {
  const parent = parentDirectory(path);
  if (parent === null || path.endsWith("/")) {
    deps.openDirectory(deps.sessionId, path);
    return;
  }
  const trimmed = path.replace(/\/+$/, "");
  const name = trimmed.slice(trimmed.lastIndexOf("/") + 1);
  let entries: TerminalLinkEntry[];
  try {
    entries = await deps.listDirectory(deps.sessionId, parent);
  } catch (error) {
    deps.notify("error", t("Cannot open {path}: {describeError}", { path, describeError: deps.describeError(error) }));
    return;
  }
  const entry = entries.find((candidate) => candidate.name === name);
  if (!entry) {
    deps.notify("error", t("{path} not found", { path }));
    return;
  }
  if (entry.kind === "dir" || (entry.kind === "symlink" && entry.targetKind === "dir")) {
    deps.openDirectory(deps.sessionId, entry.path || trimmed);
    return;
  }
  if (!deps.canOpenFile(name)) {
    deps.notify("info", t("“{name}” cannot be opened in the app; you can download it and open it locally", { name }));
    return;
  }
  deps.openFile(deps.sessionId, entry.path || trimmed);
}

export async function openTerminalLink(uri: string, deps: TerminalLinkDeps): Promise<void> {
  const shown = displayTerminalLink(uri);
  const plan = planTerminalLink(uri);
  switch (plan.kind) {
    case "blocked":
      deps.notify("error", t("Blocked opening the link ({reason}): {shown}", { reason: plan.reason, shown }));
      return;
    case "external": {
      if (deps.openInApp && /^https?:/i.test(plan.url)) {
        const mode = deps.linkOpenMode?.() ?? "system";
        let target: "system" | "app" | null = mode === "app" ? "app" : "system";
        if (mode === "ask") target = deps.chooseLinkTarget ? await deps.chooseLinkTarget() : "system";
        if (target === null) return;
        if (target === "app") {
          deps.openInApp(plan.url);
          return;
        }
      }
      try {
        await deps.openExternal(plan.url);
      } catch (error) {
        deps.notify("error", t("Cannot open link {shown}: {describeError}", { shown, describeError: deps.describeError(error) }));
      }
      return;
    }
    case "confirm": {
      const ok = await deps.confirm(
        t("The link in the terminal uses the {scheme}: protocol and will be handed to the program registered with the system. Open it only if you trust the source.\n\n{shown}", { scheme: plan.scheme, shown }),
        t("Open external link"),
      );
      if (!ok) return;
      try {
        await deps.openExternal(plan.url);
      } catch (error) {
        deps.notify("error", t("Cannot open link {shown}: {describeError}", { shown, describeError: deps.describeError(error) }));
      }
      return;
    }
    case "file": {
      if (deps.containerId) {
        deps.notify("info", t("File links in container terminals cannot be opened in the file panel: {shown}", { shown }));
        return;
      }
      const matches = fileLinkHostMatches(plan.host, await deps.sessionHost());
      if (matches === false) {
        deps.notify("info", t("The link points to another host, {host}, and was not opened: {shown}", { host: plan.host, shown }));
        return;
      }
      if (matches === null) {
        const ok = await deps.confirm(
          t("The link points to host {host}, and it cannot be confirmed that this is the current session's host.\n\n{shown}\n\nOpen {path} in the current session?", { host: plan.host, shown, path: plan.path }),
          t("Open file link"),
        );
        if (!ok) return;
      }
      await openFileLink(plan.path, deps);
      return;
    }
  }
}

export interface TerminalLinkController {
  // For the Terminal `linkHandler` option (OSC 8 hyperlinks).
  linkHandler: ILinkHandler;
  // For the link provider: the activation callback and its hover options.
  webLinkHandler: (event: MouseEvent, uri: string) => void;
  webLinkOptions: {
    hover: (event: MouseEvent, uri: string) => void;
    leave: (event: MouseEvent, uri: string) => void;
  };
  // The link target under the pointer, if any.
  hovered: () => string | null;
  // The IP or host:port under the pointer, if any (right-click menu only).
  hoveredTarget: () => DetectedTarget | null;
  // Receives the provider's onTargetHover callback.
  onTargetHover: (target: DetectedTarget | null) => void;
  // Forgets the hovered link and target and hides the tooltip.
  clear: () => void;
  dispose: () => void;
}

export interface TerminalLinkControllerOptions {
  // Element the tooltip is placed in (the xterm element or its host).
  tooltipHost: () => HTMLElement | null;
  // Element whose data-nx-link-armed attribute gates the pointer cursor.
  cursorHost: HTMLElement;
  activation: () => TerminalLinkActivation;
  // True while the running program tracks the mouse.
  mouseTracking?: () => boolean;
  open: (uri: string) => void;
  mac?: boolean;
  // Called (at most once per INACTIVE_CLICK_INTERVAL_MS) when a plain click lands on a link that needs a modifier.
  onInactiveClick?: (message: string) => void;
  // A click that ends a text selection is not a link click.
  hasSelection?: () => boolean;
  now?: () => number;
}

export const INACTIVE_CLICK_INTERVAL_MS = 10_000;

export function inactiveClickMessage(activation: TerminalLinkActivation, mac: boolean, mouseTracking: boolean): string {
  const hint = linkClickGesture(activation, mac, mouseTracking);
  return mouseTracking
    ? t("The terminal program is capturing the mouse. {hint} to open the link, or right-click and choose \"Open link\"", { hint })
    : t("{hint} to open the link, or right-click and choose \"Open link\"", { hint });
}

export function createTerminalLinkController(options: TerminalLinkControllerOptions): TerminalLinkController {
  const mac = options.mac ?? isMacPlatform();
  let hoveredUri: string | null = null;
  let hoveredTargetValue: DetectedTarget | null = null;
  let lastInactiveNotice = Number.NEGATIVE_INFINITY;
  const now = options.now ?? Date.now;
  let pointer = { x: 0, y: 0 };
  let keys: LinkModifierState = { ctrlKey: false, metaKey: false, shiftKey: false };
  let tooltip: HTMLDivElement | null = null;
  let listening = false;

  const tracking = () => options.mouseTracking?.() ?? false;
  const armed = () => shouldOpenLink(keys, options.activation(), mac, tracking());

  const hideTooltip = () => {
    tooltip?.remove();
    tooltip = null;
  };

  const render = () => {
    const isArmed = hoveredUri !== null && armed();
    options.cursorHost.dataset.nxLinkArmed = isArmed ? "true" : "false";
    if (hoveredUri === null) {
      hideTooltip();
      return;
    }
    const host = options.tooltipHost();
    if (!host) return;
    if (!tooltip) {
      tooltip = document.createElement("div");
      // xterm-hover keeps pointer events on the tooltip from re-targeting links.
      tooltip.className = "nx-term-link-tip xterm-hover";
      tooltip.setAttribute("role", "tooltip");
      const target = document.createElement("div");
      target.className = "nx-term-link-tip-target";
      const hint = document.createElement("div");
      hint.className = "nx-term-link-tip-hint";
      tooltip.append(target, hint);
      host.append(tooltip);
    }
    const [target, hint] = tooltip.children as unknown as [HTMLElement, HTMLElement];
    target.textContent = displayTerminalLink(hoveredUri);
    const mouseTracking = tracking();
    hint.textContent =
      linkOpenHint(options.activation(), mac, mouseTracking) + (mouseTracking ? t(", or right-click and choose \"Open link\"") : "");
    const rect = host.getBoundingClientRect();
    tooltip.style.left = `${Math.max(0, pointer.x - rect.left + 8)}px`;
    tooltip.style.top = `${Math.max(0, pointer.y - rect.top + 16)}px`;
  };

  const keysOf = (event: LinkModifierState): LinkModifierState => ({
    ctrlKey: event.ctrlKey,
    metaKey: event.metaKey,
    shiftKey: event.shiftKey === true,
  });

  const onKey = (event: KeyboardEvent) => {
    const next = keysOf(event);
    if (next.ctrlKey === keys.ctrlKey && next.metaKey === keys.metaKey && next.shiftKey === keys.shiftKey) return;
    keys = next;
    render();
  };

  const listen = (on: boolean) => {
    if (on === listening) return;
    listening = on;
    if (on) {
      window.addEventListener("keydown", onKey, true);
      window.addEventListener("keyup", onKey, true);
      window.addEventListener("blur", onBlur);
    } else {
      window.removeEventListener("keydown", onKey, true);
      window.removeEventListener("keyup", onKey, true);
      window.removeEventListener("blur", onBlur);
    }
  };

  const onBlur = () => {
    keys = { ctrlKey: false, metaKey: false, shiftKey: false };
    render();
  };

  const hover = (event: MouseEvent, uri: string) => {
    hoveredUri = uri;
    pointer = { x: event.clientX, y: event.clientY };
    keys = keysOf(event);
    listen(true);
    render();
  };

  const leave = () => {
    hoveredUri = null;
    listen(false);
    render();
  };

  const activate = (event: MouseEvent, uri: string) => {
    if (!shouldOpenLink(event, options.activation(), mac, tracking())) {
      if (options.onInactiveClick && !options.hasSelection?.()) {
        const at = now();
        if (at - lastInactiveNotice >= INACTIVE_CLICK_INTERVAL_MS) {
          lastInactiveNotice = at;
          options.onInactiveClick(inactiveClickMessage(options.activation(), mac, tracking()));
        }
      }
      return;
    }
    event.preventDefault();
    options.open(uri);
  };

  return {
    linkHandler: {
      activate,
      hover,
      leave,
      // Non-HTTP OSC 8 targets (file://, mailto:, ...) reach the policy
      // above, which decides what may open.
      allowNonHttpProtocols: true,
    },
    webLinkHandler: activate,
    webLinkOptions: { hover, leave },
    hovered: () => hoveredUri,
    hoveredTarget: () => hoveredTargetValue,
    onTargetHover: (target) => {
      hoveredTargetValue = target;
    },
    clear: () => {
      hoveredTargetValue = null;
      leave();
    },
    dispose: () => {
      hoveredTargetValue = null;
      leave();
      delete options.cursorHost.dataset.nxLinkArmed;
    },
  };
}

// Touch long-press on a link: the target and where the menu should open.
export interface TerminalLinkMenuRequest {
  uri: string;
  x: number;
  y: number;
}

export const LINK_LONG_PRESS_MS = 500;
const LINK_LONG_PRESS_SLOP_PX = 10;

export interface LinkLongPressOptions {
  // Returns the link target at a viewport point, if any.
  probe: (x: number, y: number) => string | null;
  onLinkMenu: (request: TerminalLinkMenuRequest) => void;
}

// attachLinkLongPress offers the link under a held finger: a single touch that
// stays within a few pixels for LINK_LONG_PRESS_MS. Returns the detach function.
export function attachLinkLongPress(host: HTMLElement, options: LinkLongPressOptions): () => void {
  let timer: ReturnType<typeof setTimeout> | null = null;
  let start: { x: number; y: number } | null = null;
  const cancel = () => {
    if (timer !== null) clearTimeout(timer);
    timer = null;
    start = null;
  };
  const onStart = (event: TouchEvent) => {
    cancel();
    if (event.touches.length !== 1) return;
    const touch = event.touches[0];
    const point = { x: touch.clientX, y: touch.clientY };
    start = point;
    timer = setTimeout(() => {
      timer = null;
      start = null;
      const uri = options.probe(point.x, point.y);
      if (uri) options.onLinkMenu({ uri, ...point });
    }, LINK_LONG_PRESS_MS);
  };
  const onMove = (event: TouchEvent) => {
    const touch = event.touches[0];
    if (!start || !touch) return;
    if (Math.hypot(touch.clientX - start.x, touch.clientY - start.y) > LINK_LONG_PRESS_SLOP_PX) cancel();
  };
  host.addEventListener("touchstart", onStart, { capture: true, passive: true });
  host.addEventListener("touchmove", onMove, { capture: true, passive: true });
  host.addEventListener("touchend", cancel, true);
  host.addEventListener("touchcancel", cancel, true);
  return () => {
    cancel();
    host.removeEventListener("touchstart", onStart, true);
    host.removeEventListener("touchmove", onMove, true);
    host.removeEventListener("touchend", cancel, true);
    host.removeEventListener("touchcancel", cancel, true);
  };
}

// hoverTerminalLink makes xterm look for a link at a viewport point. It looks once
// per cell the mouse enters, so a second press on the same cell needs a visit to
// another one first.
export function hoverTerminalLink(screen: Element, x: number, y: number): void {
  const box = screen.getBoundingClientRect();
  const away = y < box.top + box.height / 2 ? box.bottom - 1 : box.top + 1;
  for (const clientY of [away, y]) screen.dispatchEvent(new MouseEvent("mousemove", { clientX: x, clientY, bubbles: false }));
}

// probeTerminalLink asks xterm for the link at a viewport point by sending its
// link detection a mousemove there, then forgets the hover so no tooltip stays
// behind. The event is dispatched on the screen element without bubbling: the
// link detection listens there, while xterm's mouse reporting listens on the
// .xterm ancestor, so a program tracking any motion (mode 1003) gets no report.
export function probeTerminalLink(
  screen: Element | null | undefined,
  controller: Pick<TerminalLinkController, "hovered" | "clear">,
  x: number,
  y: number,
): string | null {
  if (!screen) return null;
  hoverTerminalLink(screen, x, y);
  const uri = controller.hovered();
  controller.clear();
  return uri;
}
