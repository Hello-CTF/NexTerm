import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { ask } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { formatBytes, formatTime } from "../../ui/format";
import { IconGlobe, IconRefresh } from "../../ui/icons";
import { joinStats } from "../../ui/listText";
import { listTranscriptLinks, revokeTranscriptLink, type TranscriptLinkView } from "../sharing/transcriptShareApi";

/** Links that still work, the one that ends first on top. */
function working(links: readonly TranscriptLinkView[]): TranscriptLinkView[] {
  const now = Date.now();
  return links.filter((link) => !link.revoked_at && link.expires_at > now).sort((a, b) => a.expires_at - b.expires_at);
}

/**
 * The replay links an encrypted account made before the switch. They keep working, and nobody can make new ones. The
 * server knows no name for them that this page could read, and the address of a link is shown only when it is made.
 */
export function ReplayLinksCard() {
  const [links, setLinks] = useState<TranscriptLinkView[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const live = useRef(true);
  const sequence = useRef(0);

  const load = useCallback(async () => {
    const mine = ++sequence.current;
    setError(null);
    try {
      const all = await listTranscriptLinks();
      if (live.current && mine === sequence.current) setLinks(working(all));
    } catch (cause) {
      if (live.current && mine === sequence.current) setError(describeError(cause));
    }
  }, []);
  useEffect(() => {
    live.current = true;
    void load();
    return () => {
      live.current = false;
    };
  }, [load]);

  const revoke = async (link: TranscriptLinkView) => {
    if (busy !== null) return;
    setBusy(link.id);
    try {
      const sure = await ask(t("Revoke this replay link?\n\nNobody can open it any more, and it cannot be restored. While the account is encrypted you cannot create a new one."), { title: t("Revoke link"), kind: "warning", confirmLabel: t("Revoke link") });
      if (!sure || !live.current) return;
      await revokeTranscriptLink(link.id);
      await load();
    } catch (cause) {
      if (live.current) setError(describeError(cause));
    } finally {
      if (live.current) setBusy(null);
    }
  };

  return (
    <section className="nx-card" data-testid="replay-links-card">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconGlobe size={15} className="text-neutral-400" />
        <h2 className="nx-card-title">{t("Replay links")}</h2>
      </div>
      <p className="nx-hint">{t("Replay links made before encryption was turned on keep working until they expire: anyone with such a link can watch the recording without signing in. New ones cannot be created.")}</p>
      {error && (
        <div className="nx-alert nx-alert-danger mt-3 flex flex-wrap items-center gap-2" role="alert">
          <span className="min-w-0 flex-1 break-words">{error}</span>
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm pointer-coarse:min-h-11" onClick={() => void load()}>
            <IconRefresh size={12} />
            {t("Retry")}
          </button>
        </div>
      )}
      {!links && !error && <p className="nx-hint mt-3" role="status">{t("Loading…")}</p>}
      {links?.length === 0 && <p className="mt-3 text-[12.5px] text-neutral-300">{t("No replay link of this account works any more.")}</p>}
      {links && links.length > 0 && (
        <ul className="mt-2 flex flex-col">
          {links.map((link) => {
            const until = formatTime(link.expires_at);
            return (
              <li key={link.id} className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5 border-t border-neutral-800/60 py-2.5" data-link-id={link.id}>
                <div className="min-w-0 flex-1">
                  <p className="text-[12.5px] text-neutral-200">{t("Valid until {value}", { value: until })}</p>
                  <p className="nx-hint">
                    {joinStats([
                      t("Created {value}", { value: formatTime(link.created_at) }),
                      link.last_accessed_at ? t("Last opened {time}", { time: formatTime(link.last_accessed_at) }) : t("Not opened yet"),
                      ...(link.size ? [formatBytes(link.size)] : []),
                    ])}
                  </p>
                </div>
                <button
                  type="button"
                  className="nx-btn nx-btn-outline nx-btn-sm shrink-0 pointer-coarse:min-h-11"
                  aria-label={t("Revoke the replay link that is valid until {value}", { value: until })}
                  disabled={busy !== null}
                  onClick={() => void revoke(link)}
                >
                  {busy === link.id ? t("Revoking…") : t("Revoke link")}
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
