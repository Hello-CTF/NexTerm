import { useState } from "react";
import { hostPortsApi, type ConnectivityResult } from "../../ipc/hostPortsApi";
import { confirmDialog } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { useAssetProductionClassification } from "../production/productionSettings";
import { t } from "../../i18n";

type Method = "tcp" | "http";

// Runs one connection check from the host itself. The exact command is shown and confirmed before it runs.
export function ConnectivityTest({
  sessionId,
  hostName,
  assetId,
}: {
  sessionId: string;
  hostName: string;
  assetId?: string | null;
}) {
  const production = useAssetProductionClassification(assetId)?.production === true;
  const [method, setMethod] = useState<Method>("tcp");
  const [host, setHost] = useState("");
  const [port, setPort] = useState("");
  const [url, setUrl] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<ConnectivityResult | null>(null);

  const run = async () => {
    setError(null);
    setResult(null);
    const portNumber = Number(port.trim());
    if (method === "tcp" && (!host.trim() || !port.trim())) {
      setError(t("Enter the target host and port"));
      return;
    }
    if (method === "http" && !url.trim()) {
      setError(t("Enter a URL"));
      return;
    }
    const request =
      method === "tcp"
        ? { sessionId, method, host: host.trim(), port: portNumber }
        : { sessionId, method, url: url.trim() };
    setBusy(true);
    try {
      const plan = await hostPortsApi.connectivityTest({ ...request, dryRun: true });
      const warning = production ? t("[Production host] This command will run on a production host. Make sure the target is correct.\n\n") : "";
      const script = plan.script ? t("Script actually run:\n{script}\n\nOriginal command:\n", { script: plan.script }) : "";
      const ok = await confirmDialog(t("{warning}Will run on {hostName}:\n{script}{command}", { warning, hostName, script, command: plan.command }));
      if (!ok) return;
      setResult(await hostPortsApi.connectivityTest(request));
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-1.5 border-t border-neutral-800/60 pt-2" data-testid="connectivity-test">
      <div className="text-[12px] font-semibold text-neutral-300">{t("Connectivity test")}</div>
      <div className="flex flex-wrap items-center gap-1.5">
        <div className="nx-segment" role="group" aria-label={t("Test method")}>
          {(["tcp", "http"] as const).map((m) => (
            <button
              key={m}
              type="button"
              className={`nx-segment-item ${method === m ? "is-active" : ""}`}
              aria-pressed={method === m}
              onClick={() => setMethod(m)}
            >
              {m === "tcp" ? "TCP" : "HTTP"}
            </button>
          ))}
        </div>
        {method === "tcp" ? (
          <>
            <input
              className="nx-input min-w-0 flex-1 basis-32"
              aria-label={t("Target host")}
              placeholder={t("Target host")}
              value={host}
              onChange={(e) => setHost(e.target.value)}
            />
            <input
              className="nx-input w-20"
              aria-label={t("Target port")}
              placeholder={t("Ports")}
              inputMode="numeric"
              value={port}
              onChange={(e) => setPort(e.target.value)}
            />
          </>
        ) : (
          <input
            className="nx-input min-w-0 flex-1 basis-48"
            aria-label="URL"
            placeholder="http://127.0.0.1:8080/health"
            value={url}
            onChange={(e) => setUrl(e.target.value)}
          />
        )}
        <button type="button" className="nx-btn nx-btn-primary nx-btn-xs" disabled={busy} onClick={() => void run()}>
          {t("Test")}
        </button>
      </div>
      {error && <p className="m-0 text-[12px] text-red-300" role="alert">{error}</p>}
      {result && (
        <div className="flex flex-col gap-1" data-testid="connectivity-result">
          <div className={`text-[12px] ${result.ok ? "text-green-300" : "text-red-300"}`}>
            {result.ok ? t("Success") : t("Failed")}
            {result.exitCode !== undefined && t(", exit code {exitCode}", { exitCode: result.exitCode })}{t(", took {durationMs}ms", { durationMs: result.durationMs })}</div>
          {result.output && (
            <pre className="nx-mono m-0 max-h-40 overflow-auto whitespace-pre-wrap break-all text-[11px] text-neutral-300">
              {result.output}
            </pre>
          )}
        </div>
      )}
    </div>
  );
}
