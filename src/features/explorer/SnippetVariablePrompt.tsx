import {
  useCallback,
  useId,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { IconXCircle } from "../../ui/icons";
import type { SnippetVariable, SnippetVariableValues } from "./snippetVariables";
import { t } from "../../i18n";

export function SnippetVariablePrompt({
  title,
  variables,
  onSubmit,
  onCancel,
}: {
  title: string;
  variables: readonly SnippetVariable[];
  onSubmit: (values: SnippetVariableValues) => void;
  onCancel: () => void;
}) {
  const [values, setValues] = useState<Record<string, string>>(() =>
    Object.fromEntries(variables.map((variable) => [variable.name, variable.defaultValue ?? ""])),
  );
  const [error, setError] = useState<string | null>(null);
  const modalRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const formId = useId();
  const layer = useOverlayFocus(true, modalRef, {
    initialFocus: () => modalRef.current?.querySelector<HTMLElement>("input, textarea") ?? null,
  });

  const submit = (event: FormEvent) => {
    event.preventDefault();
    const missing = variables.find((variable) => variable.required && values[variable.name]?.length === 0);
    if (missing) {
      setError(t("The required variable \"{name}\" cannot be empty", { name: missing.name }));
      return;
    }
    onSubmit(values);
  };

  const onModalKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    event.stopPropagation();
    if (!layer.isTopmost()) return;
    if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
      event.preventDefault();
      onCancel();
      return;
    }
    trapOverlayTab(event, modalRef.current);
  };

  return createPortal(
    <div
      className="nx-overlay"
      onClick={(event) => {
        event.stopPropagation();
        onCancel();
      }}
    >
      <div
        ref={modalRef}
        className="nx-modal flex nx-modal-sm flex-col"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={onModalKeyDown}
      >
        <div className="nx-modal-header shrink-0">
          <span id={titleId} className="text-[13px] font-semibold text-neutral-100">{title}</span>
        </div>
        <form className="flex min-h-0 flex-col" noValidate onSubmit={submit}>
          <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
            <p className="nx-hint mb-3">{t("Variable values are substituted into the command as is; built-in asset variables automatically use the current target's value.")}</p>
            {variables.map((variable, index) => {
              const inputId = `${formId}-${index}`;
              const value = values[variable.name] ?? "";
              return (
                <div className="nx-form-row" key={variable.name}>
                  <label className="nx-label" htmlFor={inputId}>
                    {variable.name}
                    <span className="ml-1.5 font-normal text-neutral-500">
                      {variable.required ? t("Required") : t("Optional")}{variable.multiline ? t(" · Multiline") : ""}
                    </span>
                  </label>
                  {variable.multiline ? (
                    <textarea
                      id={inputId}
                      className="nx-textarea font-mono text-[11.5px]"
                      rows={4}
                      value={value}
                      required={variable.required}
                      aria-label={t("Variable {name}", { name: variable.name })}
                      onChange={(event) => {
                        setValues((current) => ({ ...current, [variable.name]: event.target.value }));
                        setError(null);
                      }}
                    />
                  ) : (
                    <input
                      id={inputId}
                      className="nx-input font-mono text-xs"
                      value={value}
                      required={variable.required}
                      aria-label={t("Variable {name}", { name: variable.name })}
                      onChange={(event) => {
                        setValues((current) => ({ ...current, [variable.name]: event.target.value }));
                        setError(null);
                      }}
                    />
                  )}
                </div>
              );
            })}
            {error && (
              <div role="alert" className="mb-2 flex items-center gap-1.5 text-[12px] text-red-400">
                <IconXCircle size={13} /> {error}
              </div>
            )}
          </div>
          <div className="nx-modal-footer shrink-0">
            <button type="button" className="nx-btn nx-btn-ghost" onClick={onCancel}>{t("Cancel")}</button>
            <button type="submit" className="nx-btn nx-btn-primary">{t("Continue")}</button>
          </div>
        </form>
      </div>
    </div>,
    document.body,
  );
}

type PromptRequest = {
  id: number;
  title: string;
  variables: readonly SnippetVariable[];
  resolve: (values: SnippetVariableValues | null) => void;
};

export function useSnippetVariablePrompt(): {
  promptForValues: (title: string, variables: readonly SnippetVariable[]) => Promise<SnippetVariableValues | null>;
  promptElement: ReactNode;
  prompting: boolean;
} {
  const queueRef = useRef<PromptRequest[]>([]);
  const [active, setActive] = useState<PromptRequest | null>(null);
  const nextId = useRef(0);
  const promptForValues = useCallback((title: string, variables: readonly SnippetVariable[]) => {
    if (variables.length === 0) return Promise.resolve<SnippetVariableValues>({});
    // Concurrent callers queue FIFO: a later prompt never overwrites an unanswered one.
    return new Promise<SnippetVariableValues | null>((resolve) => {
      nextId.current += 1;
      const request: PromptRequest = { id: nextId.current, title, variables, resolve };
      queueRef.current = [...queueRef.current, request];
      setActive((current) => current ?? request);
    });
  }, []);

  const finish = (values: SnippetVariableValues | null) => {
    const [head, ...rest] = queueRef.current;
    queueRef.current = rest;
    head?.resolve(values);
    setActive(rest[0] ?? null);
  };

  return {
    promptForValues,
    prompting: active !== null,
    promptElement: active ? (
      <SnippetVariablePrompt
        key={active.id}
        title={active.title}
        variables={active.variables}
        onSubmit={finish}
        onCancel={() => finish(null)}
      />
    ) : null,
  };
}
