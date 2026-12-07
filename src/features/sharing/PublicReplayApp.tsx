// Public replay page for a shared terminal history (/share/replay/<token>#<key>): it downloads the ciphertext,
// decrypts and decompresses it in the browser with the key from the URL fragment (never sent to the server) and plays
// it with the same timed player as the history panel. Nothing is persisted: built seek keyframes are not cached.

import { useEffect, useMemo, useState } from "react";
import { TranscriptReplayView, type ReplaySource } from "../terminal/TranscriptReplayView";
import type { ReplayChunk } from "../terminal/transcriptReplay";
import { formatTranscriptTime, formatTranscriptDuration } from "../terminal/transcriptText";
import { fetchReplayData, ReplayFetchError } from "./transcriptShareApi";
import { decryptReplay, shareCryptoAvailable, ShareFormatError, type ShareMeta } from "./transcriptShareFormat";
import { t } from "../../i18n";

type ReplayFailure = "missing_key" | "insecure" | "bad_key" | "invalid" | "rate_limited" | "network" | "too_large";

type ReplayPhase =
  | { kind: "loading" }
  | { kind: "ready"; meta: ShareMeta; chunks: ReplayChunk[] }
  | { kind: "error"; failure: ReplayFailure };

function failureCopy(failure: ReplayFailure): { title: string; detail: string } {
  switch (failure) {
    case "missing_key":
      return { title: t("回放链接不完整"), detail: t("链接缺少解密密钥（# 之后的部分），请向分享者索取完整链接。") };
    case "insecure":
      return { title: t("当前连接不安全"), detail: t("浏览器只在 HTTPS 页面上提供解密功能，请通过 HTTPS 打开该链接。") };
    case "bad_key":
      return { title: t("无法解密回放"), detail: t("链接中的密钥不正确或内容已损坏，请核对链接是否完整。") };
    case "invalid":
      return { title: t("回放链接已失效"), detail: t("链接无效、已过期或已被撤销，请让分享者重新生成链接。") };
    case "rate_limited":
      return { title: t("尝试过于频繁，请稍后再试"), detail: t("请稍后刷新页面重试。") };
    case "too_large":
      return { title: t("回放内容过大"), detail: t("回放解压后超过浏览器可处理的上限。") };
    default:
      return { title: t("无法加载回放"), detail: t("网络异常或服务器暂不可用，请稍后刷新页面重试。") };
  }
}

function classify(error: unknown): ReplayFailure {
  if (error instanceof ReplayFetchError) return error.reason === "invalid" ? "invalid" : error.reason;
  if (error instanceof ShareFormatError) {
    if (error.code === "insecure") return "insecure";
    if (error.code === "too_large") return "too_large";
    return "bad_key";
  }
  return "network";
}

// The decrypted replay is already in memory; pages keep each append short so the page stays responsive.
function memorySource(chunks: ReplayChunk[]): ReplaySource {
  return {
    keyframes: async () => [],
    read: async (afterSeq, maxBytes) => {
      const page: ReplayChunk[] = [];
      let bytes = 0;
      for (let index = afterSeq; index < chunks.length; index++) {
        if (page.length > 0 && bytes + chunks[index].data.byteLength > maxBytes) break;
        page.push(chunks[index]);
        bytes += chunks[index].data.byteLength;
      }
      const nextSeq = afterSeq + page.length;
      return { chunks: page, nextSeq, done: nextSeq >= chunks.length };
    },
    cacheKeyframes: false,
  };
}

export function PublicReplayApp({ token }: { token: string }) {
  const [phase, setPhase] = useState<ReplayPhase>({ kind: "loading" });

  useEffect(() => {
    let cancelled = false;
    const key = window.location.hash.replace(/^#/, "");
    if (!key) {
      setPhase({ kind: "error", failure: "missing_key" });
      return;
    }
    if (!shareCryptoAvailable()) {
      setPhase({ kind: "error", failure: "insecure" });
      return;
    }
    void (async () => {
      try {
        const envelope = await fetchReplayData(token);
        const { meta, records } = await decryptReplay(envelope, key);
        if (cancelled) return;
        const chunks = records.map((record, index) => ({ seq: index, ts: record.ts, kind: record.kind, data: record.data }));
        setPhase({ kind: "ready", meta, chunks });
      } catch (error) {
        if (!cancelled) setPhase({ kind: "error", failure: classify(error) });
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [token]);

  const source = useMemo(() => (phase.kind === "ready" ? memorySource(phase.chunks) : null), [phase]);
  const meta = phase.kind === "ready" ? phase.meta : null;
  const heading = meta ? [meta.host, meta.title].filter(Boolean).join(" · ") : "";

  return (
    <div className="flex h-dvh w-full flex-col overflow-hidden bg-[#101217] text-neutral-200" data-testid="public-replay">
      <header className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-neutral-800 px-3 py-2">
        <span className="text-sm font-medium text-neutral-100">{t("NexTerm 回放")}</span>
        {heading && <span className="min-w-0 max-w-full truncate text-xs text-neutral-300">{heading}</span>}
        {meta && (
          <span className="text-xs text-neutral-500">
            {formatTranscriptTime(meta.startedAt)} · {formatTranscriptDuration(meta.startedAt, meta.endedAt ?? null)}
          </span>
        )}
        <span className="ml-auto text-xs text-neutral-500">{t("只读回放，不含键盘输入")}</span>
      </header>
      {phase.kind === "loading" && (
        <div className="flex flex-1 items-center justify-center text-sm text-neutral-400" role="status">
          {t("加载回放数据…")}
        </div>
      )}
      {phase.kind === "error" && (
        <div className="flex flex-1 items-center justify-center p-6" role="alert" data-replay-error={phase.failure}>
          <div className="max-w-md text-center">
            <p className="text-sm font-medium text-neutral-100">{failureCopy(phase.failure).title}</p>
            <p className="mt-2 text-xs text-neutral-400">{failureCopy(phase.failure).detail}</p>
          </div>
        </div>
      )}
      {phase.kind === "ready" && source && <TranscriptReplayView transcriptId={`share-${token}`} source={source} />}
    </div>
  );
}
