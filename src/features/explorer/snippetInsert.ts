import { ask } from "../../ui/dialogs";
import { terminalApi } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { visibleActiveWorkspace } from "../../app/projectFocus";
import { describeError } from "../../ui/errorText";
import type { SnippetStep } from "../../ipc/types";
import { t as tr } from "../../i18n";
import { readTerminalScreen, subscribeTerminalOutput } from "../terminal/terminalOutputTap";
import {
  createOutputTail,
  createRegexMatcher,
  createTextMatcher,
  loadRegexEngine,
  regexPatternError,
  stepWaitTimeoutMs,
  waitForOutput,
  type OutputTail,
  type RegexEngine,
  type StepMatcher,
} from "./snippetWaitFor";
import { beginSnippetRun, type SnippetRunHandle } from "./snippetRuns";
import { quoted } from "../../ui/listText";

export interface Snippet {
  id: string;
  name: string;
  body: string;
  groupId: string | null;
  sort: number;
  description?: string;
  // Present and non-empty for a multi-step snippet; the commands are already rendered when it is run.
  steps?: SnippetStep[];
}

export function isMultiStep(s: Pick<Snippet, "steps">): boolean {
  return (s.steps?.length ?? 0) > 0;
}

export type SnippetAction = "insert" | "execute";

// TerminalBlock says why there is no terminal to act on: none is open, or the active one has ended.
export type TerminalBlock = "no_terminal" | "ended";

type TerminalTarget = { tabId: string } | { blocked: TerminalBlock };

export function terminalBlockText(block: TerminalBlock): string {
  return block === "no_terminal" ? tr("Open a terminal first") : tr("The current terminal is disconnected or has ended");
}

export function terminalBlockActionText(block: TerminalBlock, action: SnippetAction): string {
  if (block === "no_terminal") return action === "insert" ? tr("Open a terminal first to insert the snippet") : tr("Open a terminal first to run the snippet");
  return action === "insert"
    ? tr("The current terminal is disconnected or has ended; open a connected terminal to insert the snippet")
    : tr("The current terminal is disconnected or has ended; open a connected terminal to run the snippet");
}

// StepTargetGone says what happened to a terminal chosen earlier: it ended, or its tab was closed.
type StepTargetGone = "ended" | "closed";

function stepTargetGoneText(gone: StepTargetGone, action: SnippetAction, name: string): string {
  if (gone === "ended") {
    return action === "insert"
      ? tr("The original terminal was disconnected or has ended; \"{name}\" was not inserted", { name })
      : tr("The original terminal was disconnected or has ended; \"{name}\" was not run", { name });
  }
  return action === "insert"
    ? tr("The original terminal was closed; \"{name}\" was not inserted", { name })
    : tr("The original terminal was closed; \"{name}\" was not run", { name });
}

export function terminalTarget(): TerminalTarget {
  const st = useUi.getState();
  const ws = visibleActiveWorkspace(st);
  const pane = ws?.panes.find((p) => p.id === ws.activePaneId) ?? ws?.panes[0] ?? null;
  const tab = pane?.tabs.find((t) => t.id === pane.activeTabId) ?? null;
  if (!tab || tab.kind !== "terminal" || !tab.tabId) {
    return { blocked: "no_terminal" };
  }
  if (tab.dead || tab.exited) {
    return { blocked: "ended" };
  }
  return { tabId: tab.tabId };
}

export type InsertRisk = "none" | "execute" | "control";

export function insertRisk(body: string): InsertRisk {
  for (const ch of body) {
    const c = ch.codePointAt(0) ?? 0;
    if (c === 0x0a || c === 0x0d) return "execute";
  }
  for (const ch of body) {
    const c = ch.codePointAt(0) ?? 0;
    if (c < 0x20 || (c >= 0x7f && c <= 0x9f)) return "control";
  }
  return "none";
}

async function confirmRisk(s: Snippet, risk: InsertRisk, action: SnippetAction): Promise<boolean> {
  if (risk === "execute") {
    return ask(
      action === "insert"
        ? tr("Snippet \"{name}\" contains carriage returns or line breaks, so each line is submitted and run when you insert it. Do you still want to insert it?", { name: s.name })
        : tr("Snippet \"{name}\" contains carriage returns or line breaks, so each line is submitted and run when you run it. Do you still want to run it?", { name: s.name }),
      { kind: "warning" },
    );
  }
  if (risk === "control") {
    return ask(
      action === "insert"
        ? tr("Snippet \"{name}\" contains terminal control characters, which may run shell code, interrupt the foreground process or change the terminal state. Do you still want to insert it?", { name: s.name })
        : tr("Snippet \"{name}\" contains terminal control characters, which may run shell code, interrupt the foreground process or change the terminal state. Do you still want to run it?", { name: s.name }),
      { kind: "warning" },
    );
  }
  return true;
}

// stepTargetState reports why the terminal a run started in can no longer take input, or null while it can.
function stepTargetState(tabId: string): StepTargetGone | null {
  for (const ws of useUi.getState().workspaces) {
    for (const pane of ws.panes) {
      const tab = pane.tabs.find((t) => t.kind === "terminal" && t.tabId === tabId);
      if (!tab) continue;
      return tab.dead || tab.exited ? "ended" : null;
    }
  }
  return "closed";
}

