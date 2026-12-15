import { useEffect, useRef, useState, type KeyboardEvent } from "react";
import { useUi } from "../../app/store";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { cleanTerminalLink, displayTerminalLink, planTerminalLink } from "./terminalLinks";
import { terminalIntegrations } from "./terminalIntegrations";
import type { ExtractedLink } from "./terminalLinkProvider";
import "./terminalLinks.css";
import { t } from "../../i18n";

interface TerminalLinkPanelProps {
  /** Newest first. */
  links: ExtractedLink[];
  onOpen: (url: string) => void;
  onClose: () => void;
}

export function TerminalLinkPanel({ links, onOpen, onClose }: TerminalLinkPanelProps) {
  const [selected, setSelected] = useState(0);
  const listRef = useRef<HTMLDivElement>(null);
  const openInApp = terminalIntegrations().openInApp;
  const last = links.length - 1;

  useEffect(() => {
    listRef.current?.focus();
  }, []);

  useEffect(() => {
    const el = listRef.current?.querySelector<HTMLElement>('[aria-selected="true"]');
    el?.scrollIntoView?.({ block: "nearest" });
  }, [selected]);

  const copy = (url: string) => {
    const pushToast = useUi.getState().pushToast;
    void copyText(cleanTerminalLink(url)).then(
      () => pushToast("success", t("Link copied")),
      (e: unknown) => pushToast("error", t("Failed to copy link: {value}", { value: describeError(e) })),
    );
  };

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.nativeEvent.isComposing) return;
    const current = links[selected];
    let handled = true;
    if (e.key === "ArrowDown") setSelected((i) => Math.min(last, i + 1));
    else if (e.key === "ArrowUp") setSelected((i) => Math.max(0, i - 1));
    else if (e.key === "Home") setSelected(0);
    else if (e.key === "End") setSelected(Math.max(0, last));
    else if (e.key === "Escape") onClose();
    else if (e.key === "Enter" && e.shiftKey) {
      if (openInApp && current) {
        const plan = planTerminalLink(current.url);
        if (plan.kind === "external" && /^https?:/i.test(plan.url)) {
          openInApp(plan.url);
          onClose();
        } else {
          useUi.getState().pushToast(
            "info",
            plan.kind === "blocked"
              ? t("Only http/https links can be opened in NexTerm ({reason})", { reason: plan.reason })
              : t("Only http/https links can be opened in NexTerm"),
          );
        }
      }
    } else if (e.key === "Enter") {
      if (current) onOpen(current.url);
    } else if ((e.key === "c" || e.key === "C") && !e.ctrlKey && !e.metaKey && !e.altKey) {
      if (current) copy(current.url);
    } else handled = false;
    if (handled) {
      e.preventDefault();
      e.stopPropagation();
    }
  };

  return (
    <div className="nx-term-link-panel" role="dialog" aria-label={t("Terminal links panel")}>
      <div
        ref={listRef}
        className="nx-term-link-list"
        role="listbox"
        aria-label={t("Terminal links")}
        tabIndex={0}
        aria-activedescendant={links[selected] ? `nx-term-link-${selected}` : undefined}
        onKeyDown={onKeyDown}
      >
        {links.length === 0 ? (
          <div className="nx-term-link-empty">{t("The current terminal has no recognizable links")}</div>
        ) : (
          links.map((link, i) => {
            const context = cleanTerminalLink(link.context);
            return (
            <div
              key={link.url}
              id={`nx-term-link-${i}`}
              role="option"
              aria-selected={i === selected}
              className="nx-term-link-row"
              onMouseMove={() => i !== selected && setSelected(i)}
              onClick={() => onOpen(link.url)}
            >
              <span className="nx-term-link-url">{displayTerminalLink(link.url)}</span>
              {context && <span className="nx-term-link-context">{context}</span>}
            </div>
            );
          })
        )}
      </div>
      <div className="nx-term-link-footer">
        {openInApp
          ? t("↑↓ select · Enter open · C copy · Shift+Enter opens in NexTerm · Esc close")
          : t("↑↓ select · Enter open · C copy · Esc close")}
      </div>
    </div>
  );
}
