import { memo, useState, useMemo, useEffect } from "react";
import { type ChatItem, type ConfirmItem, type QuestionItem, type SubagentTimeline } from "../conversation";
import { IconEdit, IconImage, IconAlert, IconRefresh, IconShield, IconLoader, IconCheck, IconXCircle, IconChevronRight, IconBot, IconList, IconPlay, IconLayers } from "../../../ui/icons";
import { Markdown } from "../Markdown";
import { type EnvironmentConfirmationChallenge, evaluateEnvironmentConfirmation, isManagedDeviceEnvironment, MANAGED_DEVICE_ENVIRONMENT_HINT, targetKey, environmentDisplayLabel } from "../../production/environmentConfirmation";
import { simpleDiff, hasVisibleChange, diffLineText } from "../diff";
import { useUi } from "../../../app/store";
import { openAiChangeReview } from "../../files/aiReview";
import { toolLabel, extractUrls, splitUserRefs } from "./aiSidebarShared";
import { confirmCommandText, resolutionLabel, TOOL_USER_DENIED } from "./aiConfirmLabels";
import { type ToolGroup, toolGroupSummary, toolGroupFailedText } from "../toolGroups";
import { scheduledRunLabel } from "../scheduledRun";
import { t, translateMessage } from "../../../i18n";


