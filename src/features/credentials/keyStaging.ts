import { useCallback, useEffect, useRef, useState } from "react";
import { discardStaged, pickKeyFile } from "../../ui/dialogs";
import { browserFilesAvailable, pickBrowserFile } from "../../ipc/webFiles";
import { t } from "../../i18n";
import { ownError } from "../../ui/errorText";

export interface InlineKeySelection {
  path: string;
  content: string | null;
}

export async function pickInlineKeyFile(): Promise<InlineKeySelection | null> {
  if (browserFilesAvailable()) {
    const picked = await pickBrowserFile();
    if (!picked) return null;
    if (picked.size > 64 * 1024) throw ownError(t("The private key file cannot exceed 64 KiB"));
    return { path: picked.name, content: await picked.text() };
  }
  const path = await pickKeyFile();
  return path ? { path, content: null } : null;
}

export function useInlineKeyPicker() {
  const generationRef = useRef(0);
  const pickedRef = useRef<string[]>([]);
  const [pending, setPending] = useState(false);

  useEffect(() => {
    const picks = pickedRef.current;
    return () => {
      generationRef.current += 1;
      // The dialog is done: its key went into the vault, was saved by path (the backend moved it), or was dropped.
      for (const path of picks.splice(0)) void discardStaged(path).catch(() => undefined);
    };
  }, []);

  const invalidate = useCallback(() => {
    generationRef.current += 1;
    setPending(false);
  }, []);

  const pick = useCallback(async (): Promise<InlineKeySelection | null> => {
    const generation = ++generationRef.current;
    setPending(true);
    try {
      const selection = await pickInlineKeyFile();
      if (selection && selection.content === null) pickedRef.current.push(selection.path);
      return generation === generationRef.current ? selection : null;
    } catch (error) {
      if (generation !== generationRef.current) return null;
      throw error;
    } finally {
      if (generation === generationRef.current) setPending(false);
    }
  }, []);

  return { pick, pending, invalidate };
}

export async function resolveInlineKeyContent(
  selection: InlineKeySelection,
  readKeyFile: (path: string) => Promise<string>,
): Promise<string> {
  return selection.content ?? readKeyFile(selection.path);
}
