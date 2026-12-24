import { useState } from "react";
import type { AnswerNote, HostLive, Prompt } from "../../ipc/generated/types";
import { t } from "../../i18n";
import { rich } from "../../ui/richText";
import { formatClock } from "../../ui/format";

// Everything in a prompt, message or step title is text printed by a remote
// script. It is only ever rendered as React text children (never as HTML,
// markdown or a link), inside a frame that names the script and the host, so a
// hostile host cannot pose as NexTerm's own interface.

const LEVEL_CLASS: Record<string, string> = {
  info: "text-neutral-300",
  warn: "text-amber-300",
  error: "text-red-300",
};
const LEVEL_LABEL: Record<string, string> = { info: t("Info"), warn: t("Warning"), error: t("Error") };

export function ScriptActivity({ live, answers }: { live: readonly HostLive[]; answers: readonly AnswerNote[] }) {
  if (live.length === 0 && answers.length === 0) return null;
  return (
    <div className="mt-3 rounded border border-neutral-800 p-2.5" data-testid="runbook-script-activity">
      <div className="mb-2 text-[11px] font-medium text-neutral-400">{t("Progress reported by the script (content provided by the remote script)")}</div>
      {live.map((host) => (
        <div key={host.sessionId} className="mb-2 last:mb-0" data-testid={`runbook-script-host-${host.sessionId}`}>
          <div className="flex flex-wrap items-center gap-2 text-[11.5px]">
            <span className="text-neutral-300" title={host.sessionId}>{t("Host {hostName}", { hostName: host.hostName })}</span>
            {host.subStep && <span className="text-neutral-400">{t("· script step: {subStep}", { subStep: host.subStep })}</span>}
          </div>
          {host.progress >= 0 && (
            <div className="mt-1 flex items-center gap-2">
              <div
                role="progressbar"
                aria-label={t("Script progress for host {hostName}", { hostName: host.hostName })}
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={host.progress}
                className="h-1.5 flex-1 overflow-hidden rounded bg-neutral-800"
              >
                <div className="h-full bg-blue-500" style={{ width: `${Math.min(100, Math.max(0, host.progress))}%` }} />
              </div>
              <span className="nx-mono text-[10.5px] text-neutral-400">{host.progress}%</span>
            </div>
          )}
          {(host.messages ?? []).map((message, index) => (
            <div key={index} className={`mt-1 whitespace-pre-wrap break-all text-[11px] ${LEVEL_CLASS[message.level] ?? "text-neutral-300"}`}>
              [{LEVEL_LABEL[message.level] ?? message.level}] {message.text}
            </div>
          ))}
        </div>
      ))}
      {answers.length > 0 && (
        <div className="mt-2 border-t border-neutral-800 pt-2" data-testid="runbook-script-answers">
          <div className="mb-1 text-[11px] text-neutral-500">{t("Inputs provided (secret inputs excluded)")}</div>
          {answers.map((answer, index) => (
            <div key={index} className="whitespace-pre-wrap break-all text-[11px] text-neutral-400">
              {answer.auto
                ? t("Host {hostName} · {name} = {value} (reused from apply to all)", { hostName: answer.hostName, name: answer.variable || (answer.kind === "confirm" ? t("Confirm") : t("Input")), value: answer.value })
                : t("Host {hostName} · {name} = {value}", { hostName: answer.hostName, name: answer.variable || (answer.kind === "confirm" ? t("Confirm") : t("Input")), value: answer.value })}
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

export function ScriptPrompts({
  prompts,
  disabled,
  onRespond,
}: {
  prompts: readonly Prompt[];
  disabled: boolean;
  onRespond: (prompt: Prompt, value: string, applyAll: boolean) => Promise<void>;
}) {
  if (prompts.length === 0) return null;
  return (
    <div className="mt-3 flex flex-col gap-2" data-testid="runbook-script-prompts">
      {prompts.map((prompt) => (
        <ScriptPromptCard
          key={prompt.id}
          prompt={prompt}
          disabled={disabled}
          shared={prompts.filter((other) => other.id !== prompt.id && other.kind === prompt.kind && other.variable === prompt.variable && other.text === prompt.text).length}
          onRespond={onRespond}
        />
      ))}
    </div>
  );
}

function ScriptPromptCard({
  prompt,
  disabled,
  shared,
  onRespond,
}: {
  prompt: Prompt;
  disabled: boolean;
  shared: number;
  onRespond: (prompt: Prompt, value: string, applyAll: boolean) => Promise<void>;
}) {
  const secret = prompt.kind === "secret";
  const confirm = prompt.kind === "confirm";
  const [value, setValue] = useState(secret ? "" : (prompt.default ?? ""));
  const [applyAll, setApplyAll] = useState(false);
  const [sending, setSending] = useState(false);
  const invalid = /[\r\n\0]/.test(value);

  const submit = async (answer: string) => {
    if (sending) return;
    setSending(true);
    try {
      await onRespond(prompt, answer, applyAll && prompt.canApplyAll);
    } finally {
      // A secret never outlives its submission in component state.
      if (secret) setValue("");
      setSending(false);
    }
  };

  return (
    <section
      className="rounded border border-amber-700/60 bg-amber-950/20 p-2.5"
      aria-label={confirm
        ? t("Confirmation request from a script on host {hostName}", { hostName: prompt.hostName })
        : t("Input request from a script on host {hostName}", { hostName: prompt.hostName })}
      data-testid={`runbook-script-prompt-${prompt.id}`}
    >
      <div className="mb-1 text-[10.5px] text-amber-300">
        {secret
          ? t("The following content comes from a script running on host \"{hostName}\" and is not a NexTerm system prompt · Secret input: not saved or recorded", { hostName: prompt.hostName })
          : t("The following content comes from a script running on host \"{hostName}\" and is not a NexTerm system prompt", { hostName: prompt.hostName })}
      </div>
      <div className="whitespace-pre-wrap break-all text-[12px] text-neutral-100" data-testid="runbook-script-prompt-text">{prompt.text}</div>
      <div className="mt-0.5 text-[10.5px] text-neutral-500">
        {prompt.variable
          ? t("Variable {variable} · Times out at {time} and fails the run on this host", { variable: prompt.variable, time: formatClock(prompt.expiresAt) })
          : t("Times out at {time} and fails the run on this host", { time: formatClock(prompt.expiresAt) })}
      </div>
      {confirm ? (
        <div className="mt-2 flex flex-wrap items-center gap-2">
          <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" disabled={disabled || sending} onClick={() => void submit("yes")}>{t("Yes")}</button>
          <button type="button" className="nx-btn nx-btn-sm" disabled={disabled || sending} onClick={() => void submit("no")}>{t("No")}</button>
        </div>
      ) : (
        <form
          className="mt-2 flex flex-wrap items-center gap-2"
          onSubmit={(event) => {
            event.preventDefault();
            if (!invalid) void submit(value);
          }}
        >
          <input
            className="nx-input min-w-48 flex-1"
            type={secret ? "password" : "text"}
            autoComplete={secret ? "new-password" : "off"}
            spellCheck={false}
            maxLength={1024}
            aria-label={secret ? t("Secret input for host {hostName}", { hostName: prompt.hostName }) : t("Input for host {hostName}", { hostName: prompt.hostName })}
            value={value}
            onChange={(event) => setValue(event.target.value)}
          />
          <button type="submit" className="nx-btn nx-btn-primary nx-btn-sm" disabled={disabled || sending || invalid}>{t("Submit")}</button>
        </form>
      )}
      {prompt.canApplyAll && shared > 0 && (
        <label className="mt-2 flex items-center gap-1.5 text-[11px] text-neutral-400">
          <input type="checkbox" className="accent-blue-500" checked={applyAll} onChange={(event) => setApplyAll(event.target.checked)} />
          {t("Apply to all (other hosts with the same prompt in this step reuse this answer)")}
        </label>
      )}
    </section>
  );
}

const HELP_EXAMPLE = t("sh -c 'printf \"@NEXTERM:STEP Prepare environment\\n@NEXTERM:PROGRESS 10\\n\"; printf \"@NEXTERM:INPUT port Listen port\\t8080\\n\"; read port; printf \"@NEXTERM:SECRET token Access token\\n\"; read token; printf \"@NEXTERM:CONFIRM Restart the service now?\\n\"; read answer; [ \"$answer\" = yes ] || exit 0; printf \"@NEXTERM:MESSAGE warn Restarting soon\\n@NEXTERM:PROGRESS 100\\n\"; echo \"port=$port\"'");

export function ScriptDirectiveHelp() {
  return (
    <details className="mb-3 rounded border border-neutral-800 p-2 text-[11px] text-neutral-400" data-testid="runbook-directive-help">
      <summary className="cursor-pointer text-neutral-300">{t("Script interaction directives")}</summary>
      <div className="mt-2 flex flex-col gap-1.5">
        <p>{rich(t("When \"Enable script interaction commands\" is checked, a line the script prints on its own that starts with {prefix} shows progress or asks the operator (asking works over SSH only)."), { prefix: <code className="nx-mono">@NEXTERM:</code> })}</p>
        <ul className="list-disc pl-4">
          <li>{rich(t("{directive}: mark the current sub-step"), { directive: <code className="nx-mono">{t("@NEXTERM:STEP title")}</code> })}</li>
          <li>{rich(t("{directive}: update progress"), { directive: <code className="nx-mono">@NEXTERM:PROGRESS 0-100</code> })}</li>
          <li>{rich(t("{directive}: pause and ask the operator for a value; the answer is written to the script's standard input as one line"), { directive: <code className="nx-mono">{t("@NEXTERM:INPUT variable-name prompt[Tab default-value]")}</code> })}</li>
          <li>{rich(t("{directive}: same as above, but with a masked input box; the answer is not saved or recorded"), { directive: <code className="nx-mono">{t("@NEXTERM:SECRET variable-name prompt")}</code> })}</li>
          <li>{rich(t("{directive}: ask yes or no; standard input receives {yes} or {no}"), {
            directive: <code className="nx-mono">{t("@NEXTERM:CONFIRM prompt")}</code>,
            yes: <code className="nx-mono">yes</code>,
            no: <code className="nx-mono">no</code>,
          })}</li>
          <li>{rich(t("{directive}: show a message"), { directive: <code className="nx-mono">{t("@NEXTERM:MESSAGE info|warn|error text")}</code> })}</li>
        </ul>
        <p>{rich(t("Each step's command is a single line in a multi-host run; wrap multiple statements with {sh}. The example below uses {printf} to print the directives and writes Tab as {tab}."), {
          sh: <code className="nx-mono">sh -c '...'</code>,
          printf: <code className="nx-mono">printf</code>,
          tab: <code className="nx-mono">{"\\t"}</code>,
        })}</p>
        <pre className="nx-pre whitespace-pre-wrap break-all text-[11px]">{HELP_EXAMPLE}</pre>
        <details>
          <summary className="cursor-pointer text-neutral-300">{t("Rules and limits")}</summary>
          <ul className="mt-1.5 list-disc pl-4">
            <li>{t("Directive lines do not appear in normal output. When unchecked, output is shown as is and standard input is still closed immediately.")}</li>
            <li>{t("When checked, standard input stays open until the script ends and only the lines the script itself requests are read; do not read until end of input.")}</li>
            <li>{t("Variable names can contain only letters, digits and underscores, and cannot start with a digit.")}</li>
            <li>{t("A directive line can be at most 1024 bytes; prompts, titles and messages can be at most 200 characters and cannot contain control characters.")}</li>
            <li>{t("Malformed directives are shown as plain output with a warning and do not interrupt the run.")}</li>
            <li>{t("Managed devices and other connection types support only STEP, PROGRESS and MESSAGE; questions show a warning and are ignored.")}</li>
            <li>{t("Each host can ask up to 32 questions; beyond that the host fails. Steps, progress and messages are rate-limited, and only the latest progress value is kept.")}</li>
            <li>{t("Each host is asked and answers separately. Waiting for an answer does not count toward the command timeout, and a host that does not answer within 5 minutes fails.")}</li>
            <li>{t("Output and questions come from the remote host and are shown as plain text with their source. Secret input is not echoed; do not print it in the script.")}</li>
          </ul>
        </details>
      </div>
    </details>
  );
}
