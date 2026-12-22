import { useCallback } from "react";
import { useUi } from "../../app/store";
import { copyText } from "../../ui/clipboard";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";

const CWD_DISPLAY_LIMIT = 28;

export function shortenCwd(cwd: string): string {
  if (cwd.length <= CWD_DISPLAY_LIMIT) return cwd;
  const segments = cwd.split("/").filter(Boolean);
  const tail = segments.slice(-2).join("/");
  return tail ? `…/${tail}` : cwd.slice(-CWD_DISPLAY_LIMIT);
}

export function Cwd({ cwd }: { cwd: string | null }) {
  const pushToast = useUi((s) => s.pushToast);
  const copy = useCallback(() => {
    void copyText(cwd ?? "")
      .then(() => pushToast("success", t("Working directory copied")))
      .catch((e) => pushToast("error", t("Failed to copy working directory: {value}", { value: describeError(e) })));
  }, [cwd, pushToast]);
  if (!cwd) return null;
  return (
    <button
      className="nx-badge nx-cwd max-w-[220px] font-mono text-neutral-400 hover:text-neutral-100"
      title={t("Working directory: {cwd}\nClick to copy the full path", { cwd })}
      onClick={copy}
    >
      <span className="truncate">{shortenCwd(cwd)}</span>
    </button>
  );
}
