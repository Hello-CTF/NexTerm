import { aiTabBusyIds, aiRunBlocksStart, isCurrentAiRun, finishAiRunSpawn, bindAiRunJob, settleAiRun } from "../runOwnership";
import { chatModelChoice } from "../chatModelChoice";
import { chatPrivacyChoice } from "../chatPrivacyChoice";
import { createAiChannel, onChannelReopen, disposeChannel } from "../../../ipc/events";
import { aiApi } from "../../../ipc/commands";
import { describeError } from "../../../ui/errorText";
import { useRef, useCallback, useState, useEffect } from "react";
import { type ChatItem, type ConfirmItem, type InteractionItem, INTERACTION_HANDLED_ELSEWHERE } from "../conversation";
import { confirmationInput, answerInput } from "../aiWire";
import { useAuth } from "../../auth/store";
import { type RefChip, runScopeForRefs, splitUserRefs, latestPlanApproved, isStaleInteractionError, PLAN_EXECUTE_MESSAGE, CONFIRM_RESOLUTION, type AiChatBase } from "./aiSidebarShared";
import type { UseChatRunSessionOut } from "./useChatRunSession";
import type { UseChatPanelStateOut } from "./useChatPanelState";
import type { UseChatRunRecoveryOut } from "./useChatRunRecovery";
import { t } from "../../../i18n";
import { withNote } from "../../../ui/listText";

