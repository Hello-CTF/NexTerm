import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { assetApi, localFileApi, terminalApi } from "../../ipc/commands";
import { logTailApi } from "../../ipc/logTailApi";
import { WEB } from "../../ipc/env";
import { pickBrowserFile, saveBrowserBlob } from "../../ipc/webFiles";
import {
  stateRuleApi,
  type StateRuleDTO,
  type StateRuleHelperStatusDTO,
  type StateRuleScreenDTO,
} from "../../ipc/stateRuleApi";
import { useUi, useWorkspaceList } from "../../app/store";
import { useSyncedRefresh } from "../../app/syncedRefresh";
import { getTerminalTabTitle } from "../../app/terminalViewStore";
import { ask, discardStaged, finishSave, pickLocalFile, pickSavePath } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import {
  IconArrowDown,
  IconArrowUp,
  IconDownload,
  IconEdit,
  IconFlag,
  IconPlus,
  IconRefresh,
  IconTrash,
  IconUpload,
  IconXCircle,
} from "../../ui/icons";
import { useHostLabeler } from "../hosts/hostLabel";
import { StateRuleForm, useRuleValidation, type HostOption } from "../session/StateRuleForm";
import {
  emptyRuleForm,
  formFromRule,
  parseRuleFile,
  saveRequestFromForm,
  screenFromSnapshot,
  stateLabel,
  type StateRuleDraftForm,
} from "../session/stateRuleDraft";
import { t } from "../../i18n";
import { joinNames, labeled } from "../../ui/listText";

// A rules file holds at most 64 short rules; anything larger is not one.
const IMPORT_MAX_BYTES = 1 << 20;

function decodeBase64Text(base64: string): string {
  const binary = atob(base64);
  return new TextDecoder().decode(Uint8Array.from(binary, (char) => char.charCodeAt(0)));
}

// The built-in local device (store.BuiltinLocalAssetID), which runs the local helper.

const STATUS_LABELS: Record<string, string> = {
  applied: t("In effect"),
  pending: t("Waiting to connect"),
  failed: t("Apply failed"),
};

interface TerminalChoice {
  appTabId: string;
  tabId: string;
  label: string;
}

// openTerminalChoices lists the terminal tabs whose screen a rule can be tested on.
function useTerminalChoices(): TerminalChoice[] {
  const workspaces = useWorkspaceList();
  return useMemo(() => {
    const choices: TerminalChoice[] = [];
    for (const workspace of workspaces) {
      for (const pane of workspace.panes) {
        for (const tab of pane.tabs) {
          if (tab.kind !== "terminal" || !tab.tabId || tab.dead || tab.exited) continue;
          choices.push({ appTabId: tab.id, tabId: tab.tabId, label: `${workspace.title} / ${tab.title}` });
        }
      }
    }
    return choices;
  }, [workspaces]);
}

