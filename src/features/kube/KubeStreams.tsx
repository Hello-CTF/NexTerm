import { useEffect, useRef, useState } from "react";
import { decodeStreamData, kubeApi, type KubeStream } from "../../ipc/kubeApi";
import { PublicShareTerminal, type PublicShareTerminalHandle } from "../sharing/PublicShareTerminal";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";
import { getKubeChallenge, kubeConfirmation } from "./kubeModel";
import type { KubeProductionChallenge } from "../production/productionChallenge";

// The log view keeps this many characters; older output is dropped from the top.
const MAX_LOG_CHARS = 2_000_000;
const TAIL_CHOICES = [100, 500, 2000];

export function KubeLogs({ assetId, namespace, pod, containers }: { assetId: string; namespace: string; pod: string; containers: string[] }) {
  const [container, setContainer] = useState(containers[0] ?? "");
  const [tailLines, setTailLines] = useState(500);
  const [follow, setFollow] = useState(true);
  const [text, setText] = useState("");
  const [status, setStatus] = useState<string | null>(null);
  const boxRef = useRef<HTMLPreElement>(null);

  useEffect(() => {
    if (containers.length > 0 && !containers.includes(container)) setContainer(containers[0]);
  }, [containers, container]);

  useEffect(() => {
    let disposed = false;
    let stream: KubeStream | null = null;
    const decoder = new TextDecoder();
    setText("");
    setStatus(null);
    void kubeApi
      .logs({ assetId, namespace, pod, container: container || undefined, tailLines, follow }, (event) => {
        if (disposed) return;
        if (event.type === "data") {
          const chunk = decoder.decode(decodeStreamData(event), { stream: true });
          setText((current) => {
            const next = current + chunk;
            return next.length > MAX_LOG_CHARS ? next.slice(next.length - MAX_LOG_CHARS) : next;
          });
        } else if (event.type === "end") {
          setStatus(event.message ? event.message : t("The log ended"));
        }
      })
      .then((opened) => {
        if (disposed) opened.close();
        else stream = opened;
      })
      .catch((cause) => {
        if (!disposed) setStatus(describeError(cause));
      });
    return () => {
      disposed = true;
      stream?.close();
    };
  }, [assetId, namespace, pod, container, tailLines, follow]);

  useEffect(() => {
    const box = boxRef.current;
    if (box && follow) box.scrollTop = box.scrollHeight;
  }, [text, follow]);

  return (
    <div className="flex h-full min-h-0 flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2 text-xs">
        {containers.length > 1 && (
          <select className="nx-input w-auto" aria-label={t("Container")} value={container} onChange={(event) => setContainer(event.target.value)}>
            {containers.map((name) => (
              <option key={name} value={name}>{name}</option>
            ))}
          </select>
        )}
        <select className="nx-input w-auto" aria-label={t("Tail lines")} value={tailLines} onChange={(event) => setTailLines(Number(event.target.value))}>
          {TAIL_CHOICES.map((count) => (
            <option key={count} value={count}>{t("Last {count} lines", { count })}</option>
          ))}
        </select>
        <label className="flex items-center gap-1">
          <input type="checkbox" checked={follow} onChange={(event) => setFollow(event.target.checked)} />
          {t("Follow")}
        </label>
        {status && <span className="text-neutral-400">{status}</span>}
      </div>
      <pre ref={boxRef} data-testid="kube-logs" className="min-h-0 flex-1 overflow-auto whitespace-pre-wrap rounded bg-neutral-950 p-2 font-mono text-[11px] text-neutral-200">
        {text}
      </pre>
    </div>
  );
}

