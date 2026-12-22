import { useState } from "react";
import type { Asset } from "../../ipc/commands";
import { DESKTOP } from "../../ipc/env";
import { kubeApi, type KubeconfigContext } from "../../ipc/kubeApi";
import { isNativeMobileShell } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { t, translateMessage } from "../../i18n";

export type KubeAuthKind = "token" | "cert" | "kubeconfig";

// KubeAssetForm is the Kubernetes part of the asset editor. secret is a new credential to store; empty keeps the one
// the asset already has.
export interface KubeAssetForm {
  authKind: KubeAuthKind;
  secret: string;
  namespace: string;
  apiPath: string;
  caData: string;
  tlsServerName: string;
  insecureSkipVerify: boolean;
  context: string;
  // aiRead lets the AI assistant and MCP clients read the cluster; off by default.
  aiRead: boolean;
}

// Kubeconfig credentials can read local files and run exec plugins, so the browser never offers them. The phone apps
// offer the ones without a plugin. The backend enforces both.
export function kubeconfigAllowed(): boolean {
  return DESKTOP;
}

function text(options: Record<string, unknown> | undefined, key: string): string {
  const value = options?.[key];
  return typeof value === "string" ? value : "";
}

export function readKubeForm(initial?: Pick<Asset, "authKind" | "options"> | null): KubeAssetForm {
  const authKind = initial?.authKind === "cert" || initial?.authKind === "kubeconfig" ? initial.authKind : "token";
  return {
    authKind,
    secret: "",
    namespace: text(initial?.options, "namespace"),
    apiPath: text(initial?.options, "apiPath"),
    caData: text(initial?.options, "caData"),
    tlsServerName: text(initial?.options, "tlsServerName"),
    insecureSkipVerify: initial?.options?.insecureSkipVerify === true,
    context: text(initial?.options, "context"),
    aiRead: initial?.options?.aiRead === true,
  };
}

export function writeKubeOptions(options: Record<string, unknown>, form: KubeAssetForm): Record<string, unknown> {
  const next = { ...options };
  const set = (key: string, value: string) => {
    if (value.trim()) next[key] = value.trim();
    else delete next[key];
  };
  set("namespace", form.namespace);
  set("apiPath", form.apiPath);
  set("caData", form.caData);
  set("tlsServerName", form.tlsServerName);
  set("context", form.authKind === "kubeconfig" ? form.context : "");
  if (form.insecureSkipVerify) next.insecureSkipVerify = true;
  else delete next.insecureSkipVerify;
  if (form.aiRead) next.aiRead = true;
  else delete next.aiRead;
  return next;
}

export function kubeCredentialKind(authKind: KubeAuthKind): string {
  return `kube_${authKind}`;
}

// keepsKubeCredential reports whether the asset's stored credential still serves the chosen authentication: only a
// cluster asset saved with the same method keeps it.
export function keepsKubeCredential(initial: Pick<Asset, "kind" | "authKind" | "credId"> | null | undefined, authKind: KubeAuthKind): boolean {
  return !!initial?.credId && initial.kind === "k8s" && initial.authKind === authKind;
}

