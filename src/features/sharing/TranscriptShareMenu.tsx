// Share entry of the terminal history panel: creates a time-limited public replay link for one finished, synced
// transcript, copies it, and lists and revokes the transcript's active links. The replay is encrypted before upload
// and the key lives only in the link (transcriptShareApi.ts). The desktop and mobile apps need a linked server
// account; the browser shares through the server it is signed in to. The URL is shown once, right after creation:
// it is never stored, so links listed later can only be revoked.

import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { syncApi, type TranscriptSummary } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { IconGlobe } from "../../ui/icons";
import { t } from "../../i18n";
import { createTranscriptLink, listTranscriptLinks, revokeTranscriptLink, type TranscriptLinkView } from "./transcriptShareApi";

// The same choices as preview links; 24 hours is the default and the server's own default.
const TTL_OPTIONS = [
  { label: t("15 分钟"), ms: 15 * 60_000 },
  { label: t("1 小时"), ms: 60 * 60_000 },
  { label: t("6 小时"), ms: 6 * 60 * 60_000 },
  { label: t("24 小时"), ms: 24 * 60 * 60_000 },
  { label: t("7 天"), ms: 7 * 24 * 60 * 60_000 },
];
const DEFAULT_TTL_MS = TTL_OPTIONS[3].ms;
const PANEL_WIDTH = 320;
const PANEL_MARGIN = 12;

function activeLinks(links: TranscriptLinkView[]): TranscriptLinkView[] {
  const now = Date.now();
  return links.filter((link) => !link.revoked_at && link.expires_at > now);
}

// unavailableReason says why this transcript cannot be shared, or null when it can.
function unavailableReason(summary: TranscriptSummary, linked: boolean | null): string | null {
  if (summary.endedAt === null) return t("记录结束后才能分享");
  if (summary.contentOmitted) return t("该记录只同步了元数据，没有可分享的内容");
  if (!summary.syncOptIn) return t("开启该记录的同步后才能分享");
  if (!WEB && linked === false) return t("连接服务器账号后才能分享回放链接");
  return null;
}

