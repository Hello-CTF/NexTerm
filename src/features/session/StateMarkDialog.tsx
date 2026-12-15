import { useEffect, useId, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { assetApi, terminalApi, toAppError } from "../../ipc/commands";
import { stateRuleApi, type StateRuleScreenDTO } from "../../ipc/stateRuleApi";
import { useUi } from "../../app/store";
import { getTerminalTabTitle } from "../../app/terminalViewStore";
import { describeError } from "../../ui/errorText";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { IconRefresh, IconSparkles } from "../../ui/icons";
import { showSettingsSection } from "../settings/settingsNavigation";
import type { StateMarkRequest } from "./stateMarkRequests";
import {
  STATE_RULE_DRAFT_ROWS,
  STATE_RULE_REDACTED_NOTE,
  draftRegionText,
  emptyRuleForm,
  formFromDraft,
  heuristicDraft,
  saveRequestFromForm,
  screenFromSnapshot,
  stateLabel,
  stateRuleTargets,
  type StateRuleDraftForm,
} from "./stateRuleDraft";
import { StateRuleForm, useRuleValidation, type HostOption } from "./StateRuleForm";
import { t } from "../../i18n";

type ScreenState = { status: "loading" } | { status: "error"; message: string } | { status: "ready"; screen: StateRuleScreenDTO };

export function StateMarkDialog({ request, onClose }: { request: StateMarkRequest; onClose: () => void }) {
  const titleId = useId();
  const modalRef = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(true, modalRef);
  const pushToast = useUi((state) => state.pushToast);
  const [screenState, setScreenState] = useState<ScreenState>({ status: "loading" });
  const [form, setForm] = useState<StateRuleDraftForm>(() => ({ ...emptyRuleForm(), state: request.intent === "this_is_it" ? "needs_me" : "idle" }));
  // Set once the user edits the form, so a stray click outside no longer discards their work.
  const [dirty, setDirty] = useState(false);
  const [draftNote, setDraftNote] = useState<string | null>(null);
  const [aiState, setAiState] = useState<{ busy: boolean; error: string | null }>({ busy: false, error: null });
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const aliveRef = useRef(true);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const assetsQuery = useQuery({ queryKey: ["assets"], queryFn: () => assetApi.list(), retry: false });
  const hosts: HostOption[] = (assetsQuery.data ?? []).map((asset) => ({ id: asset.id, name: asset.name }));

  const screen = screenState.status === "ready" ? screenState.screen : null;
  const sent = screen ? draftRegionText(screen) : null;
  const validation = useRuleValidation(form, screen);
  const targets = stateRuleTargets(request.intent, request.current);

  useEffect(() => {
    let current = true;
    terminalApi.snapshot(request.tabId).then(
      (snapshot) => {
        if (!current) return;
        const read = screenFromSnapshot(snapshot, getTerminalTabTitle(request.appTabId));
        setScreenState({ status: "ready", screen: read });
        const draft = heuristicDraft(read, request.intent, request.current);
        if (draft) {
          setForm(formFromDraft(draft, request.assetId));
          setDraftNote(
            draft.redacted
              ? t("The draft quotes the last line of text on the screen. You can have the AI draft a more general rule, or edit it directly. ({STATE_RULE_REDACTED_NOTE}; check the match pattern.)", { STATE_RULE_REDACTED_NOTE })
              : t("The draft quotes the last line of text on the screen. You can have the AI draft a more general rule, or edit it directly."),
          );
        } else {
          setForm((previous) => ({ ...previous, scope: request.assetId ? "host" : "global", assetId: request.assetId ?? "" }));
          setDraftNote(t("There is no text on the screen. Enter the match pattern manually."));
        }
      },
      (cause: unknown) => {
        if (current) setScreenState({ status: "error", message: describeError(cause) });
      },
    );
    return () => {
      current = false;
    };
  }, [request]);

  const askAi = async () => {
    if (!screen || aiState.busy) return;
    setAiState({ busy: true, error: null });
    try {
      const draft = await stateRuleApi.draft(request.intent, request.current, screen);
      if (!aliveRef.current) return;
      // The draft proposes the match; the scope, keys and enabled flag stay as the user set them.
      setForm((previous) => ({
        ...formFromDraft(draft, request.assetId),
        scope: previous.scope,
        assetId: previous.assetId,
        keys: previous.keys,
        enabled: previous.enabled,
      }));
      const note = draft.explanation ? t("AI: {explanation}", { explanation: draft.explanation }) : t("Rule drafted by the AI. Review it before saving.");
      setDraftNote(draft.redacted ? t("{note} ({STATE_RULE_REDACTED_NOTE} before sending.)", { note, STATE_RULE_REDACTED_NOTE }) : note);
      setAiState({ busy: false, error: null });
    } catch (cause) {
      if (!aliveRef.current) return;
      const error = toAppError(cause);
      setAiState({
        busy: false,
        error: error.code === "unsupported" ? t("{message}. You can use the draft above or edit it manually.", { message: error.message }) : error.message,
      });
    }
  };

  const save = async () => {
    if (saving || !validation.result?.valid || validation.pending) return;
    setSaving(true);
    setSaveError(null);
    try {
      await stateRuleApi.save(saveRequestFromForm(form));
      if (!aliveRef.current) return;
      pushToast("success", t("Status rule saved; the same screen will now be displayed according to the rule"));
      onClose();
    } catch (cause) {
      if (aliveRef.current) setSaveError(describeError(cause));
    } finally {
      if (aliveRef.current) setSaving(false);
    }
  };

  const openRules = () => {
    useUi.getState().addTab({ id: "settings", kind: "settings", title: t("Settings"), closable: true });
    showSettingsSection("settings-state-rules");
    onClose();
  };

  const heading = request.intent === "this_is_it" ? t("Mark as needs attention") : t("Status is incorrect");
  const explanation =
    request.intent === "this_is_it"
      ? t("\"{title}\" is shown as \"{value}\", but this screen is waiting for a response. Save a rule so that the same screen is shown as \"Needs attention\" from now on.", { title: request.title, value: stateLabel(request.current) })
      : t("\"{title}\" is shown as \"{value}\", but that status is wrong. Save a rule so that the same screen is shown with the selected status from now on.", { title: request.title, value: stateLabel(request.current) });
  const canSave = Boolean(validation.result?.valid) && !validation.pending && !saving;

  return (
    <div className="nx-overlay" onClick={() => !dirty && onClose()}>
      <div
        ref={modalRef}
        className="nx-modal max-w-[640px]"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => {
          event.stopPropagation();
          if (!layer.isTopmost()) return;
          if (event.key === "Escape" && !event.repeat && !isImeKeyEvent(event)) {
            event.preventDefault();
            onClose();
            return;
          }
          trapOverlayTab(event, modalRef.current);
        }}
      >
        <div className="nx-modal-body flex max-h-[75vh] flex-col gap-3 overflow-y-auto">
          <div>
            <h2 id={titleId} className="text-[14px] font-semibold text-neutral-100">
              {heading}
            </h2>
            <p className="nx-hint mt-1">{explanation}</p>
          </div>
          {screenState.status === "loading" && <div className="nx-hint">{t("Reading screen…")}</div>}
          {screenState.status === "error" && (
            <div className="nx-alert nx-alert-danger text-[12px]" role="alert">
              {t("Unable to read the screen: {message}. You can still fill in the rule manually.", { message: screenState.message })}
            </div>
          )}
          {screen && (
            <details>
              <summary className="cursor-pointer text-[12px] text-neutral-300">{t("What the AI draft will send (the last {STATE_RULE_DRAFT_ROWS} lines of the screen and the title)", { STATE_RULE_DRAFT_ROWS })}</summary>
              <div className="nx-hint mt-1.5 text-[11.5px]">{t("Window title")}</div>
              <pre className="nx-code mt-1 max-h-12 overflow-auto whitespace-pre text-[11px]" data-ai-sent-title>
                {sent?.title || t("(empty)")}
              </pre>
              <div className="nx-hint mt-1.5 text-[11.5px]">{t("End of screen")}</div>
              <pre className="nx-code mt-1 max-h-60 overflow-auto whitespace-pre text-[11px]" data-ai-sent-rows>
                {sent?.rows || t("(empty)")}
              </pre>
            </details>
          )}
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              className="nx-btn nx-btn-outline nx-btn-sm"
              disabled={!screen || aiState.busy}
              onClick={() => void askAi()}
            >
              {aiState.busy ? <IconRefresh size={11} className="animate-spin" /> : <IconSparkles size={11} />}
              {t("Draft with AI")}
            </button>
            <span className="nx-hint text-[11.5px]">{t("The content above will be sent to the current AI model; suspected keys and passwords are masked first.")}</span>
          </div>
          {aiState.error && (
            <div className="nx-alert nx-alert-danger text-[12px]" role="alert" data-ai-draft-error>
              {t("AI draft failed: {error}", { error: aiState.error })}
            </div>
          )}
          {draftNote && <p className="nx-hint text-[11.5px]">{draftNote}</p>}
          <StateRuleForm
            form={form}
            onChange={(next) => {
              setDirty(true);
              setForm(next);
            }} hosts={hosts}
            validation={validation}
            saveError={saveError}
            targets={targets}
          />
        </div>
        <div className="nx-modal-footer">
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm mr-auto" onClick={openRules}>
            {t("Manage status rules")}
          </button>
          <button type="button" className="nx-btn nx-btn-ghost" onClick={onClose}>
            {t("Cancel")}
          </button>
          <button type="button" className="nx-btn nx-btn-primary" disabled={!canSave} onClick={() => void save()}>
            {saving ? t("Saving…") : t("Save rule")}
          </button>
        </div>
      </div>
    </div>
  );
}
