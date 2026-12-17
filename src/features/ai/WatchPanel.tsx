import { useCallback, useEffect, useRef, useState } from "react";
import type { WatchApi, WatchStatus, WatchSummary, WatchTargetSummary } from "./watchTypes";
import { IconLoader, IconRefresh } from "../../ui/icons";
import { t as tr, translateMessage } from "../../i18n";

const statusLabels: Record<WatchStatus, string> = {
  armed: tr("Waiting"),
  matched: tr("Matched"),
  cancelled: tr("Canceled"),
  expired: tr("Expired"),
  unverifiable: tr("Cannot confirm"),
};

const statusClasses: Record<WatchStatus, string> = {
  armed: "nx-badge-green",
  matched: "nx-badge-blue",
  cancelled: "",
  expired: "",
  unverifiable: "nx-badge-red",
};


// Settle reasons the backend records as codes; other reasons show as stored.
const lastErrorLabels: Record<string, string> = {
  repeat_fire_limit: tr("Repeat limit reached; the watch has ended"),
};

function lastErrorText(lastError: string): string {
  return lastErrorLabels[lastError] ?? translateMessage(lastError);
}

function conditionText(type: string, pattern: string, target: string): string {
  if (type === "state") {
    if (pattern === "needs_me") return tr("Wake the AI when {target} is waiting for input", { target });
    if (pattern === "just_finished") return tr("Wake the AI when {target} finishes a command", { target });
    if (pattern === "exited") return tr("Wake the AI when {target} quits", { target });
    return tr("Wake the AI when {target} reaches state {state}", { target, state: pattern });
  }
  if (type === "contains") return tr("Notify the AI when \"{pattern}\" appears in {target}", { target, pattern });
  if (type === "regex") return tr("Notify the AI when the output of {target} matches \"{pattern}\"", { target, pattern });
  return tr("Notify the AI when {target} meets condition {type} \"{pattern}\"", { target, type, pattern });
}

// WatchPanel lists the watches the AI armed on terminals (wait until output
// matches, then wake the AI) and lets the user cancel one. It remounts by
// owner, so the first committed frame of a switch can never show the
// previous owner's rows.
export function WatchPanel({
  api,
  owner,
  onChanged,
}: {
  api: WatchApi;
  owner: string;
  onChanged?: () => void;
}) {
  return <WatchPanelContent key={owner} api={api} owner={owner} onChanged={onChanged} />;
}

