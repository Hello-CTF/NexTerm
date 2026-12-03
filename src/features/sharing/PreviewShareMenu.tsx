// Preview link creation entry (session/terminal share menu): creates an anonymously openable preview link for the current terminal tab.
// Read-only by default: viewers see the current screen and subsequent live output but cannot input; an "allow control" checkbox
// grants viewers input permission (write is sent with the create request). Links expire and can be revoked.
// This is a different entry from host shares (host_share, between logged-in accounts) and device public links. The token is held only
// at creation success to assemble the public URL - never logged, persisted, or put into web storage.
// Data sources switch by TRANSPORT: WEB talks to previewApi directly (server-hosted tab with the same id); desktop goes through the
// remote relay - create via preview_share_create (remote shell + link + output relay), the list filters remoteSharingApi.previewLinks by the
// current tab's active relay shell id, and revoke likewise goes remote.
// Desktop relay links support control only when the account's server relays it back (preview_share_active / the create result
// report canWrite); against an older server the checkbox is disabled with a hint and links stay read-only. On mobile the relay
// runs only while the app is in the foreground, which a hint states.
// A durable device terminal is linked in "device" mode when the server supports it: the server holds the terminal itself,
// so the link outlives this desktop; its links carry the tab id as session id. The menu says so instead of the
// foreground hint only once the tab has a device link; before that, a create may still fall back to the relay, so
// neither hint is shown. Links found after a restart are listed with revoke only: their token was shown once, at creation.

import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import {
  createPreviewLink,
  listPreviewLinks,
  previewPublicUrl,
  revokePreviewLink,
  type PreviewLinkView,
} from "./previewApi";
import { WEB } from "../../ipc/env";
import { isMobileShell } from "../../app/shell";
import { remotePreviewApi, remoteSharingApi, type PreviewShareMode } from "../../ipc/remoteApi";
import { describeError } from "../../ui/errorText";
import { copyText } from "../../ui/clipboard";
import { Select } from "../../ui/Select";
import { IconGlobe } from "../../ui/icons";
import { t } from "../../i18n";

// All TTL options fall within the server-side minShareTTL(1 minute)-maxShareTTL(30 days) bounds;
// the 1h default aligns with the server defaultLinkTTL, and ttl_ms is always sent explicitly on create.
const PREVIEW_TTL_OPTIONS = [
  { label: t("15 分钟"), ms: 15 * 60_000 },
  { label: t("1 小时"), ms: 60 * 60_000 },
  { label: t("6 小时"), ms: 6 * 60 * 60_000 },
  { label: t("24 小时"), ms: 24 * 60 * 60_000 },
  { label: t("7 天"), ms: 7 * 24 * 60 * 60_000 },
];

function activePreviews(links: PreviewLinkView[], sessionId: string, deviceTabId?: string): PreviewLinkView[] {
  const now = Date.now();
  return links.filter(
    (link) =>
      (link.session_id === sessionId || (deviceTabId !== undefined && Boolean(link.device_id) && link.session_id === deviceTabId)) &&
      !link.revoked_at &&
      link.expires_at > now,
  );
}

// Active links may carry a permission field (read/read_write); missing or unknown values are always displayed as read-only.
function previewPermission(link: PreviewLinkView): "read" | "read_write" {
  const raw = (link as PreviewLinkView & { permission?: unknown }).permission;
  return raw === "read_write" ? "read_write" : "read";
}

const PANEL_MARGIN = 12;
const PANEL_GAP = 4;
const PANEL_WIDTH = 320;
const PANEL_MAX_HEIGHT = 448;
const PANEL_MIN_HEIGHT = 120;

interface Box {
  left: number;
  top: number;
  right: number;
  bottom: number;
}