export const ChatBubble = memo(function ChatBubble({
  item,
  streaming,
  planApproved,
  onApprovePlan,
  onRetry,
  onContinue,
  onEdit,
  readOnly = false,
}: {
  item: ChatItem;
  streaming: boolean;
  planApproved: boolean;
  onApprovePlan: () => void;
  onRetry: (item: ChatItem) => void;
  // onContinue is set on the latest step-limit notice; it starts a new run in the same conversation.
  onContinue?: () => void;
  onEdit: (item: ChatItem) => void;
  // readOnly shows a saved conversation without its actions (edit, retry, plan approval), as in the AI workbench.
  readOnly?: boolean;
}) {
  if (item.role === "user" && item.event) {
    return (
      <div className="flex items-center gap-1.5 text-[11px] text-neutral-500" data-testid="ai-event-trigger">
        <span className="h-px flex-1 bg-neutral-800" />
        <span title={item.text}>{t("Run triggered by a terminal event")}</span>
        <span className="h-px flex-1 bg-neutral-800" />
      </div>
    );
  }
  if (item.role === "user" && item.scheduled) {
    return (
      <div className="flex items-center gap-1.5 text-[11px] text-neutral-500" data-testid="ai-scheduled-trigger">
        <span className="h-px flex-1 bg-neutral-800" />
        <span title={item.text}>{scheduledRunLabel(item.triggerName, item.triggerAt)}</span>
        <span className="h-px flex-1 bg-neutral-800" />
      </div>
    );
  }
  if (item.role === "notice") {
    return (
      <div role="status" className="flex items-center gap-1.5 text-[11px] text-[var(--nx-fg-warning)]" data-testid="ai-notice">
        <span className="h-px flex-1 bg-neutral-800" />
        <span>{item.text}</span>
        <span className="h-px flex-1 bg-neutral-800" />
      </div>
    );
  }
  if (item.role === "user") {
    const { refs, body } = splitUserRefs(item.text);
    return (
      <div className="group/user relative ml-10 rounded-[10px] rounded-br-[3px] border border-blue-500/25 bg-blue-500/20 px-3 py-2 text-[12.3px] leading-relaxed text-[var(--nx-fg-on-tint)]">
        {item.messageId && !readOnly ? (
          <button
            type="button"
            className="absolute right-1.5 top-1.5 rounded p-0.5 text-[var(--nx-fg-soft)] opacity-0 transition-opacity hover:text-neutral-100 focus:opacity-100 group-hover/user:opacity-100 pointer-coarse:opacity-100"
            title={t("Edit and resend")}
            aria-label={t("Edit and resend")}
            onClick={() => onEdit(item)}
          >
            <IconEdit size={11} />
          </button>
        ) : null}
        {item.imageCount ? (
          <div className="mb-1 flex items-center gap-1 text-[11px] text-[var(--nx-fg-soft)]">
            <IconImage size={11} />
            {t("{imageCount} images", { imageCount: item.imageCount })}
          </div>
        ) : null}
        {refs.length > 0 ? (
          <ul className="mb-1 flex flex-wrap gap-1" aria-label={t("Reference")}>
            {refs.map((ref, index) => (
              <li
                key={`${index}:${ref}`}
                className="max-w-full truncate rounded border border-blue-400/30 bg-blue-500/15 px-1.5 py-px text-[11px] text-[var(--nx-fg-soft)]"
                title={ref}
              >
                @{ref}
              </li>
            ))}
          </ul>
        ) : null}
        <pre className="font-sans break-words whitespace-pre-wrap">{body}</pre>
        {item.steer ? (
          <div className="mt-1 text-[10.5px] text-[var(--nx-fg-soft)]">
            {item.steer === "pending"
              ? t("Extra instruction · Waiting to be delivered…")
              : item.steer === "delivered"
                ? t("Extra instruction · Delivered")
                : t("Extra instruction · Not delivered")}
          </div>
        ) : null}
      </div>
    );
  }
  if (item.role === "assistant") {
    return (
      <div className="mr-2 rounded-[10px] rounded-bl-[3px] border border-neutral-800 bg-neutral-800 px-3 py-2 text-[12.3px] leading-relaxed text-neutral-200">
        <Markdown text={item.text} streaming={streaming} />
        {item.interrupted ? (
          <div className="mt-1 text-[10.5px] text-[var(--nx-fg-tertiary)]">{t("Answer interrupted")}</div>
        ) : null}
      </div>
    );
  }
  if (item.role === "reasoning") {
    return <ReasoningBubble text={item.text} streaming={streaming} />;
  }
  if (item.role === "confirm" || item.role === "question") {
    return <InteractionRecord item={item} />;
  }
  if (item.role === "compact") {
    return (
      <details className="rounded-lg border border-dashed border-neutral-800 px-2.5 py-1.5 text-[11px] text-neutral-500">
        <summary className="cursor-pointer select-none">
          {item.messages > 0
            ? t("Context compressed ({messages} messages); later replies are based on the summary below", { messages: item.messages })
            : t("Context compressed; later replies are based on the summary below")}
        </summary>
        <div className="mt-1.5 whitespace-pre-wrap text-[11.5px] leading-relaxed text-neutral-400">{item.text}</div>
      </details>
    );
  }
  if (item.role === "outcome") {
    if (item.outcome === "error" && item.maxIterations) {
      // Reaching the step limit pauses the run; it is not a failure.
      return (
        <div
          role="status"
          className="flex items-start gap-1.5 rounded-lg border border-amber-500/30 bg-amber-500/[0.08] px-2.5 py-2 text-[11.5px] leading-relaxed text-[var(--nx-fg-warning)]"
        >
          <IconAlert size={12} className="mt-0.5 shrink-0" />
          <span className="whitespace-pre-wrap">{item.text}</span>
          {onContinue ? (
            <button
              type="button"
              className="nx-btn nx-btn-outline nx-btn-xs ml-auto shrink-0"
              title={t("Let the AI continue in this conversation")}
              onClick={onContinue}
            >
              <IconPlay size={11} />
              {t("Continue")}
            </button>
          ) : null}
        </div>
      );
    }
    if (item.outcome === "error") {
      return (
        <div
          role="alert"
          className="flex items-start gap-1.5 rounded-lg border border-red-500/30 bg-red-500/[0.08] px-2.5 py-2 text-[11.5px] leading-relaxed text-red-200"
        >
          <IconAlert size={12} className="mt-0.5 shrink-0 text-red-300" />
          <span className="whitespace-pre-wrap">{t("This reply failed: {text}", { text: item.text })}</span>
          {item.retryable && !readOnly ? (
            <button
              className="nx-btn nx-btn-outline nx-btn-xs ml-auto shrink-0"
              title={t("Answer again using the same message")}
              onClick={() => onRetry(item)}
            >
              <IconRefresh size={11} />
              {t("Retry")}
            </button>
          ) : null}
        </div>
      );
    }
    return (
      <div
        role="status"
        className={`flex items-center justify-center gap-1.5 py-0.5 text-[10.5px] ${
          item.outcome === "canceled" ? "text-[var(--nx-fg-warning)]" : "text-[var(--nx-fg-tertiary)]"
        }`}
      >
        {item.text}
      </div>
    );
  }
  if (item.role === "diff") return <DiffBubble item={item} readOnly={readOnly} />;
  if (item.role === "plan") {
    return <PlanBubble item={item} approved={planApproved} onApprove={onApprovePlan} readOnly={readOnly} />;
  }
  if (item.role === "tool") return <ToolBubble item={item} />;
  return null;
});

