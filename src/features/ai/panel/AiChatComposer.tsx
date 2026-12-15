import { useEffect } from "react";
import { useUi } from "../../../app/store";
import { IconList, IconEdit, IconAlert, IconLoader, IconClose, IconImage, IconKey, IconMonitor, IconDownload } from "../../../ui/icons";
import { exportConversationMarkdown } from "../workbench/workbenchShared";
import { ProductionWriteRiskNotice } from "../../production/ProductionWarning";
import { DESKTOP } from "../../../ipc/env";
import { isImeEnter } from "../../../ui/imeEnter";
import { isMobileShell, useCoarsePointer } from "../../../app/shell";
import { ComposerMoreMenu, type ComposerMoreItem } from "./ComposerMoreMenu";
import { ModelSelector } from "../ModelSelector";
import { UsageRing } from "../UsageRing";
import { modelApi } from "../../../ipc/commands";
import { ModelPanel } from "../ModelPanel";
import { PrivacyIndicator, useChatPrivacy } from "../PrivacyIndicator";
import { acknowledgePrivacyImageNotice, PRIVACY_IMAGE_NOTICE, usePrivacyImageNoticeSeen } from "../privacyImageNotice";
import { PLAN_MODE_HINT, statusText, MODE_LABEL, appliedPermissionMode, permissionSourceText } from "./aiSidebarShared";
import type { AiChatCtx } from "./aiChatCtx";
import { t } from "../../../i18n";
import { refSourceHint, revealRefSource } from "../refSource";
import { conversationVoiceContext, useComposerVoice } from "../../voice/ComposerVoice";

