import { useEffect, useState } from "react";
import { EVENTS, listenEvent, type KubeSignInEvent } from "../../ipc/events";
import { t } from "../../i18n";

// KubeSignIn shows what the cluster's credential plugin prints while it is still running, such as a device code. It
// is the program's own text, so it is shown as plain, selectable text and its addresses are not links.
export function KubeSignIn({ assetId }: { assetId: string }) {
  const [signIn, setSignIn] = useState<KubeSignInEvent | null>(null);
  useEffect(() => {
    let disposed = false;
    let unlisten: (() => void) | undefined;
    setSignIn(null);
    void listenEvent<KubeSignInEvent>(EVENTS.kubeSignIn, (event) => {
      if (!disposed && event.assetIds.includes(assetId)) setSignIn(event.done ? null : event);
    }).then((off) => {
      if (disposed) off();
      else unlisten = off;
    });
    return () => {
      disposed = true;
      unlisten?.();
    };
  }, [assetId]);
  if (!signIn) return null;
  return (
    <div className="flex max-w-xl flex-col gap-1 text-sm" role="status" data-testid="kube-sign-in">
      <div className="break-all text-amber-300">{t("{command} is still running and may be waiting for you to sign in. It printed:", { command: signIn.command })}</div>
      <pre className="max-h-48 select-text overflow-auto whitespace-pre-wrap break-all rounded bg-neutral-950 p-2 font-mono text-[11px] text-neutral-200">
        {signIn.output}
      </pre>
    </div>
  );
}
