import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { modelApi, type ModelProfilesView } from "../../../ipc/commands";
import { IconAlert, IconArrowDown, IconRefresh, IconBot, IconShield, IconInfo, IconList } from "../../../ui/icons";
import { useUi } from "../../../app/store";
import { PLAN_EXECUTE_MESSAGE, confirmTitle, toolLabel, CONFIRM_HELP, permanentScopeText, interceptionRuleFromCard } from "./aiSidebarShared";
import { CONFIRM_ACTION_LABELS, CONFIRM_ALWAYS_BLOCK_LABEL } from "./aiConfirmLabels";
import { ChatBubble, ConfirmBody, ProductionEnvironmentChallenge, ToolGroupSummary } from "./AiMessageBubbles";
import { type ToolGroup, groupToolRuns, pendingConfirmCallIds, toolNeedsAttention } from "../toolGroups";
import { ChooseModel, needsModelChoice, ReceivedModel } from "../ChooseModel";
import { useChatModelChoice } from "../chatModelChoice";
import type { AiChatCtx } from "./aiChatCtx";
import type { ChatItem, ConfirmItem } from "../conversation";
import { continuableOutcomeId, useContinueRun } from "./continueRun";
import { t as tr, translateMessage } from "../../../i18n";
import { labeled } from "../../../ui/listText";