function stepLabel(step: SnippetStep, index: number): string {
  const name = step.name.trim();
  return name ? tr("step {value} “{name}”", { value: index + 1, name }) : tr("step {value}", { value: index + 1 });
}

export interface SnippetRunOptions {
  // Run in this terminal instead of the active one.
  tabId?: string;
  // Called once when the run first waits for terminal output, so a dialog that started it can get out of the way.
  onWaiting?: () => void;
}

// Terminals with a snippet run that waits for output.
const waitingTabs = new Set<string>();

async function runSteps(s: Snippet, steps: readonly SnippetStep[], tabId: string, options: SnippetRunOptions): Promise<boolean> {
  const pushToast = useUi.getState().pushToast;
  const epoch = useUi.getState().accountEpoch;
  if (steps.some((step) => insertRisk(step.command) === "control")) {
    if (!(await confirmRisk(s, "control", "execute"))) return false;
  }
  if (!steps.some((step) => step.waitFor)) return sendSteps(s, steps, tabId, epoch, null, options);
  // Two runs waiting on one terminal would race for the same output.
  if (waitingTabs.has(tabId)) {
    pushToast("info", tr("A snippet is already waiting for output in this terminal; wait for it to finish or cancel it before running “{name}”", { name: s.name }));
    return false;
  }
  waitingTabs.add(tabId);
  try {
    return await runWaitingSteps(s, steps, tabId, epoch, options);
  } finally {
    waitingTabs.delete(tabId);
  }
}

async function runWaitingSteps(s: Snippet, steps: readonly SnippetStep[], tabId: string, epoch: number, options: SnippetRunOptions): Promise<boolean> {
  const pushToast = useUi.getState().pushToast;
  let engine: RegexEngine | null = null;
  if (steps.some((step) => step.waitFor && step.waitForRegex)) {
    try {
      engine = await loadRegexEngine();
    } catch (cause) {
      pushToast("error", tr("Could not load the regular expression engine; “{name}” was not run: {value}", { name: s.name, value: describeError(cause) }));
      return false;
    }
    if (useUi.getState().accountEpoch !== epoch) return false;
  }
  // Wait patterns are checked before anything is sent, so a bad one never leaves the run half done.
  const matchers = new Map<number, StepMatcher>();
  for (const [index, step] of steps.entries()) {
    if (!step.waitFor) continue;
    if (step.waitForRegex && engine) {
      const problem = regexPatternError(engine, step.waitFor);
      if (problem !== null) {
        pushToast("error", tr("“{name}” {step}: the wait condition is not a valid regular expression; no step was run: {value}", { name: s.name, step: stepLabel(step, index), value: problem }));
        return false;
      }
      matchers.set(index, createRegexMatcher(engine, step.waitFor));
    } else {
      matchers.set(index, createTextMatcher(step.waitFor));
    }
  }
  // The first wait starts from the current screen; every later one sees only the output after the previous step.
  const tail = createOutputTail();
  tail.append(readTerminalScreen(tabId) ?? "");
  const unsubscribeOutput = subscribeTerminalOutput(tabId, tail.appendBytes);
  const abort = new AbortController();
  const run = beginSnippetRun({ name: s.name, total: steps.length, cancel: () => abort.abort() });
  // A closed or ended terminal and an account switch end a wait at once instead of after its timeout.
  const unsubscribeUi = useUi.subscribe((state) => {
    if (state.accountEpoch !== epoch || stepTargetState(tabId)) abort.abort();
  });
  try {
    return await sendSteps(s, steps, tabId, epoch, { tail, matchers, signal: abort.signal, run }, options);
  } finally {
    unsubscribeUi();
    unsubscribeOutput();
    run.end();
  }
}

interface StepWaits {
  tail: OutputTail;
  matchers: ReadonlyMap<number, StepMatcher>;
  signal: AbortSignal;
  run: SnippetRunHandle;
}

