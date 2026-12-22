import { useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import {
  KEYBINDING_ACTIONS,
  bindingConflicts,
  defaultBindingFor,
  captureBindingForAction,
  formatBinding,
  resetAllKeybindings,
  resetKeybinding,
  setKeybinding,
  useKeybindings,
  type CaptureResult,
  type KeybindingAction,
  type KeybindingActionId,
} from "../../app/keybindings";
import { isMac } from "../../app/platform";
import { WEB } from "../../ipc/env";
import { formatKeySequence } from "../terminal/terminalKeys";
import { terminalShortcutConflicts, type TerminalShortcutConflict } from "../terminal/terminalInput/shortcutConflicts";
import { ask } from "../../ui/dialogs";
import { IconClose, IconCommand, IconEdit, IconRefresh } from "../../ui/icons";
import { SyncScopeBadge } from "./SyncScopeBadge";
import { t } from "../../i18n";
import { joinClauses, joinNames, withNote } from "../../ui/listText";

function describeWithheldInput(conflict: TerminalShortcutConflict): string {
  if (conflict.bytes === null) return conflict.meaning ?? t("None (the terminal sends nothing by default)");
  const bytes = formatKeySequence(conflict.bytes);
  return conflict.meaning ? withNote(bytes, conflict.meaning) : bytes;
}

export function ShortcutsCard() {
  const bindings = useKeybindings();
  const [captureFor, setCaptureFor] = useState<KeybindingActionId | null>(null);
  const [captureError, setCaptureError] = useState<string | null>(null);

  const conflicts = bindingConflicts(bindings);
  const terminalConflicts = terminalShortcutConflicts(bindings, isMac(), WEB);
  const conflictPeers = new Map<string, string>();
  for (const conflict of conflicts) {
    const [first, second] = conflict.actions;
    conflictPeers.set(
      first.id,
      joinNames([conflictPeers.get(first.id), withNote(second.label, formatBinding(conflict.bindings[1]))].filter((name): name is string => Boolean(name))),
    );
    conflictPeers.set(
      second.id,
      joinNames([conflictPeers.get(second.id), withNote(first.label, formatBinding(conflict.bindings[0]))].filter((name): name is string => Boolean(name))),
    );
  }

  const startCapture = (id: KeybindingActionId) => {
    setCaptureError(null);
    setCaptureFor(id);
  };

  const resetAll = async () => {
    const ok = await ask(t("Restore all default shortcuts?\nCustom shortcuts will be reset."), { title: t("Reset all to default"), kind: "warning" });
    if (ok) resetAllKeybindings();
  };

  const finishCapture = () => {
    setCaptureFor(null);
    setCaptureError(null);
  };

  const handleCaptureKey = (id: KeybindingActionId, event: ReactKeyboardEvent<HTMLInputElement>) => {
    event.preventDefault();
    event.stopPropagation();
    if (event.repeat) return;
    if (event.key === "Escape") {
      finishCapture();
      return;
    }
    if (event.key === "Backspace" || event.key === "Delete") {
      setKeybinding(id, null);
      finishCapture();
      return;
    }
    const result: CaptureResult = captureBindingForAction(event.nativeEvent, id);
    if (result.kind === "modifier") return;
    if (result.kind === "invalid") {
      setCaptureError(result.reason);
      return;
    }
    setKeybinding(id, result.binding);
    finishCapture();
  };

  const renderRow = (action: KeybindingAction) => {
    if (captureFor === action.id) {
      return (
        <div key={action.id} className="flex flex-col gap-1 text-xs" data-shortcut-row={action.id}>
          <input
            autoFocus
            readOnly
            data-shortcut-capture=""
            className="nx-input nx-input-sm min-w-0 flex-1 font-mono"
            placeholder={t("Press the new shortcut (currently {value})", { value: formatBinding(bindings[action.id]) })}
            aria-label={t("Capture shortcut: {label}", { label: action.label })}
            aria-invalid={captureError ? true : undefined}
            onKeyDown={(event) => handleCaptureKey(action.id, event)}
            onBlur={finishCapture}
          />
          {captureError && (
            <p role="alert" className="text-xs text-red-300">
              {captureError}
            </p>
          )}
        </div>
      );
    }
    const peers = conflictPeers.get(action.id);
    return (
      <div
        key={action.id}
        className="flex items-center gap-2 text-xs text-neutral-400 @max-[479px]:flex-wrap @max-[479px]:gap-y-0.5 @max-[479px]:border-b @max-[479px]:border-neutral-800/50 @max-[479px]:pb-1.5"
        data-shortcut-row={action.id}
      >
        <span className="nx-kbd shrink-0">{formatBinding(bindings[action.id])}</span>
        <span className="min-w-0 flex-1 truncate @max-[479px]:order-first @max-[479px]:basis-full @max-[479px]:whitespace-normal @max-[479px]:break-words" title={action.label}>{action.label}</span>
        {peers && (
          <span className="nx-badge nx-badge-amber shrink-0" title={t("Conflicts with the shortcuts of {peers}", { peers })}>
            {t("Conflict")}
          </span>
        )}
        <button
          type="button"
          className="nx-icon-btn nx-icon-btn-sm shrink-0 @max-[479px]:ml-auto"
          aria-label={t("Change shortcut: {label}", { label: action.label })}
          title={t("Change shortcut")}
          onClick={() => startCapture(action.id)}
        >
          <IconEdit size={11} />
        </button>
        {bindings[action.id] !== null && (
          <button
            type="button"
            className="nx-icon-btn nx-icon-btn-sm shrink-0"
            aria-label={t("Clear shortcut: {label}", { label: action.label })}
            title={t("Clear shortcut")}
            onClick={() => setKeybinding(action.id, null)}
          >
            <IconClose size={11} />
          </button>
        )}
        {bindings[action.id] !== defaultBindingFor(action) && (
          <button
            type="button"
            className="nx-icon-btn nx-icon-btn-sm shrink-0"
            aria-label={t("Restore default shortcut: {label}", { label: action.label })}
            title={t("Restore defaults")}
            onClick={() => resetKeybinding(action.id)}
          >
            <IconRefresh size={11} />
          </button>
        )}
      </div>
    );
  };

  return (
    <section className="nx-card @container">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconCommand size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Shortcuts")}</span>
        <SyncScopeBadge scope="sync" />
        <div className="nx-spacer" />
        <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void resetAll()}>
          <IconRefresh size={11} />
          {t("Reset all to default")}
        </button>
      </div>
      <p className="nx-hint mb-3.5">
        {t("Click the edit icon, then press a key combination; Esc cancels and Backspace clears. The web version cannot intercept key combinations reserved by the browser.")}
      </p>
      <div className="grid grid-cols-1 gap-x-6 gap-y-1.5 @min-[640px]:grid-cols-2">
        {KEYBINDING_ACTIONS.map(renderRow)}
      </div>
      {conflicts.length > 0 && (
        <p className="mt-2 text-[11px] text-amber-300">
          {t("{length} conflicts: {join}. When shortcuts match, the action listed first wins.", { length: conflicts.length, join: joinClauses(conflicts
            .map(
              (conflict) =>
                t("{label} ({value}) overlaps {label2} ({value2})", { label: conflict.actions[0].label, value: formatBinding(conflict.bindings[0]), label2: conflict.actions[1].label, value2: formatBinding(conflict.bindings[1]) }),
            )) })}{" "}
          {t("Custom shortcuts take priority over built-in defaults.")}
        </p>
      )}
      {terminalConflicts.length > 0 && (
        <div className="mt-4 border-t border-neutral-800/60 pt-3.5" data-testid="terminal-shortcut-conflicts">
          <div className="text-[12.5px] text-neutral-200">{t("Conflicts with terminal keys")}</div>
          <p className="nx-hint mt-0.5 mb-2">
            {t("With the terminal focused, these keys are handled by the app and never reach the program. To pass one through, clear or change its shortcut.")}
          </p>
          <div className="overflow-x-auto">
            <table className="nx-table text-[11.5px]" aria-label={t("Conflicts with terminal keys")}>
              <thead>
                <tr>
                  <th scope="col">{t("Keys")}</th>
                  <th scope="col">{t("App actions")}</th>
                  <th scope="col">{t("Received by the terminal program by default")}</th>
                </tr>
              </thead>
              <tbody>
                {terminalConflicts.map((conflict) => (
                  <tr key={conflict.chord} data-terminal-conflict={conflict.action.id}>
                    <td className="whitespace-nowrap font-mono">{conflict.chord}</td>
                    <td>{conflict.action.label}</td>
                    <td>{describeWithheldInput(conflict)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
      <p className="nx-hint mt-3 border-t border-neutral-800/60 pt-2 text-[11px]">
        {t("The run shortcut in the SQL editor is fixed to Ctrl+Enter and is not listed here.")}
      </p>
    </section>
  );
}