// panelBox is where the panel goes, in viewport coordinates: under the trigger, or under the toolbar when the
// trigger is hidden (narrow or collapsed toolbar, entry through the overflow menu), inside the terminal pane and the
// viewport less PANEL_MARGIN. A wide pane keeps the panel at its natural width, shifted left only as far as needed; a
// narrow one stretches it across the pane. It returns null when nothing has a layout (hidden pane, jsdom).
function panelBox(pane: Box, toolbar: Box, trigger: Box | null, viewport: { width: number; height: number }): Box | null {
  const left = Math.max(pane.left, 0) + PANEL_MARGIN;
  const right = Math.min(pane.right, viewport.width) - PANEL_MARGIN;
  const bottom = Math.min(pane.bottom, viewport.height) - PANEL_MARGIN;
  if (right <= left) return null;
  const width = Math.min(PANEL_WIDTH, right - left);
  const anchor = trigger ?? toolbar;
  const top = Math.max(anchor.bottom, toolbar.top) + PANEL_GAP;
  const start = trigger ? Math.max(left, Math.min(trigger.left, right - width)) : left;
  const end = trigger ? start + width : right;
  const height = Math.max(PANEL_MIN_HEIGHT, Math.min(PANEL_MAX_HEIGHT, bottom - top));
  return { left: start, top, right: end, bottom: top + height };
}

function visibleRect(element: Element | null | undefined): DOMRect | null {
  const rect = element?.getBoundingClientRect();
  return rect && rect.width > 0 && rect.height > 0 ? rect : null;
}

// placePanel positions the fixed panel at panelBox. The toolbar scrolls horizontally on narrow panes, which would clip
// an absolutely positioned panel, so the panel is fixed; its containing block is the viewport or, where the pane's
// container query applies layout containment, the pane, so the offset is read back from where the panel landed.
function placePanel(root: HTMLElement, panel: HTMLElement, trigger: HTMLElement | null): void {
  const toolbar = root.closest(".nx-toolbar") ?? root.parentElement;
  const paneRect = visibleRect(root.closest(".nx-pane") ?? toolbar?.parentElement);
  const toolbarRect = visibleRect(toolbar);
  if (!paneRect || !toolbarRect) return;
  const box = panelBox(paneRect, toolbarRect, visibleRect(trigger), { width: window.innerWidth, height: window.innerHeight });
  if (!box) return;
  const style = panel.style;
  style.width = `${box.right - box.left}px`;
  style.maxWidth = "none";
  style.maxHeight = `${box.bottom - box.top}px`;
  const appliedLeft = Number.parseFloat(style.left) || 0;
  const appliedTop = Number.parseFloat(style.top) || 0;
  const landed = panel.getBoundingClientRect();
  style.left = `${box.left - (landed.left - appliedLeft)}px`;
  style.top = `${box.top - (landed.top - appliedTop)}px`;
}

const NAME_SLOT = "\u0000";

interface PreviewShareMenuProps {
  tabId: string;
  sessionName?: string;
  // The toolbar overflow menu opens the panel by increasing this counter; the standalone button is hidden on narrow
  // panes, where the overflow menu carries the entry instead.
  openRequest?: number;
  // Reports whether the tab has an active preview link, so the host can keep the sharing state visible. The list is
  // also loaded once on mount when this is set.
  onActiveChange?: (active: boolean) => void;
}

