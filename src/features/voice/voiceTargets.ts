import type { VoiceController } from "./voiceSession";
import type { VoiceStyle } from "./voiceApi";

export type TerminalTypeResult = { ok: true } | { ok: false; message: string | null };

/** A place with its own voice input that the shortcut can address: an AI composer or a terminal. */
export interface VoiceInputTarget {
  controller: VoiceController;
  /** Whether focus on this element addresses the target. */
  owns: (element: Element) => boolean;
  /** Set by terminals: which workspace tab it is, and typing text through its paste path without pressing Enter. */
  terminal?: {
    tabId: () => string;
    type: (text: string, style: VoiceStyle) => Promise<TerminalTypeResult>;
  };
}

/** A recording without a target of its own, shown in the floating panel. */
export interface FloatingVoice {
  id: number;
  controller: VoiceController;
  /** The text field to insert into; null for the clipboard. */
  field: HTMLElement | null;
  /** What had focus when the shortcut was pressed. */
  origin: Element | null;
  /** The composer or terminal that started this recording is gone or closed. */
  orphaned: boolean;
  /** The text exists only in the panel, because the clipboard refused it. */
  unsaved: boolean;
}

const targets = new Set<VoiceInputTarget>();
let floating: readonly FloatingVoice[] = [];
let hosts = 0;
let nextId = 1;
const listeners = new Set<() => void>();

function publish(): void {
  for (const listener of [...listeners]) listener();
}

export function subscribeVoiceTargets(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function registerVoiceTarget(target: VoiceInputTarget): () => void {
  targets.add(target);
  publish();
  return () => {
    targets.delete(target);
    publish();
  };
}

export function voiceTargetAt(element: Element): VoiceInputTarget | null {
  for (const target of targets) if (target.owns(element)) return target;
  return null;
}

export function terminalVoiceTarget(tabId: string | null): VoiceInputTarget["terminal"] | null {
  if (!tabId) return null;
  for (const target of targets) if (target.terminal?.tabId() === tabId) return target.terminal;
  return null;
}

export function floatingVoices(): readonly FloatingVoice[] {
  return floating;
}

/** Shows a controller in the floating panel until it goes back to idle. Returns false when no panel is mounted. */
export function floatVoice(
  controller: VoiceController,
  options: { field?: HTMLElement | null; origin?: Element | null; orphaned?: boolean } = {},
): boolean {
  if (hosts === 0) return false;
  const voice: FloatingVoice = {
    id: nextId++,
    controller,
    field: options.field ?? null,
    origin: options.origin ?? null,
    orphaned: options.orphaned ?? false,
    unsaved: false,
  };
  const unsubscribe = controller.subscribe((state) => {
    if (state.phase !== "idle") return;
    unsubscribe();
    floating = floating.filter((item) => item !== voice);
    publish();
  });
  // A finished result makes room for the next recording, unless its text exists nowhere else.
  const keeps = (item: FloatingVoice) => item.unsaved || (item.controller.state.phase !== "done" && item.controller.state.phase !== "error");
  floating = [...floating.filter(keeps), voice];
  publish();
  return true;
}

/** Called by the floating host while it is mounted; unmounting it drops what it shows. */
export function mountFloatingVoices(): () => void {
  hosts += 1;
  return () => {
    hosts -= 1;
    if (hosts > 0) return;
    for (const voice of floating) voice.controller.cancel();
    floating = [];
  };
}