export function KubeAssetSection({
  value,
  onChange,
  hasStoredCredential,
  onImport,
}: {
  value: KubeAssetForm;
  onChange: (patch: Partial<KubeAssetForm>) => void;
  hasStoredCredential: boolean;
  // Applies an imported context's API server address to the editor.
  onImport: (context: KubeconfigContext) => void;
}) {
  const [importOpen, setImportOpen] = useState(false);
  const [kubeconfig, setKubeconfig] = useState("");
  const [contexts, setContexts] = useState<KubeconfigContext[] | null>(null);
  const [choice, setChoice] = useState("");
  const [importError, setImportError] = useState<string | null>(null);
  const allowKubeconfig = kubeconfigAllowed();

  const parse = async (source: string) => {
    setImportError(null);
    setContexts(null);
    try {
      const parsed = await kubeApi.parseKubeconfig(source);
      setContexts(parsed);
      setChoice((parsed.find((item) => item.current && !item.error) ?? parsed.find((item) => !item.error) ?? parsed[0])?.name ?? "");
    } catch (cause) {
      setImportError(describeError(cause));
    }
  };
  const chosen = contexts?.find((item) => item.name === choice);
  const apply = () => {
    if (!chosen || chosen.error || !chosen.authKind) return;
    onImport(chosen);
    onChange({
      authKind: chosen.authKind as KubeAuthKind,
      secret: chosen.secret ?? "",
      namespace: chosen.namespace ?? "",
      apiPath: chosen.apiPath ?? "",
      caData: chosen.caData ?? "",
      tlsServerName: chosen.tlsServerName ?? "",
      insecureSkipVerify: chosen.insecureSkipVerify === true,
      context: chosen.authKind === "kubeconfig" ? chosen.name : "",
    });
    setImportOpen(false);
    setKubeconfig("");
    setContexts(null);
  };

  const authOptions = [
    { value: "token", label: t("Bearer token") },
    { value: "cert", label: t("Client certificate") },
    ...(allowKubeconfig || value.authKind === "kubeconfig" ? [{ value: "kubeconfig", label: isNativeMobileShell() ? t("Kubeconfig") : t("Kubeconfig (exec plugin)") }] : []),
  ];
  const secretPlaceholder =
    value.authKind === "token"
      ? t("Bearer token")
      : value.authKind === "cert"
        ? t("Client certificate PEM followed by its private key PEM")
        : t("Kubeconfig YAML");

  return (
    <div className="space-y-2" data-testid="kube-asset-section">
      <div className="nx-form-row">
        <button type="button" className="nx-btn nx-btn-outline" onClick={() => setImportOpen((open) => !open)}>
          {t("Import from kubeconfig")}
        </button>
      </div>
      {importOpen && (
        <div className="space-y-1.5 rounded border border-neutral-800 p-2">
          <textarea
            className="nx-input h-28 font-mono text-[11px]"
            aria-label={t("Kubeconfig")}
            data-no-dictation=""
            placeholder={t("Paste a kubeconfig or choose a file")}
            value={kubeconfig}
            onChange={(event) => setKubeconfig(event.target.value)}
          />
          <div className="flex flex-wrap items-center gap-2">
            <input
              type="file"
              aria-label={t("Kubeconfig file")}
              className="text-xs"
              onChange={(event) => {
                const file = event.target.files?.[0];
                if (!file) return;
                void file.text().then((content) => {
                  setKubeconfig(content);
                  void parse(content);
                });
              }}
            />
            <button type="button" className="nx-btn nx-btn-outline" disabled={!kubeconfig.trim()} onClick={() => void parse(kubeconfig)}>
              {t("Read contexts")}
            </button>
          </div>
          {importError && <div className="text-xs text-red-300">{importError}</div>}
          {contexts && (
            <div className="space-y-1">
              <Select
                ariaLabel={t("Context")}
                value={choice}
                onChange={setChoice}
                options={contexts.map((item) => ({ value: item.name, label: item.error ? `${item.name} · ${t("cannot be imported")}` : item.name }))}
              />
              {chosen?.error && <div className="text-xs text-amber-300">{translateMessage(chosen.error)}</div>}
              {chosen?.execPlugin && (
                <div className="text-xs text-amber-300" data-testid="kube-exec-plugin-command">
                  {t("This context signs in by running a program on this computer; each computer asks once before running it:")}
                  <pre className="mt-1 whitespace-pre-wrap break-all rounded bg-neutral-950 p-1.5 font-mono text-[11px] text-neutral-200">
                    {[chosen.execPlugin.command, ...chosen.execPlugin.args].join(" ")}
                    {(chosen.execPlugin.env ?? []).map((line) => `\n${line}`).join("")}
                  </pre>
                </div>
              )}
              <button type="button" className="nx-btn nx-btn-primary" disabled={!chosen || !!chosen.error} onClick={apply}>
                {t("Use this context")}
              </button>
            </div>
          )}
        </div>
      )}
      <div className="nx-form-row">
        <label className="nx-label">{t("Authentication")}</label>
        <Select ariaLabel={t("Authentication")} value={value.authKind} options={authOptions} onChange={(next) => onChange({ authKind: next as KubeAuthKind })} />
        {value.authKind === "kubeconfig" && !allowKubeconfig && (
          <div className="nx-hint mt-1 text-amber-300">{t("Kubeconfig credentials only work in the NexTerm apps, not in the browser")}</div>
        )}
        {value.authKind === "kubeconfig" && allowKubeconfig && isNativeMobileShell() && (
          <div className="nx-hint mt-1 text-amber-300">{t("Phones and tablets cannot run exec plugins. A kubeconfig with a token or a client certificate works.")}</div>
        )}
      </div>
      <div className="nx-form-row">
        <label className="nx-label">{t("Credential")}</label>
        <textarea
          className="nx-input h-20 font-mono text-[11px]"
          aria-label={t("Kubernetes credential")}
          data-no-dictation=""
          autoComplete="off"
          placeholder={secretPlaceholder}
          value={value.secret}
          onChange={(event) => onChange({ secret: event.target.value })}
        />
        <div className="nx-hint mt-1">
          {hasStoredCredential
            ? t("↳ Leave empty to keep the stored credential; a new value is saved to the credential vault.")
            : t("↳ Saved to the credential vault on save.")}
        </div>
      </div>
      {value.authKind === "kubeconfig" && (
        <div className="nx-form-row">
          <label className="nx-label">{t("Context")}</label>
          <input className="nx-input" aria-label={t("Context")} value={value.context} onChange={(event) => onChange({ context: event.target.value })} />
        </div>
      )}
      <div className="nx-form-row">
        <label className="nx-label">{t("Default namespace")}</label>
        <input className="nx-input" aria-label={t("Default namespace")} placeholder="default" value={value.namespace} onChange={(event) => onChange({ namespace: event.target.value })} />
      </div>
      <label className="flex items-start gap-2 text-xs">
        <input type="checkbox" className="mt-0.5" checked={value.aiRead} onChange={(event) => onChange({ aiRead: event.target.checked })} />
        <span>
          {t("Allow the AI assistant to read this cluster")}
          <span className="block text-neutral-500">
            {t("The assistant and MCP clients can then list objects, read their YAML, logs and events with this cluster's credentials. Secret values are never shown to them.")}
          </span>
        </span>
      </label>
      {value.authKind !== "kubeconfig" && (
        <>
          <div className="nx-form-row">
            <label className="nx-label">{t("CA certificate")}</label>
            <textarea
              className="nx-input h-16 font-mono text-[11px]"
              aria-label={t("CA certificate")}
              placeholder={t("PEM; empty uses the system trust store")}
              value={value.caData}
              onChange={(event) => onChange({ caData: event.target.value })}
            />
          </div>
          <div className="nx-form-row">
            <label className="nx-label">{t("API path prefix")}</label>
            <input className="nx-input" aria-label={t("API path prefix")} placeholder="/k8s/clusters/c-xxxxx" value={value.apiPath} onChange={(event) => onChange({ apiPath: event.target.value })} />
          </div>
          <div className="nx-form-row">
            <label className="nx-label">{t("TLS server name")}</label>
            <input className="nx-input" aria-label={t("TLS server name")} value={value.tlsServerName} onChange={(event) => onChange({ tlsServerName: event.target.value })} />
          </div>
          <label className="flex items-center gap-2 text-xs">
            <input type="checkbox" checked={value.insecureSkipVerify} onChange={(event) => onChange({ insecureSkipVerify: event.target.checked })} />
            {t("Skip TLS certificate verification (insecure)")}
          </label>
        </>
      )}
    </div>
  );
}
