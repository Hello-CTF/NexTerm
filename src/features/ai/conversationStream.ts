import {
  applyAiEvent,
  appendSteerMessage,
  appendUserMessage,
  attemptOf,
  beginRun,
  bindRunJob,
  cancelRun,
  createConversation,
  hydrateUserMessageIds,
  appendNotice,
  placeReplayedRuns,
  resetConversation,
  resolveInteraction,
  resolveSteerById,
  takeDroppedSteers,
  truncateItemsAfter,
  type ApplyResult,
  type ChatItem,
  type ConversationState,
  type DrainedEvent,
  type SteerDelivery,
} from "./conversation";
import {
  applyHitlReplay as foldHitlReplay,
  planHitlReplay as planHitlReplayFold,
  type HitlFoldResult,
  type HitlReplayPlan,
} from "./hitlReplay";
import type { AiHitlEventDto, AiHitlSnapshotDto } from "../../ipc/types";
import type { AiUsage } from "./UsageRing";

export type StreamScheduler = (cb: () => void) => () => void;

export const rafScheduler: StreamScheduler = (cb) => {
  if (typeof requestAnimationFrame === "function") {
    const id = requestAnimationFrame(cb);
    return () => cancelAnimationFrame(id);
  }
  const id = setTimeout(cb, 16);
  return () => clearTimeout(id);
};

export const MAX_PENDING_CHARS = 64 * 1024;

interface PendingFragment {
  generation: number;
  role: "assistant" | "reasoning" | "subagent";
  text: string;
  subagent?: { parentCallId: string; subagentId: string; depth: number };
}

function positiveSafeInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 1;
}

function eventSequence(ev: Record<string, unknown>): number | null {
  return positiveSafeInteger(ev.seq) ? ev.seq : null;
}

export interface ConversationStream {
  getState(): ConversationState;
  subscribe(listener: (state: ConversationState) => void): () => void;
  beginRun(generation: number, kind?: "chat" | "takeover"): void;
  appendUser(generation: number, text: string, imageCount?: number): void;
  appendSteer(generation: number, text: string): string;
  resolveSteer(generation: number, itemId: string, delivery: SteerDelivery): void;
  takeDroppedSteers(generation: number): string[];
  bindJob(generation: number, jobId: string): void;
  resumeFromNextEvent(generation: number): void;
  pushEvent(generation: number, ev: Record<string, unknown>): ApplyResult;
  resolveInteraction(generation: number, itemId: string, nonce: string, label: string): void;
  cancelRun(generation: number, settle: boolean): void;
  restoreUsage(usage: AiUsage): void;
  reset(items?: ChatItem[]): void;
  replaceHistory(items: ChatItem[], leadingJobIds?: ReadonlySet<string>): void;
  placeReplayedRuns(leadingJobIds?: ReadonlySet<string>): void;
  truncateAfterItem(itemId: string): void;
  hydrateUserMessageIds(messages: { id?: string; role: string; content: unknown }[]): void;
  appendNotice(text: string): void;
  lastSeq(generation: number): number;
  hasGap(generation: number): boolean;
  hitlSeq(generation: number): number;
  planHitlReplay(generation: number): HitlReplayPlan;
  applyHitlReplay(
    generation: number,
    plan: HitlReplayPlan,
    events: AiHitlEventDto[],
    snapshot: AiHitlSnapshotDto | null,
  ): void;
  flush(): void;
  dispose(): void;
}

const REORDER_CAP = 1024;