// RuleScreenPicker reads the screen of a chosen terminal tab for the rule test.
function RuleScreenPicker({ onScreen }: { onScreen: (screen: StateRuleScreenDTO | null) => void }) {
  const choices = useTerminalChoices();
  const [selected, setSelected] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const chosen = choices.find((choice) => choice.appTabId === selected) ?? null;

  const read = async () => {
    if (!chosen) return;
    setBusy(true);
    setError(null);
    try {
      const snapshot = await terminalApi.snapshot(chosen.tabId);
      onScreen(screenFromSnapshot(snapshot, getTerminalTabTitle(chosen.appTabId)));
    } catch (cause) {
      setError(describeError(cause));
      onScreen(null);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-1.5">
      <div className="nx-setting-label">{t("Test on the terminal screen")}</div>
      <div className="flex flex-wrap items-center gap-2">
        <Select
          className="min-w-0 flex-1"
          ariaLabel={t("Choose the terminal to test")}
          value={selected}
          onChange={(value) => {
            setSelected(value);
            onScreen(null);
          }}
          options={[
            { value: "", label: choices.length === 0 ? t("No open terminals") : t("Choose terminal…") },
            ...choices.map((choice) => ({ value: choice.appTabId, label: choice.label })),
          ]}
        />
        <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={!chosen || busy} onClick={() => void read()}>
          {busy ? <IconRefresh size={11} className="animate-spin" /> : <IconRefresh size={11} />}
          {t("Read screen and test")}
        </button>
      </div>
      {error && (
        <div className="nx-alert nx-alert-danger text-[12px]" role="alert">
          {t("Unable to read the screen: {error}", { error })}
        </div>
      )}
    </div>
  );
}

function RuleEditor({
  initial,
  asNew = false,
  hosts,
  hostLabel,
  onSaved,
  onCancel,
}: {
  initial: StateRuleDraftForm;
  // Saves the form as a new rule: the one it was opened for no longer exists.
  asNew?: boolean;
  hosts: readonly HostOption[];
  hostLabel: (id: string | undefined) => string;
  onSaved: (rule: StateRuleDTO) => void;
  onCancel: () => void;
}) {
  const [form, setForm] = useState(initial);
  const [screen, setScreen] = useState<StateRuleScreenDTO | null>(null);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const validation = useRuleValidation(form, screen);
  const canSave = Boolean(validation.result?.valid) && !validation.pending && !saving;

  const save = async () => {
    if (!canSave) return;
    setSaving(true);
    setSaveError(null);
    try {
      onSaved(await stateRuleApi.save(saveRequestFromForm(asNew ? { ...form, id: undefined } : form)));
    } catch (cause) {
      setSaveError(describeError(cause));
      setSaving(false);
    }
  };

  return (
    <div className="flex flex-col gap-3 rounded-md border border-[var(--nx-border)] p-3" data-rule-editor>
      <StateRuleForm form={form} onChange={setForm} hosts={hosts} hostLabel={hostLabel} validation={validation} saveError={saveError} />
      <RuleScreenPicker onScreen={setScreen} />
      <div className="flex justify-end gap-2">
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={onCancel}>
          {t("Cancel")}
        </button>
        <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" disabled={!canSave} onClick={() => void save()}>
          {saving ? t("Saving…") : t("Save")}
        </button>
      </div>
    </div>
  );
}

export function SessionRulesCard() {
  const pushToast = useUi((state) => state.pushToast);
  const [rules, setRules] = useState<StateRuleDTO[] | null>(null);
  const [statuses, setStatuses] = useState<StateRuleHelperStatusDTO[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [query, setQuery] = useState("");
  // "new" for the create form, the rule as it was opened for an edit, null when no editor is open.
  const [editing, setEditing] = useState<"new" | StateRuleDTO | null>(null);
  const aliveRef = useRef(true);
  const loadGenRef = useRef(0);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const assetsQuery = useQuery({ queryKey: ["assets"], queryFn: () => assetApi.list(), retry: false });
  const hosts: HostOption[] = useMemo(
    () => (assetsQuery.data ?? []).map((asset) => ({ id: asset.id, name: asset.name })),
    [assetsQuery.data],
  );
  const hostName = useHostLabeler();

  const reload = useCallback(async () => {
    const gen = ++loadGenRef.current;
    setLoading(true);
    try {
      const [list, status] = await Promise.all([stateRuleApi.list(), stateRuleApi.status()]);
      if (!aliveRef.current || gen !== loadGenRef.current) return;
      setRules(list);
      setStatuses(status);
      setError(null);
    } catch (cause) {
      if (!aliveRef.current || gen !== loadGenRef.current) return;
      setError(describeError(cause));
    } finally {
      if (aliveRef.current && gen === loadGenRef.current) setLoading(false);
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [reload]);
  useSyncedRefresh(() => void reload());

  // run performs one change and reloads, so the list and the push status always show the stored result.
  const run = async (action: () => Promise<unknown>, failure: string) => {
    if (busy) return;
    setBusy(true);
    try {
      await action();
    } catch (cause) {
      if (aliveRef.current) setError(labeled(failure, describeError(cause)));
    } finally {
      if (aliveRef.current) setBusy(false);
      await reload();
    }
  };

  const toggle = (rule: StateRuleDTO) =>
    void run(() => stateRuleApi.save(saveRequestFromForm({ ...formFromRule(rule), enabled: !rule.enabled })), t("Switch failed"));

  const move = (index: number, step: -1 | 1) => {
    if (!rules) return;
    const order = rules.map((rule) => rule.id);
    const target = index + step;
    if (target < 0 || target >= order.length) return;
    [order[index], order[target]] = [order[target], order[index]];
    void run(() => stateRuleApi.reorder(order), t("Failed to reorder"));
  };

  const remove = async (rule: StateRuleDTO) => {
    const ok = await ask(t("Delete the status rule \"{name}\"?", { name: rule.name }), { title: t("Delete status rule"), kind: "warning" });
    if (!ok) return;
    await run(async () => {
      await stateRuleApi.delete(rule.id);
      setEditing((current) => (current !== null && current !== "new" && current.id === rule.id ? null : current));
    }, t("Delete failed"));
  };

  const exportRules = async () => {
    try {
      const file = await stateRuleApi.export();
      const text = `${JSON.stringify(file, null, 2)}\n`;
      if (WEB) {
        await saveBrowserBlob("nexterm-state-rules.json", new Blob([text], { type: "application/json" }));
        pushToast("success", t("Exported {length} status rules", { length: file.rules.length }));
      } else {
        const path = await pickSavePath("nexterm-state-rules.json");
        if (!path) return;
        const saved = await logTailApi.save(path, text);
        pushToast("success", t("Exported {length} status rules to {path}", { length: file.rules.length, path: (await finishSave(path, "nexterm-state-rules.json")) ?? saved.path }));
      }
    } catch (cause) {
      setError(t("Export failed: {value}", { value: describeError(cause) }));
    }
  };

  const importRules = async () => {
    let text: string | null;
    try {
      if (WEB) {
        const file = await pickBrowserFile(".json,application/json");
        text = file ? await file.text() : null;
      } else {
        const path = await pickLocalFile();
        try {
          text = path ? decodeBase64Text((await localFileApi.read(path, IMPORT_MAX_BYTES)).contentBase64) : null;
        } finally {
          if (path) await discardStaged(path).catch(() => undefined);
        }
      }
    } catch (cause) {
      setError(t("Import failed: {value}", { value: describeError(cause) }));
      return;
    }
    if (!text?.trim()) return;
    let parsed;
    try {
      parsed = parseRuleFile(text);
    } catch (cause) {
      setError(t("Import failed: {value}", { value: describeError(cause) }));
      return;
    }
    await run(async () => {
      const result = await stateRuleApi.import(parsed);
      pushToast("success", t("Import complete: {created} added, {updated} updated, {unchanged} unchanged", { created: result.created, updated: result.updated, unchanged: result.unchanged }));
    }, t("Import failed"));
  };

  const q = query.trim().toLowerCase();
  // The rule being edited stays in the list, whatever the search or a sync does, so its unsaved changes stay too.
  const edited = editing === "new" ? null : editing;
  const editedGone = !!edited && !!rules && !rules.some((rule) => rule.id === edited.id);
  const visible = [...(rules ?? []), ...(editedGone ? [edited] : [])]
    .map((rule, index) => ({ rule, index }))
    .filter(({ rule }) => !q || rule.id === edited?.id || [rule.name, rule.pattern, stateLabel(rule.state), hostName(rule.assetId)].some((text) => text.toLowerCase().includes(q)));
  const sortable = !q;

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconFlag size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Status rules")}</span>
        {rules && <span className="nx-badge">{t("{length} entries", { length: rules.length })}</span>}
        <div className="nx-spacer" />
        {rules && rules.length > 0 && (
          <input
            className="nx-input nx-input-sm w-full sm:w-40"
            aria-label={t("Search status rules")}
            placeholder={t("Search name / pattern")}
            value={query}
            onChange={(event) => setQuery(event.target.value)}
          />
        )}
        <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => void reload()}>
          <IconRefresh size={11} className={loading ? "animate-spin" : undefined} />
          {t("Refresh")}
        </button>
      </div>
      <p className="nx-hint mb-3">
        {t("When the bottom of the screen or the window title matches a rule, the session shows as needs attention, running, idle or just finished. Rules are checked in order, the first match wins, and host rules beat global ones. The persistent terminal component runs them on each host. Pick \"Wrong status\" or \"This needs attention\" in the tab menu to draft a rule from the current screen.")}
      </p>

      {error && (
        <div className="nx-alert nx-alert-danger mb-2 flex items-start gap-2 text-[12px]" role="alert">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{error}</span>
        </div>
      )}

      <div className="mb-3 flex flex-wrap gap-2" data-setting="state-rules-import">
        <button className="nx-btn nx-btn-outline nx-btn-sm" disabled={editing !== null} onClick={() => setEditing("new")}>
          <IconPlus size={11} />
          {t("New rule")}
        </button>
        <button className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy} onClick={() => void importRules()}>
          <IconUpload size={11} />
          {t("Import")}
        </button>
        <button className="nx-btn nx-btn-ghost nx-btn-sm" disabled={!rules || rules.length === 0} onClick={() => void exportRules()}>
          <IconDownload size={11} />
          {t("Export")}
        </button>
      </div>

      {editing === "new" && (
        <div className="mb-3">
          <RuleEditor
            initial={emptyRuleForm()}
            hosts={hosts}
            hostLabel={hostName}
            onCancel={() => setEditing(null)}
            onSaved={() => {
              setEditing(null);
              pushToast("success", t("Status rule saved"));
              void reload();
            }}
          />
        </div>
      )}

      {rules === null ? (
        !error && <div className="nx-hint py-2 text-[12px]">{t("Reading…")}</div>
      ) : rules.length === 0 && !editedGone ? (
        <div className="nx-hint py-2 text-[12px]">{t("No status rules.")}</div>
      ) : (
        <ol className="flex flex-col gap-1.5" aria-label={t("Status rules")}>
          {visible.map(({ rule, index }) => (
            <li key={rule.id} data-rule-id={rule.id}>
              {editedGone && rule.id === edited?.id ? (
                <div className="nx-hint text-[12px]" role="status">
                  {t("The rule \"{name}\" was deleted elsewhere. Saving adds it again as a new rule.", { name: rule.name })}
                </div>
              ) : (
              <div className="flex items-start gap-2">
                <input
                  type="checkbox"
                  className="mt-1 h-4 w-4 shrink-0"
                  aria-label={t("Enable {name}", { name: rule.name })}
                  checked={rule.enabled}
                  disabled={busy}
                  onChange={() => toggle(rule)}
                />
                <div className="min-w-0 flex-1">
                  <div className={`flex flex-wrap items-baseline gap-x-2 text-[12.5px] ${rule.enabled ? "text-neutral-200" : "text-neutral-500"}`}>
                    <span className="min-w-0 truncate">{rule.name}</span>
                    <span className="nx-badge">{stateLabel(rule.state)}</span>
                    <span className="nx-hint shrink-0">
                      {rule.scope === "host" ? t("{value} only", { value: hostName(rule.assetId) }) : t("All hosts")} ·{" "}
                      {rule.region === "title" ? t("Window title") : t("Bottom {count} lines", { count: rule.lines ?? 5 })}
                    </span>
                  </div>
                  <div className="truncate font-mono text-[11px] text-neutral-500" title={rule.pattern}>
                    {rule.pattern}
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-0.5">
                  <button
                    className="nx-icon-btn"
                    aria-label={t("Move {name} up", { name: rule.name })}
                    disabled={!sortable || busy || index === 0}
                    onClick={() => move(index, -1)}
                  >
                    <IconArrowUp size={12} />
                  </button>
                  <button
                    className="nx-icon-btn"
                    aria-label={t("Move {name} down", { name: rule.name })}
                    disabled={!sortable || busy || index === rules.length - 1}
                    onClick={() => move(index, 1)}
                  >
                    <IconArrowDown size={12} />
                  </button>
                  <button
                    className="nx-icon-btn"
                    aria-label={t("Edit {name}", { name: rule.name })}
                    disabled={editing !== null}
                    onClick={() => setEditing(rule)}
                  >
                    <IconEdit size={12} />
                  </button>
                  <button className="nx-icon-btn" aria-label={t("Delete {name}", { name: rule.name })} disabled={busy} onClick={() => void remove(rule)}>
                    <IconTrash size={12} />
                  </button>
                </div>
              </div>
              )}
              {edited?.id === rule.id && (
                <div className="mt-2">
                  <RuleEditor
                    initial={formFromRule(rule)}
                    asNew={editedGone}
                    hosts={hosts}
                    hostLabel={hostName}
                    onCancel={() => setEditing(null)}
                    onSaved={() => {
                      setEditing(null);
                      pushToast("success", t("Status rule saved"));
                      void reload();
                    }}
                  />
                </div>
              )}
            </li>
          ))}
          {visible.length === 0 && <li className="nx-hint py-2 text-[12px]">{t("No matching rules.")}</li>}
        </ol>
      )}
      {!sortable && rules && rules.length > 1 && <p className="nx-hint mt-2 text-[11.5px]">{t("Clear the search to reorder.")}</p>}

      <div className="mt-4">
        <div className="nx-setting-label mb-1.5" data-setting="state-rules-status">{t("Rule status per host")}</div>
        {statuses.length === 0 ? (
          <p className="nx-hint text-[12px]">{t("No host uses persistent terminals yet.")}</p>
        ) : (
          <ul className="flex flex-col gap-1" aria-label={t("Rule status per host")}>
            {statuses.map((status) => (
              <li key={status.assetId} className="flex flex-wrap items-baseline gap-x-2 text-[12px]" data-status={status.status}>
                <span className="text-neutral-200">{hostName(status.assetId)}</span>
                <span className={status.status === "applied" ? "text-green-500" : status.status === "failed" ? "text-red-400" : "text-neutral-400"}>
                  {STATUS_LABELS[status.status] ?? status.status}
                </span>
                {status.skipped && status.skipped.length > 0 && (
                  <span className="text-[var(--nx-fg-warning)]">
                    {t("Skipped invalid rules: {join}", { join: joinNames(status.skipped.map((id) => rules?.find((rule) => rule.id === id)?.name ?? id)) })}
                  </span>
                )}
                {status.error && status.status !== "applied" && <span className="nx-hint break-all">{status.error}</span>}
              </li>
            ))}
          </ul>
        )}
      </div>
    </section>
  );
}