export function useChatActions(p: AiChatBase & UseChatRunSessionOut & UseChatPanelStateOut & UseChatRunRecoveryOut) {
  const { input, images, refs, planMode, busyRef, tabKey, activeRunRef, permOpen, setPermOpen, beginRun, requestSnapshotsRef, setBusy, setInput, setRefs, setAtOpen, setImages, stream, isLifecycleActive, clearResyncState, pushAgentEvent, resyncRun, maybeOpenAiCreatedTerminal, settleRestoredRun, pushToast, runChannelRef, conversationId, aiScope, composeMessage, deletedConversationIdsRef, updateConversationId, setActiveRun, driveCancellation, hydrateMessageIds, unconfirmCancellation, conv, setPlanMode, busy, conversationRuns, inputRef, conversationIdRef, disposeRestoredChannel, submittingCardIdRef, setSubmittingCardId, restoredChannelRef, replayHitl, replayRestoredIfBound, confirmCard, submittingCardId, currentProductionConfirm, questionCard, questionInput, clearExpiryWatch, noteLiveDelivery } = p;

  const send = async (override?: {
    message?: string;
    images?: string[];
    refs?: RefChip[];
    planMode?: boolean;
    // The override text was typed in the composer (edit and resend), so a start
    // that fails puts it back like a normal send.
    fromComposer?: boolean;
  }) => {
    const fromComposer = override?.message === undefined || override.fromComposer === true;
    const message = (override?.message ?? input).trim();
    const sentImages = override?.images ?? images;
    const sentRefs = override?.refs ?? refs;
    const usePlan = override?.planMode ?? planMode;
    if (
      (!message && sentImages.length === 0) ||
      busyRef.current ||
      aiTabBusyIds.has(tabKey) ||
      aiRunBlocksStart(activeRunRef.current)
    ) {
      return;
    }
    if (permOpen) setPermOpen(false);
    const run = beginRun();
    requestSnapshotsRef.current.set(run.generation, {
      message,
      images: [...sentImages],
      refs: [...sentRefs],
      planMode: usePlan,
    });
    setBusy(true);
    setInput("");
    setRefs([]);
    setAtOpen(false);
    setImages([]);
    stream.appendUser(run.generation, composeMessage(message, sentRefs), sentImages.length);

    let channelDisposed = false;
    const channel = createAiChannel((ev) => {
      if (!isLifecycleActive()) return;
      const type = ev.type as string;
      const current = activeRunRef.current;
      if (!isCurrentAiRun(current, run.generation) || (current.settled && current.cancellation === "idle")) {
        if (type === "done" || type === "error" || type === "canceled") {
          clearResyncState(run.generation);
          dispose();
        }
        return;
      }
      noteLiveDelivery(run.generation);
      const result = pushAgentEvent(run.generation, ev);
      if (result.gap && current.jobId) resyncRun(run.generation, current.jobId);
      maybeOpenAiCreatedTerminal(run.generation, ev, result);
      if (!result.terminal) return;
      settleRestoredRun(run.generation);
      if (type === "error" && result.accepted && ev.maxIterations !== true) pushToast("error", t("AI response error: {value}", { value: ev.message as string }));
    });

    const offHitlReopen = onChannelReopen(channel, () => {
      if (!isLifecycleActive()) return;
      const current = activeRunRef.current;
      if (!isCurrentAiRun(current, run.generation) || current.settled || !current.jobId) return;
      resyncRun(run.generation, current.jobId);
    });
    const dispose = () => {
      if (channelDisposed) return;
      channelDisposed = true;
      if (runChannelRef.current?.channel === channel) runChannelRef.current = null;
      offHitlReopen();
      disposeChannel(channel);
    };
    runChannelRef.current = { channel, dispose, generation: run.generation };
    // The backend streams a run it starts to this channel from the first event.
    noteLiveDelivery(run.generation);

    try {
      const payloadRefs = sentRefs.map((r) => ({
        kind: r.kind,
        id: r.refId,
        // Terminal titles repeat across hosts; the detail names the host and workspace.
        label: r.kind === "tab" ? withNote(r.label, r.detail) : r.label,
        path: r.path,
        sessionId: r.sessionId,
        text: r.text,
      }));
      const res = await aiApi.chat({
        conversationId,
        scope: runScopeForRefs(aiScope, sentRefs),
        message: composeMessage(message, sentRefs),
        images: sentImages.length ? sentImages : undefined,
        refs: payloadRefs.length ? payloadRefs : undefined,
        planMode: usePlan || undefined,
        modelProfileId: chatModelChoice(tabKey),
        privacy: chatPrivacyChoice(tabKey),
        channel,
      });
      const current = activeRunRef.current;
      if (!isLifecycleActive() || !isCurrentAiRun(current, run.generation)) {
        dispose();
        return;
      }
      if (!deletedConversationIdsRef.current.has(res.conversationId)) {
        updateConversationId(res.conversationId);
      }
      if (current.settled && current.cancellation === "idle") {
        setActiveRun(finishAiRunSpawn(current));
        setBusy(false);
        return;
      }
      setActiveRun(bindAiRunJob(current, res.jobId));
      stream.bindJob(run.generation, res.jobId);
      void driveCancellation();
      if (stream.hasGap(run.generation)) resyncRun(run.generation, res.jobId);
      void hydrateMessageIds(res.conversationId);
    } catch (e) {
      const current = activeRunRef.current;
      if (isLifecycleActive() && isCurrentAiRun(current, run.generation)) {
        const result = pushAgentEvent(run.generation, {
          type: "error",
          message: describeError(e),
        });
        if (result.accepted && !current.settled) pushToast("error", describeError(e));
        setActiveRun(settleAiRun(finishAiRunSpawn(current)));
        setBusy(false);
        if (current.cancellation !== "idle") unconfirmCancellation(run.generation, e);
        clearResyncState(run.generation);
        // The run never started (for example the conversation is still busy with a
        // task elsewhere): put what was typed back so nothing is lost.
        if (fromComposer) {
          setInput((prev) => (prev.trim() ? `${message}\n${prev}` : message));
          if (sentImages.length > 0) setImages((prev) => (prev.length > 0 ? prev : [...sentImages]));
          if (sentRefs.length > 0) setRefs((prev) => (prev.length > 0 ? prev : [...sentRefs]));
        }
      }
      dispose();
    }
  };

  const steer = async () => {
    const message = input.trim();
    if (!message) return;
    const run = activeRunRef.current;
    if (!run || run.settled) {
      // The run ended before the instruction was sent: it starts the next turn instead.
      void send();
      return;
    }
    if (run.spawnPending) {
      pushToast("info", t("The task is starting; try again shortly"));
      return;
    }
    if (images.length > 0) {
      pushToast("info", t("Extra instructions cannot include images; remove them first"));
      return;
    }
    const target = run;
    const jobId = run.jobId;
    if (run.kind !== "chat" || !jobId) {
      pushToast("info", t("Adding instructions is not supported during a terminal takeover"));
      return;
    }
    if (refs.length > 0) {
      pushToast("info", t("Extra instructions cannot include references; remove them, or send after the answer ends"));
      return;
    }
    if (permOpen) setPermOpen(false);
    const text = message;
    setInput("");
    const itemId = stream.appendSteer(target.generation, text);
    try {
      await aiApi.steer(jobId, text);
    } catch {
      // Usually the run finished in the meantime; once it settles the instruction is sent as a new turn.
      stream.resolveSteer(target.generation, itemId, "dropped");
    }
  };

  const sendRef = useRef(send);
  sendRef.current = send;
  // An instruction the run ended without reading starts the next turn when the run completed; after an error or a
  // stop it goes back to the composer, so nothing the user typed is lost or sent unasked.
  useEffect(() => {
    if (busy || busyRef.current || aiTabBusyIds.has(tabKey) || aiRunBlocksStart(activeRunRef.current)) return;
    for (const attempt of conv.attempts) {
      if (attempt.outcome === null) continue;
      if (!conv.items.some((item) => item.attempt === attempt.generation && item.role === "user" && item.steer === "dropped")) continue;
      const texts = stream.takeDroppedSteers(attempt.generation);
      if (texts.length === 0) continue;
      const message = texts.join("\n\n");
      if (attempt.outcome === "done") {
        void sendRef.current({ message, images: [], refs: [] });
        return;
      }
      setInput((prev) => (prev.trim() ? `${message}\n${prev}` : message));
    }
  }, [busy, conv, tabKey, setInput, stream, busyRef, activeRunRef]);

  const approvePlan = () => {
    if (latestPlanApproved(conv.items)) {
      pushToast("info", t("This plan has already run and will not run again; ask the AI for a new plan to change it"));
      return;
    }
    setPlanMode(false);
    void send({ message: PLAN_EXECUTE_MESSAGE, images: [], refs: [], planMode: false });
  };
  const approvePlanRef = useRef(approvePlan);
  approvePlanRef.current = approvePlan;
  const handleApprovePlan = useCallback(() => approvePlanRef.current(), []);

  const retryRun = (item: ChatItem) => {
    if (item.role !== "outcome" || item.outcome !== "error" || !item.retryable) return;
    if (busy || aiRunBlocksStart(activeRunRef.current)) {
      pushToast("info", t("The AI is replying. Stop it before retrying."));
      return;
    }
    const jobId = item.attempt === null
      ? undefined
      : conv.attempts.find((attempt) => attempt.generation === item.attempt)?.jobId;
    // A run rebuilt from its events after a remount gets a new generation; its
    // message is the saved user row of the same job.
    const source = [...conv.items]
      .reverse()
      .find(
        (candidate): candidate is Extract<ChatItem, { role: "user" }> =>
          candidate.attempt === item.attempt && candidate.role === "user" && candidate.steer === undefined,
      ) ?? (jobId
      ? conv.items.find(
          (candidate): candidate is Extract<ChatItem, { role: "user" }> =>
            candidate.role === "user" && candidate.attempt === null && candidate.jobId === jobId && !candidate.steered,
        )
      : undefined);
    if (!source) {
      pushToast("info", t("The original message was not found. Send it again manually."));
      return;
    }
    if (source.text.trim() === PLAN_EXECUTE_MESSAGE) {
      pushToast("info", t("This plan has already run and cannot be retried; ask the AI for a new plan to change it"));
      return;
    }
    const snapshot = item.attempt === null ? undefined : requestSnapshotsRef.current.get(item.attempt);
    if (snapshot) {
      void send(snapshot);
      return;
    }
    const planMode = conversationRuns.find((run) => run.id === jobId)?.planMode ?? false;
    const { refs: droppedRefs, body } = splitUserRefs(source.text);
    const droppedImages = source.imageCount ?? 0;
    if (!body.trim()) {
      pushToast("info", t("The original message's images or references could not be restored; add them again"));
      return;
    }
    if (droppedRefs.length > 0) pushToast("info", t("{length} references in the original message could not be restored; add them again with @", { length: droppedRefs.length }));
    if (droppedImages > 0) pushToast("info", t("{count} image(s) in the original message could not be restored; add them again", { count: droppedImages }));
    void send({ message: body, images: [], refs: [], planMode });
  };
  const retryRunRef = useRef(retryRun);
  retryRunRef.current = retryRun;
  const handleRetryRun = useCallback((item: ChatItem) => retryRunRef.current(item), []);

  const [editing, setEditing] = useState<{ itemId: string; messageId: string } | null>(null);
  const [editSubmitting, setEditSubmitting] = useState(false);
  const editSubmittingRef = useRef(false);
  const startEditResend = (item: ChatItem) => {
    if (item.role !== "user" || !item.messageId) return;
    setEditing({ itemId: item.id, messageId: item.messageId });
    const { refs: droppedRefs, body } = splitUserRefs(item.text);
    setInput(body);
    if (droppedRefs.length > 0) pushToast("info", t("Editing does not keep the {length} references of the original message; add them again with @", { length: droppedRefs.length }));
    setAtOpen(false);
    inputRef.current?.focus();
  };
  const startEditResendRef = useRef(startEditResend);
  startEditResendRef.current = startEditResend;
  const handleEditResend = useCallback((item: ChatItem) => startEditResendRef.current(item), []);

  const submitEditResend = async () => {
    const edit = editing;
    const text = input.trim();
    const conversationId = conversationIdRef.current;
    if (!edit || !text || editSubmittingRef.current) return;
    if (!conversationId) {
      pushToast("error", t("Editing and resending requires an open conversation first"));
      return;
    }
    editSubmittingRef.current = true;
    setEditSubmitting(true);
    try {
      await aiApi.editResend(conversationId, edit.messageId);
    } catch (e) {
      editSubmittingRef.current = false;
      setEditSubmitting(false);
      pushToast("error", t("Failed to edit and resend: {value}", { value: describeError(e) }));
      return;
    }
    try {
      const current = activeRunRef.current;
      if (current && (!current.settled || current.cancellation !== "idle")) {
        // The edited message supersedes this run: settle it as finished so a pending stop
        // request resolves now instead of timing out during the new run.
        if (!current.settled) stream.cancelRun(current.generation, false);
        settleRestoredRun(current.generation);
      }
      setBusy(false);
      const live = runChannelRef.current;
      if (live) live.dispose();
      disposeRestoredChannel();
      stream.truncateAfterItem(edit.itemId);
      setEditing(null);
      await send({ message: text, fromComposer: true });
    } finally {
      editSubmittingRef.current = false;
      setEditSubmitting(false);
    }
  };

  // A card answered elsewhere (another client, expiry, or the end of its run) is
  // closed with a calm notice instead of an error.
  const settleStaleInteraction = useCallback(
    (generation: number, card: InteractionItem) => {
      pushToast("info", t("This request was handled elsewhere or is no longer valid"));
      if (isCurrentAiRun(activeRunRef.current, generation)) {
        stream.resolveInteraction(generation, card.id, card.nonce, INTERACTION_HANDLED_ELSEWHERE);
      }
    },
    [activeRunRef, pushToast, stream],
  );

  // One formal confirmation path shared by the card buttons and the agent
  // approval delegate: the busy guard, takeover/restored-channel routing,
  // failure replay/resync and interaction resolution are never a reduced
  // copy. Returns whether the card is settled: the decision reached the
  // backend, or the request was already handled elsewhere.
  const submitConfirmCard = useCallback(
    async (
      card: ConfirmItem,
      decision: "allow" | "allow_session" | "allow_persistent" | "deny",
      environmentNames?: string[],
    ): Promise<boolean> => {
      const run = activeRunRef.current;
      const id = run?.jobId;
      if (!run || !id) {
        pushToast("info", t("The task is starting; try again shortly"));
        return false;
      }
      if (submittingCardIdRef.current) return false;
      setSubmittingCardId(card.id);
      try {
        const input = confirmationInput(
          { jobId: id, callId: card.callId, nonce: card.nonce },
          decision,
          environmentNames,
        );
        const channel = card.jobId === restoredChannelRef.current?.jobId ? restoredChannelRef.current.channel : undefined;
        if (run.kind === "takeover") {
          await aiApi.takeoverConfirm(input);
        } else if (channel) {
          await aiApi.confirm(input, channel);
        } else {
          await aiApi.confirm(input);
        }
      } catch (e) {
        const stale = isStaleInteractionError(e);
        if (stale) {
          settleStaleInteraction(run.generation, card);
        } else {
          pushToast("error", t("Failed to submit choice: {value}", { value: describeError(e) }));
        }
        if (run.kind === "chat" && isCurrentAiRun(activeRunRef.current, run.generation)) {
          void replayHitl(run.generation, id);
        }
        replayRestoredIfBound(id);
        return stale;
      } finally {
        setSubmittingCardId(null);
      }
      clearExpiryWatch(id);
      if (isCurrentAiRun(activeRunRef.current, run.generation)) {
        stream.resolveInteraction(run.generation, card.id, card.nonce, CONFIRM_RESOLUTION[decision]);
      }
      return true;
    },
    [activeRunRef, submittingCardIdRef, setSubmittingCardId, pushToast, restoredChannelRef, replayRestoredIfBound, replayHitl, stream, clearExpiryWatch, settleStaleInteraction],
  );

  const confirm = async (decision: "allow" | "allow_session" | "allow_persistent" | "deny") => {
    const run = activeRunRef.current;
    const card = confirmCard;
    const id = run?.jobId;
    if (!run || !id || !card) {
      pushToast("info", t("The task is starting; try again shortly"));
      return;
    }
    if (submittingCardId) return;
    // A production challenge is only answered with the user's actual typed
    // environment names, and only with the state bound to this exact card;
    // anything less never reaches the backend.
    if (decision !== "deny" && card.requiredEnvironmentNames) {
      if (currentProductionConfirm === null || !currentProductionConfirm.canConfirm) return;
    }
    await submitConfirmCard(
      card,
      decision,
      decision !== "deny" && card.requiredEnvironmentNames && currentProductionConfirm ? currentProductionConfirm.submittedNames : undefined,
    );
  };

  const answer = async (option?: string) => {
    const run = activeRunRef.current;
    const card = questionCard;
    const id = run?.jobId;
    const text = option ?? questionInput;
    if (!run || !id || !card) {
      pushToast("info", t("The task is starting; try again shortly"));
      return;
    }
    if (!text.trim()) {
      pushToast("info", t("Enter an answer or choose an option"));
      return;
    }
    if (submittingCardId) return;
    setSubmittingCardId(card.id);
    try {
      const input = answerInput({ jobId: id, callId: card.callId, nonce: card.nonce }, text);
      const channel = card.jobId === restoredChannelRef.current?.jobId ? restoredChannelRef.current.channel : undefined;
      if (channel) {
        await aiApi.answer(input, channel);
      } else {
        await aiApi.answer(input);
      }
    } catch (e) {
      if (isStaleInteractionError(e)) {
        settleStaleInteraction(run.generation, card);
      } else {
        pushToast("error", t("Failed to submit answer: {value}", { value: describeError(e) }));
      }
      if (run.kind === "chat" && isCurrentAiRun(activeRunRef.current, run.generation)) {
        void replayHitl(run.generation, id);
      }
      replayRestoredIfBound(id);
      return;
    } finally {
      setSubmittingCardId(null);
    }
    clearExpiryWatch(id);
    if (isCurrentAiRun(activeRunRef.current, run.generation)) {
      stream.resolveInteraction(run.generation, card.id, card.nonce, t("Answered: {text}", { text }));
    }
  };

  const authUser = useAuth((s) => s.user);
  const watchOwner = authUser?.id ? authUser.id : "local";

  return { setEditing, watchOwner, handleApprovePlan, handleRetryRun, handleEditResend, confirm, answer, editing, editSubmitting, submitEditResend, steer, send };
}

export type UseChatActionsOut = ReturnType<typeof useChatActions>;
