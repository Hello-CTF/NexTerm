import { useEffect, useId, useRef, useState } from "react";
import { EVENTS, listenEvent } from "../../ipc/events";
import { mcpApi, type McpApproval, type McpApprovalsDTO } from "../../ipc/mcpApi";
import { useUi } from "../../app/store";
import { DESKTOP } from "../../ipc/env";
import { useAuth } from "../auth/store";
import { useOverlayFocus } from "../../ui/DialogHost";
import { describeError } from "../../ui/errorText";
import { t, translateMessage } from "../../i18n";

// McpApprovalHost shows the calls of external MCP clients that wait for the user's confirmation. The oldest waits on
// top; it is answered once, here, and a client never answers for the user. In the browser it shows the signed-in
// account's own requests, once someone is signed in.
export function McpApprovalHost() {
  const userId = useAuth((s) => s.user?.id);
  const active = DESKTOP || !!userId;
  const [pending, setPending] = useState<McpApproval[]>([]);

  useEffect(() => {
    if (!active) {
      setPending([]);
      return;
    }
    let cancelled = false;
    // An event carries a newer list than the initial load, which may resolve after it.
    let heard = false;
    let unlisten: (() => void) | undefined;
    void listenEvent<McpApprovalsDTO | undefined>(EVENTS.mcpApprovals, (payload) => {
      if (!payload || !Array.isArray(payload.pending)) return;
      heard = true;
      setPending(payload.pending);
    }).then((off) => {
      if (cancelled) off();
      else unlisten = off;
    });
    // A reloaded interface picks up the requests that were already waiting.
    Promise.resolve()
      .then(() => mcpApi.approvals())
      .then((result) => {
        if (!cancelled && !heard) setPending(result.pending);
      })
      .catch(() => {
        // Builds without the MCP server have no approvals.
      });
    return () => {
      cancelled = true;
      unlisten?.();
    };
  }, [active, userId]);

  const current = pending[0];
  if (!current) return null;
  return <McpApprovalDialog key={current.id} approval={current} waiting={pending.length - 1} onAnswered={(next) => setPending(next)} />;
}

function McpApprovalDialog({ approval, waiting, onAnswered }: { approval: McpApproval; waiting: number; onAnswered: (pending: McpApproval[]) => void }) {
  const pushToast = useUi((s) => s.pushToast);
  const [names, setNames] = useState("");
  const [busy, setBusy] = useState(false);
  const modalRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  useOverlayFocus(approval, modalRef);
  const required = approval.requiredEnvironmentNames ?? [];
  const typed = names
    .split(/[,\s]+/)
    .map((name) => name.trim())
    .filter(Boolean);
  const namesMatch = required.length === 0 || (typed.length === required.length && required.every((name) => typed.includes(name)));

  const answer = async (allow: boolean) => {
    if (busy) return;
    setBusy(true);
    try {
      const result = await mcpApi.answer(approval.id, allow, allow && required.length > 0 ? typed : undefined);
      onAnswered(result.pending);
    } catch (error) {
      pushToast(
        "error",
        t("Failed to answer the MCP request: {error}", {
          error: describeError(error),
        }),
      );
      // The request may have ended meanwhile; show what still waits.
      mcpApi.approvals().then(
        (result) => onAnswered(result.pending),
        () => undefined,
      );
    } finally {
      setBusy(false);
    }
  };

  const client = approval.clientName ? `${approval.tokenName} (${approval.clientName})` : approval.tokenName;
  return (
    <div className="nx-overlay">
      <div ref={modalRef} className="nx-modal max-w-[560px]" role="alertdialog" aria-modal="true" aria-labelledby={titleId} tabIndex={-1} data-mcp-approval={approval.id}>
        <div id={titleId} className="nx-card-title mb-2">
          {t("An MCP client asks to run an operation")}
        </div>
        <p className="nx-hint mb-2">{t("Client: {client}", { client })}</p>
        <div className="mb-2 flex flex-wrap items-center gap-2 text-[12.5px] text-neutral-200">
          <span>{t("Tool: {tool}", { tool: approval.tool })}</span>
          {approval.risk && <span className="nx-badge nx-badge-amber">{approval.risk}</span>}
        </div>
        {approval.reason && <p className="nx-alert mb-2">{translateMessage(approval.reason)}</p>}
        {approval.detail && <p className="nx-hint mb-2 break-words">{approval.detail}</p>}
        <pre className="nx-code mb-2 max-h-[240px] overflow-auto whitespace-pre-wrap break-all">{approval.rendered}</pre>
        {(approval.previewBefore || approval.previewAfter) && (
          <div className="mb-2" data-mcp-preview>
            {approval.previewTitle && <div className="nx-hint mb-1">{approval.previewTitle}</div>}
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
              {approval.previewBefore && (
                <div className="min-w-0">
                  <div className="nx-hint mb-1">{t("Before")}</div>
                  <pre className="nx-code max-h-[200px] overflow-auto whitespace-pre-wrap break-all" data-mcp-before>
                    {approval.previewBefore}
                  </pre>
                </div>
              )}
              <div className={approval.previewBefore ? "min-w-0" : "min-w-0 sm:col-span-2"}>
                <div className="nx-hint mb-1">{t("After")}</div>
                <pre className="nx-code max-h-[200px] overflow-auto whitespace-pre-wrap break-all" data-mcp-after>
                  {approval.previewAfter}
                </pre>
              </div>
            </div>
          </div>
        )}
        {approval.commands && approval.commands.length > 0 && (
          <ol className="nx-code mb-2 max-h-[160px] list-decimal overflow-auto pl-6">
            {approval.commands.map((command, index) => (
              <li key={index} className="whitespace-pre-wrap break-all">
                {command}
              </li>
            ))}
          </ol>
        )}
        {required.length > 0 && (
          <label className="mb-2 flex flex-col gap-1 text-[12.5px] text-neutral-200">
            {t("This targets a production environment. Type its name to allow: {names}", { names: required.join(", ") })}
            <input className="nx-input nx-input-sm" aria-label={t("Environment names")} value={names} disabled={busy} onChange={(e) => setNames(e.target.value)} />
          </label>
        )}
        {waiting > 0 && <p className="nx-hint mb-2">{t("{count} more requests are waiting", { count: waiting })}</p>}
        <div className="flex flex-wrap justify-end gap-2">
          <button type="button" className="nx-btn nx-btn-ghost" disabled={busy} onClick={() => void answer(false)}>
            {t("Deny")}
          </button>
          <button type="button" className="nx-btn nx-btn-primary" disabled={busy || !namesMatch} onClick={() => void answer(true)}>
            {t("Allow once")}
          </button>
        </div>
      </div>
    </div>
  );
}
