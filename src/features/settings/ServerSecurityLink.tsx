import { useState } from "react";
import { syncApi } from "../../ipc/commands";
import { openExternalURL } from "../../ipc/wails";
import { copyText } from "../../ui/clipboard";
import { describeError, ownError } from "../../ui/errorText";
import { IconCopy } from "../../ui/icons";
import { t } from "../../i18n";

function securitySettingsURL(raw: string): string {
  const url = new URL(raw);
  if (!(["http:", "https:"].includes(url.protocol)) || !url.hostname || url.username || url.password || url.search || url.hash) {
    throw ownError(t("The server address is invalid. Check the connection address in account sync."));
  }
  url.hash = "settings-account";
  return url.toString();
}

export function ServerSecurityLink() {
  const [busy, setBusy] = useState(false);
  const [fallbackURL, setFallbackURL] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const open = async () => {
    setBusy(true);
    setError(null);
    setFallbackURL(null);
    try {
      const link = await syncApi.linkGet();
      const url = securitySettingsURL(link.url);
      try {
        await openExternalURL(url);
      } catch (e) {
        setFallbackURL(url);
        setError(t("Couldn't open the browser: {value}. Copy the address and open it manually.", { value: describeError(e) }));
      }
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="mt-2">
      <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={busy} onClick={() => void open()}>
        {busy ? t("Opening…") : t("Open server security settings")}
      </button>
      {error && <p className="nx-hint mt-2 text-amber-300" role="alert">{error}</p>}
      {fallbackURL && (
        <div className="mt-2 flex flex-wrap items-center gap-2">
          <input className="nx-input min-w-0 flex-1 font-mono" aria-label={t("Server security settings address")} value={fallbackURL} readOnly onFocus={(e) => e.currentTarget.select()} />
          <button
            type="button"
            className="nx-btn nx-btn-ghost nx-btn-sm"
            onClick={() => void copyText(fallbackURL).catch((e: unknown) => setError(t("Copy failed: {value}. Select the address and copy it manually.", { value: describeError(e) })))}
          >
            <IconCopy size={12} />
            {t("Copy address")}
          </button>
        </div>
      )}
    </div>
  );
}
