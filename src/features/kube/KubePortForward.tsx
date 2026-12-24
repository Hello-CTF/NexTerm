import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { forwardApi, type ForwardSpec } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { Modal } from "../../ui/Modal";
import { describeError } from "../../ui/errorText";
import { t, translateMessage } from "../../i18n";
import { LOOPBACK, isExposureRisk, isKubeForward, kubeForwardCommand, kubeForwardEndpoint, kubeForwardTarget } from "./kubeForward";
import { getKubeChallenge, kubeConfirmation } from "./kubeModel";
import type { ProductionChallengeHandler } from "./KubeYamlDialogs";

function validPort(value: string, allowZero: boolean): number | null {
  const port = Number(value.trim());
  if (!value.trim() || !Number.isInteger(port) || port < (allowZero ? 0 : 1) || port > 65535) return null;
  return port;
}

function ForwardRow({ forward, onChanged, onProductionChallenge }: { forward: ForwardSpec; onChanged: () => void; onProductionChallenge: ProductionChallengeHandler }) {
  const pushToast = useUi((state) => state.pushToast);
  const [busy, setBusy] = useState(false);
  const address = `${forward.listenHost ?? LOOPBACK}:${forward.listenPort}`;
  const run = (action: () => Promise<unknown>, done: string) => {
    setBusy(true);
    action()
      .then(() => pushToast("success", done))
      .catch((cause) => pushToast("error", describeError(cause)))
      .finally(() => {
        setBusy(false);
        onChanged();
      });
  };
  // A restart of a forward to a production cluster asks for the typed confirmation again.
  const restart = (confirmation?: unknown) => {
    setBusy(true);
    forwardApi
      .retry(forward.id, undefined, confirmation)
      .then(() => pushToast("success", t("Forward restarted")))
      .catch((cause) => {
        const challenge = getKubeChallenge(cause);
        if (challenge && forward.kube) {
          onProductionChallenge(challenge, kubeForwardCommand(forward.kube.target), (names) => restart(kubeConfirmation(challenge, names)));
          return;
        }
        pushToast("error", describeError(cause));
      })
      .finally(() => {
        setBusy(false);
        onChanged();
      });
  };
  return (
    <li className="flex flex-wrap items-center gap-2 border-t border-neutral-800/60 py-1 text-xs">
      <span className="font-mono">{address}</span>
      <span className="text-neutral-400">→ {kubeForwardTarget(forward)}</span>
      <span className="text-neutral-500">{kubeForwardEndpoint(forward)}</span>
      <span className={forward.status === "failed" ? "text-red-300" : forward.status === "reconnecting" ? "text-amber-300" : "text-green-300"}>
        {forward.status === "failed" ? t("Failed") : forward.status === "reconnecting" ? t("Reconnecting") : t("Running")}
      </span>
      {forward.error && <span role="alert" className="w-full break-words text-red-300">{translateMessage(forward.error)}</span>}
      <span className="flex-1" />
      <button type="button" className="nx-btn nx-btn-ghost nx-btn-xs" disabled={busy} onClick={() => restart()}>
        {t("Restart")}
      </button>
      <button type="button" className="nx-btn nx-btn-danger nx-btn-xs" disabled={busy} onClick={() => run(() => forwardApi.remove(forward.id), t("Stopped"))}>
        {t("Stop")}
      </button>
    </li>
  );
}

