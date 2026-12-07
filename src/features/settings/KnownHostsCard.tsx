import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { assetApi } from "../../ipc/commands";
import { listenEvent } from "../../ipc/events";
import type { KnownHostDto } from "../../ipc/types";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { IconRefresh, IconShield, IconTrash, IconXCircle } from "../../ui/icons";
import { t } from "../../i18n";

export function KnownHostsCard() {
  const pushToast = useUi((s) => s.pushToast);
  const [hosts, setHosts] = useState<KnownHostDto[] | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [revokingId, setRevokingId] = useState<string | null>(null);
  const [query, setQuery] = useState("");
  const [page, setPage] = useState(0);
  const pageSize = 8;

  const aliveRef = useRef(true);
  const loadGenRef = useRef(0);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const reload = useCallback(async () => {
    const gen = ++loadGenRef.current;
    setLoading(true);
    setError(null);
    try {
      const list = await assetApi.knownHostList();
      if (!aliveRef.current || gen !== loadGenRef.current) return;
      setHosts(list);
    } catch (e) {
      if (!aliveRef.current || gen !== loadGenRef.current) return;
      setError(describeError(e));
    } finally {
      if (aliveRef.current && gen === loadGenRef.current) setLoading(false);
    }
  }, []);

  useEffect(() => {
    void reload();
    let cancelled = false;
    let unlisten: (() => void) | undefined;
    void listenEvent<{ applied?: boolean } | undefined>("sync://status", (payload) => {
      // Known hosts change locally through this card; only a sync that applied remote changes needs a refetch.
      if (payload?.applied === true) void reload();
    }).then((off) => {
      if (cancelled) off();
      else unlisten = off;
    }).catch(() => undefined);
    return () => {
      cancelled = true;
      unlisten?.();
    };
  }, [reload]);

  const revoke = async (host: KnownHostDto) => {
    const ok = await ask(
      t("确定要撤销对 {host}:{port} 的信任吗？\n指纹（{keyType}）：{fingerprint}\n\n撤销后，下次连接该主机时将重新确认指纹。", { host: host.host, port: host.port, keyType: host.keyType, fingerprint: host.fingerprint }),
      { title: t("撤销主机信任"), kind: "warning" },
    );
    if (!ok) return;
    setRevokingId(host.id);
    try {
      await assetApi.knownHostRemove(host.id);
      pushToast("success", t("已撤销对 {host}:{port} 的信任，下次连接时将重新确认指纹", { host: host.host, port: host.port }));
      await reload();
    } catch (e) {
      pushToast("error", t("撤销失败：{value}。请重试。", { value: describeError(e) }));
    } finally {
      if (aliveRef.current) setRevokingId(null);
    }
  };

  const q = query.trim().toLowerCase();
  const filtered = useMemo(
    () =>
      (hosts ?? []).filter((h) => {
        if (!q) return true;
        return (
          h.host.toLowerCase().includes(q) ||
          h.fingerprint.toLowerCase().includes(q) ||
          h.keyType.toLowerCase().includes(q)
        );
      }),
    [hosts, q],
  );
  const pageCount = Math.max(1, Math.ceil(filtered.length / pageSize));
  const currentPage = Math.min(page, pageCount - 1);
  const pageHosts = filtered.slice(currentPage * pageSize, (currentPage + 1) * pageSize);

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconShield size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("已知主机")}</span>
        {hosts && <span className="nx-badge">{t("{length} 台", { length: filtered.length })}</span>}
        <div className="nx-spacer" />
        {hosts && hosts.length > 0 && (
          <input
            className="nx-input nx-input-sm w-full sm:w-40"
            aria-label={t("搜索已知主机")}
            placeholder={t("搜索主机 / 指纹")}
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setPage(0);
            }}
          />
        )}
        <button className="nx-btn nx-btn-ghost nx-btn-sm" aria-busy={loading} onClick={() => void reload()}>
          <IconRefresh size={11} className={loading ? "animate-spin" : undefined} />
          {t("刷新")}
        </button>
      </div>
      <p className="nx-hint mb-3.5">
        {t("首次连接 SSH 服务器并确认指纹后，将记录在此处。删除条目即撤销信任，下次连接时将重新确认指纹；服务器重装或更换主机密钥后，请删除旧条目并重新确认。")}
      </p>

      {hosts === null ? (
        error ? (
          <div className="nx-alert nx-alert-danger flex items-start gap-2">
            <IconXCircle size={13} className="mt-0.5 shrink-0" />
            <div className="min-w-0 flex-1">
              <div className="break-words">{t("未能读取：{error}", { error })}</div>
              <button className="nx-btn nx-btn-outline nx-btn-sm mt-2" onClick={() => void reload()}>
                <IconRefresh size={11} />
                {t("重试")}
              </button>
            </div>
          </div>
        ) : (
          <div className="nx-hint py-2 text-[12px]">{t("正在读取…")}</div>
        )
      ) : hosts.length === 0 ? (
        <div className="nx-hint py-2 text-[12px]">{t("尚未信任任何主机。")}</div>
      ) : (
        <div className="flex flex-col gap-1">
          {error && (
            <div className="nx-alert nx-alert-danger mb-1 flex items-center gap-2 text-[12px]">
              <IconXCircle size={13} className="shrink-0" />
              <span className="min-w-0 break-words">{t("未能读取：{error}。请选择「刷新」重试。", { error })}</span>
            </div>
          )}
          {pageHosts.map((h) => (
            <div key={h.id} className="flex items-center gap-2">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-baseline gap-x-2 text-[12.5px] text-neutral-200">
                  <span className="min-w-0 truncate" title={`${h.host}:${h.port}`}>
                    {h.host}:{h.port}
                  </span>
                  <span className="nx-hint shrink-0">{h.keyType}</span>
                </div>
                <div className="truncate font-mono text-[11px] text-neutral-500" title={h.fingerprint}>
                  {h.fingerprint}
                </div>
              </div>
              <button
                className="nx-btn nx-btn-outline nx-btn-sm shrink-0"
                disabled={revokingId !== null}
                aria-busy={revokingId === h.id}
                title={revokingId !== null && revokingId !== h.id ? t("正在撤销另一台主机，请稍候") : t("撤销对 {host}:{port} 的信任", { host: h.host, port: h.port })}
                onClick={() => void revoke(h)}
              >
                {revokingId === h.id ? (
                  <IconRefresh size={11} className="animate-spin" />
                ) : (
                  <IconTrash size={11} />
                )}
                {revokingId === h.id ? t("正在撤销…") : t("撤销信任")}
              </button>
            </div>
          ))}
          {filtered.length > pageSize && (
            <div className="mt-1 flex items-center gap-2 text-[11px] text-neutral-500">
              <span>
                {t("第 {value} / {pageCount} 页", { value: currentPage + 1, pageCount })}
              </span>
              <div className="nx-spacer" />
              <button
                className="nx-btn nx-btn-ghost nx-btn-xs"
                disabled={currentPage === 0}
                onClick={() => setPage((p) => Math.max(0, p - 1))}
              >
                {t("上一页")}
              </button>
              <button
                className="nx-btn nx-btn-ghost nx-btn-xs"
                disabled={currentPage >= pageCount - 1}
                onClick={() => setPage((p) => Math.min(pageCount - 1, p + 1))}
              >
                {t("下一页")}
              </button>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