export function PreviewShareMenu({ tabId, sessionName, openRequest, onActiveChange }: PreviewShareMenuProps) {
  const [open, setOpen] = useState(false);
  const [ttlMs, setTtlMs] = useState(PREVIEW_TTL_OPTIONS[1].ms);
  const [allowWrite, setAllowWrite] = useState(false);
  // Desktop: whether the account's server relays control; unknown counts as capable until a create or the active query says otherwise.
  const [relayCanWrite, setRelayCanWrite] = useState(true);
  // Desktop: how the tab's links are served, from the active query or the last create.
  const [mode, setMode] = useState<PreviewShareMode>("relay");
  // Desktop: the tab is a device terminal with no relay active, so a new link may or may not outlive this desktop.
  const [deviceCapable, setDeviceCapable] = useState(false);
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [createdUrl, setCreatedUrl] = useState<string | null>(null);
  const [copyHint, setCopyHint] = useState<string | null>(null);
  const [links, setLinks] = useState<PreviewLinkView[]>([]);
  const epochRef = useRef(0);
  const unmountedRef = useRef(false);
  const copyHintTimerRef = useRef<number | null>(null);
  const rootRef = useRef<HTMLDivElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const panelId = useId();
  const introId = useId();

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
      epochRef.current += 1;
      if (copyHintTimerRef.current !== null) window.clearTimeout(copyHintTimerRef.current);
    };
  }, []);

  const refresh = useCallback(async () => {
    const epoch = epochRef.current;
    try {
      if (WEB) {
        const result = await listPreviewLinks();
        if (epoch !== epochRef.current || unmountedRef.current) return;
        setLinks(activePreviews(result.links ?? [], tabId));
      } else {
        // Desktop: links hang off remote shells; query the current tab's active relay shell id first, then filter.
        const active = await remotePreviewApi.active(tabId);
        if (epoch !== epochRef.current || unmountedRef.current) return;
        setRelayCanWrite(active.canWrite !== false);
        setMode(active.mode === "device" ? "device" : "relay");
        setDeviceCapable(active.sessionId === tabId);
        if (!active.sessionId) {
          setLinks([]);
          return;
        }
        const result = await remoteSharingApi.previewLinks();
        if (epoch !== epochRef.current || unmountedRef.current) return;
        // Device links of the tab stay listed while a fallback relay is the active one.
        const listed = activePreviews(result.links ?? [], active.sessionId, tabId);
        setLinks(listed);
        // A live device link listed for the tab, with no relay active, means its links are device links even before
        // the backend's owner channel for it has started.
        if (active.sessionId === tabId && listed.some((link) => Boolean(link.device_id))) setMode("device");
      }
    } catch {
      // A list failure does not break the create entry; the next panel open retries.
    }
  }, [tabId]);

  useEffect(() => {
    if (open || onActiveChange) void refresh();
  }, [open, onActiveChange, refresh]);

  const hasActive = links.length > 0;
  useEffect(() => {
    onActiveChange?.(hasActive);
  }, [hasActive, onActiveChange]);

  const handledOpenRequest = useRef(openRequest ?? 0);
  useEffect(() => {
    if (openRequest === undefined || openRequest === handledOpenRequest.current) return;
    handledOpenRequest.current = openRequest;
    setOpen(true);
  }, [openRequest]);

  const close = useCallback(() => {
    epochRef.current += 1;
    setOpen(false);
    setCreating(false);
    setCreatedUrl(null);
    setError(null);
  }, []);

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (event: PointerEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) close();
    };
    // Bubble phase on document, so a nested control that handles Escape itself (the TTL Select calls
    // preventDefault) closes only itself, and Escape works even when focus stayed outside the panel.
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      close();
      triggerRef.current?.focus();
    };
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [open, close]);

  useLayoutEffect(() => {
    if (!open) return;
    const place = () => {
      if (rootRef.current && panelRef.current) placePanel(rootRef.current, panelRef.current, triggerRef.current);
    };
    place();
    panelRef.current?.focus({ preventScroll: true });
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    const pane = rootRef.current?.closest(".nx-pane") ?? rootRef.current?.parentElement;
    const observer = pane && typeof ResizeObserver !== "undefined" ? new ResizeObserver(place) : null;
    if (pane) observer?.observe(pane);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
      observer?.disconnect();
    };
  }, [open]);

  const toggle = useCallback(() => {
    if (open) {
      close();
      return;
    }
    setOpen(true);
  }, [open, close]);

  const create = useCallback(async () => {
    if (creating) return;
    const epoch = epochRef.current;
    setCreating(true);
    setError(null);
    try {
      if (WEB) {
        const link = await createPreviewLink({ sessionId: tabId, ttlMs, write: allowWrite });
        if (epoch !== epochRef.current || unmountedRef.current) return;
        setCreatedUrl(previewPublicUrl(link.token));
      } else {
        const created = await remotePreviewApi.create(tabId, ttlMs, allowWrite && relayCanWrite);
        if (epoch !== epochRef.current || unmountedRef.current) return;
        setRelayCanWrite(created.canWrite !== false);
        setMode(created.mode === "device" ? "device" : "relay");
        setCreatedUrl(created.url);
      }
      setAllowWrite(false);
      void refresh();
    } catch (e) {
      if (epoch !== epochRef.current || unmountedRef.current) return;
      setError(describeError(e));
    } finally {
      if (epoch === epochRef.current && !unmountedRef.current) setCreating(false);
    }
  }, [creating, tabId, ttlMs, allowWrite, relayCanWrite, refresh]);

  const revoke = useCallback(
    async (id: string) => {
      try {
        if (WEB) {
          await revokePreviewLink(id);
        } else {
          await remoteSharingApi.revokePreviewLink(id);
        }
      } catch (e) {
        if (!unmountedRef.current) setError(describeError(e));
      }
      if (!unmountedRef.current) void refresh();
    },
    [refresh],
  );

  const copyUrl = useCallback(async (url: string) => {
    if (copyHintTimerRef.current !== null) window.clearTimeout(copyHintTimerRef.current);
    try {
      await copyText(url);
      setCopyHint(t("链接已复制"));
    } catch {
      setCopyHint(t("复制失败，请手动复制链接"));
    }
    copyHintTimerRef.current = window.setTimeout(() => {
      copyHintTimerRef.current = null;
      setCopyHint(null);
    }, 1500);
  }, []);

  const intro = t("为「{value}」创建预览链接：获得链接的人无需登录即可查看当前屏幕和后续输出。默认只读，观看者不能输入。", { value: NAME_SLOT });
  const [introBefore, introAfter] = intro.split(NAME_SLOT);
  const displayName = sessionName || t("当前终端");
  const writeUnsupported = !WEB && !relayCanWrite;
  const deviceMode = !WEB && mode === "device";
  const deviceWritable = deviceMode && ((allowWrite && !writeUnsupported) || links.some((link) => previewPermission(link) === "read_write"));

  return (
    <div ref={rootRef} className="relative inline-block">
      <button
        ref={triggerRef}
        type="button"
        title={t("创建预览链接")}
        aria-label={t("预览链接")}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        className="flex items-center gap-1 whitespace-nowrap rounded-md px-2 py-1 text-xs max-sm:min-h-10 text-neutral-400 hover:bg-neutral-800 hover:text-neutral-200 nx-term-collapsible @max-[560px]:hidden"
        onClick={toggle}
      >
        <IconGlobe className="h-3.5 w-3.5" />
        <span className="nx-term-btn-label">{t("预览链接")}</span>
      </button>
      {open && (
        <div
          ref={panelRef}
          id={panelId}
          role="dialog"
          aria-label={t("创建预览链接")}
          aria-describedby={introId}
          tabIndex={-1}
          className="fixed left-0 top-0 z-30 w-80 max-w-[calc(100vw-1.5rem)] max-h-[min(70vh,28rem)] overflow-y-auto whitespace-normal break-words rounded-md border border-neutral-700 bg-neutral-900 p-3 text-left shadow-xl outline-none"
        >
          <p id={introId} className="min-w-0 text-xs text-neutral-300">
            {introAfter === undefined ? (
              intro
            ) : (
              <>
                {introBefore}
                <span className="inline-block max-w-[12rem] truncate align-bottom font-medium text-neutral-100" title={displayName}>
                  {displayName}
                </span>
                {introAfter}
              </>
            )}
          </p>
          <div className="mt-2 flex min-w-0 flex-wrap items-center gap-2">
            <Select
              className="w-32 shrink-0"
              ariaLabel={t("预览链接有效期")}
              value={String(ttlMs)}
              onChange={(value) => setTtlMs(Number(value))}
              options={PREVIEW_TTL_OPTIONS.map((option) => ({ value: String(option.ms), label: option.label }))}
            />
            <button
              type="button"
              className="rounded-md bg-indigo-600 px-3 py-1 text-xs max-sm:min-h-10 text-white hover:bg-indigo-500 disabled:opacity-50"
              disabled={creating}
              onClick={() => void create()}
            >
              {creating ? t("正在创建…") : t("创建链接")}
            </button>
          </div>
          <div className="mt-2 flex min-w-0 flex-wrap items-center gap-2">
            <label className="flex min-w-0 items-center gap-1.5 text-xs text-neutral-300">
              <input
                type="checkbox"
                checked={allowWrite && !writeUnsupported}
                disabled={writeUnsupported}
                onChange={(event) => setAllowWrite(event.target.checked)}
              />
              {t("允许控制")}
            </label>
            {writeUnsupported && <span className="min-w-0 text-xs text-neutral-500">{t("所连接的服务器版本过旧，暂不支持远程控制")}</span>}
          </div>
          {deviceMode && <p className="mt-2 min-w-0 text-xs text-neutral-500">{t("该终端由设备托管：关闭桌面后链接仍可使用")}</p>}
          {deviceWritable && <p className="mt-1 min-w-0 text-xs text-neutral-500">{t("无人在场时访客可直接输入")}</p>}
          {!WEB && !deviceMode && !deviceCapable && isMobileShell() && <p className="mt-2 min-w-0 text-xs text-neutral-500">{t("在手机上，预览链接仅在应用位于前台时可用")}</p>}
          {error && <p className="mt-2 text-xs text-red-400">{error}</p>}
          {createdUrl && (
            <div className="mt-2 min-w-0 rounded-md border border-green-500/20 bg-green-500/10 p-2">
              <div className="flex min-w-0 items-center gap-2">
                <input
                  type="text"
                  readOnly
                  value={createdUrl}
                  aria-label={t("预览链接")}
                  spellCheck={false}
                  className="nx-input nx-input-sm w-full min-w-0 flex-1 truncate font-mono text-xs"
                  onFocus={(event) => event.currentTarget.select()}
                />
                <button
                  type="button"
                  className="shrink-0 whitespace-nowrap rounded-md bg-neutral-800 px-2 py-1 text-xs max-sm:min-h-9 text-neutral-200 hover:bg-neutral-700"
                  onClick={() => void copyUrl(createdUrl)}
                >
                  {t("复制链接")}
                </button>
              </div>
              <p aria-live="polite" className="mt-1 min-h-4 text-xs text-neutral-400">
                {copyHint}
              </p>
            </div>
          )}
          {links.length > 0 && (
            <div className="mt-3 border-t border-neutral-800 pt-2">
              <p className="text-xs text-neutral-500">{t("进行中的预览")}</p>
              {links.map((link) => {
                const permission = previewPermission(link);
                return (
                  <div key={link.id} className="mt-1 flex min-w-0 flex-wrap items-center justify-between gap-1 text-xs">
                    <span className="min-w-0 text-neutral-400">{t("有效期至 {toLocaleString}", { toLocaleString: new Date(link.expires_at).toLocaleString() })}</span>
                    <span className="flex shrink-0 items-center gap-2">
                      <span
                        className={
                          permission === "read_write"
                            ? "nx-badge nx-badge-green"
                            : "rounded-full bg-neutral-800 px-2 py-0.5 text-neutral-400"
                        }
                      >
                        {permission === "read_write" ? t("可控制") : t("只读")}
                      </span>
                      <button
                        type="button"
                        className="rounded-md px-2 py-0.5 max-sm:min-h-9 text-red-400 hover:bg-neutral-800"
                        onClick={() => void revoke(link.id)}
                      >
                        {t("撤销链接")}
                      </button>
                    </span>
                  </div>
                );
              })}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
