import { ask } from "../../ui/dialogs";
import { fsApi } from "../../ipc/commands";
import { cachedFsRoots } from "../../ipc/fsRootsCache";
import { useUi } from "../../app/store";
import type { FileEntryDto } from "../../ipc/types";
import { baseName } from "./pathUtils";
import { conflictCaseInsensitive, findConflict } from "./transferQueue";
import { t } from "../../i18n";
import { formatBytes } from "../../ui/format";

export type UploadOverwriteCheck = "proceed" | "cancelled";

export async function checkUploadOverwrite(
  sessionId: string,
  dir: string,
  remote: string,
  knownSiblings?: FileEntryDto[],
): Promise<UploadOverwriteCheck> {
  const siblings = knownSiblings ?? (await fsApi.list(sessionId, dir));
  const kind = useUi.getState().sessions.find((s) => s.id === sessionId)?.kind ?? "";
  const conflict = findConflict(baseName(remote), siblings, conflictCaseInsensitive(kind, cachedFsRoots(sessionId)));
  if (!conflict) return "proceed";
  const detail = conflict.kind === "dir" ? t("Directory") : t("Files · {value}", { value: formatBytes(conflict.size) });
  const ok = await ask(
    t("\"{remote}\" already exists ({detail}). Continuing the upload will overwrite it with the local file and the existing remote content will be lost; cancel to leave it unchanged.\n\nOverwrite \"{remote2}\"?", { remote, detail, remote2: remote }),
    { title: t("Confirm upload overwrite"), kind: "warning" },
  );
  return ok ? "proceed" : "cancelled";
}
