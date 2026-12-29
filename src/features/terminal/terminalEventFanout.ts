import {
  EVENTS,
  listenEvent,
  type TerminalControlEvent,
  type TerminalInputSourceEvent,
  type TerminalThrottledEvent,
} from "../../ipc/events";
import { patchAggregateSessionTitle } from "../../app/sessionAggregate";
import { useUi } from "../../app/store";
import { reconcileBackendTabTitle } from "../../app/terminalViewStore";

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
const controlListeners = new Set<(event: TerminalControlEvent) => void>();
// The latest control event of each tab (each one carries the tab's full state): a pane about to attach a tab applies
// it, since viewers watching through a preview link are only announced by control events.
const pendingControl = new Map<string, TerminalControlEvent>();
// The last control event of each tab a pane showed, to tell recording notifications apart from ordinary updates.
const lastControl = new Map<string, TerminalControlEvent>();
let controlUnlisten: (() => void) | null = null;
let controlGeneration = 0;
let controlSubscribed = false;
let sinkUnlisten: (() => void)[] = [];
let sinkGeneration = 0;

function remember(map: Map<string, TerminalControlEvent>, event: TerminalControlEvent, limit: number): void {
  map.delete(event.tabId);
  map.set(event.tabId, event);
  if (map.size > limit) {
    const oldest = map.keys().next().value;
    if (oldest !== undefined) map.delete(oldest);
  }
}

// The recording status is reread for the event a recording status change emits (recordingChanged: started elsewhere,
// stopped at its size limit or by an error), for an exit (which ends a recording) and for the first event a pane sees,
// but not for the resize, title, directory and viewer updates that make up most control traffic. While a recording
// runs every control event rereads it, so a stop is never missed when its notification was merged.
function recordingRelevant(event: TerminalControlEvent): boolean {
  const previous = lastControl.get(event.tabId);
  if (previous && event.version <= previous.version) return false;
  remember(lastControl, event, LAST_CONTROL_LIMIT);
  if (!previous || event.recordingChanged) return true;
  if (useUi.getState().recordings[event.tabId]?.state === "running") return true;
  return previous.exited !== event.exited;
}

function reconcileWorkspaceTitles(event: TerminalControlEvent): void {
  const workspaces = useUi.getState().workspaces;
  if (!workspaces) return;
  for (const workspace of workspaces) {
    for (const pane of workspace.panes) {
      for (const tab of pane.tabs) {
        if (tab.tabId === event.tabId) {
          void reconcileBackendTabTitle(tab.id, event, null);
        }
      }
    }
  }
}

function onControl(event: TerminalControlEvent): void {
  if (!event || typeof event.tabId !== "string") return;
  const pending = pendingControl.get(event.tabId);
  if (!pending || event.version > pending.version) remember(pendingControl, event, PENDING_LIMIT);
  for (const listener of [...controlListeners]) listener(event);
  let owned = false;
  for (const sink of [...sinks]) {
    if (sink.tabId() !== event.tabId) continue;
    owned = true;
    sink.control(event);
  }
  // Reconcile title even when no TerminalPane is mounted for this tab (e.g., background tab or inactive workspace).
  reconcileWorkspaceTitles(event);
  if (event.titleCustom !== undefined) {
    patchAggregateSessionTitle(event.tabId, event.title ?? "", event.titleCustom);
  }
  if (owned && recordingRelevant(event)) void useUi.getState().resyncRecording(event.tabId);
}

function onThrottled(event: TerminalThrottledEvent): void {
  for (const sink of [...sinks]) if (sink.tabId() === event.tabId) sink.throttled(event);
}

function onInputSource(event: TerminalInputSourceEvent): void {
  for (const sink of [...sinks]) if (sink.tabId() === event.tabId) sink.inputSource(event);
}

function startControl(): void {
  if (controlSubscribed) return;
  controlSubscribed = true;
  const current = ++controlGeneration;
  void listenEvent<TerminalControlEvent>(EVENTS.terminalControl, onControl).then(
    (off) => {
      if (current === controlGeneration && controlSubscribed) controlUnlisten = off;
      else off();
    },
    () => {
      if (current === controlGeneration) controlSubscribed = false;
    },
  );
}

function stopControl(): void {
  if (!controlSubscribed) return;
  controlSubscribed = false;
  controlGeneration += 1;
  controlUnlisten?.();
  controlUnlisten = null;
  pendingControl.clear();
  lastControl.clear();
}

function startSinks(): void {
  startControl();
  const current = ++sinkGeneration;
  const subscribe = <T,>(topic: string, handler: (payload: T) => void) => {
    void listenEvent<T>(topic, handler).then(
      (off) => {
        if (current === sinkGeneration) sinkUnlisten.push(off);
        else off();
      },
      () => undefined,
    );
  };
  subscribe(EVENTS.terminalThrottled, onThrottled);
  subscribe(EVENTS.terminalInputSource, onInputSource);
}

function stopSinks(): void {
  sinkGeneration += 1;
  for (const off of sinkUnlisten) off();
  sinkUnlisten = [];
  lastControl.clear();
  if (controlListeners.size === 0) stopControl();
}

export function subscribeTerminalControl(listener: (event: TerminalControlEvent) => void): () => void {
  controlListeners.add(listener);
  startControl();
  let attached = true;
  return () => {
    if (!attached) return;
    attached = false;
    controlListeners.delete(listener);
    if (controlListeners.size === 0 && sinks.size === 0) stopControl();
  };
}

export function attachTerminalEvents(sink: TerminalEventSink): () => void {
  sinks.add(sink);
  if (sinks.size === 1) startSinks();
  let attached = true;
  return () => {
    if (!attached) return;
    attached = false;
    sinks.delete(sink);
    if (sinks.size === 0) stopSinks();
  };
}

// The latest control event seen for a tab no pane may have shown yet; the pane's version gate drops one it already applied.
export function pendingTerminalControl(tabId: string): TerminalControlEvent | undefined {
  return pendingControl.get(tabId);
}

export function resetTerminalEventsForTest(): void {
  sinks.clear();
  controlListeners.clear();
  stopSinks();
  stopControl();
}
