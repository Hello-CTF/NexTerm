import { useEffect, useRef } from "react";
import { deleteConversationGuarded } from "../workbench/workbenchShared";
import { setChatModelChoice } from "../chatModelChoice";
import { useUi, type TakeoverState } from "../../../app/store";
import { aiApi } from "../../../ipc/commands";
import { describeError, ownError } from "../../../ui/errorText";
import { aiTabBusyIds, aiTabRunControls, setAiTabBusy, clearAiTabRun, aiRunBlocksStart, type AiRunSlot, isCurrentAiRun, bindAiRunJob, createAiRun, registerAiRunGeneration, finishAiRunSpawn, settleAiRun } from "../runOwnership";
import { RUN_RESTORE_LIMIT } from "../runRestore";
import type { AiRunDto } from "../../../ipc/types";
import { promptText, askChoice } from "../../../ui/dialogs";
import { withTakeoverPaused, registerTakeoverResumeHandler, takeoverPaused } from "../../../app/TakeoverBanner";
import { createAiChannel, disposeChannel } from "../../../ipc/events";
import { runStatusOf, type SlashItem, type RefChip, readAsDataUrl, type AiChatBase } from "./aiSidebarShared";
import { currentAtQuery, MAX_MESSAGE_REFS } from "../userRefs";
import type { UseChatRunSessionOut } from "./useChatRunSession";
import type { UseChatPanelStateOut } from "./useChatPanelState";
import type { UseChatRunRecoveryOut } from "./useChatRunRecovery";
import type { UseChatActionsOut } from "./useChatActions";
import { t } from "../../../i18n";

/** Image files on a paste, deduplicated across the items and files views. */
export function clipboardImageFiles(data: DataTransfer): File[] {
  const files = Array.from(data.items)
    .filter((it) => it.kind === "file" && it.type.startsWith("image/"))
    .map((it) => it.getAsFile())
    .filter((f): f is File => f !== null);
  for (const file of Array.from(data.files)) {
    if (!file.type.startsWith("image/")) continue;
    if (files.some((f) => f.name === file.name && f.size === file.size && f.type === file.type)) continue;
    files.push(file);
  }
  return files;
}

