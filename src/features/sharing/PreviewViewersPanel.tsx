import { useCallback, useEffect, useId, useRef, useState } from "react";
import type { PreviewViewerEntry } from "./previewApi";
import { previewViewerName } from "./previewViewerName";
import { t } from "../../i18n";

const SAVED_HINT_MS = 2000;

interface PreviewViewersPanelProps {
  viewers: PreviewViewerEntry[];
  selfId: string;
  // The name this viewer saved ("" for none) and its length limit.
  viewerName: string;
  maxName: number;
  onSaveName: (name: string) => void;
}

// PreviewViewersPanel is the viewer page's "N watching" toggle and, opened, a strip under the header listing who
// watches (this viewer marked, the guest in control tagged) and this viewer's display name with an explicit edit and
// save. Names are self-reported, which the strip says. It sits in the page flow, so it never overflows a narrow window.
export function PreviewViewersPanel({ viewers, selfId, viewerName, maxName, onSaveName }: PreviewViewersPanelProps) {
  const id = useId();
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const [saved, setSaved] = useState(false);
  const savedTimerRef = useRef<number | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const editRef = useRef<HTMLButtonElement>(null);
  const toggleRef = useRef<HTMLButtonElement>(null);
  // Where focus goes once the next render lands: the Edit button after an edit ends, the toggle after the panel closes.
  const focusNextRef = useRef<"edit" | "toggle" | null>(null);

  useEffect(() => {
    return () => {
      if (savedTimerRef.current !== null) window.clearTimeout(savedTimerRef.current);
    };
  }, []);

  const endEdit = useCallback(() => {
    focusNextRef.current = "edit";
    setEditing(false);
  }, []);
  const closePanel = useCallback(() => {
    // Only a panel holding focus hands it back; Escape pressed elsewhere leaves focus where it is.
    if (document.getElementById(`${id}-panel`)?.contains(document.activeElement)) focusNextRef.current = "toggle";
    setEditing(false);
    setOpen(false);
  }, [id]);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      if (editing) endEdit();
      else closePanel();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [open, editing, endEdit, closePanel]);

  useEffect(() => {
    if (editing) inputRef.current?.focus();
  }, [editing]);

  useEffect(() => {
    const target = focusNextRef.current;
    focusNextRef.current = null;
    if (target === "edit") editRef.current?.focus();
    else if (target === "toggle") toggleRef.current?.focus();
  }, [editing, open]);

  const self = viewers.find((viewer) => viewer.id === selfId);
  const startEdit = () => {
    setDraft(viewerName);
    setSaved(false);
    setEditing(true);
  };
  const save = () => {
    onSaveName(draft.trim().slice(0, maxName));
    endEdit();
    setSaved(true);
    if (savedTimerRef.current !== null) window.clearTimeout(savedTimerRef.current);
    savedTimerRef.current = window.setTimeout(() => {
      savedTimerRef.current = null;
      setSaved(false);
    }, SAVED_HINT_MS);
  };

  return (
    <>
      <button
        ref={toggleRef}
        type="button"
        className="ml-auto shrink-0 rounded-md border border-neutral-700 px-2 py-0.5 text-xs min-h-8 text-neutral-300 hover:bg-neutral-800"
        aria-expanded={open}
        aria-controls={`${id}-panel`}
        data-preview-presence=""
        onClick={() => setOpen((value) => !value)}
      >
        {viewers.length > 0 ? t("{count} watching", { count: viewers.length }) : t("Viewers")}
      </button>
      {open && (
        <section
          id={`${id}-panel`}
          aria-label={t("Viewers")}
          className="order-last basis-full min-w-0 border-t border-neutral-800 pt-2 pb-1 text-xs"
          data-preview-presence-panel=""
        >
          {viewers.length > 0 && (
            <ul className="flex min-w-0 flex-col gap-1" data-preview-presence-list="">
              {viewers.map((viewer) => (
                <li key={viewer.id} className="flex min-w-0 items-center gap-2" data-preview-viewer={viewer.id}>
                  <span className="min-w-0 truncate text-neutral-200">
                    {viewer.id === selfId ? t("{name} (you)", { name: previewViewerName(viewer) }) : previewViewerName(viewer)}
                  </span>
                  {viewer.controlling && <span className="shrink-0 rounded-full bg-amber-900/60 px-2 text-amber-300">{t("In control")}</span>}
                </li>
              ))}
            </ul>
          )}
          <div className="mt-2 flex min-w-0 flex-wrap items-center gap-2">
            <span id={`${id}-name-label`} className="shrink-0 text-neutral-400">
              {t("Your display name")}
            </span>
            {editing ? (
              <form
                className="flex min-w-0 flex-1 flex-wrap items-center gap-2"
                onSubmit={(event) => {
                  event.preventDefault();
                  save();
                }}
              >
                <input
                  ref={inputRef}
                  type="text"
                  aria-labelledby={`${id}-name-label`}
                  className="w-40 min-w-0 flex-1 rounded border border-neutral-700 bg-neutral-900 px-2 py-0.5 min-h-8 text-neutral-200 placeholder:text-neutral-500"
                  placeholder={self ? t("Guest {ordinal}", { ordinal: self.ordinal }) : undefined}
                  maxLength={maxName}
                  value={draft}
                  data-preview-name=""
                  onChange={(event) => setDraft(event.target.value)}
                />
                <button type="submit" className="rounded-md bg-indigo-600 px-2 py-0.5 min-h-8 text-white hover:bg-indigo-500" data-preview-name-save="">
                  {t("Save")}
                </button>
                <button type="button" className="rounded-md px-2 py-0.5 min-h-8 text-neutral-300 hover:bg-neutral-800" onClick={endEdit}>
                  {t("Cancel")}
                </button>
              </form>
            ) : (
              <>
                <span className="min-w-0 truncate text-neutral-100" data-preview-name-value="">
                  {viewerName || (self ? previewViewerName(self) : t("Not set"))}
                </span>
                <button type="button" className="rounded-md border border-neutral-700 px-2 py-0.5 min-h-8 text-neutral-200 hover:bg-neutral-800" data-preview-name-edit="" ref={editRef} onClick={startEdit}>
                  {t("Edit")}
                </button>
                <span role="status" className="text-green-400" data-preview-name-saved="">
                  {saved ? t("Saved") : ""}
                </span>
              </>
            )}
          </div>
          <p className="mt-1 text-neutral-500">{t("Each viewer chooses their own name; names are not verified.")}</p>
        </section>
      )}
    </>
  );
}
