import {
  EVENTS,
  listenEvent,
  type TerminalControlEvent,
  type TerminalInputSourceEvent,
  type TerminalThrottledEvent,
} from "../../ipc/events";
import { useUi } from "../../app/store";

// One terminal://control, terminal://throttled and terminal://input-source listener serves every terminal pane: each
// pane attaches a sink that names its current backend tab, instead of adding three IPC listeners per pane.

export interface TerminalEventSink {
  // The backend tab the pane shows right now (read per event, so a tab switch needs no resubscription).
  tabId: () => string | null;
  control: (event: TerminalControlEvent) => void;
  throttled: (event: TerminalThrottledEvent) => void;
  inputSource: (event: TerminalInputSourceEvent) => void;
}

const PENDING_LIMIT = 64;
const LAST_CONTROL_LIMIT = 256;

const sinks = new Set<TerminalEventSink>();
// The latest control event of each tab (each one carries the tab's full state): a pane about to attach a tab applies
// it, since viewers watching through a preview link are only announced by control events.
const pendingControl = new Map<string, TerminalControlEvent>();
// The last control event of each tab a pane showed, to tell recording notifications apart from ordinary updates.
const lastControl = new Map<string, TerminalControlEvent>();
let unlisten: (() => void)[] = [];
let generation = 0;

function remember(map: Map<string, TerminalControlEvent>, event: TerminalControlEvent, limit: number): void {
  map.delete(event.tabId);
  map.set(event.tabId, event);
  if (map.size > limit) {
    const oldest = map.keys().next().value;
    if (oldest !== undefined) map.delete(oldest);
  }
}

function withoutVersion(event: TerminalControlEvent): string {
  const { version: _version, ...rest } = event;
  return JSON.stringify(rest);
}

// A recording status change (started elsewhere, stopped at its size limit or by an error) reaches the frontend only as
// a control event that repeats the tab's current state with a new version: the payload has no recording field. So
// the recording status is reread for such a repeat, for an exit (which ends a recording) and for the first event a
// pane sees, but not for the resize, title, directory and viewer updates that make up most control traffic. While a
// recording runs every control event rereads it, so a stop is never missed when its notification was merged.
function recordingRelevant(event: TerminalControlEvent): boolean {
  const previous = lastControl.get(event.tabId);
  if (previous && event.version <= previous.version) return false;
  remember(lastControl, event, LAST_CONTROL_LIMIT);
  if (!previous) return true;
  if (useUi.getState().recordings[event.tabId]?.state === "running") return true;
  if (previous.exited !== event.exited) return true;
  return withoutVersion(previous) === withoutVersion(event);
}

function onControl(event: TerminalControlEvent): void {
  if (!event || typeof event.tabId !== "string") return;
  const pending = pendingControl.get(event.tabId);
  if (!pending || event.version > pending.version) remember(pendingControl, event, PENDING_LIMIT);
  let owned = false;
  for (const sink of [...sinks]) {
    if (sink.tabId() !== event.tabId) continue;
    owned = true;
    sink.control(event);
  }
  if (owned && recordingRelevant(event)) void useUi.getState().resyncRecording(event.tabId);
}

function onThrottled(event: TerminalThrottledEvent): void {
  for (const sink of [...sinks]) if (sink.tabId() === event.tabId) sink.throttled(event);
}

function onInputSource(event: TerminalInputSourceEvent): void {
  for (const sink of [...sinks]) if (sink.tabId() === event.tabId) sink.inputSource(event);
}

function start(): void {
  const current = ++generation;
  const subscribe = <T,>(topic: string, handler: (payload: T) => void) => {
    void listenEvent<T>(topic, handler).then(
      (off) => {
        if (current === generation) unlisten.push(off);
        else off();
      },
      () => undefined,
    );
  };
  subscribe(EVENTS.terminalControl, onControl);
  subscribe(EVENTS.terminalThrottled, onThrottled);
  subscribe(EVENTS.terminalInputSource, onInputSource);
}

function stop(): void {
  generation += 1;
  for (const off of unlisten) off();
  unlisten = [];
  pendingControl.clear();
  lastControl.clear();
}

export function attachTerminalEvents(sink: TerminalEventSink): () => void {
  sinks.add(sink);
  if (sinks.size === 1) start();
  let attached = true;
  return () => {
    if (!attached) return;
    attached = false;
    sinks.delete(sink);
    if (sinks.size === 0) stop();
  };
}

// The latest control event seen for a tab no pane may have shown yet; the pane's version gate drops one it already applied.
export function pendingTerminalControl(tabId: string): TerminalControlEvent | undefined {
  return pendingControl.get(tabId);
}

export function resetTerminalEventsForTest(): void {
  sinks.clear();
  stop();
}