export function useChatAgentsAndHistory(p: AiChatBase & UseChatRunSessionOut & UseChatPanelStateOut & UseChatRunRecoveryOut & UseChatActionsOut) {
  const { refs, pushToast, requestCancellation, stopRef, tabKey, runControl, cancelWaitersRef, activeRunRef, cancelOperationRef, setRunStatusByConv, setHistoryStatus, setHistoryError, setConversations, conversationIdRef, onTitleChange, historyOpen, setHistoryOpen, busy, restoreGenerationRef, isRestoreActive, updateConversationId, resetMessageHistory, setConversationError, setEditing, restoreConversationRuns, clearMessageHistory, setConversationRuns, stream, isLifecycleActive, deletedConversationIdsRef, setInput, setAtOpen, inputRef, setCompacting, restoreConversation, planMode, setPlanMode, compacting, setPermOpen, slashQuery, modelQuery, modelOptions, skillOptions, setRefs, setImages, pushAgentEvent, settleRestoredRun, runChannelRef, tabId, activeRun, takeoverState, active, runSequenceRef, setActiveRun, setBusy, anyAiBusy, beginRun, driveCancellation, bindings, reclaimKeyLabel, unconfirmCancellation } = p;

  const stop = () => {
    void requestCancellation(false);
  };
  stopRef.current = requestCancellation;
  useEffect(() => {
    if (!aiTabBusyIds.has(tabKey) || !aiTabRunControls.has(tabKey)) {
      aiTabRunControls.set(tabKey, runControl);
    }
    const cancelWaiters = cancelWaitersRef.current;
    return () => {
      if (aiTabRunControls.get(tabKey) !== runControl) return;
      // eslint-disable-next-line react-hooks/exhaustive-deps
      if (activeRunRef.current && !activeRunRef.current.settled) return;
      setAiTabBusy(tabKey, false);
      clearAiTabRun(tabKey);
      for (const waiter of cancelWaiters) {
        clearTimeout(waiter.timer);
        waiter.resolve(false);
      }
      cancelWaiters.clear();
      cancelOperationRef.current = null;
    };
  }, [tabKey, runControl, cancelWaitersRef, activeRunRef, cancelOperationRef]);

  const loadRunStatuses = async (ids: string[]) => {
    const entries = await Promise.all(
      ids.map(async (id) => {
        try {
          const runs = await aiApi.runs(id, 20);
          return [id, runStatusOf(Array.isArray(runs) ? runs : [])] as const;
        } catch {
          return [id, null] as const;
        }
      }),
    );
    setRunStatusByConv((prev) => {
      const next = { ...prev };
      for (const [id, status] of entries) {
        if (status) next[id] = status;
        else delete next[id];
      }
      return next;
    });
  };

  const loadConversations = async () => {
    setHistoryStatus("loading");
    setHistoryError(null);
    let ids: string[] = [];
    try {
      const list = await aiApi.conversationList();
      ids = list.map((c) => c.id);
      setConversations(
        list.map((c) => ({ id: c.id, title: c.title, updatedAt: c.updatedAt })),
      );
      setHistoryStatus("ready");
      const currentId = conversationIdRef.current;
      const current = currentId ? list.find((c) => c.id === currentId) : undefined;
      if (current?.title) onTitleChange(current.title);
    } catch (e) {
      setHistoryStatus("error");
      setHistoryError(describeError(e));
      return;
    }
    void loadRunStatuses(ids);
  };

  const toggleHistory = () => {
    const next = !historyOpen;
    setHistoryOpen(next);
    if (next) void loadConversations();
  };

  const openConversation = async (id: string, title?: string) => {
    if (busy || aiRunBlocksStart(activeRunRef.current)) {
      pushToast("info", t("The AI is replying. Stop it before switching conversations."));
      return;
    }
    const restoreGeneration = ++restoreGenerationRef.current;
    const generation = activeRunRef.current?.generation ?? null;
    let runsFailed = false;
    try {
      const [msgs, runs] = await Promise.all([
        aiApi.messages(id),
        aiApi
          .runs(id, RUN_RESTORE_LIMIT)
          .then((rows) => rows.slice(0, RUN_RESTORE_LIMIT))
          .catch((): AiRunDto[] => {
            runsFailed = true;
            return [];
          }),
      ]);
      if (
        !isRestoreActive(restoreGeneration) ||
        aiRunBlocksStart(activeRunRef.current) ||
        (activeRunRef.current?.generation ?? null) !== generation
      ) {
        return;
      }
      updateConversationId(id, title);
      resetMessageHistory(id, msgs, runs);
      setConversationError(null);
      setEditing(null);
      setHistoryOpen(false);
      void restoreConversationRuns(id, restoreGeneration, runs, !runsFailed);
    } catch (e) {
      if (isRestoreActive(restoreGeneration)) {
        pushToast("error", t("Failed to open conversation: {value}", { value: describeError(e) }));
      }
    }
  };

  const newConversation = () => {
    if (busy || aiRunBlocksStart(activeRunRef.current)) {
      pushToast("info", t("The AI is replying. Stop it before creating a new conversation."));
      return;
    }
    restoreGenerationRef.current += 1;
    updateConversationId(undefined);
    clearMessageHistory();
    setConversationRuns([]);
    setConversationError(null);
    setEditing(null);
    stream.reset();
    setHistoryOpen(false);
  };

  const deleteConversation = async (c: { id: string; title: string }) => {
    const blocksReset = (id: string) =>
      id === conversationIdRef.current && aiRunBlocksStart(activeRunRef.current);
    if (blocksReset(c.id)) {
      pushToast("info", t("The AI is replying. Stop it before deleting this conversation."));
      return;
    }
    const deleted = await deleteConversationGuarded(c, () => {
      if (!blocksReset(c.id)) return true;
      pushToast("info", t("The AI is replying. Stop it before deleting this conversation."));
      return false;
    });
    if (!deleted) return;
    setConversations((prev) => prev.filter((it) => it.id !== c.id));
    setRunStatusByConv((prev) => {
      const next = { ...prev };
      delete next[c.id];
      return next;
    });
    if (isLifecycleActive() && conversationIdRef.current === c.id) {
      deletedConversationIdsRef.current.add(c.id);
      restoreGenerationRef.current += 1;
      updateConversationId(undefined);
      clearMessageHistory();
      setConversationError(null);
      setEditing(null);
      if (!aiRunBlocksStart(activeRunRef.current)) stream.reset();
    }
  };

  const onInputChange = (v: string) => {
    setInput(v);
    setAtOpen(currentAtQuery(v) !== null);
  };

  const pickSkill = (name: string) => {
    setInput(`/${name} `);
    inputRef.current?.focus();
  };

  const compactConversation = async () => {
    const id = conversationIdRef.current;
    if (!id) {
      pushToast("info", t("There is no conversation content to compress"));
      return;
    }
    if (busy) {
      pushToast("info", t("The AI is replying. Compact after the reply finishes."));
      return;
    }
    setCompacting(true);
    try {
      const result = await aiApi.compactConversation(id);
      pushToast("success", t("Compressed {messages} messages into a summary", { messages: result.messages }));
      await restoreConversation(id);
    } catch (e) {
      pushToast("error", t("Failed to compact chat: {value}", { value: describeError(e) }));
    } finally {
      setCompacting(false);
    }
  };

  // switchModel changes the model of this chat tab only; the default model stays as the settings chose it.
  const switchModel = (profile: { id: string; name: string }) => {
    setInput("");
    setChatModelChoice(tabKey, profile.id);
    pushToast("success", t("This conversation now uses model: {name}", { name: profile.name }));
  };

  const slashCommands: SlashItem[] = [
    { key: "new", label: "/new", hint: t("New chat"), run: () => { setInput(""); newConversation(); } },
    {
      key: "plan",
      label: "/plan",
      hint: planMode ? t("Turn off plan mode") : t("Plan mode on: the AI proposes a plan first and runs it after you confirm"),
      run: () => {
        setInput("");
        setPlanMode((value) => !value);
        pushToast("info", planMode ? t("Plan mode turned off") : t("Plan mode turned on"));
      },
    },
    { key: "model", label: "/model", hint: t("Switch model"), run: () => setInput("/model ") },
    {
      key: "compact",
      label: "/compact",
      hint: compacting ? t("Compacting…") : t("Compress the current conversation into a summary to save context space"),
      run: () => {
        setInput("");
        void compactConversation();
      },
    },
    { key: "permissions", label: "/permissions", hint: t("Open AI permissions and no-confirmation authorizations"), run: () => { setInput(""); setPermOpen(true); } },
  ];
  const slashMenuOpen = slashQuery !== null || modelQuery !== null;
  const slashItems: SlashItem[] =
    modelQuery !== null
      ? (modelOptions ?? [])
          .filter((profile) => `${profile.name} ${profile.model}`.toLowerCase().includes(modelQuery.trim().toLowerCase()))
          .map((profile) => ({
            key: `model:${profile.id}`,
            label: profile.name,
            hint: profile.active ? t("{model} · current", { model: profile.model }) : profile.model,
            run: () => switchModel(profile),
          }))
      : slashQuery !== null
        ? [
            ...slashCommands.filter((command) => command.key.startsWith(slashQuery)),
            ...(skillOptions ?? [])
              .filter((skill) => skill.name.includes(slashQuery))
              .map((skill) => ({ key: `skill:${skill.name}`, label: `/${skill.name}`, hint: skill.description, run: () => pickSkill(skill.name) })),
          ].slice(0, 10)
        : [];
  const slashEmptyText =
    modelQuery !== null
      ? modelOptions === null
        ? t("Reading models…")
        : modelOptions.length === 0
          ? t("No model configured yet")
          : t("No matching models")
      : t("No matching commands or skills");

  const pickRef = (ref: RefChip) => {
    if (!refs.some((r) => r.id === ref.id) && refs.length >= MAX_MESSAGE_REFS) {
      pushToast("info", t("A message can reference up to {MAX_MESSAGE_REFS} items. Remove one reference first.", { MAX_MESSAGE_REFS }));
      setAtOpen(false);
      return;
    }
    setRefs((prev) => (prev.some((r) => r.id === ref.id) ? prev : [...prev, ref]));
    setInput((prev) => prev.replace(/@[^@\s]*$/, ""));
    setAtOpen(false);
    inputRef.current?.focus();
  };

  const appendImages = (files: File[]) => {
    if (files.length === 0) return;
    void Promise.all(files.map(readAsDataUrl))
      .then((urls) => setImages((prev) => [...prev, ...urls]))
      .catch((err) => pushToast("error", describeError(err)));
  };

  const onPaste = (e: React.ClipboardEvent<HTMLTextAreaElement>) => {
    const files = clipboardImageFiles(e.clipboardData);
    if (files.length === 0) return;
    e.preventDefault();
    appendImages(files);
  };

  const onPickImages = (e: React.ChangeEvent<HTMLInputElement>) => {
    const files = Array.from(e.target.files ?? []).filter((f) => f.type.startsWith("image/"));
    e.target.value = "";
    appendImages(files);
  };

  const takeoverPausedRef = useRef(false);
  const adoptedTakeoverRef = useRef<{ generation: number; jobId: string } | null>(null);
  const resumeTakeoverRef = useRef<(generation: number, jobId: string) => Promise<void>>(async () => undefined);

  const updateTakeoverPaused = (jobId: string | null, paused: boolean) => {
    takeoverPausedRef.current = paused;
    if (!jobId) return;
    const current = useUi.getState().takeover;
    if (current?.jobId === jobId) useUi.getState().setTakeover(withTakeoverPaused(current, paused));
  };

  const clearTakeoverForJob = (jobId: string) => {
    const current = useUi.getState().takeover;
    if (current?.jobId === jobId) useUi.getState().setTakeover(null);
  };

  const createTakeoverChannel = (run: AiRunSlot, onTerminal: () => void) => {
    let channelDisposed = false;
    const emit = (ev: Record<string, unknown>) => {
      if (channelDisposed || !isLifecycleActive()) return;
      const type = ev.type as string;
      const current = activeRunRef.current;
      if (!isCurrentAiRun(current, run.generation) || (current.settled && current.cancellation === "idle")) {
        if (type === "done" || type === "error" || type === "canceled") dispose();
        return;
      }
      const result = pushAgentEvent(run.generation, ev);
      if (result.accepted && type === "paused") {
        updateTakeoverPaused(activeRunRef.current?.jobId ?? run.jobId, true);
      } else if (result.accepted && type === "resumed") {
        updateTakeoverPaused(activeRunRef.current?.jobId ?? run.jobId, false);
      } else if (result.accepted && type === "confirmRequired") {
        // A pending pause settles on the confirmation the run now waits for.
        const banner = useUi.getState().takeover;
        if (banner && banner.jobId === (activeRunRef.current?.jobId ?? run.jobId) && banner.control === "pausing") {
          useUi.getState().setTakeover({ ...banner, control: undefined });
        }
      }
      if (!result.terminal) return;
      takeoverPausedRef.current = false;
      onTerminal();
      settleRestoredRun(run.generation);
      if (type === "error" && result.accepted) pushToast("error", t("Terminal takeover error: {value}", { value: ev.message as string }));
      // A reclaim already reported itself; an AI-ended takeover surfaces its outcome even with the AI panel hidden.
      if (type === "done" && result.accepted && ev.status !== "stopped") {
        pushToast("info", t("Takeover ended: {answer}", { answer: (ev.answer as string) || t("(no answer)") }));
      }
      dispose();
    };
    const channel = createAiChannel(emit);
    const dispose = () => {
      if (channelDisposed) return;
      channelDisposed = true;
      if (runChannelRef.current?.channel === channel) runChannelRef.current = null;
      disposeChannel(channel);
    };
    return { channel, dispose, emit };
  };

  const resumeTakeoverRun = async (generation: number, jobId: string) => {
    const current = activeRunRef.current;
    const banner = useUi.getState().takeover;
    if (
      !isLifecycleActive() ||
      !isCurrentAiRun(current, generation) ||
      current.kind !== "takeover" ||
      current.jobId !== jobId ||
      current.settled ||
      !banner ||
      banner.jobId !== jobId
    ) {
      throw ownError(t("The takeover task is no longer in this conversation; reopen the terminal"));
    }
    const next = createTakeoverChannel(current, () => clearTakeoverForJob(jobId));
    try {
      const result = await aiApi.takeoverResume({
        tabId: banner.tabId,
        token: banner.token,
        jobId,
        channel: next.channel,
      });
      if (result.jobId !== jobId) throw ownError(t("Takeover resume failed: the returned task does not match the current task"));
      const latest = activeRunRef.current;
      if (!isLifecycleActive() || !isCurrentAiRun(latest, generation) || latest.settled) {
        next.dispose();
        return;
      }
      const previous = runChannelRef.current;
      runChannelRef.current = { channel: next.channel, dispose: next.dispose, generation };
      previous?.dispose();
      stream.bindJob(generation, jobId);
      const latestBanner = useUi.getState().takeover;
      if (latestBanner?.jobId === jobId) {
        useUi.getState().setTakeover(
          withTakeoverPaused({ ...latestBanner, token: result.token }, false),
        );
      }
    } catch (e) {
      next.dispose();
      throw e;
    }
  };
  resumeTakeoverRef.current = resumeTakeoverRun;

  const activeRunGeneration = activeRun?.generation;
  const activeRunKind = activeRun?.kind;
  const activeRunJobId = activeRun?.jobId;
  const activeRunSettled = activeRun?.settled;
  useEffect(() => {
    if (activeRunKind !== "takeover" || !activeRunJobId || activeRunSettled) return;
    return registerTakeoverResumeHandler(
      activeRunJobId,
      () => resumeTakeoverRef.current(activeRunGeneration ?? 0, activeRunJobId),
    );
  }, [activeRunGeneration, activeRunKind, activeRunJobId, activeRunSettled]);

  useEffect(() => {
    const restored = takeoverState;
    if (
      !active ||
      !tabId ||
      !restored?.jobId ||
      restored.tabId !== tabId ||
      !takeoverPaused(restored) ||
      activeRunRef.current
    ) {
      return;
    }
    restoreGenerationRef.current += 1;
    const generation = ++runSequenceRef.current;
    const run = bindAiRunJob(createAiRun(generation, "takeover"), restored.jobId);
    registerAiRunGeneration(tabKey, generation);
    aiTabRunControls.set(tabKey, runControl);
    setActiveRun(run);
    stream.beginRun(generation, "takeover");
    stream.bindJob(generation, restored.jobId);
    stream.resumeFromNextEvent(generation);
    takeoverPausedRef.current = true;
    adoptedTakeoverRef.current = { generation, jobId: restored.jobId };
    setBusy(true);
  }, [active, activeRunRef, restoreGenerationRef, runControl, runSequenceRef, setActiveRun, setBusy, stream, tabId, tabKey, takeoverState]);

  // An adopted paused takeover has no channel or conversation to report its end; once the
  // takeover state is cleared (reclaimed from the banner) or replaced, the run is over.
  useEffect(() => {
    const adopted = adoptedTakeoverRef.current;
    if (!adopted || takeoverState?.jobId === adopted.jobId) return;
    adoptedTakeoverRef.current = null;
    const current = activeRunRef.current;
    if (isCurrentAiRun(current, adopted.generation) && !current.settled) settleRestoredRun(adopted.generation);
  }, [takeoverState, activeRunRef, settleRestoredRun]);

  const runTakeover = async () => {
    if (!tabId) {
      pushToast("error", t("A terminal takeover requires an open terminal tab first"));
      return;
    }
    const instruction = await promptText(
      t("Terminal takeover task (for example: install and start nginx)"),
      "",
      { multiLine: true },
    );
    if (!instruction || !isLifecycleActive()) return;
    const choice = await askChoice(t("Allow the AI to operate this terminal directly?"), {
      title: t("Terminal takeover (experimental)"),
      level: "warning",
      choices: [
        { key: "allow", label: t("Allow"), hint: t("The AI can run commands"), primary: true },
        { key: "readonly", label: t("Read-only"), hint: t("The AI can only view and cannot run commands") },
        { key: "abort", label: t("Cancel"), hint: t("Do not start takeover"), danger: true },
      ],
    });
    if ((choice !== "allow" && choice !== "readonly") || !isLifecycleActive()) return;
    const allowWrite = choice === "allow";

    if (anyAiBusy || aiRunBlocksStart(activeRunRef.current)) {
      pushToast("info", t("The AI is replying. Stop it before taking over the terminal."));
      return;
    }
    takeoverPausedRef.current = false;
    const run = beginRun("takeover");
    const holder = { settled: false };
    let banner: TakeoverState | null = null;
    const clearTakeover = () => {
      if (banner && useUi.getState().takeover?.jobId === banner.jobId) useUi.getState().setTakeover(null);
    };
    const { channel, dispose } = createTakeoverChannel(run, () => {
      holder.settled = true;
      clearTakeover();
    });
    runChannelRef.current = { channel, dispose, generation: run.generation };

    setBusy(true);
    let ownershipToken: string | undefined;
    try {
      ownershipToken = (await aiApi.takeoverEnter(tabId)).token;
      if (!isLifecycleActive() || !isCurrentAiRun(activeRunRef.current, run.generation)) {
        await aiApi.takeoverExit(tabId, ownershipToken, t("The takeover page was closed")).catch(() => undefined);
        dispose();
        return;
      }
      const result = await aiApi.takeoverRun({
        tabId,
        token: ownershipToken,
        instruction,
        allowWrite,
        channel,
      });
      ownershipToken = result.token;
      const current = activeRunRef.current;
      if (!isLifecycleActive() || !isCurrentAiRun(current, run.generation)) {
        dispose();
        return;
      }
      if ((current.settled && current.cancellation === "idle") || holder.settled) {
        setActiveRun(finishAiRunSpawn(current));
        setBusy(false);
        return;
      }
      setActiveRun(bindAiRunJob(current, result.jobId));
      stream.bindJob(run.generation, result.jobId);
      void driveCancellation();
      banner = {
        tabId,
        jobId: result.jobId,
        token: result.token,
        task: instruction,
        allowWrite,
        startedAt: Date.now(),
      };
      if (takeoverPausedRef.current) banner = withTakeoverPaused(banner, true);
      useUi.getState().setTakeover(banner);
      pushToast(
        "info",
        bindings.reclaimTakeover
          ? t("Takeover started. Take back control from the top banner or with {reclaimKeyLabel}.", { reclaimKeyLabel })
          : t("Takeover started. Take back control from the top banner."),
      );
    } catch (e) {
      if (ownershipToken) {
        await aiApi.takeoverExit(tabId, ownershipToken, t("Failed to start takeover")).catch(() => undefined);
      }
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
        clearTakeover();
      }
      dispose();
    }
  };

  return { toggleHistory, newConversation, loadConversations, openConversation, deleteConversation, stop, slashMenuOpen, slashItems, slashEmptyText, pickRef, onInputChange, onPaste, onPickImages, runTakeover };
}

export type UseChatAgentsAndHistoryOut = ReturnType<typeof useChatAgentsAndHistory>;