export function AiChatComposer({ ctx }: { ctx: AiChatCtx }) {
  const chatPrivacy = useChatPrivacy(ctx.tabKey);
  const privacyGuard = chatPrivacy.guard;
  const imageNoticeSeen = usePrivacyImageNoticeSeen();
  const { planMode, editing, editSubmitting, input, submitEditResend, setEditing, activeRun, stop, follow, syncNotice, activeGeneration, activeRunRef, resyncRun, busy, hitlWaiting, conv, aiScopeProduction, refs, setRefs, images, setImages, slashMenuOpen, slashItems, slashEmptyText, slashIndex, setSlashIndex, modelQuery, skillOptions, atOpen, atItems, atIndex, setAtIndex, pickRef, inputRef, sessionId, onInputChange, onPaste, setAtOpen, steer, send, setModelPanelOpen, imageInputRef, onPickImages, conversationRuns, perm, permState, permOpen, permError, setPermOpen, tabId, bindings, reclaimKeyLabel, runTakeover, modelPanelOpen, setInput } = ctx;
  // A prompt queued elsewhere (the jump palette's "ask AI" row) prefills the visible composer; it is never sent.
  const pendingPrompt = useUi((s) => s.aiPendingPrompt);
  const dockTitle = useUi((s) => s.aiBoards[ctx.boardKey]?.tabs.find((tab) => tab.id === ctx.tabKey)?.title ?? "");
  useEffect(() => {
    if (pendingPrompt === null) return;
    const text = useUi.getState().takeAiPendingPrompt();
    if (!text) return;
    setInput((prev) => (prev.trim() === "" ? text : `${prev.trimEnd()}\n${text}`));
    inputRef.current?.focus();
  }, [pendingPrompt, setInput, inputRef]);
  // Images are sent unchanged under the guard; tell the user once per device.
  const imageNoticeVisible = privacyGuard.enabled && images.length > 0 && !imageNoticeSeen;
  const sendMessage = () => {
    if (imageNoticeVisible) acknowledgePrivacyImageNotice();
    void send();
  };
  const sendDisabled = (!input.trim() && images.length === 0) || editSubmitting;
  // Soft keyboards have no Shift+Enter, so on touch screens Enter starts a new line and the send button sends.
  const touch = useCoarsePointer() || isMobileShell();
  // Voice input fills the message field; see features/voice/ComposerVoice.
  const voice = useComposerVoice({ inputRef, setInput, touch, mobile: isMobileShell(), context: () => conversationVoiceContext(conv.items) });
  // The indicator names the mode tool calls here are decided with, and why it applies.
  const applied = perm ? appliedPermissionMode(perm.mode, aiScopeProduction?.production === true) : null;
  const permReason = applied?.capped
    ? t("In production, Full access is treated as Auto run")
    : permissionSourceText(permState?.source ?? "global");
  const permTitle = permError
    ? t("Failed to read AI permissions (click to view and retry)")
    : applied
      ? t("AI permissions and mode: {value} ({value2}), including plan mode and confirmation-free authorizations", { value: MODE_LABEL[applied.mode], value2: permReason })
      : t("AI permissions and mode: loading (click to set)");
  // Rarely used or experimental actions live here; with no terminal tab the
  // takeover entry is omitted instead of shown disabled.
  const conversationId = ctx.conversationId;
  const exportItems: ComposerMoreItem[] = conversationId
    ? [
        {
          key: "export",
          label: t("Export current conversation"),
          icon: <IconDownload size={12} />,
          title: t("Export the current conversation as a Markdown file"),
          run: () => void exportConversationMarkdown({ id: conversationId, title: dockTitle }),
        },
      ]
    : [];
  const moreItems: ComposerMoreItem[] = tabId
    ? [
        {
          key: "takeover",
          label: t("Terminal takeover"),
          badge: t("Experimental"),
          icon: <IconMonitor size={12} />,
          title: bindings.reclaimTakeover
            ? t("Terminal takeover (experimental): the AI takes over the current terminal; press {reclaimKeyLabel} to take back control", { reclaimKeyLabel })
            : t("Terminal takeover (experimental): the AI takes over the current terminal"),
          disabled: busy,
          disabledReason: t("Available after the AI run finishes"),
          run: () => void runTakeover(),
        },
      ]
    : [];
  return (
    <>
      <div className="shrink-0 border-t border-neutral-800/60 p-2.5">
        {planMode && (
          <div className="mb-1.5 flex items-center gap-1.5 text-[11px] text-blue-300">
            <IconList size={10} className="shrink-0" />
            <span className="truncate">{t("Plan mode · {PLAN_MODE_HINT}", { PLAN_MODE_HINT })}</span>
          </div>
        )}
        {editing && (
          <div className="mb-1.5 flex items-center gap-1.5 rounded-lg border border-blue-500/30 bg-blue-500/10 px-2 py-1 text-[11px] text-blue-300">
            <IconEdit size={10} className="shrink-0" />
            <span className="min-w-0 flex-1 truncate">
              {editSubmitting ? t("Editing and resending…") : t("Editing and resending will delete the messages and run records after this message")}
            </span>
            <button
              className="nx-btn nx-btn-primary nx-btn-xs shrink-0"
              disabled={!input.trim() || editSubmitting}
              onClick={() => void submitEditResend()}
            >
              {t("Edit and resend")}
            </button>
            <button
              className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
              disabled={editSubmitting}
              onClick={() => setEditing(null)}
            >
              {t("Cancel")}
            </button>
          </div>
        )}
        {activeRun && activeRun.cancellation !== "idle" && (
          <div
            className="mb-1.5 flex items-center gap-1.5 text-[11px] text-amber-300"
            role="status"
            aria-live="polite"
          >
            <IconAlert size={10} className="shrink-0" />
            <span className="truncate">
              {activeRun.cancellation === "cancelling" ? t("Stopping, waiting for the task to end…") : t("Stop not confirmed")}
            </span>
            {activeRun.cancellation === "unconfirmed" && !activeRun.settled && (
              <button className="nx-btn nx-btn-outline nx-btn-xs shrink-0" onClick={stop}>
                {t("Retry")}
              </button>
            )}
            {activeRun.cancellation === "unconfirmed" && (
              <button className="nx-btn nx-btn-ghost nx-btn-xs shrink-0" onClick={follow.jumpToLatest}>
                {t("View tasks")}
              </button>
            )}
          </div>
        )}
        {syncNotice && syncNotice.generation === activeGeneration && (
          <div
            className="mb-1.5 flex items-center gap-1.5 text-[11px] text-neutral-500 [@media(max-height:480px)]:sr-only"
            role="status"
            aria-live="polite"
          >
            {syncNotice.phase === "syncing" ? (
              <>
                <IconLoader size={10} className="animate-spin text-amber-300/80" />
                <span className="truncate">{t("Connection restored; filling in missing output…")}</span>
              </>
            ) : syncNotice.phase === "failed" ? (
              <>
                <IconAlert size={10} className="shrink-0 text-red-300" />
                <span className="truncate">{t("Completion failed. The output may be incomplete.")}</span>
                <button
                  className="nx-btn nx-btn-outline nx-btn-xs shrink-0"
                  onClick={() => {
                    const current = activeRunRef.current;
                    if (current?.jobId) resyncRun(current.generation, current.jobId);
                  }}
                >
                  {t("Fill in again")}
                </button>
              </>
            ) : (
              <span className="truncate text-[var(--nx-fg-tertiary)]">
                {syncNotice.count > 0 ? t("Caught up on {count} output lines missed while disconnected", { count: syncNotice.count }) : t("Connection restored; no output missing")}
              </span>
            )}
          </div>
        )}
        {busy && hitlWaiting && (
          <div
            className="nx-ai-hitl-waiting mb-1.5 flex items-center gap-1.5 text-[11px] text-amber-300 [@media(max-height:480px)]:sr-only"
            role="status"
            aria-live="polite"
          >
            <IconAlert size={10} className="shrink-0 text-amber-300" />
            <span className="truncate">{hitlWaiting}</span>
          </div>
        )}
        {busy && !hitlWaiting && conv.status && (
          <div
            className="mb-1.5 flex items-center gap-1.5 text-[11px] text-neutral-500 [@media(max-height:480px)]:sr-only"
            role="status"
            aria-live="polite"
          >
            <IconLoader size={10} className="animate-spin text-amber-300/80" />
            <span className="truncate">{statusText(conv.status)}</span>
          </div>
        )}
        {aiScopeProduction?.production && (
          <div className="mb-1.5">
            <ProductionWriteRiskNotice
              environment={aiScopeProduction.environment}
              production
              operation="AI"
            />
          </div>
        )}
        {refs.length > 0 && (
          <div className="mb-1.5 flex flex-wrap gap-1">
            {refs.map((r) => (
              <span key={r.id} className="nx-chip nx-chip-accent" title={r.detail} data-ref-id={r.id}>
                {refSourceHint(r) !== null ? (
                  <button
                    type="button"
                    className="truncate"
                    data-ref-source=""
                    title={refSourceHint(r) ?? undefined}
                    onClick={() => revealRefSource(r)}
                  >
                    {r.label}
                  </button>
                ) : (
                  <span className="truncate">{r.label}</span>
                )}
                <button
                  className="nx-chip-x"
                  title={t("Remove reference")}
                  onClick={() => setRefs((prev) => prev.filter((x) => x.id !== r.id))}
                >
                  <IconClose size={10} />
                </button>
              </span>
            ))}
          </div>
        )}

        {images.length > 0 && (
          <div className="mb-1.5 flex flex-wrap gap-1.5">
            {images.map((src, i) => (
              <span key={i} className="nx-attach" title={t("Pasted image")}>
                <img src={src} alt="" draggable={false} />
                <button
                  className="nx-attach-x"
                  title={t("Remove image")}
                  onClick={() => setImages((prev) => prev.filter((_, j) => j !== i))}
                >
                  <IconClose size={10} />
                </button>
              </span>
            ))}
          </div>
        )}

        {imageNoticeVisible && (
          <div role="status" className="mb-1.5 flex items-center gap-1.5 text-[11px] text-amber-300">
            <IconAlert size={10} className="shrink-0" />
            <span className="min-w-0 flex-1">{PRIVACY_IMAGE_NOTICE}</span>
            <button className="nx-btn nx-btn-ghost nx-btn-xs shrink-0" onClick={acknowledgePrivacyImageNotice}>
              {t("OK")}
            </button>
          </div>
        )}

        {slashMenuOpen && (
          <div className="mb-1.5 max-h-56 overflow-y-auto rounded-lg border border-neutral-800 bg-neutral-900 p-1" role="listbox" aria-label={t("Commands and skills")}>
            {slashItems.length === 0 ? (
              <div className="px-2 py-1.5 text-[11.5px] text-neutral-500">{slashEmptyText}</div>
            ) : (
              slashItems.map((item, index) => (
                <button
                  key={item.key}
                  role="option"
                  aria-selected={index === slashIndex}
                  className={`nx-menu-item w-full ${index === slashIndex ? "bg-neutral-800/70" : ""}`}
                  onMouseEnter={() => setSlashIndex(index)}
                  onClick={() => item.run()}
                >
                  <span className="nx-menu-label">{item.label}</span>
                  <span className="nx-menu-hint truncate">{item.hint}</span>
                </button>
              ))
            )}
            {modelQuery === null && skillOptions !== null && skillOptions.length === 0 && (
              <div className="border-t border-neutral-800/70 px-2 pt-1.5 text-[10.5px] text-neutral-500">{t("Skills defined in \"Settings → AI skills\" also appear here.")}</div>
            )}
          </div>
        )}

        {atOpen && (
          <div className="mb-1.5 max-h-56 overflow-y-auto rounded-lg border border-neutral-800 bg-neutral-900 p-1" role="listbox" aria-label={t("Reference")}>
            {atItems.length === 0 ? (
              <div className="px-2 py-1.5 text-[11.5px] text-neutral-500">{t("No matching terminals or files")}</div>
            ) : (
              atItems.map((r, index) => (
                <button
                  key={r.id}
                  role="option"
                  aria-selected={index === atIndex}
                  className={`nx-menu-item w-full ${index === atIndex ? "bg-neutral-800/70" : ""}`}
                  onMouseEnter={() => setAtIndex(index)}
                  onClick={() => pickRef(r)}
                >
                  <span className="nx-menu-label truncate">{r.label}</span>
                  <span className="nx-menu-hint truncate">{r.detail}</span>
                </button>
              ))
            )}
          </div>
        )}

        {voice.panel}

        <textarea
          ref={inputRef}
          className="nx-textarea pointer-coarse:text-[16px] max-h-40 min-h-[64px] w-full [@media(max-height:480px)]:h-9 [@media(max-height:480px)]:min-h-0"
          placeholder={
            touch
              ? busy
                ? t("Running: send an extra instruction; the AI gets it after the current step")
                : sessionId || ctx.surface === "console"
                  ? t("Ask NexTerm; @ to reference, / for commands and skills")
                  : t("No terminal connected; you can still ask questions")
              : busy
                ? t("Running: press Enter to send an extra instruction; the AI gets it after the current step")
                : sessionId || ctx.surface === "console"
                  ? DESKTOP
                    ? t("Ask NexTerm (Enter to send, Shift+Enter for a new line), @ to reference, / for commands and skills")
                    : t("Ask NexTerm (Enter to send, Shift+Enter for a new line), @ to reference, / for commands and skills, paste images")
                  : t("No terminal connected; you can still ask questions")
          }
          enterKeyHint={touch ? "enter" : "send"}
          aria-label={t("Message input")}
          value={input}
          rows={3}
          onChange={(e) => onInputChange(e.target.value)}
          onPaste={onPaste}
          onKeyDown={(e) => {
            if (slashMenuOpen && slashItems.length > 0) {
              if (e.key === "ArrowDown" || e.key === "ArrowUp") {
                e.preventDefault();
                const step = e.key === "ArrowDown" ? 1 : -1;
                setSlashIndex((index) => (index + step + slashItems.length) % slashItems.length);
                return;
              }
              if ((e.key === "Enter" && !e.shiftKey && !isImeEnter(e)) || e.key === "Tab") {
                e.preventDefault();
                slashItems[Math.min(slashIndex, slashItems.length - 1)].run();
                return;
              }
            }
            if (atOpen && atItems.length > 0) {
              if (e.key === "ArrowDown" || e.key === "ArrowUp") {
                e.preventDefault();
                const step = e.key === "ArrowDown" ? 1 : -1;
                setAtIndex((index) => (index + step + atItems.length) % atItems.length);
                return;
              }
              if ((e.key === "Enter" && !e.shiftKey && !isImeEnter(e)) || e.key === "Tab") {
                e.preventDefault();
                pickRef(atItems[Math.min(atIndex, atItems.length - 1)]);
                return;
              }
            }
            if (e.key === "Escape" && atOpen) {
              e.preventDefault();
              setAtOpen(false);
              return;
            }
            if (e.key === "Enter" && !e.shiftKey) {
              if (isImeEnter(e)) return;
              // A hardware keyboard on a touch screen still sends with Ctrl/Cmd+Enter.
              if (touch && !e.ctrlKey && !e.metaKey) return;
              e.preventDefault();
              if (busy) void steer();
              else if (editing) void submitEditResend();
              else sendMessage();
            }
          }}
        />

        <div className="nx-ai-composer-actions mt-1.5 flex items-center gap-1">
          <div className="flex min-w-0 flex-1 items-center gap-1">
            <ModelSelector tabKey={ctx.tabKey} onManage={() => setModelPanelOpen(true)} />
            <input
              ref={imageInputRef}
              type="file"
              accept="image/*"
              multiple
              className="hidden"
              aria-hidden="true"
              tabIndex={-1}
              onChange={onPickImages}
            />
            <button
              type="button"
              className="nx-cbar-icon"
              title={`${DESKTOP ? t("Add image") : t("Add image (you can also paste it)")}${privacyGuard.enabled ? t(", images are not masked") : ""}`}
              aria-label={t("Add image")}
              onClick={() => imageInputRef.current?.click()}
            >
              <IconImage size={14} />
            </button>
            {voice.button}
          </div>
          <div className="flex shrink-0 items-center gap-1">
            <button
              type="button"
              className={`nx-cbar-btn ${permError ? "is-error" : ""} ${applied?.mode === "silent" || applied?.mode === "full_access" ? "is-attention" : ""} ${permOpen ? "is-open" : ""}`}
              title={permTitle}
              aria-label={permTitle}
              aria-expanded={permOpen}
              onClick={() => setPermOpen((v) => !v)}
            >
              {permError ? <IconAlert size={13} /> : <IconKey size={13} />}
              <span className="nx-cbar-label">{permError ? t("Permissions error") : applied ? MODE_LABEL[applied.mode] : t("Permissions")}</span>
            </button>
            <PrivacyIndicator guard={privacyGuard} chat={chatPrivacy} />
            <UsageRing
              usage={conv.usage}
              runs={conversationRuns}
              loadSummary={() => modelApi.usageSummary()}
            />
            <ComposerMoreMenu items={[...moreItems, ...exportItems]} />
            {busy && touch && input.trim() && (
              <button className="nx-send-btn" aria-label={t("Send")} title={t("Send")} onClick={() => void steer()}>
                <IconSendArrow />
              </button>
            )}
            {busy ? (
              <button
                className="nx-send-btn nx-send-btn-stop"
                aria-label={t("Stop")}
                title={
                  activeRun?.cancellation === "cancelling"
                    ? t("Stop the current task: stop requested, waiting for the task to end")
                    : activeRun?.cancellation === "unconfirmed"
                      ? t("Stop the current task: stop not confirmed, click to retry")
                      : t("Stop the current task (keep completed output)")
                }
                disabled={activeRun?.cancellation === "cancelling"}
                onClick={() => void stop()}
              >
                {activeRun?.cancellation === "cancelling" ? <IconLoader size={14} className="animate-spin" /> : <IconStopSquare />}
              </button>
            ) : (
              <button
                className="nx-send-btn"
                aria-label={editing ? t("Edit and resend") : t("Send")}
                aria-keyshortcuts={touch ? undefined : "Enter"}
                title={editing ? t("Edit and resend") : touch ? t("Send") : t("Send (Enter)")}
                disabled={sendDisabled}
                onClick={() => (editing ? void submitEditResend() : sendMessage())}
              >
                <IconSendArrow />
              </button>
            )}
          </div>
        </div>
      </div>

      {modelPanelOpen && <ModelPanel onClose={() => setModelPanelOpen(false)} />}
    </>
  );
}


function IconSendArrow() {
  return (
    <svg width="15" height="15" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <path
        d="M8 12.5V3.5M8 3.5L4 7.5M8 3.5l4 4"
        stroke="currentColor"
        strokeWidth="1.6"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function IconStopSquare() {
  return (
    <svg width="15" height="15" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <rect x="4.5" y="4.5" width="7" height="7" rx="1.5" fill="currentColor" />
    </svg>
  );
}