// The folded row of a run of tool calls. Calls that are running, failed or waiting for the user render below it even
// while it is closed; opening it shows every call of the run.
export function ToolGroupSummary({
  group,
  expanded,
  onToggle,
}: {
  group: ToolGroup;
  expanded: boolean;
  onToggle: (key: string) => void;
}) {
  const failed = toolGroupFailedText(group);
  return (
    <button
      type="button"
      data-tool-group={group.key}
      className="flex w-full min-w-0 items-center gap-1.5 rounded-lg border border-neutral-800 bg-neutral-900/40 px-2.5 py-1.5 text-left text-[11px] text-neutral-400 hover:text-neutral-200"
      aria-expanded={expanded}
      title={expanded ? t("Collapse tool calls") : t("Expand tool calls")}
      onClick={() => onToggle(group.key)}
    >
      <IconChevronRight size={10} className={`shrink-0 text-neutral-500 ${expanded ? "rotate-90" : ""}`} />
      <IconLayers size={11} className="shrink-0 text-neutral-500" />
      <span className="min-w-0 flex-1 truncate">{toolGroupSummary(group)}</span>
      {failed ? <span className="nx-badge nx-badge-red shrink-0">{failed}</span> : null}
    </button>
  );
}

// Reasoning stays collapsed: while it streams, only its newest lines show
// under the summary, and opening it shows all of it.
function ReasoningBubble({ text, streaming }: { text: string; streaming: boolean }) {
  const [open, setOpen] = useState(false);
  return (
    <div className="ml-1 border-l-2 border-neutral-700 pl-2.5 text-[11.5px] leading-relaxed text-neutral-500">
      <details open={open} onToggle={(event) => setOpen(event.currentTarget.open)}>
        <summary className="cursor-pointer select-none text-[10.5px] text-[var(--nx-fg-tertiary)] hover:text-neutral-400">
          {streaming
            ? t("Reasoning ({length} characters) · In progress", { length: text.length })
            : t("Reasoning ({length} characters)", { length: text.length })}
        </summary>
        <div className="mt-1 whitespace-pre-wrap italic">{text}</div>
      </details>
      {streaming && !open && text.trim() ? (
        <div
          data-testid="reasoning-preview"
          className="mt-1 flex max-h-[5em] flex-col justify-end overflow-hidden whitespace-pre-wrap italic [mask-image:linear-gradient(to_bottom,transparent,black_1.6em)]"
        >
          <div>{text.trimEnd()}</div>
        </div>
      ) : null}
    </div>
  );
}

function InteractionRecord({ item }: { item: ConfirmItem | QuestionItem }) {
  const pending = item.resolution === undefined;
  const text =
    item.role === "confirm"
      ? pending
        ? t("Waiting for confirmation: {value}", { value: toolLabel(item.tool) })
        : `${toolLabel(item.tool)} · ${resolutionLabel(item.resolution ?? "")}`
      : pending
        ? t("Waiting for an answer: {question}", { question: item.question })
        : t("Question · {resolution}", { resolution: item.resolution });
  return (
    <div
      className={`flex items-center gap-1.5 text-[10.5px] ${
        pending ? "text-[var(--nx-fg-warning)]" : "text-[var(--nx-fg-tertiary)]"
      }`}
      title={text}
    >
      {item.role === "confirm" ? <IconShield size={10} className="shrink-0" /> : <IconAlert size={10} className="shrink-0" />}
      <span className="truncate">{text}</span>
    </div>
  );
}

