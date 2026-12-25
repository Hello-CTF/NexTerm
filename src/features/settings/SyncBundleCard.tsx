import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { syncApi } from "../../ipc/commands";
import type { ImportReport, SyncBundle, SyncDigest } from "../../ipc/types";
import { pickBundleBuffer, saveBundleBytes } from "../../ipc/bundleFiles";
import { buildPlaintextNxbm, parseNxbmContainer } from "../../ipc/nxbm";
import { baseName } from "../../ipc/webFiles";
import { openWailsFile } from "../../ipc/wails";
import { useUi } from "../../app/store";
import { WEB } from "../../ipc/env";
import { announceMobileSave, discardStaged, pickSavePath, promptText } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { SecretInput } from "../../ui/SecretInput";
import { ImportReportView } from "./SyncCardReport";
import {
  IconArchive,
  IconCheckCircle,
  IconChevronDown,
  IconChevronRight,
  IconDownload,
  IconInfo,
  IconLock,
  IconRefresh,
  IconShield,
  IconUpload,
  IconXCircle,
} from "../../ui/icons";
import { t, translateMessage } from "../../i18n";
import { joinNames, labeled } from "../../ui/listText";
import { rich } from "../../ui/richText";
import { formatTimestamp } from "../../ui/format";

const BUNDLE_PROTOCOL = 1;

const canEncryptBundle = !WEB;

function isEncryptedBundleError(e: unknown): boolean {
  const o = e as { code?: unknown; message?: unknown } | null;
  return o?.code === "bad_param" && typeof o.message === "string" && /is encrypted|已加密/.test(o.message);
}

interface BundlePreview {
  bundle: SyncBundle;
  fileName: string;
  existingAssetIds: Set<string>;
  danglingCredAssets: number;
  tombstones: number;
}

function parseBundle(text: string): { bundle?: SyncBundle; error?: string } {
  let raw: unknown;
  try {
    raw = JSON.parse(text);
  } catch {
    return { error: t("Not a valid JSON file") };
  }
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return { error: t("The asset bundle content is not formatted correctly") };
  }
  const candidate = raw as Record<string, unknown>;
  if (candidate.protocol !== BUNDLE_PROTOCOL) {
    return {
      error: t("Unsupported asset bundle version (file is {value}, currently supported: {BUNDLE_PROTOCOL})", { value: String(candidate.protocol), BUNDLE_PROTOCOL }),
    };
  }
  for (const key of ["groups", "assets", "creds"] as const) {
    if (candidate[key] !== undefined && !Array.isArray(candidate[key])) {
      return { error: t("{key} in the asset bundle must be a list", { key }) };
    }
  }
  const bundle = candidate as unknown as SyncBundle;
  bundle.groups ??= [];
  bundle.assets ??= [];
  bundle.creds ??= [];
  return { bundle };
}

function formatExportedAt(ms: number): string | null {
  if (!Number.isFinite(ms) || ms <= 0) return null;
  return formatTimestamp(ms);
}

// BundleProvenance lists only the provenance a bundle actually records, and nothing when it records none.
function BundleProvenance({ origin, exportedAt }: { origin: string | undefined; exportedAt: number }) {
  const exported = formatExportedAt(exportedAt);
  const text = [origin?.trim() ? t("Source {trim}", { trim: origin.trim() }) : null, exported ? t("Exported on {exported}", { exported }) : null]
    .filter((part): part is string => part !== null)
    .join(" · ");
  return text ? <div className="nx-hint">{text}</div> : null;
}

async function pickEncryptedBundlePayload(path: string): Promise<string | null> {
  const password = await promptText(t("This asset bundle is encrypted. Enter the passphrase:"), "", { secret: true });
  if (!password) return null;
  return syncApi.readBundleFile(path, password);
}

