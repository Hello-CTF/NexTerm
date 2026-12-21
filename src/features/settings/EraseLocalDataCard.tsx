import { useState } from "react";
import { localEraseApi } from "../../ipc/localEraseApi";
import { WEB } from "../../ipc/env";
import { isMobileShell } from "../../app/shell";
import { ask, messageBox, promptText } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { IconTrash } from "../../ui/icons";
import { t, translateMessage } from "../../i18n";
import { eraseWebviewStorage } from "./eraseWebviewStorage";

// The word typed to confirm; it stays the same in every language so the instruction can name it exactly.
export const ERASE_CONFIRM_WORD = "ERASE";

// EraseLocalDataCard is the desktop "sign out and erase local data" action. Mobile builds cannot relaunch
// themselves to finish the erase, so the card is not offered there; the browser client keeps no local data.
export function EraseLocalDataCard() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  if (WEB || isMobileShell()) return null;

  const erase = async () => {
    if (busy) return;
    setError(null);
    const confirmed = await ask(
      t("This signs you out and permanently deletes everything NexTerm stores on this device: hosts, credentials and keys, snippets, AI conversations and memory, settings, logs and caches. Local persistent terminals end, including those the device agent on this computer runs. Data on the server is kept, so signing in again restores what was synced. NexTerm then restarts."),
      { title: t("Sign out and erase local data"), kind: "warning", confirmLabel: t("Continue"), danger: true },
    );
    if (!confirmed) return;
    const typed = await promptText(t("Type {word} to erase this device's data. This cannot be undone.", { word: ERASE_CONFIRM_WORD }), "");
    if (typed === null) return;
    if (typed.trim() !== ERASE_CONFIRM_WORD) {
      setError(t("The confirmation did not match, so nothing was erased."));
      return;
    }
    setBusy(true);
    try {
      const result = await localEraseApi.prepare();
      // Cleared only once the erase is scheduled, so a refused erase keeps the interface settings.
      const storageFailures = await eraseWebviewStorage();
      const notes: string[] = [];
      if (result.remoteSignOut === "failed") {
        notes.push(t("The server session could not be ended: {error}. It stays valid until it expires; you can end it in the server's web interface.", { error: translateMessage(result.remoteError ?? "") }));
      }
      for (const step of result.skipped ?? []) notes.push(translateMessage(step));
      if (storageFailures.length > 0) {
        notes.push(t("Some interface storage could not be cleared: {stores}", { stores: storageFailures.join(", ") }));
      }
      if (!result.canRestart) {
        notes.push(t("Close and reopen NexTerm to finish erasing this device's data."));
      }
      if (notes.length > 0) await messageBox(notes.join("\n\n"));
      // The interface stayed live while the notes were open and may have saved state again.
      await eraseWebviewStorage();
      if (!result.canRestart) return;
      try {
        await localEraseApi.restart();
      } catch (e) {
        setError(t("NexTerm could not restart: {error}. Close and reopen NexTerm to finish erasing this device's data.", { error: describeError(e) }));
      }
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="nx-card">
      <div className="mb-1 flex items-center gap-2">
        <IconTrash size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Erase this device")}</span>
      </div>
      <p className="nx-hint mb-3">{t("Sign out and delete all NexTerm data stored on this device, as if it were newly installed. Data on the server is kept.")}</p>
      {error && <div role="alert" className="nx-alert nx-alert-danger mb-3 break-words">{error}</div>}
      <button type="button" className="nx-btn nx-btn-danger nx-btn-sm" data-testid="erase-local-data" disabled={busy} onClick={() => void erase()}>
        {busy ? t("Erasing…") : t("Sign out and erase local data")}
      </button>
    </section>
  );
}