async function sendSteps(
  s: Snippet,
  steps: readonly SnippetStep[],
  tabId: string,
  epoch: number,
  waits: StepWaits | null,
  options: SnippetRunOptions,
): Promise<boolean> {
  const pushToast = useUi.getState().pushToast;
  let notifiedWaiting = false;
  for (const [index, step] of steps.entries()) {
    const done = index;
    if (useUi.getState().accountEpoch !== epoch) return false;
    const matcher = waits?.matchers.get(index);
    if (waits && matcher && step.waitFor) {
      waits.run.update({ step: index + 1, waitingFor: step.waitFor });
      if (!notifiedWaiting) {
        notifiedWaiting = true;
        options.onWaiting?.();
      }
      const timeoutMs = stepWaitTimeoutMs(step);
      const outcome = await waitForOutput(waits.tail, matcher, timeoutMs, waits.signal);
      waits.run.update({ waitingFor: null });
      if (useUi.getState().accountEpoch !== epoch) return false;
      if (outcome === "timeout") {
        pushToast("error", tr("“{name}” {step}: timed out waiting for output “{pattern}” ({seconds} s); stopped after step {done}", {
          name: s.name, step: stepLabel(step, index), pattern: step.waitFor, seconds: Math.round(timeoutMs / 100) / 10, done,
        }));
        return false;
      }
      if (outcome === "cancelled") {
        const blocked = stepTargetState(tabId);
        pushToast("info", blocked
          ? tr("{blocked}; stopped \"{name}\" after {done} steps", { blocked, name: s.name, done })
          : tr("Cancelled “{name}”: stopped after step {done}", { name: s.name, done }));
        return false;
      }
    } else {
      waits?.run.update({ step: index + 1 });
    }
    if (step.confirm) {
      const title = step.name.trim() ? quoted(step.name.trim()) : "";
      const ok = await ask(
        tr("Step {value} / {length}{title} of snippet \"{name}\" will run:\n{command}\n\nRun it?", { name: s.name, value: index + 1, length: steps.length, title, command: step.command }),
        { kind: "warning" },
      );
      if (useUi.getState().accountEpoch !== epoch) return false;
      if (!ok) {
        pushToast("info", tr("Stopped \"{name}\" after step {done}", { name: s.name, done }));
        return false;
      }
    }
    const blocked = stepTargetState(tabId);
    if (blocked) {
      pushToast("info", tr("{blocked}; stopped \"{name}\" after {done} steps", { blocked, name: s.name, done }));
      return false;
    }
    // Cancelled while a confirmation was open.
    if (waits?.signal.aborted) {
      pushToast("info", tr("Cancelled “{name}”: stopped after step {done}", { name: s.name, done }));
      return false;
    }
    const payload = /[\r\n]$/.test(step.command) ? step.command : step.command + "\r";
    // Output that arrives from here on belongs to this step.
    waits?.tail.clear();
    try {
      await terminalApi.write(tabId, new TextEncoder().encode(payload));
    } catch (e) {
      pushToast("error", tr("Run failed: {value} (ran up to step {done})", { value: describeError(e), done }));
      return false;
    }
  }
  pushToast("success", tr("Ran \"{name}\" · {length} steps", { name: s.name, length: steps.length }));
  return true;
}

// runSnippetAction acts on the active terminal, or on options.tabId (a terminal id) when the caller chose the terminal.
export async function runSnippetAction(s: Snippet, action: SnippetAction, options: SnippetRunOptions = {}): Promise<boolean> {
  const target = options.tabId ? { tabId: options.tabId } : undefined;
  const pushToast = useUi.getState().pushToast;
  if (isMultiStep(s)) {
    if (action === "insert") {
      pushToast("info", tr("Multi-step snippets can only be run, not inserted"));
      return false;
    }
    const first = target ?? terminalTarget();
    if ("blocked" in first) {
      pushToast("info", terminalBlockActionText(first.blocked, action));
      return false;
    }
    const missing = target ? stepTargetState(first.tabId) : null;
    if (missing) {
      pushToast("info", stepTargetGoneText(missing, action, s.name));
      return false;
    }
    return runSteps(s, s.steps ?? [], first.tabId, options);
  }
  const resolved = target ?? terminalTarget();
  if ("blocked" in resolved) {
    pushToast("info", terminalBlockActionText(resolved.blocked, action));
    return false;
  }
  // A terminal the caller chose earlier may have closed or ended while variables were being filled in.
  const gone = target ? stepTargetState(resolved.tabId) : null;
  if (gone) {
    pushToast("info", stepTargetGoneText(gone, action, s.name));
    return false;
  }
  const risk = insertRisk(s.body);
  if (risk !== "none" && !(await confirmRisk(s, risk, action))) return false;
  const payload =
    action === "execute" && !/[\r\n]$/.test(s.body) ? s.body + "\r" : s.body;
  try {
    await terminalApi.write(resolved.tabId, new TextEncoder().encode(payload));
    pushToast(
      "success",
      action === "insert"
        ? risk === "none"
          ? tr("Inserted \"{name}\"; press Enter to run", { name: s.name })
          : risk === "execute"
            ? tr("Inserted \"{name}\" · ran line by line at carriage returns or line breaks", { name: s.name })
            : tr("Inserted \"{name}\" · control characters may have changed the terminal state", { name: s.name })
        : risk === "none"
          ? tr("Ran \"{name}\"", { name: s.name })
          : risk === "execute"
            ? tr("Ran \"{name}\" · ran line by line at carriage returns or line breaks", { name: s.name })
            : tr("Ran \"{name}\" · control characters may have changed the terminal state", { name: s.name }),
    );
    return true;
  } catch (e) {
    pushToast("error", action === "insert" ? tr("Failed to insert the snippet: {error}", { error: describeError(e) }) : tr("Failed to run the snippet: {error}", { error: describeError(e) }));
    return false;
  }
}

export function insertSnippet(s: Snippet, options?: SnippetRunOptions): Promise<boolean> {
  return runSnippetAction(s, "insert", options);
}

export function executeSnippet(s: Snippet, options?: SnippetRunOptions): Promise<boolean> {
  return runSnippetAction(s, "execute", options);
}