export function TranscriptShareMenu({ summary }: { summary: TranscriptSummary }) {
  const [open, setOpen] = useState(false);
  const [linked, setLinked] = useState<boolean | null>(WEB ? true : null);
  const [ttlMs, setTtlMs] = useState(DEFAULT_TTL_MS);
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [createdUrl, setCreatedUrl] = useState<string | null>(null);
  const [copyHint, setCopyHint] = useState<string | null>(null);
  const [links, setLinks] = useState<TranscriptLinkView[]>([]);
  const rootRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  const epochRef = useRef(0);
  const unmountedRef = useRef(false);
  const copyTimerRef = useRef<number | null>(null);
  const panelId = useId();

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
      epochRef.current += 1;
      if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current);
    };
  }, []);

  useEffect(() => {
    if (WEB) return;
    let cancelled = false;
    syncApi
      .linkGet()
      .then((link) => {
        if (!cancelled) setLinked(Boolean(link?.url && link.username && link.hasPassword));
      })
      .catch(() => {
        if (!cancelled) setLinked(false);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  // A different transcript starts from a closed menu.
  useEffect(() => {
    epochRef.current += 1;
    setOpen(false);
    setCreatedUrl(null);
    setError(null);
    setLinks([]);
  }, [summary.id]);

  const reason = unavailableReason(summary, linked);

  const refresh = useCallback(async () => {
    const epoch = epochRef.current;
    try {
      const result = await listTranscriptLinks(summary.id);
      if (epoch !== epochRef.current || unmountedRef.current) return;
      setLinks(activeLinks(result.filter((link) => link.transcript_id === summary.id)));
    } catch {
      // The create entry still works; the next open lists again.
    }
  }, [summary.id]);

  useEffect(() => {
    if (open) void refresh();
  }, [open, refresh]);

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

  // The panel is fixed under the trigger, so a scrolling or clipping toolbar cannot cut it off.
  useLayoutEffect(() => {
    if (!open) return;
    const place = () => {
      const trigger = triggerRef.current?.getBoundingClientRect();
      const panel = panelRef.current;
      if (!trigger || !panel || trigger.width === 0) return;
      const width = Math.min(PANEL_WIDTH, window.innerWidth - 2 * PANEL_MARGIN);
      const left = Math.max(PANEL_MARGIN, Math.min(trigger.right - width, window.innerWidth - PANEL_MARGIN - width));
      panel.style.width = `${width}px`;
      panel.style.left = `${left}px`;
      panel.style.top = `${trigger.bottom + 4}px`;
    };
    place();
    panelRef.current?.focus({ preventScroll: true });
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
  }, [open]);

  const create = useCallback(async () => {
    if (creating) return;
    const epoch = epochRef.current;
    setCreating(true);
    setError(null);
    setCreatedUrl(null);
    try {
      const url = await createTranscriptLink(summary, ttlMs);
      if (epoch !== epochRef.current || unmountedRef.current) return;
      setCreatedUrl(url);
      void refresh();
    } catch (e) {
      if (epoch !== epochRef.current || unmountedRef.current) return;
      setError(describeError(e));
    } finally {
      if (epoch === epochRef.current && !unmountedRef.current) setCreating(false);
    }
  }, [creating, summary, ttlMs, refresh]);

  const revoke = useCallback(
    async (id: string) => {
      try {
        await revokeTranscriptLink(id);
      } catch (e) {
        if (!unmountedRef.current) setError(describeError(e));
      }
      if (!unmountedRef.current) void refresh();
    },
    [refresh],
  );

  const copyUrl = useCallback(async (url: string) => {
    if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current);
    try {
      await copyText(url);
      setCopyHint(t("链接已复制"));
    } catch {
      setCopyHint(t("复制失败，请手动复制链接"));
    }
    copyTimerRef.current = window.setTimeout(() => {
      copyTimerRef.current = null;
      setCopyHint(null);
    }, 1500);
  }, []);

  return (
    <div ref={rootRef} className="relative inline-block">
      <button
        ref={triggerRef}
        type="button"
        className="nx-btn nx-btn-ghost nx-btn-sm pointer-coarse:min-h-11"
        data-testid="transcript-share"
        aria-label={t("分享回放链接")}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        disabled={reason !== null || linked === null}
        title={reason ?? t("创建限时回放链接：获得链接的人无需登录即可观看这段终端输出，不含键盘输入")}
        onClick={() => (open ? close() : setOpen(true))}
      >
        <IconGlobe size={12} />
        {t("分享")}
      </button>
      {open && (
        <div
          ref={panelRef}
          id={panelId}
          role="dialog"
          aria-label={t("分享回放链接")}
          tabIndex={-1}
          data-testid="transcript-share-panel"
          className="fixed left-0 top-0 z-30 w-80 max-w-[calc(100vw-1.5rem)] max-h-[min(70vh,28rem)] overflow-y-auto whitespace-normal break-words rounded-md border border-neutral-700 bg-neutral-900 p-3 text-left shadow-xl outline-none"
        >
          <p className="text-xs text-neutral-300">
            {t("获得链接的人无需登录即可在浏览器中观看这段记录的回放，链接到期后失效。回放在本机加密后上传，解密密钥只在链接里，不会发送给服务器；键盘输入不会包含在内。")}
          </p>
          <div className="mt-2 flex min-w-0 flex-wrap items-center gap-2">
            <Select
              className="w-32 shrink-0"
              ariaLabel={t("回放链接有效期")}
              value={String(ttlMs)}
              onChange={(value) => setTtlMs(Number(value))}
              options={TTL_OPTIONS.map((option) => ({ value: String(option.ms), label: option.label }))}
            />
            <button
              type="button"
              data-testid="transcript-share-create"
              className="rounded-md bg-indigo-600 px-3 py-1 text-xs max-sm:min-h-10 text-white hover:bg-indigo-500 disabled:opacity-50"
              disabled={creating}
              onClick={() => void create()}
            >
              {creating ? t("正在创建…") : t("创建链接")}
            </button>
          </div>
          {error && (
            <p className="mt-2 text-xs text-red-400" role="alert">
              {error}
            </p>
          )}
          {createdUrl && (
            <div className="mt-2 min-w-0 rounded-md border border-green-500/20 bg-green-500/10 p-2">
              <div className="flex min-w-0 items-center gap-2">
                <input
                  type="text"
                  readOnly
                  value={createdUrl}
                  aria-label={t("回放链接")}
                  data-testid="transcript-share-url"
                  spellCheck={false}
                  className="nx-input nx-input-sm w-full min-w-0 flex-1 truncate font-mono text-xs"
                  onFocus={(event) => event.currentTarget.select()}
                />
                <button
                  type="button"
                  data-testid="transcript-share-copy"
                  className="shrink-0 whitespace-nowrap rounded-md bg-neutral-800 px-2 py-1 text-xs max-sm:min-h-9 text-neutral-200 hover:bg-neutral-700"
                  onClick={() => void copyUrl(createdUrl)}
                >
                  {t("复制链接")}
                </button>
              </div>
              <p className="mt-1 text-xs text-neutral-400">{t("链接只显示这一次，请现在复制保存")}</p>
              <p aria-live="polite" className="min-h-4 text-xs text-neutral-400">
                {copyHint}
              </p>
            </div>
          )}
          {links.length > 0 && (
            <div className="mt-3 border-t border-neutral-800 pt-2" data-testid="transcript-share-links">
              <p className="text-xs text-neutral-500">{t("有效的回放链接")}</p>
              {links.map((link) => (
                <div key={link.id} className="mt-1 flex min-w-0 flex-wrap items-center justify-between gap-1 text-xs" data-link-id={link.id}>
                  <span className="min-w-0 text-neutral-400">{t("有效期至 {toLocaleString}", { toLocaleString: new Date(link.expires_at).toLocaleString() })}</span>
                  <button
                    type="button"
                    data-testid="transcript-share-revoke"
                    className="rounded-md px-2 py-0.5 max-sm:min-h-9 text-red-400 hover:bg-neutral-800"
                    onClick={() => void revoke(link.id)}
                  >
                    {t("撤销链接")}
                  </button>
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