export function createConversationStream(
  scheduler: StreamScheduler = rafScheduler,
): ConversationStream {
  let state = createConversation();
  let pending: PendingFragment[] = [];
  let pendingChars = 0;
  let cancelScheduled: (() => void) | null = null;
  let disposed = false;
  const listeners = new Set<(state: ConversationState) => void>();
  const lastSequences = new Map<number, number>();
  const sequenceAnchors = new Set<number>();
  const reorderBuffers = new Map<number, Map<number, Record<string, unknown>>>();
  const hitlSequences = new Map<number, number>();
  const lastSeqOf = (generation: number): number => lastSequences.get(generation) ?? 0;
  const hitlSeqOf = (generation: number): number => hitlSequences.get(generation) ?? 0;

  const publish = () => {
    for (const listener of [...listeners]) listener(state);
  };

  const cancelFrame = () => {
    if (cancelScheduled) {
      cancelScheduled();
      cancelScheduled = null;
    }
  };

  const flush = () => {
    cancelFrame();
    if (pending.length === 0) return;
    const fragments = pending;
    pending = [];
    pendingChars = 0;
    let changed = false;
    for (const fragment of fragments) {
      const result =
        fragment.role === "subagent" && fragment.subagent
          ? applyAiEvent(state, fragment.generation, {
              type: "subagentDelta",
              text: fragment.text,
              parentCallId: fragment.subagent.parentCallId,
              subagentId: fragment.subagent.subagentId,
              depth: fragment.subagent.depth,
            })
          : applyAiEvent(state, fragment.generation, {
              type: fragment.role === "assistant" ? "delta" : "reasoning",
              text: fragment.text,
            });
      if (result.accepted) {
        state = result.state;
        changed = true;
      }
    }
    if (changed) publish();
  };

  const scheduleFlush = () => {
    if (cancelScheduled || disposed) return;
    cancelScheduled = scheduler(() => {
      cancelScheduled = null;
      flush();
    });
  };

  const mutate = (fn: () => void) => {
    if (disposed) return;
    flush();
    fn();
  };

  const applyEvent = (generation: number, ev: Record<string, unknown>): ApplyResult => {
    const type = ev.type as string;
    if (type === "delta" || type === "reasoning") {
      const attempt = attemptOf(state, generation);
      if (!attempt || attempt.outcome) return { state, accepted: false, terminal: null };
      const text = typeof ev.text === "string" ? ev.text : "";
      if (!text) return { state, accepted: true, terminal: null };
      const role = type === "delta" ? "assistant" : "reasoning";
      const last = pending[pending.length - 1];
      if (last && last.generation === generation && last.role === role) {
        last.text += text;
      } else {
        pending.push({ generation, role, text });
      }
      pendingChars += text.length;
      if (pendingChars > MAX_PENDING_CHARS) {
        flush();
      } else {
        scheduleFlush();
      }
      return { state, accepted: true, terminal: null };
    }
    if (type === "subagentDelta") {
      const attempt = attemptOf(state, generation);
      if (!attempt || attempt.outcome) return { state, accepted: false, terminal: null };
      const text = typeof ev.text === "string" ? ev.text : "";
      if (!text) return { state, accepted: true, terminal: null };
      const identity = {
        parentCallId: typeof ev.parentCallId === "string" ? ev.parentCallId : "",
        subagentId: typeof ev.subagentId === "string" ? ev.subagentId : "",
        depth: Number(ev.depth) >= 1 ? Number(ev.depth) : 1,
      };
      const last = pending[pending.length - 1];
      if (
        last &&
        last.generation === generation &&
        last.role === "subagent" &&
        last.subagent?.parentCallId === identity.parentCallId &&
        last.subagent.subagentId === identity.subagentId
      ) {
        last.text += text;
      } else {
        pending.push({ generation, role: "subagent", text, subagent: identity });
      }
      pendingChars += text.length;
      if (pendingChars > MAX_PENDING_CHARS) {
        flush();
      } else {
        scheduleFlush();
      }
      return { state, accepted: true, terminal: null };
    }
    flush();
    const result = applyAiEvent(state, generation, ev);
    if (result.accepted) {
      state = result.state;
      if (result.terminal) {
        hitlSequences.delete(generation);
        reorderBuffers.delete(generation);
      }
      publish();
    }
    return result;
  };

  const drainBuffer = (generation: number, fromSeq: number, terminal: ApplyResult["terminal"]): { terminal: ApplyResult["terminal"]; events: DrainedEvent[] } => {
    const buffer = reorderBuffers.get(generation);
    if (!buffer) return { terminal, events: [] };
    let next = fromSeq + 1;
    let result = terminal;
    const events: DrainedEvent[] = [];
    while (buffer.has(next)) {
      const buffered = buffer.get(next) as Record<string, unknown>;
      buffer.delete(next);
      const applied = applyEvent(generation, buffered);
      events.push({ ev: buffered, accepted: applied.accepted });
      lastSequences.set(generation, next);
      if (applied.terminal) result = applied.terminal;
      next += 1;
    }
    if (buffer.size === 0) reorderBuffers.delete(generation);
    return { terminal: result, events };
  };

  return {
    getState: () => state,
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    beginRun(generation, kind = "chat") {
      mutate(() => {
        const next = beginRun(state, generation, kind);
        if (next !== state) {
          state = next;
          publish();
        }
      });
    },
    appendUser(generation, text, imageCount) {
      mutate(() => {
        state = appendUserMessage(state, generation, text, imageCount);
        publish();
      });
    },
    appendSteer(generation, text) {
      let id = "";
      mutate(() => {
        const appended = appendSteerMessage(state, generation, text);
        state = appended.state;
        id = appended.id;
        publish();
      });
      return id;
    },
    resolveSteer(generation, itemId, delivery) {
      mutate(() => {
        const next = resolveSteerById(state, generation, itemId, delivery);
        if (next !== state) {
          state = next;
          publish();
        }
      });
    },
    takeDroppedSteers(generation) {
      let texts: string[] = [];
      mutate(() => {
        const taken = takeDroppedSteers(state, generation);
        texts = taken.texts;
        if (taken.state !== state) {
          state = taken.state;
          publish();
        }
      });
      return texts;
    },
    bindJob(generation, jobId) {
      mutate(() => {
        const next = bindRunJob(state, generation, jobId);
        if (next !== state) {
          state = next;
          publish();
        }
      });
    },
    resumeFromNextEvent(generation) {
      if (!disposed && !lastSequences.has(generation)) sequenceAnchors.add(generation);
    },
    pushEvent(generation, ev): ApplyResult {
      if (disposed) return { state, accepted: false, terminal: null };
      const seq = eventSequence(ev);
      if (seq === null) return applyEvent(generation, ev);
      if (sequenceAnchors.has(generation) && !lastSequences.has(generation)) {
        sequenceAnchors.delete(generation);
        const anchored = applyEvent(generation, ev);
        lastSequences.set(generation, seq);
        const drained = drainBuffer(generation, seq, anchored.terminal);
        return { ...anchored, terminal: drained.terminal, drained: drained.events };
      }
      const last = lastSeqOf(generation);
      const type = ev.type as string;
      const terminalEvent =
        type === "done" || type === "error" || type === "canceled"
          ? (type as "done" | "error" | "canceled")
          : null;
      if (seq <= last) return { state, accepted: false, terminal: terminalEvent };
      if (seq > last + 1) {
        let buffer = reorderBuffers.get(generation);
        if (!buffer) {
          buffer = new Map();
          reorderBuffers.set(generation, buffer);
        }
        const gap = { from: last + 1, to: seq - 1 };
        if (buffer.size >= REORDER_CAP) {
          return { state, accepted: false, terminal: null, gap };
        }
        buffer.set(seq, ev);
        return { state, accepted: false, terminal: null, gap };
      }
      const result = applyEvent(generation, ev);
      lastSequences.set(generation, seq);
      const drained = drainBuffer(generation, seq, result.terminal);
      return { ...result, terminal: drained.terminal, drained: drained.events };
    },
    resolveInteraction(generation, itemId, nonce, label) {
      mutate(() => {
        const next = resolveInteraction(state, generation, itemId, nonce, label);
        if (next !== state) {
          state = next;
          publish();
        }
      });
    },
    cancelRun(generation, settle) {
      mutate(() => {
        const next = cancelRun(state, generation, settle);
        if (next !== state) {
          state = next;
          if (settle) {
            hitlSequences.delete(generation);
            reorderBuffers.delete(generation);
          }
          publish();
        }
      });
    },
    restoreUsage(usage) {
      mutate(() => {
        state = { ...state, usage };
        publish();
      });
    },
    reset(items = []) {
      mutate(() => {
        state = resetConversation(state, items);
        lastSequences.clear();
        reorderBuffers.clear();
        hitlSequences.clear();
        sequenceAnchors.clear();
        publish();
      });
    },
    replaceHistory(items, leadingJobIds) {
      mutate(() => {
        const activeItems = state.items.filter((item) => item.attempt !== null);
        state = placeReplayedRuns(
          { ...state, items: [...items, ...activeItems], seq: state.seq + items.length },
          leadingJobIds,
        );
        publish();
      });
    },
    placeReplayedRuns(leadingJobIds) {
      mutate(() => {
        const next = placeReplayedRuns(state, leadingJobIds);
        if (next !== state) {
          state = next;
          publish();
        }
      });
    },
    truncateAfterItem(itemId) {
      mutate(() => {
        const next = truncateItemsAfter(state, itemId);
        if (next !== state) {
          state = next;
          publish();
        }
      });
    },
    appendNotice(text) {
      mutate(() => {
        state = appendNotice(state, text);
        publish();
      });
    },
    hydrateUserMessageIds(messages) {
      mutate(() => {
        const next = hydrateUserMessageIds(state, messages);
        if (next !== state) {
          state = next;
          publish();
        }
      });
    },
    lastSeq: lastSeqOf,
    hasGap: (generation) => (reorderBuffers.get(generation)?.size ?? 0) > 0,
    hitlSeq: hitlSeqOf,
    planHitlReplay(generation) {
      return planHitlReplayFold(state, generation, hitlSeqOf(generation));
    },
    applyHitlReplay(generation, plan, events, snapshot) {
      if (disposed) return;
      flush();
      const result: HitlFoldResult = foldHitlReplay(
        state,
        generation,
        plan,
        events,
        snapshot,
        hitlSeqOf(generation),
      );
      if (result.lastSeq !== hitlSeqOf(generation)) {
        hitlSequences.set(generation, result.lastSeq);
      }
      if (result.changed) {
        state = result.state;
        publish();
      }
    },
    flush,
    dispose() {
      if (disposed) return;
      flush();
      disposed = true;
      cancelFrame();
      lastSequences.clear();
      reorderBuffers.clear();
      hitlSequences.clear();
      sequenceAnchors.clear();
      listeners.clear();
    },
  };
}