function WatchPanelContent({
  api,
  owner,
  onChanged,
}: {
  api: WatchApi;
  owner: string;
  onChanged?: () => void;
}) {
  const [watches, setWatches] = useState<WatchSummary[] | null>(null);
  const [targets, setTargets] = useState<WatchTargetSummary[]>([]);
  const [loading, setLoading] = useState(false);
  const [cancelling, setCancelling] = useState<Set<string>>(new Set());
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<{ tone: "ok" | "error"; text: string } | null>(null);
  const [noticeHeld, setNoticeHeld] = useState(false);
  const loadGenRef = useRef(0);
  const aliveRef = useRef(true);
  const onChangedRef = useRef(onChanged);
  onChangedRef.current = onChanged;

  const load = useCallback(async () => {
    const gen = ++loadGenRef.current;
    setLoading(true);
    try {
      const [nextWatches, nextTargets] = await Promise.all([
        api.listWatches(owner),
        api.listTargets(owner).catch(() => [] as WatchTargetSummary[]),
      ]);
      if (!aliveRef.current || gen !== loadGenRef.current) return;
      setWatches(nextWatches);
      setTargets(nextTargets);
      setError(null);
      onChangedRef.current?.();
    } catch (err) {
      if (!aliveRef.current || gen !== loadGenRef.current) return;
      setError(tr("Failed to read watches: {value}", { value: String(err) }));
    } finally {
      if (aliveRef.current && gen === loadGenRef.current) setLoading(false);
    }
  }, [api, owner]);

  useEffect(() => {
    aliveRef.current = true;
    void load();
    const loadGen = loadGenRef;
    return () => {
      aliveRef.current = false;
      loadGen.current++;
    };
  }, [load]);

  // A success notice clears itself, but never while the user is pointing at
  // or focused inside it. Errors stay until acknowledged.
  useEffect(() => {
    if (!notice || noticeHeld || notice.tone === "error") return;
    const timer = window.setTimeout(() => setNotice(null), 5000);
    return () => window.clearTimeout(timer);
  }, [notice, noticeHeld]);

  const cancel = useCallback(
    async (watch: WatchSummary) => {
      if (cancelling.has(watch.id)) return;
      setNotice(null);
      setCancelling((prev) => new Set(prev).add(watch.id));
      try {
        await api.cancelWatch(owner, watch.id, watch.revision);
        if (!aliveRef.current) return;
        // The row moves to the ended section at once; the reload reconciles.
        setWatches((prev) => (prev ?? []).map((w) => (w.id === watch.id ? { ...w, status: "cancelled" } : w)));
        setNotice({ tone: "ok", text: tr("Stopped watching \"{name}\"", { name: watch.name }) });
        void load();
      } catch (err) {
        if (!aliveRef.current) return;
        setNotice({
          tone: "error",
          text: tr("Failed to cancel watch: {value}", { value: err instanceof Error ? err.message : String(err) }),
        });
      } finally {
        if (aliveRef.current) {
          setCancelling((prev) => {
            const next = new Set(prev);
            next.delete(watch.id);
            return next;
          });
        }
      }
    },
    [api, owner, load, cancelling],
  );

  const targetLabel = (targetId: string) => {
    const t = targets.find((x) => x.targetId === targetId);
    return t?.identity ? tr("Terminal {identity}", { identity: t.identity }) : tr("Terminal");
  };

  const active = (watches ?? []).filter((w) => w.status === "armed" || w.status === "matched");
  const ended = (watches ?? []).filter((w) => !(w.status === "armed" || w.status === "matched"));

  const row = (watch: WatchSummary, canCancel: boolean) => (
    <div
      key={watch.id}
      className="flex flex-wrap items-center gap-1.5 rounded-lg border border-neutral-800/60 px-2 py-1.5 text-[11.5px]"
    >
      <span className="font-medium">{watch.name}</span>
      <span className="min-w-0 flex-1 truncate text-neutral-500" title={watch.condition.pattern}>
        {conditionText(watch.condition.type, watch.condition.pattern, targetLabel(watch.targetId))}
      </span>
      <span className={`nx-badge ${statusClasses[watch.status]}`}>{statusLabels[watch.status]}</span>
      {watch.repeat && <span className="nx-badge">{tr("Repeat")}</span>}
      {watch.lastError && <span className="text-neutral-500">{lastErrorText(watch.lastError)}</span>}
      {canCancel && (
        <button
          type="button"
          className="nx-btn nx-btn-outline nx-btn-xs"
          aria-label={tr("Stop watching \"{name}\"", { name: watch.name })}
          disabled={cancelling.has(watch.id)}
          aria-busy={cancelling.has(watch.id)}
          onClick={() => void cancel(watch)}
        >
          {cancelling.has(watch.id) ? tr("Canceling…") : tr("Stop watching")}
        </button>
      )}
    </div>
  );

  return (
    <div className="flex flex-col gap-1.5 p-2.5">
      <header className="flex items-center gap-1.5 text-[11.5px] font-medium text-neutral-200">
        {tr("Watches")}
        {watches && <span className="nx-badge">{tr("{length} in progress", { length: active.length })}</span>}
        <span className="nx-spacer" />
        <button
          type="button"
          className="nx-icon-btn nx-icon-btn-sm"
          title={tr("Refresh")}
          aria-label={tr("Refresh watch list")}
          disabled={loading}
          aria-busy={loading}
          onClick={() => void load()}
        >
          {loading ? <IconLoader size={11} className="animate-spin" /> : <IconRefresh size={11} />}
        </button>
      </header>
      <p className="nx-hint text-[11px]">{tr("The AI keeps watching a terminal and is notified when given output appears or the process ends.")}</p>
      {error && (
        <div role="alert" className="nx-badge nx-badge-red">
          {error}
        </div>
      )}
      {notice && (
        <div
          role={notice.tone === "error" ? "alert" : "status"}
          className={`nx-badge ${notice.tone === "error" ? "nx-badge-red" : "nx-badge-green"}`}
          onMouseEnter={() => setNoticeHeld(true)}
          onMouseLeave={() => setNoticeHeld(false)}
          onFocus={() => setNoticeHeld(true)}
          onBlur={() => setNoticeHeld(false)}
        >
          {notice.text}
          {notice.tone === "error" && (
            <button type="button" className="ml-1.5 underline" onClick={() => setNotice(null)}>
              {tr("OK")}
            </button>
          )}
        </div>
      )}
      {watches !== null && active.length === 0 && !error && (
        <div className="py-1 text-[11px] text-neutral-500">{tr("No active watches")}</div>
      )}
      {active.map((w) => row(w, true))}
      {ended.length > 0 && (
        <details className="text-[11px] text-neutral-500">
          <summary className="cursor-pointer py-0.5">{tr("Ended ({length})", { length: ended.length })}</summary>
          <div className="mt-1 flex flex-col gap-1">{ended.map((w) => row(w, false))}</div>
        </details>
      )}
    </div>
  );
}