// Matches the backend refusal text exactly, half-width colon included; it is not display copy.
const POLICY_DENIED_PREFIX = t("Denied by permission policy: ");
const USER_DENIED_TEXT = t("The user declined this action");

// blockedOutcome recognizes the two refusals the backend reports as tool
// failures, so the card shows them as interceptions rather than errors.
function blockedOutcome(text: string): { by: "policy" | "user"; reason: string } | null {
  const trimmed = text.trim();
  if (trimmed.startsWith(POLICY_DENIED_PREFIX)) return { by: "policy", reason: trimmed.slice(POLICY_DENIED_PREFIX.length) };
  if (trimmed === USER_DENIED_TEXT) return { by: "user", reason: "" };
  return null;
}

function firstLine(text: string): string {
  return text.trim().split(/\r?\n/, 1)[0] ?? "";
}

// The bubble is one line until opened: the tool, its input, the outcome. Opening it shows the whole input and
// output. A failure or refusal keeps its first line visible while closed, so a collapsed card never hides an error.
function ToolBubble({ item }: { item: Extract<ChatItem, { role: "tool" }> }) {
  const [open, setOpen] = useState(false);
  const running = item.summary === undefined;
  const full = item.text ?? "";
  const preview = item.summary ?? "";
  const output = full || preview;
  const blocked = !running && !item.ok && !item.panic ? blockedOutcome(output) : null;
  const body = blocked ? (blocked.by === "policy" ? t("Blocked because: {reason}", { reason: blocked.reason }) : TOOL_USER_DENIED.body) : output;
  const headline = !running && !item.ok ? firstLine(body) : "";
  return (
    <div
      className="rounded-lg border border-neutral-800 bg-neutral-900/70 px-2.5 py-2 text-[11.5px]"
      aria-busy={running}
    >
      <div className="flex items-center gap-1.5">
        <button
          type="button"
          className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
          aria-expanded={open}
          title={open ? t("Collapse input and output") : t("Expand input and output")}
          onClick={() => setOpen((v) => !v)}
        >
          <IconChevronRight size={10} className={`shrink-0 text-neutral-500 ${open ? "rotate-90" : ""}`} />
          <span className="nx-badge nx-badge-purple shrink-0" title={item.name}>{toolLabel(item.name)}</span>
          <span className="min-w-0 flex-1 truncate font-mono text-neutral-400">{item.display}</span>
        </button>
        <span className="sr-only">
          {running ? t("Tool running") : item.panic ? t("Tool error") : item.ok ? t("Tool succeeded") : blocked ? (blocked.by === "policy" ? t("Blocked by permission policy") : TOOL_USER_DENIED.status) : t("Tool failed")}
        </span>
        {item.panic && !running ? <span className="nx-badge nx-badge-red">{t("Error")}</span> : null}
        {blocked ? (
          <span className={blocked.by === "policy" ? "nx-badge nx-badge-amber" : "nx-badge"}>
            <IconShield size={10} className="mr-0.5 inline" />
            {blocked.by === "policy" ? t("Blocked") : TOOL_USER_DENIED.badge}
          </span>
        ) : running ? (
          <IconLoader size={11} className="animate-spin text-amber-300" />
        ) : item.ok ? (
          <IconCheck size={12} className="text-green-300" />
        ) : (
          <IconXCircle size={12} className="text-red-300" />
        )}
        {!running && !blocked && item.exitCode !== null && item.exitCode !== undefined && (
          <span className="font-mono text-[10px] text-neutral-500">{item.exitCode}</span>
        )}
      </div>
      {!open && headline && (
        <p className="mt-1 truncate pl-4 text-[10.5px] text-neutral-500" title={headline}>
          {headline}
        </p>
      )}
      {item.subagent ? <SubagentTimelineView timeline={item.subagent} /> : null}
      {open && (item.display || body) && (
        <div className="mt-1.5 flex flex-col gap-1.5">
          {item.display && (
            <div>
              <div className="text-[10px] text-neutral-500">{t("Input")}</div>
              <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-all font-mono text-[10.5px] text-neutral-300">
                {item.display}
              </pre>
            </div>
          )}
          {body && (
            <div>
              <div className="text-[10px] text-neutral-500">{blocked ? t("Result") : t("Output ({length} characters)", { length: output.length })}</div>
              <pre className="max-h-[26rem] overflow-auto whitespace-pre-wrap font-mono text-[10.5px] text-neutral-300">
                {body}
              </pre>
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function SubagentTimelineView({ timeline }: { timeline: SubagentTimeline }) {
  const [open, setOpen] = useState(timeline.status === "running");
  const running = timeline.status === "running";
  const label = running
    ? t("Subtask · Running")
    : timeline.status === "completed"
      ? t("Subtask · Completed")
      : timeline.status === "canceled"
        ? t("Subtask · Canceled")
        : t("Subtask · Failed");
  return (
    <div className="mt-1.5 border-t border-neutral-800 pt-1.5">
      <button
        className="flex w-full items-center gap-1.5 text-[10.5px] text-neutral-400 hover:text-neutral-200"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        {running ? (
          <IconLoader size={10} className="shrink-0 animate-spin text-amber-300" />
        ) : timeline.status === "completed" ? (
          <IconCheck size={11} className="shrink-0 text-green-300" />
        ) : (
          <IconXCircle size={11} className="shrink-0 text-red-300" />
        )}
        <IconBot size={11} className="shrink-0 text-neutral-500" />
        <span className="min-w-0 flex-1 truncate text-left">{label}</span>
        <span className="shrink-0 text-neutral-500">
          {t("{length} characters · {length2} tools", { length: timeline.text.length, length2: timeline.tools.length })}
        </span>
        <IconChevronRight size={10} className={open ? "rotate-90" : undefined} />
      </button>
      {open ? (
        <div className="mt-1 space-y-1">
          {timeline.text ? (
            <pre className="max-h-24 overflow-auto whitespace-pre-wrap font-mono text-[10.5px] text-neutral-400">
              {timeline.text}
            </pre>
          ) : null}
          {timeline.tools.map((tool) => (
            <div key={tool.callId} className="flex items-center gap-1.5 text-[10.5px]">
              {tool.status === "running" ? (
                <IconLoader size={9} className="shrink-0 animate-spin text-amber-300" />
              ) : tool.status === "ok" ? (
                <IconCheck size={10} className="shrink-0 text-green-300" />
              ) : (
                <IconXCircle size={10} className="shrink-0 text-red-300" />
              )}
              <span className="shrink-0 font-mono text-neutral-400">{tool.name || "tool"}</span>
              {tool.panic && tool.status !== "running" ? <span className="nx-badge nx-badge-red">{t("Error")}</span> : null}
              {tool.summary ? (
                <span className="min-w-0 flex-1 truncate text-neutral-500" title={tool.summary}>
                  {tool.summary}
                </span>
              ) : null}
            </div>
          ))}
          {!running ? (
            <div className="text-[10.5px] text-neutral-500">
              {timeline.status === "completed"
                ? (timeline.summary ?? t("Completed"))
                : (timeline.error ?? timeline.summary ?? t("Ended"))}
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function PlanBubble({
  item,
  approved,
  onApprove,
  readOnly,
}: {
  item: Extract<ChatItem, { role: "plan" }>;
  approved: boolean;
  onApprove: () => void;
  readOnly: boolean;
}) {
  return (
    <div className="rounded-lg border border-blue-500/30 bg-blue-500/[0.07] px-2.5 py-2 text-[11.5px]">
      <div className="mb-1.5 flex items-center gap-1.5">
        <IconList size={12} className="shrink-0 text-blue-300" />
        <span className="font-medium text-[var(--nx-fg-on-tint)]">{t("Plan submitted")}</span>
        <span className="text-neutral-500">{approved ? t("Approved") : t("No actions performed yet")}</span>
      </div>
      <div className="max-h-72 overflow-y-auto">
        <Markdown text={item.text} className="text-neutral-300" />
      </div>
      {!approved && !readOnly && (
        <button className="nx-btn nx-btn-outline nx-btn-xs mt-2" onClick={onApprove}>
          <IconPlay size={11} />
          {t("Approve and run the plan")}
        </button>
      )}
    </div>
  );
}

// The one sentence saying why the call needs the user, in the interface language. Technical context such as a parser
// error stays behind a disclosure so it never replaces that sentence.
function ConfirmReason({ card }: { card: ConfirmItem }) {
  if (!card.reason && !card.reasonDetail) return null;
  return (
    <div className="mb-1.5 text-[10.5px] leading-relaxed text-[var(--nx-fg-warning)]">
      {card.reason ? <div>{translateMessage(card.reason)}</div> : null}
      {card.reasonDetail ? (
        <details className="mt-0.5">
          <summary className="cursor-pointer text-[var(--nx-fg-tertiary)] hover:text-neutral-400">{t("Details")}</summary>
          <pre className="mt-0.5 whitespace-pre-wrap break-all font-mono text-neutral-500">{card.reasonDetail}</pre>
        </details>
      ) : null}
    </div>
  );
}

export function ConfirmBody({ card }: { card: ConfirmItem }) {
  const pv = card.preview;
  const urls = extractUrls([...(card.commands ?? []), card.rendered].join("\n"));
  const urlBlock =
    urls.length > 0 ? (
      <div className="mb-1.5 rounded border border-neutral-800 bg-neutral-950/70 px-2 py-1.5">
        <div className="mb-0.5 text-[10.5px] text-neutral-500">{t("Includes URL")}</div>
        {urls.map((url) => (
          <div key={url} className="truncate font-mono text-[10.5px] text-blue-300" title={url}>
            {url}
          </div>
        ))}
      </div>
    ) : null;
  if (card.commands && card.commands.length > 0) {
    return (
      <>
        <div className="mb-1.5 max-h-52 overflow-auto whitespace-pre-wrap rounded border border-neutral-800 bg-neutral-950/70 px-2 py-1.5 font-mono text-[10.5px] leading-relaxed text-neutral-200">
          {card.commands.map((command, index) => (
            <div key={index}>$ {command}</div>
          ))}
        </div>
        {urlBlock}
        <ConfirmReason card={card} />
      </>
    );
  }
  if (!pv) {
    return (
      <>
        <pre className="mb-1.5 max-h-28 overflow-auto whitespace-pre-wrap break-all font-mono text-[11px] text-neutral-200">
          {confirmCommandText(card.tool, card.rendered)}
        </pre>
        {urlBlock}
        <ConfirmReason card={card} />
      </>
    );
  }
  return (
    <>
      <div className="mb-1 flex items-baseline gap-1.5 font-mono text-[11px]">
        <span className="shrink-0 text-neutral-500">
          {pv.kind === "create" ? t("Will create") : t("Will modify")}
        </span>
        <span className="min-w-0 flex-1 truncate text-neutral-200" title={pv.path}>
          {pv.path}
        </span>
      </div>
      <div className="mb-1.5 max-h-52 overflow-auto whitespace-pre-wrap rounded border border-neutral-800 bg-neutral-950/70 px-2 py-1.5 font-mono text-[10.5px] leading-relaxed">
        <DiffLines before={pv.before} after={pv.after} />
      </div>
      {urlBlock}
      <ConfirmReason card={card} />
      <details className="mb-2">
        <summary className="cursor-pointer text-[10.5px] text-[var(--nx-fg-tertiary)] hover:text-neutral-400">
          {t("View raw parameters")}
        </summary>
        <pre className="mt-1 max-h-28 overflow-auto whitespace-pre-wrap font-mono text-[10.5px] text-neutral-500">
          {card.rendered}
        </pre>
      </details>
    </>
  );
}

// R-01 typed environment-name confirmation for a production-classified AI
// target. Each required name gets one input; the user types the actual
// environment names themselves — the submitted set is their own input,
// evaluated by the shared Go-semantics view-model, never echoed from the
// challenge. The backend re-validates the set at resume.
export function ProductionEnvironmentChallenge({
  names,
  onStateChange,
}: {
  names: string[];
  onStateChange: (canConfirm: boolean, submittedNames: string[]) => void;
}) {
  const [typedByTarget, setTypedByTarget] = useState<Record<string, string>>({});
  const challenge: EnvironmentConfirmationChallenge = useMemo(
    () => ({
      targetSetHash: "ai-production-challenge",
      requiredEnvironmentNames: names,
      productionTargets: names.map((name, index) => ({
        sessionId: `required-${index}`,
        sessionName: name,
        environment: name,
      })),
    }),
    [names],
  );
  const state = evaluateEnvironmentConfirmation(challenge, typedByTarget, challenge.targetSetHash);
  const canConfirm = state.canConfirm;
  const submittedNames = state.submittedNames;
  const submittedKey = submittedNames.join("\u0000");
  useEffect(() => {
    onStateChange(canConfirm, submittedNames);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [canConfirm, submittedKey, onStateChange]);
  return (
    <div className="mb-2 rounded border border-amber-900/50 bg-amber-950/10 px-2.5 py-2" role="note">
      <div className="mb-1.5 flex items-center gap-1.5 text-[11px] text-amber-300">
        <IconAlert size={12} />
        {t("Production write risk: AI writes will require typing the actual environment name each time, and authorization is not remembered for this conversation.")}
      </div>
      {names.some(isManagedDeviceEnvironment) && (
        <p className="mb-1.5 text-[11px] leading-relaxed text-neutral-300">{MANAGED_DEVICE_ENVIRONMENT_HINT}</p>
      )}
      <ul className="flex flex-col gap-1.5" aria-label={t("Production environment names")}>
        {state.targets.map(({ target, typed, missing, matches }) => (
          <li key={targetKey(target)} className="flex items-center gap-2 text-[11px]">
            <span className="nx-badge nx-badge-amber shrink-0">{environmentDisplayLabel(target.environment)}</span>
            <input
              className="nx-input font-mono text-xs"
              aria-label={t("Enter the environment name {environment}", { environment: target.environment })}
              autoComplete="off"
              value={typed}
              onChange={(event) =>
                setTypedByTarget((current) => ({ ...current, [targetKey(target)]: event.target.value }))
              }
            />
            {!missing && !matches && <span className="shrink-0 text-red-300">{t("Environment name does not match")}</span>}
          </li>
        ))}
      </ul>
    </div>
  );
}

function DiffBubble({ item, readOnly }: { item: Extract<ChatItem, { role: "diff" }>; readOnly: boolean }) {
  const sessionId = item.sessionId;
  const sessionOpen = useUi((s) => !!sessionId && s.sessions.some((session) => session.id === sessionId));
  return (
    <div className="rounded-lg border border-neutral-700 bg-neutral-900/70 px-2.5 py-2 text-[11.5px]">
      <div className="mb-1.5 flex items-center gap-1.5">
        <IconEdit size={12} className="shrink-0 text-neutral-400" />
        <span className="shrink-0 font-medium text-neutral-200">{t("File modified")}</span>
        <span className="min-w-0 flex-1 truncate font-mono text-neutral-400" title={item.path}>
          {item.path}
        </span>
        {!readOnly && sessionId && (
          <button
            type="button"
            className="nx-link shrink-0"
            disabled={!sessionOpen}
            title={sessionOpen ? undefined : t("The session of this file is closed")}
            onClick={() => openAiChangeReview(sessionId, item.path, { before: item.before, after: item.after })}
          >
            {t("View diff in editor")}
          </button>
        )}
      </div>
      <pre className="max-h-44 overflow-auto whitespace-pre-wrap font-mono text-[10.5px] leading-relaxed">
        <DiffLines before={item.before} after={item.after} />
      </pre>
    </div>
  );
}

function DiffLines({ before, after }: { before: string; after: string }) {
  const lines = simpleDiff(before, after);
  if (!hasVisibleChange(lines)) {
    return (
      <div className="text-neutral-500">
        {before === after ? t("(content unchanged)") : t("(only the newline at the end of the file differs)")}
      </div>
    );
  }
  return (
    <>
      {lines.map((l, i) => (
        <div
          key={i}
          className={
            l.kind === "add" ? "nx-diff-add" : l.kind === "del" ? "nx-diff-del" : "text-neutral-500"
          }
        >
          {diffLineText(l)}
        </div>
      ))}
    </>
  );
}