export function KubeExec({
  assetId,
  namespace,
  pod,
  containers,
  onProductionChallenge,
}: {
  assetId: string;
  namespace: string;
  pod: string;
  containers: string[];
  onProductionChallenge: (challenge: KubeProductionChallenge, retry: (environmentNames: string[]) => void) => void;
}) {
  const [container, setContainer] = useState(containers[0] ?? "");
  const [command, setCommand] = useState("/bin/sh");
  const [session, setSession] = useState(0);
  const [status, setStatus] = useState<string | null>(null);
  const [running, setRunning] = useState(false);
  const handleRef = useRef<PublicShareTerminalHandle | null>(null);
  const streamRef = useRef<KubeStream | null>(null);
  const inputQueueRef = useRef<Promise<unknown>>(Promise.resolve());
  const hostRef = useRef<HTMLDivElement>(null);

  // attemptRef numbers the shell attempts; a stream that opens after a newer attempt or after unmount is closed at once,
  // and its events are ignored.
  const attemptRef = useRef(0);
  useEffect(
    () => () => {
      attemptRef.current += 1;
      streamRef.current?.close();
      streamRef.current = null;
    },
    [],
  );

  const start = (confirmation?: unknown) => {
    const attempt = ++attemptRef.current;
    streamRef.current?.close();
    streamRef.current = null;
    handleRef.current?.reset();
    const grid = handleRef.current?.localGrid() ?? { cols: 80, rows: 24 };
    const argv = command.trim().split(/\s+/).filter(Boolean);
    setStatus(null);
    setRunning(true);
    setSession(attempt);
    void kubeApi
      .exec(
        { assetId, namespace, pod, container: container || undefined, command: argv, cols: grid.cols, rows: grid.rows, productionConfirmation: confirmation },
        (event) => {
          if (attempt !== attemptRef.current) return;
          if (event.type === "data") handleRef.current?.write(decodeStreamData(event));
          else if (event.type === "end") {
            setRunning(false);
            setStatus(event.message ? event.message : t("The command exited with code {code}", { code: event.code ?? -1 }));
          }
        },
      )
      .then((opened) => {
        if (attempt !== attemptRef.current) {
          opened.close();
          return;
        }
        streamRef.current = opened;
        handleRef.current?.focus();
      })
      .catch((cause) => {
        if (attempt !== attemptRef.current) return;
        setRunning(false);
        const challenge = getKubeChallenge(cause);
        if (challenge) {
          onProductionChallenge(challenge, (names) => start(kubeConfirmation(challenge, names)));
          return;
        }
        setStatus(describeError(cause));
      });
  };

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;
    let last = "";
    const observer = new ResizeObserver(() => {
      const stream = streamRef.current;
      const grid = handleRef.current?.localGrid();
      if (!stream || !grid) return;
      const key = `${grid.cols}x${grid.rows}`;
      if (key === last) return;
      last = key;
      void kubeApi.execResize(stream.streamId, grid.cols, grid.rows).catch(() => undefined);
    });
    observer.observe(host);
    return () => observer.disconnect();
  }, [session]);

  return (
    <div className="flex h-full min-h-0 flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2 text-xs">
        {containers.length > 1 && (
          <select className="nx-input w-auto" aria-label={t("Container")} value={container} onChange={(event) => setContainer(event.target.value)}>
            {containers.map((name) => (
              <option key={name} value={name}>{name}</option>
            ))}
          </select>
        )}
        <input className="nx-input w-40" aria-label={t("Command")} value={command} onChange={(event) => setCommand(event.target.value)} />
        <button type="button" className="nx-btn nx-btn-outline" onClick={() => start()} disabled={!command.trim()}>
          {running ? t("Restart shell") : t("Open shell")}
        </button>
        {status && <span className="text-neutral-400">{status}</span>}
      </div>
      <div ref={hostRef} className="min-h-[240px] flex-1">
        <PublicShareTerminal
          onHandle={(handle) => {
            handleRef.current = handle;
          }}
          onInput={(data) => {
            const stream = streamRef.current;
            if (!stream) return;
            const bytes = new TextEncoder().encode(data);
            // Keystrokes are sent one call at a time so they reach the shell in the order they were typed.
            inputQueueRef.current = inputQueueRef.current
              .then(() => (streamRef.current === stream ? kubeApi.execInput(stream.streamId, bytes) : undefined))
              .catch(() => undefined);
          }}
        />
      </div>
    </div>
  );
}