// Without a model the composer cannot work, so the panel says so and offers the next step: adding one in an empty
// conversation, or choosing one of those that arrived by sync, which older conversations need as well.
function NoModelHint({ tabKey, empty, onConfigure }: { tabKey: string; empty: boolean; onConfigure: () => void }) {
  const revision = useUi((s) => s.modelProfilesRevision);
  const choice = useChatModelChoice(tabKey);
  const [view, setView] = useState<ModelProfilesView | null>(null);
  const shown = useRef(false);
  useEffect(() => {
    let alive = true;
    Promise.resolve(modelApi.overview()).then(
      (next) => {
        // In a conversation the hint is the exception: without one before or now there is nothing to draw again.
        const hint = !!next?.profiles && (empty || needsModelChoice(next) || next.profiles.some(({ received }) => received));
        if (!alive || (!hint && !shown.current)) return;
        shown.current = hint;
        setView(hint ? next : null);
      },
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [revision, empty]);
  const chosen = view?.profiles.find(({ id }) => id === choice);
  if (needsModelChoice(view) && !chosen) return <ChooseModel profiles={view?.profiles ?? []} />;
  if (chosen?.received) return <ReceivedModel profile={chosen} activeId={view?.activeId} />;
  if (!empty || view?.profiles.length !== 0) return null;
  return (
    <div className="flex flex-col items-center gap-2">
      <div className="text-xs text-amber-300">{tr("No model is configured, so the AI cannot answer for now.")}</div>
      <button className="nx-btn nx-btn-primary nx-btn-xs" onClick={onConfigure}>
        {tr("Add model")}
      </button>
    </div>
  );
}

// While the approval card is open it is the only place a pending call appears: the card names the tool, shows the
// action and the reason, and holds the decision. The call's own bubble and its "waiting" record return once the card
// is resolved, carrying the result and the decision.
function shownByConfirmCard(item: ChatItem, card: ConfirmItem | null): boolean {
  if (!card) return false;
  if (item.role === "confirm") return item.id === card.id;
  return item.role === "tool" && card.callId !== "" && item.callId === card.callId && item.attempt === card.attempt && item.summary === undefined;
}

export function AiChatMessageStream({ ctx }: { ctx: AiChatCtx }) {
  const { setScrollEl, messageWindowStart, loadOlderMessages, conv, conversationError, conversationIdRef, restoreConversation, virtual, activeMatchIndex, busy, handleApprovePlan, handleRetryRun, handleEditResend, submittingCardId, confirmCard, confirmCardRef, confirm, productionNames, handleProductionState, productionBlocked, questionCard, answer, questionInput, setQuestionInput, follow, setModelPanelOpen } = ctx;
  const continueRun = useContinueRun(ctx);
  const continuableId = useMemo(() => continuableOutcomeId(conv.items), [conv.items]);
  const groupAt = useMemo(() => {
    const out = new Map<number, ToolGroup>();
    for (const group of groupToolRuns(conv.items)) {
      for (let index = group.start; index < group.end; index++) out.set(index, group);
    }
    return out;
  }, [conv.items]);
  const pendingConfirms = useMemo(() => pendingConfirmCallIds(conv.items), [conv.items]);
  const [expandedGroups, setExpandedGroups] = useState<ReadonlySet<string>>(() => new Set());
  const toggleGroup = useCallback((key: string) => {
    setExpandedGroups((prev) => {
      const next = new Set(prev);
      if (!next.delete(key)) next.add(key);
      return next;
    });
  }, []);
  return (
    <>
      <div className="relative min-h-0 flex-1 overflow-hidden">
        <div
          ref={setScrollEl}
          role="log"
          aria-label={tr("AI conversation history")}
          className="h-full overflow-y-auto p-3"
        >
          {messageWindowStart > 0 && (
            <div className="mb-2 flex justify-center">
              <button className="nx-btn nx-btn-ghost nx-btn-xs" onClick={loadOlderMessages}>
                {tr("Load earlier messages")}
              </button>
            </div>
          )}
          {conv.items.length === 0 && conversationError && (
            <div className="flex flex-col items-center gap-3 px-2 pt-10 text-center">
              <span className="nx-empty-icon">
                <IconAlert size={19} />
              </span>
              <div className="text-xs text-red-300">{tr("Could not open this conversation: {conversationError}", { conversationError })}</div>
              <button
                className="nx-btn nx-btn-outline nx-btn-xs"
                onClick={() => {
                  const id = conversationIdRef.current;
                  if (id) void restoreConversation(id);
                }}
              >
                <IconRefresh size={11} />
                {tr("Retry")}
              </button>
            </div>
          )}
          {conv.items.length === 0 && !conversationError && (
            <div className="flex flex-col items-center gap-3 px-2 pt-10 text-center">
              <span className="nx-empty-icon">
                <IconBot size={19} />
              </span>
              <div className="text-xs text-neutral-400">{tr("Type below to start a new conversation.")}</div>
              <NoModelHint tabKey={ctx.tabKey} empty onConfigure={() => setModelPanelOpen(true)} />
            </div>
          )}
          {conv.items.length > 0 && !busy && <div className="sticky top-0 z-10 mb-2 max-h-48 overflow-y-auto bg-neutral-900 empty:hidden"><NoModelHint tabKey={ctx.tabKey} empty={false} onConfigure={() => setModelPanelOpen(true)} /></div>}
          {virtual.range.padTop > 0 && (
            <div style={{ height: virtual.range.padTop }} aria-hidden="true" />
          )}
          {conv.items.slice(virtual.range.start, virtual.range.end).map((item, i) => {
            const index = virtual.range.start + i;
            const planApproved =
              item.role === "plan" &&
              conv.items.some((candidate, candidateIndex) => candidateIndex > index && candidate.role === "user" && candidate.text.trim() === PLAN_EXECUTE_MESSAGE);
            // A folded run hides its finished calls; a call the user must see or act on, and the current search
            // match, stay in place below the summary.
            const group = groupAt.get(index);
            const expanded = group ? expandedGroups.has(group.key) : true;
            const showSummary = group !== undefined && index === group.start;
            const showItem =
              !shownByConfirmCard(item, confirmCard) &&
              (expanded ||
                index === activeMatchIndex ||
                (item.role === "tool" && toolNeedsAttention(item, pendingConfirms)));
            if (!showItem && !showSummary) {
              return (
                <div
                  key={item.id}
                  data-conversation-index={index}
                  data-index={index}
                  ref={virtual.measureRef}
                />
              );
            }
            const bubble = showItem ? (
              <ChatBubble
                item={item}
                streaming={busy && index === conv.items.length - 1}
                planApproved={planApproved}
                onApprovePlan={handleApprovePlan}
                onRetry={handleRetryRun}
                onContinue={!busy && item.id === continuableId ? continueRun : undefined}
                onEdit={handleEditResend}
              />
            ) : null;
            return (
              <div
                key={item.id}
                data-conversation-index={index}
                data-index={index}
                ref={virtual.measureRef}
                className={
                  [
                    i > 0 ? "mt-2.5" : null,
                    index === activeMatchIndex ? "rounded-xl ring-2 ring-amber-400/70" : null,
                  ]
                    .filter(Boolean)
                    .join(" ") || undefined
                }
              >
                {showSummary && group ? (
                  <>
                    <ToolGroupSummary group={group} expanded={expanded} onToggle={toggleGroup} />
                    {bubble ? <div className="mt-2.5">{bubble}</div> : null}
                  </>
                ) : (
                  bubble
                )}
              </div>
            );
          })}
          {virtual.range.padBottom > 0 && (
            <div style={{ height: virtual.range.padBottom }} aria-hidden="true" />
          )}
          {confirmCard && (
            <div
              ref={confirmCardRef}
              tabIndex={-1}
              role="group"
              aria-label={labeled(confirmTitle(confirmCard.risk), toolLabel(confirmCard.tool))}
              aria-describedby={`ai-confirm-help-${confirmCard.id}`}
              className={`${confirmCard.risk === "danger" ? "nx-alert nx-alert-danger" : "nx-alert"} mt-2.5 outline-none`}
              onPointerDown={(event) => {
                delete event.currentTarget.dataset.autoFocused;
              }}
              onBlur={(event) => {
                if (event.target === event.currentTarget) delete event.currentTarget.dataset.autoFocused;
              }}
              onKeyDown={(event) => {
                if (event.key !== "Escape") return;
                // Focus the card took by itself (useChatRunSession) is not the user choosing to answer it, so the key
                // goes on to whatever else handles Escape.
                if (event.target === event.currentTarget && event.currentTarget.dataset.autoFocused !== undefined) return;
                event.preventDefault();
                event.stopPropagation();
                void confirm("deny");
              }}
            >
              <div className="mb-1.5 flex items-center gap-1.5 font-semibold">
                <IconShield size={13} className="shrink-0" />
                <span className="min-w-0 truncate">{confirmTitle(confirmCard.risk)}</span>
                <span className="nx-spacer" />
                <span className={confirmCard.risk === "danger" ? "nx-badge nx-badge-red" : "nx-badge nx-badge-amber"}>
                  {toolLabel(confirmCard.tool)}
                </span>
                <span
                  className="shrink-0 cursor-help text-neutral-500"
                  title={CONFIRM_HELP}
                  aria-label={tr("Authorization notes")}
                  role="img"
                >
                  <IconInfo size={12} />
                </span>
                <span id={`ai-confirm-help-${confirmCard.id}`} hidden>
                  {CONFIRM_HELP}
                </span>
              </div>
              <ConfirmBody card={confirmCard} />
              {productionNames && (
                <ProductionEnvironmentChallenge
                  key={confirmCard.id}
                  names={productionNames}
                  onStateChange={handleProductionState}
                />
              )}
              <div className="flex flex-wrap items-center gap-1.5">
                <button
                  className={`nx-btn ${confirmCard.risk === "danger" ? "nx-btn-danger-solid" : "nx-btn-primary"} nx-btn-xs`}
                  title={tr("Allow this one time only")}
                  disabled={submittingCardId === confirmCard.id || productionBlocked}
                  onClick={() => void confirm("allow")}
                >
                  {CONFIRM_ACTION_LABELS.allow}
                </button>
                {confirmCard.sessionScope && (
                  <button
                    className="nx-btn nx-btn-outline nx-btn-xs"
                    title={tr("Do not ask again in this chat: {sessionScope}", { sessionScope: translateMessage(confirmCard.sessionScope) })}
                    disabled={submittingCardId === confirmCard.id || productionBlocked}
                    onClick={() => void confirm("allow_session")}
                  >
                    {CONFIRM_ACTION_LABELS.allow_session}
                  </button>
                )}
                {confirmCard.permanentScope && (
                  <button
                    className="nx-btn nx-btn-outline nx-btn-xs"
                    title={tr("{value}; not in effect in read-only mode or scheduled jobs; can be revoked any time in Grant Management", { value: permanentScopeText(confirmCard) })}
                    disabled={submittingCardId === confirmCard.id || productionBlocked}
                    onClick={() => void confirm("allow_persistent")}
                  >
                    {CONFIRM_ACTION_LABELS.allow_persistent}
                  </button>
                )}
                <button
                  className="nx-btn nx-btn-ghost nx-btn-xs"
                  title={tr("Deny this action (Esc)")}
                  disabled={submittingCardId === confirmCard.id}
                  onClick={() => void confirm("deny")}
                >
                  {CONFIRM_ACTION_LABELS.deny}
                </button>
                <span className="nx-spacer" />
                {interceptionRuleFromCard(confirmCard) && (
                  <button
                    className="text-[10.5px] text-neutral-500 underline-offset-2 hover:text-neutral-300 hover:underline"
                    title={tr("Open block rules in Settings with the current action prefilled")}
                    onClick={() => {
                      const rule = interceptionRuleFromCard(confirmCard);
                      if (!rule) return;
                      const ui = useUi.getState();
                      ui.setAiRulePrefill(rule);
                      ui.addTab({ id: "settings", kind: "settings", title: tr("Settings"), closable: true });
                    }}
                  >
                    {CONFIRM_ALWAYS_BLOCK_LABEL}
                  </button>
                )}
              </div>
              {confirmCard.sessionScope && (
                <div className="mt-1.5 text-[10.5px] leading-relaxed text-neutral-500">
                  {tr("After \"Allow for this conversation\", no more asking here: {sessionScope}", { sessionScope: translateMessage(confirmCard.sessionScope) })}
                </div>
              )}
            </div>
          )}

          {questionCard && (
            <form
              className="nx-alert mt-2.5"
              onSubmit={(event) => {
                event.preventDefault();
                void answer();
              }}
            >
              <div className="mb-1.5 flex items-center gap-1.5 font-semibold">
                <IconAlert size={13} />
                {tr("The AI needs your answer")}
              </div>
              <div className="mb-2 whitespace-pre-wrap text-[12px] leading-relaxed text-neutral-200">
                {questionCard.question}
              </div>
              {questionCard.options.length > 0 && (
                <div className="mb-2 flex flex-wrap gap-1.5">
                  {questionCard.options.map((option) => (
                    <button
                      key={option}
                      type="button"
                      className="nx-btn nx-btn-outline nx-btn-xs"
                      disabled={submittingCardId === questionCard.id}
                      onClick={() => void answer(option)}
                    >
                      {option}
                    </button>
                  ))}
                </div>
              )}
              <div className="flex items-end gap-1.5">
                <textarea
                  className="nx-textarea pointer-coarse:text-[16px] min-h-[36px] flex-1"
                  rows={2}
                  value={questionInput}
                  placeholder={tr("Enter an answer…")}
                  aria-label={tr("Answer the AI's question")}
                  onChange={(event) => setQuestionInput(event.target.value)}
                />
                <button
                  type="submit"
                  className="nx-btn nx-btn-primary nx-btn-xs shrink-0"
                  disabled={!questionInput.trim() || submittingCardId === questionCard.id}
                >
                  {tr("Answer")}
                </button>
              </div>
            </form>
          )}

          {conv.todos.length > 0 && (
            <div className="mt-2.5 rounded-lg border border-neutral-800/60 bg-neutral-900/50 px-2.5 py-2">
              <div className="mb-1 flex items-center gap-1.5 text-[10.5px] text-neutral-400">
                <IconList size={11} />
                {tr("Task list")}
                <span className="text-[var(--nx-fg-tertiary)]">
                  {conv.todos.filter((t) => t.status === "completed").length}/{conv.todos.length}
                </span>
              </div>
              <div className="flex max-h-28 flex-col gap-0.5 overflow-y-auto">
                {conv.todos.map((t, i) => (
                  <div key={i} className="flex items-start gap-1.5 text-[11px] leading-snug">
                    <span
                      className={
                        t.status === "completed"
                          ? "text-green-300"
                          : t.status === "in_progress"
                            ? "text-blue-300"
                            : "text-[var(--nx-fg-tertiary)]"
                      }
                    >
                      {t.status === "completed" ? "✓" : t.status === "in_progress" ? "▸" : "○"}
                    </span>
                    <span
                      className={
                        t.status === "completed"
                          ? "text-neutral-500 line-through"
                          : "text-neutral-300"
                      }
                    >
                      {t.content}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
        {/* Scrolled away from the end, the way back is always one tap; it names new output when some arrived. */}
        {(follow.newOutput || !follow.following) && (
          <button
            type="button"
            className="absolute bottom-2 left-1/2 z-10 inline-flex min-h-7 min-w-7 -translate-x-1/2 items-center justify-center gap-1 rounded-full border border-neutral-700 bg-neutral-800/95 px-3 py-1 text-[11px] text-neutral-200 shadow-lg hover:bg-neutral-700 pointer-coarse:min-h-10 pointer-coarse:min-w-10"
            aria-label={tr("Back to latest output")}
            title={tr("Back to latest output")}
            data-new-output={follow.newOutput ? "true" : undefined}
            onClick={follow.jumpToLatest}
          >
            {follow.newOutput ? tr("↓ New output") : <IconArrowDown size={12} />}
          </button>
        )}
      </div>
    </>
  );
}