// KubePortForward starts a port forward to a pod or service port of the cluster and lists the cluster's forwards,
// which the port forwarding panel also shows with the SSH forwards.
export function KubePortForward({
  assetId,
  namespace,
  kind,
  name,
  defaultPort,
  onClose,
  onProductionChallenge,
}: {
  assetId: string;
  namespace: string;
  kind: "pod" | "service";
  name: string;
  defaultPort: number | null;
  onClose: () => void;
  onProductionChallenge: ProductionChallengeHandler;
}) {
  const pushToast = useUi((state) => state.pushToast);
  const queryClient = useQueryClient();
  const forwards = useQuery({ queryKey: ["forwards"], queryFn: () => forwardApi.list(), refetchInterval: 5000 });
  const [targetPort, setTargetPort] = useState(defaultPort ? String(defaultPort) : "");
  const [listenPort, setListenPort] = useState("0");
  const [listenHost, setListenHost] = useState(LOOPBACK);
  const typed = JSON.stringify([targetPort, listenPort, listenHost]);
  const [started, setStarted] = useState(typed);
  // A start outlives a dialog that is closed meanwhile; its failure is a toast then.
  const open = useRef(true);
  useEffect(() => {
    open.current = true;
    return () => {
      open.current = false;
    };
  }, []);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const refresh = () => void queryClient.invalidateQueries({ queryKey: ["forwards"] });

  const target = validPort(targetPort, false);
  const local = validPort(listenPort, true);
  const start = async (acknowledgeRisk = false, confirmation?: unknown) => {
    if (target === null || local === null) return;
    setBusy(true);
    setError(null);
    const forwardTarget = { assetId, namespace, kind, name, port: target };
    try {
      const spec = await forwardApi.createKube({
        target: forwardTarget,
        listenHost: listenHost.trim(),
        listenPort: local,
        ...(acknowledgeRisk ? { acknowledgeRisk: true } : {}),
        ...(confirmation === undefined ? {} : { confirmation }),
      });
      pushToast("success", t("Forwarding {address} to {target}", { address: `${spec.listenHost ?? listenHost}:${spec.listenPort}`, target: kubeForwardTarget(spec) }));
      setStarted(typed);
      refresh();
    } catch (cause) {
      if (!acknowledgeRisk && isExposureRisk(cause)) {
        const confirmed = await ask(
          t("{address} is not a loopback address: anyone who can reach it gets into the pod without authentication. Listen there anyway?", { address: listenHost.trim() }),
          { kind: "warning", confirmLabel: t("Listen anyway") },
        );
        if (confirmed) {
          await start(true, confirmation);
          return;
        }
      } else if (!open.current) {
        pushToast("error", t("Starting the forward to {target} failed: {error}", { target: `${kind}/${name}:${target}`, error: describeError(cause) }));
      } else if (getKubeChallenge(cause)) {
        const challenge = getKubeChallenge(cause)!;
        onProductionChallenge(challenge, kubeForwardCommand(forwardTarget), (names) => void start(acknowledgeRisk, kubeConfirmation(challenge, names)));
      } else {
        setError(describeError(cause));
      }
    } finally {
      setBusy(false);
    }
  };

  const requestClose = async () => {
    if (!busy && typed !== started && !(await ask(t("You have unsaved changes; closing the panel will discard them. Continue?"), { title: t("Discard unsaved changes"), kind: "warning" }))) return;
    onClose();
  };
  const close = () => void requestClose();

  const mine = (forwards.data ?? []).filter((forward) => isKubeForward(forward) && forward.kube?.target.assetId === assetId);
  return createPortal(
    <Modal className="nx-modal-md" aria-label={t("Port forward")} closeOnBackdrop={false} onClose={close}>
      <div className="nx-modal-header">
        <span className="truncate">{kind === "service" ? t("Port forward to service {name}", { name: `${namespace}/${name}` }) : t("Port forward to pod {name}", { name: `${namespace}/${name}` })}</span>
        <div className="nx-spacer" />
        <button type="button" className="nx-icon-btn nx-icon-btn-sm" aria-label={t("Close")} onClick={close}>
          ×
        </button>
      </div>
      <div className="nx-modal-body flex flex-col gap-2 text-xs">
        <div className="grid grid-cols-[auto_1fr] items-center gap-2">
          <label htmlFor="kube-forward-target">{kind === "service" ? t("Service port") : t("Pod port")}</label>
          <input id="kube-forward-target" className="nx-input" inputMode="numeric" value={targetPort} onChange={(event) => setTargetPort(event.target.value)} />
          <label htmlFor="kube-forward-local">{t("Local port")}</label>
          <input id="kube-forward-local" className="nx-input" inputMode="numeric" value={listenPort} onChange={(event) => setListenPort(event.target.value)} />
          <label htmlFor="kube-forward-host">{t("Bind address")}</label>
          <input id="kube-forward-host" className="nx-input font-mono" value={listenHost} onChange={(event) => setListenHost(event.target.value)} />
        </div>
        <div className="text-neutral-400">
          {t("Local port 0 picks a free port. Connections go through the cluster's API server; a broken connection ends alone and the next one picks a ready pod again; the forward stops only when no pod is left, and can then be restarted.")}
        </div>
        {(target === null || local === null) && <div className="text-amber-300">{t("Ports are whole numbers up to 65535")}</div>}
        {busy && <div role="status" className="text-neutral-400">{t("The forward is starting. It goes on when you close this dialog, and a notification then shows the result.")}</div>}
        {error && <div role="alert" className="whitespace-pre-wrap text-red-300">{error}</div>}
        <div className="mt-1 font-medium">{t("Port forwards of this cluster")}</div>
        {mine.length === 0 ? (
          <div className="text-neutral-500">{t("No port forwards")}</div>
        ) : (
          <ul data-testid="kube-forwards">
            {mine.map((forward) => (
              <ForwardRow key={forward.id} forward={forward} onChanged={refresh} onProductionChallenge={onProductionChallenge} />
            ))}
          </ul>
        )}
      </div>
      <div className="nx-modal-footer flex justify-end gap-2">
        <button type="button" className="nx-btn nx-btn-ghost" onClick={close}>
          {t("Close")}
        </button>
        <button type="button" className="nx-btn nx-btn-primary" disabled={busy || target === null || local === null || !listenHost.trim()} onClick={() => void start()}>
          {t("Start forward")}
        </button>
      </div>
    </Modal>,
    document.body,
  );
}