export function SyncBundleCard() {
  const pushToast = useUi((s) => s.pushToast);
  const qc = useQueryClient();

  const [digest, setDigest] = useState<SyncDigest | null>(null);
  const [digestError, setDigestError] = useState<string | null>(null);

  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [withCreds, setWithCreds] = useState(false);
  const [password, setPassword] = useState("");
  const [password2, setPassword2] = useState("");
  const [exporting, setExporting] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);
  const [exportSummary, setExportSummary] = useState<{
    assets: number;
    groups: number;
    creds: number;
    encrypted: boolean;
    warnings: string[];
  } | null>(null);

  const [preview, setPreview] = useState<BundlePreview | null>(null);
  const [importError, setImportError] = useState<string | null>(null);
  const [force, setForce] = useState(false);
  const [importing, setImporting] = useState(false);
  const [report, setReport] = useState<ImportReport | null>(null);
  const digestRequestRef = useRef(0);
  const mountedRef = useRef(true);

  const exportPanelId = useId();
  const importPanelId = useId();
  const [exportOpen, setExportOpen] = useState(false);
  const [importOpen, setImportOpen] = useState(false);

  const refreshDigest = useCallback(() => {
    const requestId = ++digestRequestRef.current;
    setDigestError(null);
    return syncApi
      .digest()
      .then((result) => {
        if (!mountedRef.current || digestRequestRef.current !== requestId) return;
        setDigest(result);
      })
      .catch((e: unknown) => {
        if (!mountedRef.current || digestRequestRef.current !== requestId) return;
        setDigestError(describeError(e));
      });
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    void refreshDigest();
    return () => {
      mountedRef.current = false;
    };
  }, [refreshDigest]);

  const exportable = useMemo(
    () => (digest?.assets ?? []).filter((a) => a.deletedAt === null),
    [digest],
  );

  const toggle = (id: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const doExport = async () => {
    const ids = [...selected];
    if (ids.length === 0) {
      pushToast("error", t("Choose the assets to export first"));
      return;
    }
    if (password !== password2) {
      setExportError(t("The two export passphrases do not match"));
      return;
    }
    setExporting(true);
    setExportError(null);
    setExportSummary(null);
    try {
      const bundle = await syncApi.exportAssets(ids, withCreds);
      const text = JSON.stringify(bundle, null, 2);
      const stamp = new Date().toISOString().slice(0, 10);
      const encrypted = canEncryptBundle && password !== "";
      if (canEncryptBundle) {
        const name = `nexterm-assets-${stamp}.nxbm`;
        const path = await pickSavePath(name);
        if (!path) return;
        await syncApi.writeBundleFile(path, text, password);
        await announceMobileSave(path, name);
        setPassword("");
        setPassword2("");
      } else {
        const saved = await saveBundleBytes(`nexterm-assets-${stamp}.nxbm`, buildPlaintextNxbm(text));
        if (!saved) return;
      }
      setExportSummary({
        assets: bundle.assets.length,
        groups: bundle.groups.length,
        creds: bundle.creds.length,
        encrypted,
        warnings: bundle.warnings ?? [],
      });
      pushToast(
        "success",
        encrypted
          ? t("Exported {length} assets with encryption (.nxbm container)", { length: bundle.assets.length })
          : t("Exported {length} assets (.nxbm container)", { length: bundle.assets.length }),
      );
    } catch (e) {
      setExportError(describeError(e));
    } finally {
      setExporting(false);
    }
  };

  const doPick = async () => {
    setImportError(null);
    setPreview(null);
    setReport(null);
    try {
      let fileName: string;
      let payload: string;
      if (canEncryptBundle) {
        const path = await openWailsFile([{ name: t("NexTerm asset bundle"), extensions: ["nxbm"] }]);
        if (!path) return;
        fileName = baseName(path);
        try {
          payload = await syncApi.readBundleFile(path);
        } catch (e) {
          if (!isEncryptedBundleError(e)) throw e;
          const decrypted = await pickEncryptedBundlePayload(path);
          if (!decrypted) return;
          payload = decrypted;
        } finally {
          await discardStaged(path).catch(() => undefined);
        }
      } else {
        const picked = await pickBundleBuffer();
        if (!picked) return;
        fileName = picked.name;
        const parsed = parseNxbmContainer(picked.buffer);
        if (parsed.kind === "encrypted") {
          setImportError(t("{name}: this asset bundle is encrypted; import it in NexTerm desktop", { name: picked.name }));
          return;
        }
        if (parsed.kind === "invalid") {
          setImportError(labeled(picked.name, parsed.error));
          return;
        }
        payload = parsed.payload;
      }
      const { bundle, error } = parseBundle(payload);
      if (!bundle) {
        setImportError(labeled(fileName, error ?? ""));
        return;
      }
      const existing = new Set((digest?.assets ?? []).map((a) => a.id));
      const credIds = new Set(bundle.creds.map((c) => c.id));
      setPreview({
        bundle,
        fileName,
        existingAssetIds: existing,
        danglingCredAssets: bundle.assets.filter((a) => a.credId && !credIds.has(a.credId)).length,
        tombstones: bundle.assets.filter((a) => a.deletedAt !== null).length,
      });
    } catch (e) {
      setImportError(describeError(e));
    }
  };

  const doImport = async () => {
    if (!preview) return;
    setImporting(true);
    setImportError(null);
    setReport(null);
    try {
      const data = await syncApi.importBundle(preview.bundle, force);
      setReport(data);
      setPreview(null);
      setSelected(new Set());
      void qc.invalidateQueries();
      await refreshDigest();
      const touched =
        data.assetsCreated +
        data.assetsUpdated +
        data.groupsCreated +
        data.groupsUpdated +
        data.credsCreated +
        data.credsUpdated;
      pushToast(
        touched > 0 ? "success" : "error",
        touched > 0
          ? t("Import complete: {value} created · {value2} updated", { value: data.assetsCreated + data.groupsCreated + data.credsCreated, value2: data.assetsUpdated + data.groupsUpdated + data.credsUpdated })
          : t("No entries were written. See the reasons below."),
      );
    } catch (e) {
      setImportError(describeError(e));
    } finally {
      setImporting(false);
    }
  };

  return (
    <section className="nx-card">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconArchive size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Asset bundle")}</span>
      </div>
      <p className="nx-hint mb-3.5">
        {t("Export assets to an .nxbm file or import from one. Independent of \"Account and sync\" above.")}
      </p>

      {digestError && (
        <div className="nx-alert nx-alert-danger mb-3 flex items-start gap-2">
          <IconXCircle size={13} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words">{t("Could not read the local asset summary: {digestError}", { digestError })}</span>
          <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => void refreshDigest()}>
            <IconRefresh size={12} />
            {t("Retry")}
          </button>
        </div>
      )}

      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
          aria-expanded={exportOpen}
          aria-controls={exportPanelId}
          onClick={() => setExportOpen((v) => !v)}
        >
          {exportOpen ? (
            <IconChevronDown size={12} className="shrink-0" />
          ) : (
            <IconChevronRight size={12} className="shrink-0" />
          )}
          {t("Export asset bundle")}
        </button>
        <button
          type="button"
          className="flex items-center gap-1.5 text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
          aria-expanded={importOpen}
          aria-controls={importPanelId}
          onClick={() => setImportOpen((v) => !v)}
        >
          {importOpen ? (
            <IconChevronDown size={12} className="shrink-0" />
          ) : (
            <IconChevronRight size={12} className="shrink-0" />
          )}
          {t("Import asset bundle")}
        </button>
      </div>

      {exportOpen && (
      <div id={exportPanelId} className="mt-2 flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="w-[76px] shrink-0 text-[12px] text-neutral-400">{t("Export")}</span>
          <div className="nx-spacer" />
          <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => setSelected(new Set(exportable.map((a) => a.id)))}>
            {t("Select all")}
          </button>
          <button className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => setSelected(new Set())}>
            {t("Clear all")}
          </button>
        </div>

        {exportable.length === 0 ? (
          <div className="nx-hint py-2 text-[12px]">{t("This device has no assets to export.")}</div>
        ) : (
          <div className="max-h-[220px] overflow-y-auto rounded border border-neutral-800/60">
            {exportable.map((a) => (
              <label
                key={a.id}
                className="flex cursor-pointer items-center gap-2 border-b border-neutral-800/40 px-2.5 py-1.5 last:border-b-0 hover:bg-neutral-800/30"
              >
                <input
                  type="checkbox"
                  className="h-3.5 w-3.5 shrink-0"
                  checked={selected.has(a.id)}
                  onChange={() => toggle(a.id)}
                />
                <span className="min-w-0 flex-1 truncate text-[12.5px] text-neutral-200" title={a.name}>
                  {a.name}
                </span>
                <span className="min-w-0 shrink truncate font-mono text-[11px] text-neutral-500" title={a.host ?? a.kind}>
                  {a.host ?? a.kind}
                </span>
                {a.hasCred ? (
                  <span className="nx-hint shrink-0" title={t("Linked credential (password or private key)")}>
                    {t("Includes credentials")}
                  </span>
                ) : null}
              </label>
            ))}
          </div>
        )}

        <label className="flex items-start gap-2">
          <input
            type="checkbox"
            className="mt-0.5 h-4 w-4 shrink-0"
            checked={withCreds}
            onChange={(e) => setWithCreds(e.target.checked)}
          />
          <span className="text-[12px] text-neutral-300">
            {t("Export credentials (passwords, inline private keys and API keys are written into the asset bundle)")}
            <span className="nx-hint block">
              {t("Path references save only the path, and the target environment must be able to access the same path. When unchecked, assets keep only the credential reference, and credentials must be linked again after import.")}
            </span>
          </span>
        </label>

        {withCreds && (
          <div className="nx-alert nx-alert-danger flex items-start gap-2">
            <IconShield size={14} className="mt-0.5 shrink-0" />
            <div>
              <b>{t("The asset bundle will contain sensitive credential information")}</b>{t(": unencrypted, anyone with the file can read passwords, inline private keys and API keys; encrypted, a leaked passphrase carries the same risk. Move it only between trusted devices and delete it afterwards.")}
            </div>
          </div>
        )}

        {canEncryptBundle && (
          <div className="flex flex-col gap-2">
            <p className="nx-hint text-[12px]">
              {rich(t("Export as a {extension} container. The passphrase is optional; if left empty, the file is not encrypted and anyone with it can read it. A lost passphrase cannot be recovered."), { extension: <code>.nxbm</code> })}
            </p>
            <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
              <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="bundle-password">
                {t("Export passphrase")}
              </label>
              <div className="min-w-0 flex-1">
                <SecretInput id="bundle-password" kind="password" autoComplete="off" value={password} onChange={setPassword} />
              </div>
            </div>
            <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:gap-2">
              <label className="sm:w-[76px] sm:shrink-0 text-[12px] text-neutral-400" htmlFor="bundle-password2">
                {t("Confirm passphrase")}
              </label>
              <div className="min-w-0 flex-1">
                <SecretInput id="bundle-password2" kind="password" autoComplete="off" value={password2} onChange={setPassword2} />
              </div>
            </div>
            {password !== password2 && (
              <span className="text-[12px] text-amber-300">{t("The two export passphrases do not match")}</span>
            )}
          </div>
        )}

        {!canEncryptBundle && (
          <p className="nx-hint text-[12px]">
            {t("The browser can only export an unencrypted .nxbm that anyone with the file can read. Passphrase encryption is available in the desktop app only.")}
          </p>
        )}

        {canEncryptBundle && password === "" && (
          <div className="nx-alert nx-alert-danger flex items-start gap-2">
            <IconShield size={14} className="mt-0.5 shrink-0" />
            <div>
              <b>{t("No passphrase set")}</b>{t(": anyone can read the exported .nxbm file, including hosts and accounts, and credential contents if credentials are exported too. Move it only between trusted devices and delete it afterwards.")}
            </div>
          </div>
        )}

        <div>
          <button
            className="nx-btn nx-btn-primary nx-btn-sm"
            disabled={exporting || selected.size === 0 || password !== password2}
            onClick={() => void doExport()}
          >
            {exporting ? <IconRefresh size={12} className="animate-spin" /> : <IconDownload size={12} />}
            {exporting ? t("Exporting…") : t("Export asset bundle (.nxbm)")}
          </button>
        </div>

        {exportError && (
          <div className="nx-alert nx-alert-danger flex items-start gap-2">
            <IconXCircle size={13} className="mt-0.5 shrink-0" />
            <span className="min-w-0 flex-1 break-words">{exportError}</span>
          </div>
        )}

        {exportSummary && (
          <div className="nx-alert flex items-start gap-2">
            <IconCheckCircle size={13} className="mt-0.5 shrink-0" />
            <div className="min-w-0 flex-1">
              <div>
                {exportSummary.encrypted
                  ? t("Exported with encryption (.nxbm container): assets {assets} · groups {groups} · credentials {creds}", { assets: exportSummary.assets, groups: exportSummary.groups, creds: exportSummary.creds })
                  : t("Exported (.nxbm container): assets {assets} · groups {groups} · credentials {creds}", { assets: exportSummary.assets, groups: exportSummary.groups, creds: exportSummary.creds })}
              </div>
              {exportSummary.warnings.length > 0 && (
                <ul className="mt-1 list-disc pl-4 text-[11.5px]">
                  {exportSummary.warnings.map((w, i) => (
                    <li key={i}>{translateMessage(w)}</li>
                  ))}
                </ul>
              )}
            </div>
          </div>
        )}
      </div>
      )}

      {importOpen && (
      <div id={importPanelId} className="mt-2 flex flex-col gap-2">
        <div className="mb-2 flex flex-wrap items-center gap-2">
          <span className="w-[76px] shrink-0 text-[12px] text-neutral-400">{t("Import")}</span>
          <div className="nx-spacer" />
          <button className="nx-btn nx-btn-outline nx-btn-sm" disabled={importing} onClick={() => void doPick()}>
            <IconUpload size={12} />
            {t("Choose asset bundle file…")}
          </button>
        </div>
        <p className="nx-hint mb-2 text-[12px]">
          {canEncryptBundle
            ? t("Only .nxbm asset bundles are supported; enter the passphrase to import an encrypted asset bundle.")
            : t("Only unencrypted .nxbm asset bundles are supported; use NexTerm desktop to import encrypted asset bundles.")}
        </p>

        {importError && (
          <div className="nx-alert nx-alert-danger flex items-start gap-2">
            <IconXCircle size={13} className="mt-0.5 shrink-0" />
            <span className="min-w-0 flex-1 break-words">{importError}</span>
          </div>
        )}

        {preview && (
          <div className="mt-2 flex flex-col gap-2">
            <div className="rounded border border-neutral-800/60 px-2.5 py-2 text-[12px] text-neutral-300">
              <div className="mb-1 font-semibold text-neutral-200">{preview.fileName}</div>
              <BundleProvenance origin={preview.bundle.origin} exportedAt={preview.bundle.exportedAt} />
              <div className="mt-1">
                {t("Assets {length} ({value} already on this machine) · groups {length2} · credentials {length3}", { length: preview.bundle.assets.length, value: preview.existingAssetIds.size > 0 ? preview.bundle.assets.filter((a) => preview.existingAssetIds.has(a.id)).length : 0, length2: preview.bundle.groups.length, length3: preview.bundle.creds.length })}
              </div>
            </div>

            {preview.bundle.creds.length > 0 && (
              <div className="nx-alert nx-alert-danger flex items-start gap-2">
                <IconLock size={14} className="mt-0.5 shrink-0" />
                <div>
                  <b>{t("Includes {length} credentials", { length: preview.bundle.creds.length })}</b>{t(" ({join}). They are written to the local credential vault, which must be unlocked; local credentials with the same ID are overwritten.", { join: joinNames(preview.bundle.creds.map((c) => c.name)) })}
                </div>
              </div>
            )}

            {preview.danglingCredAssets > 0 && (
              <div className="nx-alert nx-alert-info flex items-start gap-2">
                <IconInfo size={14} className="mt-0.5 shrink-0" />
                <div>
                  {t("{danglingCredAssets} assets reference credentials that are not in the bundle. If this machine has none with the same IDs, the references are cleared and must be relinked.", { danglingCredAssets: preview.danglingCredAssets })}
                </div>
              </div>
            )}

            {preview.tombstones > 0 && (
              <div className="nx-alert nx-alert-info flex items-start gap-2">
                <IconInfo size={14} className="mt-0.5 shrink-0" />
                <div>
                  {t("Includes {tombstones} deleted records; the matching assets will be marked as deleted after import, through sync on all devices of your account too.", { tombstones: preview.tombstones })}
                </div>
              </div>
            )}

            <label className="flex items-start gap-2">
              <input
                type="checkbox"
                className="mt-0.5 h-4 w-4 shrink-0"
                checked={force}
                onChange={(e) => setForce(e.target.checked)}
              />
              <span className="text-[12px] text-neutral-300">
                {t("Overwrite newer local entries")}
                <span className="nx-hint block">
                  {t("When unchecked, newer entries are kept. When checked, the versions and deletions in the bundle replace newer ones, through sync on all devices of your account too.")}
                </span>
              </span>
            </label>

            <div>
              <button
                className="nx-btn nx-btn-primary nx-btn-sm"
                disabled={importing}
                onClick={() => void doImport()}
              >
                {importing ? <IconRefresh size={12} className="animate-spin" /> : <IconUpload size={12} />}
                {importing ? t("Importing…") : t("Confirm import of {length} assets", { length: preview.bundle.assets.length })}
              </button>
            </div>
          </div>
        )}

        {report && <ImportReportView title={t("Import results")} data={report} />}
      </div>
      )}
    </section>
  );
}
