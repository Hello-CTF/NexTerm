import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useUi, useSessionList } from "../../app/store";
import { forwardRuleApi, type ForwardRule, type ForwardRuleInput } from "../../ipc/forwardRuleApi";
import { ask } from "../../ui/dialogs";
import { ContextMenu, type ContextMenuState } from "../../ui/ContextMenu";
import { useCompactWidth } from "../../lib/useCompactWidth";
import { describeError } from "../../ui/errorText";
import { describeForwardError } from "./forwardErrors";
import {
  IconChevronDown,
  IconChevronRight,
  IconEdit,
  IconPlay,
  IconRefresh,
  IconSave,
  IconStop,
  IconTrash,
} from "../../ui/icons";
import { t, translateMessage } from "../../i18n";

interface ForwardRuleDraft {
  listenPort: string;
  targetHost: string;
  targetPort: string;
}

export function ForwardRules({
  sessionId,
  draft,
  canSave,
  visible,
}: {
  sessionId?: string;
  draft: ForwardRuleDraft;
  canSave: boolean;
  visible: boolean;
}) {
  const qc = useQueryClient();
  const pushToast = useUi((s) => s.pushToast);
  const sessions = useSessionList();
  const [expanded, setExpanded] = useState(false);
  const [editing, setEditing] = useState<ForwardRule | null>(null);
  const [name, setName] = useState("");
  const [listenPort, setListenPort] = useState("");
  const [targetHost, setTargetHost] = useState("");
  const [targetPort, setTargetPort] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  const panelId = useId();
  const [rootRef, compact] = useCompactWidth(760);
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const [openRules, setOpenRules] = useState<ReadonlySet<string>>(() => new Set());
  const editFormRef = useRef<HTMLDivElement>(null);
  const toggleRule = (id: string) =>
    setOpenRules((prev) => {
      const next = new Set(prev);
      if (!next.delete(id)) next.add(id);
      return next;
    });
  useEffect(() => {
    // On a phone the edit form sits below the list; bring it into view when editing starts.
    const el = editFormRef.current;
    if (editing && el && typeof el.scrollIntoView === "function") el.scrollIntoView({ block: "nearest" });
  }, [editing]);

  const rules = useQuery({
    queryKey: ["forwardRules"],
    queryFn: () => forwardRuleApi.list(),
    enabled: expanded && visible,
    refetchInterval: expanded && visible ? 5000 : false,
  });

  const refreshRules = () => void qc.invalidateQueries({ queryKey: ["forwardRules"] });
  const refreshAll = () => {
    refreshRules();
    void qc.invalidateQueries({ queryKey: ["forwards"] });
  };

  const parsePorts = (listen: string, target: string): { listenPort: number; targetPort: number } | null => {
    const listenPort = Number(listen.trim());
    const targetPort = Number(target.trim());
    if (!Number.isInteger(listenPort) || listenPort < 1 || listenPort > 65535) return null;
    if (!Number.isInteger(targetPort) || targetPort < 1 || targetPort > 65535) return null;
    return { listenPort, targetPort };
  };

  const save = async (input: ForwardRuleInput) => {
    setBusy("save");
    try {
      await forwardRuleApi.save(input);
      setEditing(null);
      refreshRules();
      pushToast("success", input.id ? t("Rule saved. The running configuration was not changed automatically.") : t("Rule saved. It starts listening once started."));
    } catch (error) {
      pushToast("error", t("Failed to save rule: {value}", { value: describeError(error) }));
    } finally {
      setBusy(null);
    }
  };

  const saveDraft = async () => {
    const assetId = sessions.find((session) => session.id === sessionId)?.assetId;
    const ports = parsePorts(draft.listenPort, draft.targetPort);
    if (!canSave || !assetId || !draft.targetHost.trim() || !ports) {
      pushToast("info", t("Choose an SSH session first and enter a valid fixed port and target host"));
      return;
    }
    await save({
      assetId,
      name: "",
      listenPort: ports.listenPort,
      targetHost: draft.targetHost.trim(),
      targetPort: ports.targetPort,
    });
  };

  const beginEdit = (rule: ForwardRule) => {
    setEditing(rule);
    setName(rule.name);
    setListenPort(String(rule.listenPort));
    setTargetHost(rule.targetHost);
    setTargetPort(String(rule.targetPort));
  };

  const saveEdit = async () => {
    if (!editing) return;
    const ports = parsePorts(listenPort, targetPort);
    if (!targetHost.trim() || !ports) {
      pushToast("info", t("The target host cannot be empty, and the port must be an integer from 1 to 65535"));
      return;
    }
    await save({
      id: editing.id,
      assetId: editing.assetId,
      name: name.trim(),
      listenPort: ports.listenPort,
      targetHost: targetHost.trim(),
      targetPort: ports.targetPort,
    });
  };

  const start = async (rule: ForwardRule) => {
    const candidates = sessions.filter(
      (session) => session.status === "connected" && session.kind === "ssh" && session.assetId === rule.assetId,
    );
    const current = candidates.find((session) => session.id === sessionId);
    const selected = current ?? (candidates.length === 1 ? candidates[0] : undefined);
    if (!selected) {
      pushToast(
        "info",
        candidates.length > 1
          ? t("This asset has multiple connections; start the rule from its host workspace")
          : t("The SSH asset this rule belongs to is not connected yet. Connect it manually first."),
      );
      return;
    }
    setBusy(rule.id);
    try {
      await forwardRuleApi.start(rule.id, selected.id);
      refreshAll();
      pushToast("success", t("Rule started → 127.0.0.1:{listenPort}", { listenPort: rule.listenPort }));
    } catch (error) {
      refreshAll();
      pushToast("error", t("Cannot start rule: {value}", { value: describeForwardError(error, rule.listenPort) }));
    } finally {
      setBusy(null);
    }
  };

  const stop = async (rule: ForwardRule) => {
    if (
      rule.status === "active" &&
      !(await ask(t("Stop rule \"{name}\"?\n\nEstablished connections will be disconnected; the rule definition is kept.", { name: rule.name }), { kind: "warning" }))
    ) {
      return;
    }
    setBusy(rule.id);
    try {
      await forwardRuleApi.stop(rule.id);
      refreshAll();
      pushToast("success", t("Rule stopped. Its definition is kept."));
    } catch (error) {
      refreshAll();
      pushToast("error", t("Failed to stop rule: {value}", { value: describeError(error) }));
    } finally {
      setBusy(null);
    }
  };

  const remove = async (rule: ForwardRule) => {
    const running = rule.status !== "stopped";
    if (
      !(await ask(
        running
          ? t("Delete rule \"{name}\"?\n\nIt is stopped and its connections are disconnected first; if stopping fails, the rule definition is kept.", { name: rule.name })
          : t("Delete the saved rule \"{name}\"?", { name: rule.name }),
        { kind: "warning" },
      ))
    ) {
      return;
    }
    setBusy(rule.id);
    try {
      await forwardRuleApi.delete(rule.id);
      if (editing?.id === rule.id) setEditing(null);
      refreshAll();
      pushToast("success", t("Rule deleted"));
    } catch (error) {
      refreshAll();
      pushToast("error", t("Failed to delete rule: {value}", { value: describeError(error) }));
    } finally {
      setBusy(null);
    }
  };

  return (
    <section ref={rootRef} className="shrink-0 border-t border-neutral-800/60 bg-neutral-950/20">
      <ContextMenu state={menu} onClose={() => setMenu(null)} />
      <button
        className="nx-btn nx-btn-ghost nx-btn-sm m-2"
        aria-expanded={expanded}
        aria-controls={panelId}
        onClick={() => setExpanded((value) => !value)}
      >
        {expanded ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
        {t("Saved rules")}
      </button>
      {expanded && (
        <div id={panelId} className={`overflow-auto overscroll-contain border-t border-neutral-800/60 px-3 py-2 ${compact ? "max-h-[min(60dvh,32rem)] [padding-bottom:calc(0.5rem+var(--nx-safe-bottom,0px))]" : "max-h-72"}`}>
          <div className="mb-2 flex flex-wrap items-center gap-2">
            <span className="text-[11px] text-neutral-500">{t("Local forwarding only; listens on 127.0.0.1 only and does not start automatically.")} {t("Rules sync with your account; auto-start is set on each device.")}</span>
            <div className="nx-spacer" />
            <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={refreshRules} disabled={busy !== null}>
              <IconRefresh size={11} />
              {t("Refresh")}
            </button>
            <button className="nx-btn nx-btn-primary nx-btn-xs" onClick={() => void saveDraft()} disabled={!canSave || busy !== null}>
              <IconSave size={11} />
              {t("Save current as rule")}
            </button>
          </div>
          {rules.isPending ? (
            <div className="py-3 text-[11px] text-neutral-500">{t("Loading rules…")}</div>
          ) : rules.isError && !rules.data ? (
            <div className="flex flex-wrap items-center gap-2 py-2 text-[11px] text-red-300" role="alert">
              <span>{t("Could not load rules: {value}", { value: describeError(rules.error) })}</span>
              <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={() => void rules.refetch()}>{t("Retry")}</button>
            </div>
          ) : (
            <div className="flex flex-col gap-1.5">
              {rules.isError && (
                <div className="text-[11px] text-amber-300" role="status">
                  {t("Could not refresh rules: {value}. The last result is kept.", { value: describeError(rules.error) })}
                </div>
              )}
              {(rules.data ?? []).length === 0 ? (
                <div className="py-2 text-[11px] text-neutral-500">{t("No saved forwarding rules")}</div>
              ) : (
                (rules.data ?? []).map((rule) => (
                  <div key={rule.id} className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded border border-neutral-800/70 px-2 py-1.5 text-[11px]">
                    <div
                      className={`min-w-0 flex-1 basis-44 ${compact ? "cursor-pointer" : ""}`}
                      {...(compact
                        ? {
                            role: "button",
                            tabIndex: 0,
                            "aria-expanded": openRules.has(rule.id),
                            "aria-label": t("{name} details", { name: rule.name }),
                            onClick: () => toggleRule(rule.id),
                            onKeyDown: (e: KeyboardEvent<HTMLElement>) => {
                              if (e.target !== e.currentTarget) return;
                              if (e.key === "Enter" || e.key === " ") {
                                e.preventDefault();
                                toggleRule(rule.id);
                              }
                            },
                          }
                        : {})}
                    >
                      <div className={`${compact && openRules.has(rule.id) ? "break-all" : "truncate"} font-medium text-neutral-200`} title={rule.name}>{rule.name}</div>
                      <div className={`nx-mono ${compact && openRules.has(rule.id) ? "break-all" : "truncate"} text-neutral-500`} title={`${rule.listenHost}:${rule.listenPort} → ${rule.targetHost}:${rule.targetPort}`}>
                        {rule.listenHost}:{rule.listenPort} → {rule.targetHost}:{rule.targetPort}
                      </div>
                      <div className={rule.status === "failed" ? "text-red-300" : rule.status === "active" ? "text-green-300" : "text-neutral-500"}>
                        {rule.status === "active" ? t("Running") : rule.status === "failed" ? t("Failed") : rule.status === "reconnecting" ? t("Starting") : t("Not running")}
                        {rule.error && <span className="ml-1 break-words text-red-300">{translateMessage(rule.error)}</span>}
                      </div>
                    </div>
                    {compact ? (
                      <div className="flex shrink-0 items-center gap-1">
                        {rule.status === "stopped" || rule.status === "failed" ? (
                          <button className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busy !== null} onClick={() => void start(rule)}>
                            <IconPlay size={11} />
                            {t("Start")}
                          </button>
                        ) : (
                          <button className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busy !== null} onClick={() => void stop(rule)}>
                            <IconStop size={11} />
                            {t("Stop")}
                          </button>
                        )}
                        <button
                          className="nx-btn nx-btn-ghost nx-btn-xs pointer-coarse:w-11"
                          aria-label={t("More actions for {name}", { name: rule.name })}
                          aria-haspopup="menu"
                          disabled={busy !== null}
                          onClick={(e) => {
                            const rect = e.currentTarget.getBoundingClientRect();
                            setMenu({
                              x: rect.right,
                              y: rect.bottom,
                              title: rule.name,
                              items: [
                                ...(rule.status === "failed"
                                  ? [{ kind: "item" as const, label: t("Clear status"), onSelect: () => void stop(rule) }]
                                  : []),
                                { kind: "item", label: t("Edit"), icon: <IconEdit size={13} />, disabled: rule.status !== "stopped", hint: rule.status !== "stopped" ? t("Stop it and clear its running state before editing") : undefined, onSelect: () => beginEdit(rule) },
                                { kind: "item", label: t("Delete"), icon: <IconTrash size={13} />, danger: true, onSelect: () => void remove(rule) },
                              ],
                            });
                          }}
                        >
                          <span aria-hidden="true">⋯</span>
                        </button>
                      </div>
                    ) : (
                      <div className="flex shrink-0 flex-wrap items-center gap-1">
                        {rule.status === "stopped" || rule.status === "failed" ? (
                          <button className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busy !== null} onClick={() => void start(rule)}>
                            <IconPlay size={11} />
                            {t("Start")}
                          </button>
                        ) : (
                          <button className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busy !== null} onClick={() => void stop(rule)}>
                            <IconStop size={11} />
                            {t("Stop")}
                          </button>
                        )}
                        {rule.status === "failed" && (
                          <button className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busy !== null} onClick={() => void stop(rule)}>
                            {t("Clear status")}
                          </button>
                        )}
                        <button
                          className="nx-btn nx-btn-ghost nx-btn-xs"
                          disabled={busy !== null || rule.status !== "stopped"}
                          title={rule.status !== "stopped" ? t("Stop it and clear its running state before editing") : t("Edit rule")}
                          onClick={() => beginEdit(rule)}
                        >
                          <IconEdit size={11} />
                          {t("Edit")}
                        </button>
                        <button className="nx-btn nx-btn-danger nx-btn-xs" disabled={busy !== null} onClick={() => void remove(rule)}>
                          <IconTrash size={11} />
                          {t("Delete")}
                        </button>
                      </div>
                    )}
                  </div>
                ))
              )}
            </div>
          )}
          {editing && (
            <div
              ref={editFormRef}
              className={compact ? "mt-2 grid grid-cols-2 gap-2 border-t border-neutral-800/60 pt-2" : "mt-2 flex flex-wrap items-center gap-2 border-t border-neutral-800/60 pt-2"}
              onFocus={compact ? (event) => {
                const target = event.target;
                if (target instanceof HTMLInputElement && typeof target.scrollIntoView === "function") {
                  window.setTimeout(() => target.scrollIntoView({ block: "center", behavior: "smooth" }), 250);
                }
              } : undefined}
            >
              <input className={`nx-input nx-input-sm min-w-36 flex-1 ${compact ? "col-span-2" : ""}`} value={name} onChange={(event) => setName(event.target.value)} aria-label={t("Rule name")} placeholder={t("Rule name (optional)")} />
              <input className={`nx-input nx-input-sm font-mono ${compact ? "w-full" : "w-24"}`} value={listenPort} onChange={(event) => setListenPort(event.target.value)} aria-label={t("Rule listen port")} inputMode="numeric" />
              <span className={compact ? "hidden" : "text-neutral-500"}>→</span>
              <input className={`nx-input nx-input-sm min-w-40 flex-1 font-mono ${compact ? "order-last col-span-2" : ""}`} value={targetHost} onChange={(event) => setTargetHost(event.target.value)} aria-label={t("Rule target host")} />
              <input className={`nx-input nx-input-sm font-mono ${compact ? "w-full" : "w-24"}`} value={targetPort} onChange={(event) => setTargetPort(event.target.value)} aria-label={t("Rule target port")} inputMode="numeric" />
              <button className={`nx-btn nx-btn-primary nx-btn-xs ${compact ? "order-last justify-center" : ""}`} disabled={busy !== null} onClick={() => void saveEdit()}>{t("Save edit")}</button>
              <button className={`nx-btn nx-btn-ghost nx-btn-xs ${compact ? "order-last justify-center" : ""}`} disabled={busy !== null} onClick={() => setEditing(null)}>{t("Cancel")}</button>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
