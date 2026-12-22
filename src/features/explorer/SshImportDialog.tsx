import { useEffect, useId, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  assetApi,
  sshImportApi,
  type SshImportClientSource,
  type SshImportItemAction,
  type SshImportSource,
} from "../../ipc/commands";
import type {
  SshImportApplyDto,
  SshImportHostDto,
  SshImportKeyDto,
  SshImportKeyResultDto,
  SshImportPreviewDto,
} from "../../ipc/types";
import { describeError, errorSearchText } from "../../ui/errorText";
import { notifyAssetDataChanged } from "../../ipc/assetEvents";
import { WEB } from "../../ipc/env";
import { isMac, isWindows } from "../../app/platform";
import { openWailsFile, openWailsFolder } from "../../ipc/wails";
import { useShell } from "../../app/shell";
import { discardStaged, isNativeMobileShell } from "../../ui/dialogs";
import { isAndroidShell } from "../../ui/mobileDownload";
import { useUi } from "../../app/store";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { IconAlert, IconKey, IconSearch, IconServer, IconXCircle } from "../../ui/icons";
import { useVaultInitGate } from "../credentials/useVaultInitGate";
import { normalizeAssetTags } from "./assetSearch";
import { Select } from "../../ui/Select";
import { useServerAccountRestrictions } from "../auth/useServerAccountRestrictions";
import { ServerRestrictionNote } from "../auth/ServerRestrictionNote";
import { t, translateMessage } from "../../i18n";
import {
  HOST_BUCKETS,
  allowedActions,
  applyBulkAction,
  bucketCounts,
  defaultActions,
  filterHosts,
  groupDiagnostics,
  hostEndpoint,
  keyName,
  keyPassphrasesFor,
  notImportedItems,
  selectionSummary,
  type HostFilter,
  type ImportActions,
  type NotImportedItem,
  type NotImportedReason,
} from "./sshImportModel";
import { joinStats } from "../../ui/listText";

type Phase = "form" | "loading" | "preview" | "applying" | "done";

const ACTION_LABELS: Record<string, string> = {
  add: t("Add"),
  "skip-duplicate": t("Duplicate · skipped"),
  "conflict-alias": t("Alias conflict"),
  "conflict-endpoint": t("Address conflict"),
  "blocked-jump": t("Jump host configuration cannot be imported"),
};

const DIAGNOSTIC_LABELS: Record<string, string> = {
  "host-pattern-skipped": t("Wildcard Host not imported as a host"),
  "match-skipped": t("Match blocks skipped"),
  "include-not-read": t("Include not read"),
  "duplicate-alias": t("Repeated Host merged"),
  "invalid-port": t("Invalid port"),
  "hostname-token-unsupported": t("HostName token not expanded"),
  "include-cycle": t("Include cycle"),
  "include-depth-exceeded": t("Include nested too deeply"),
  "include-ignored": t("Include ignored"),
  "include-out-of-bounds": t("Include outside the allowed directory"),
  "file-too-large": t("File too large"),
  "unsupported-key-type": t("Unsupported key type"),
  "key-unreadable": t("File cannot be read"),
  "symlink-unresolved": t("The symbolic link cannot be resolved"),
  "symlink-escape": t("The symbolic link points outside the scanned directory"),
  "limit-truncated": t("Exceeds the count limit"),
  "home-missing": t("The SSH directory does not exist"),
  "config-unparsed": t("Failed to parse the configuration file"),
  "termius-key-unparsed": t("The Termius key cannot be parsed"),
  "unsupported-file": t("Unsupported file type"),
  "encrypted-key-unreadable": t("The encrypted private key cannot be read"),
  "session-protocol-skipped": t("Non-SSH session skipped"),
  "session-host-missing": t("Session has no host address"),
  "template-skipped": t("Default template skipped"),
  "password-not-imported": t("Passwords not imported"),
  "file-unreadable": t("File cannot be read"),
  "encoding-assumed": t("File encoding is a guess"),
  "limit-depth": t("Directory nesting is too deep"),
};

const FILTER_LABELS: Record<HostFilter, string> = {
  all: t("All"),
  add: t("Add"),
  conflict: t("Conflict"),
  duplicate: t("Repeat"),
  blocked: t("Cannot import"),
};

const NOT_IMPORTED_LABELS: Record<NotImportedReason, string> = {
  unselected: t("Not selected"),
  duplicate: t("Already exists; no import needed"),
  "conflict-alias": t("Alias conflict; skipping was chosen"),
  "conflict-endpoint": t("The address already exists; skipping was chosen"),
  "blocked-jump": t("Jump host configuration cannot be imported"),
};

// The backend refuses pasted config text above this size.
const MAX_CONFIG_TEXT_BYTES = 1 << 20;

// Rows rendered before "show more": a list of a few thousand hosts stays responsive.
const HOST_PAGE = 200;

type ClientSourceInfo = {
  label: string;
  pick: "file" | "folder";
  extensions?: string[];
  pathLabel: string;
  hint: string;
};

const CLIENT_SOURCES: Record<SshImportClientSource, ClientSourceInfo> = {
  putty: {
    label: "PuTTY",
    pick: "file",
    extensions: ["reg"],
    pathLabel: t("PuTTY session export (.reg)"),
    hint: t("On Windows, export HKEY_CURRENT_USER\\Software\\SimonTatham\\PuTTY\\Sessions with regedit, then choose that .reg file."),
  },
  mobaxterm: {
    label: "MobaXterm",
    pick: "file",
    extensions: ["ini"],
    pathLabel: t("MobaXterm.ini file"),
    hint: t("Found in the MobaXterm program folder (portable edition) or %APPDATA%\\MobaXterm; bookmark folders become groups."),
  },
  xshell: {
    label: "Xshell",
    pick: "folder",
    pathLabel: t("Xshell sessions folder"),
    hint: t("Usually “Documents\\NetSarang Computer\\<version>\\Xshell\\Sessions”; subfolders become groups."),
  },
  securecrt: {
    label: "SecureCRT",
    pick: "folder",
    pathLabel: t("SecureCRT Sessions folder"),
    hint: t("Usually %APPDATA%\\VanDyke\\Config\\Sessions; subfolders become groups."),
  },
};

const CLIENT_SOURCE_IDS = Object.keys(CLIENT_SOURCES) as SshImportClientSource[];

function isClientSource(source: SshImportSource): source is SshImportClientSource {
  return source in CLIENT_SOURCES;
}

// A Go nil slice marshals as JSON null, so list fields can decode as null
// (observed on the ~/.ssh import path, where entries without warnings took the
// whole UI down via warnings.length). Normalize at the boundary so rendering
// never sees a non-array.
function normalizeSshImportPreview(preview: SshImportPreviewDto): SshImportPreviewDto {
  return {
    ...preview,
    hosts: (preview.hosts ?? []).map((host) => ({
      ...host,
      identityFiles: host.identityFiles ?? [],
      warnings: host.warnings ?? [],
    })),
    keys: (preview.keys ?? []).map((key) => ({
      ...key,
      aliases: key.aliases ?? [],
      warnings: key.warnings ?? [],
    })),
    diagnostics: preview.diagnostics ?? [],
  };
}

export function SshImportDialog({ onClose }: { onClose: () => void }) {
  const pushToast = useUi((s) => s.pushToast);
  const qc = useQueryClient();
  const groups = useQuery({
    queryKey: ["groups"],
    queryFn: () => assetApi.groupList(),
    refetchOnWindowFocus: false,
  });
  const [source, setSource] = useState<SshImportSource>("ssh-config");
  const [path, setPath] = useState("");
  const [clientPath, setClientPath] = useState("");
  const [groupId, setGroupId] = useState("");
  const [tags, setTags] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const [phase, setPhase] = useState<Phase>("form");
  const [preview, setPreview] = useState<SshImportPreviewDto | null>(null);
  const [hostActions, setHostActions] = useState<Record<string, SshImportItemAction>>({});
  const [keyActions, setKeyActions] = useState<Record<string, SshImportItemAction>>({});
  const [applyResult, setApplyResult] = useState<SshImportApplyDto | null>(null);
  const [notImported, setNotImported] = useState<NotImportedItem[]>([]);
  // A path only means something where the backend runs on the user's own computer; in a browser and on a phone
  // the config is pasted or uploaded instead.
  const [chosenConfigMode, setConfigMode] = useState<"path" | "text" | null>(null);
  const [configText, setConfigText] = useState("");
  const [copyKeys, setCopyKeys] = useState(false);
  const [copyRequested, setCopyRequested] = useState(false);
  const [passphrases, setPassphrases] = useState<Record<string, string>>({});
  const [error, setError] = useState<string | null>(null);
  const { ensureVaultInit, vaultInitGate, vaultStatus } = useVaultInitGate();
  // Copying needs the vault's key. The backend refuses any import while the vault is locked, so the option stays
  // off until it is unlocked.
  const vaultLocked = vaultStatus?.initialized === true && vaultStatus.unlocked === false;

  const modalRef = useRef<HTMLDivElement>(null);
  const pathInputRef = useRef<HTMLInputElement>(null);
  const textInputRef = useRef<HTMLTextAreaElement>(null);
  const uploadRef = useRef<HTMLInputElement>(null);
  const titleId = useId();
  const textId = useId();
  const pathId = useId();
  const confirmId = useId();
  const layer = useOverlayFocus(true, modalRef, {
    initialFocus: () => pathInputRef.current ?? textInputRef.current,
  });

  // The path sources read server files, which a multi-user server refuses for account users; pasted config text
  // reads nothing there and stays available.
  const { restricted: serverLimited, text: serverText } = useServerAccountRestrictions();

  const termius = source === "termius";
  const mobile = useShell() === "mobile";
  const configMode = chosenConfigMode ?? (WEB || mobile ? "text" : "path");
  const textMode = source === "ssh-config" && (configMode === "text" || serverLimited);
  const configTextTooLarge = new Blob([configText]).size > MAX_CONFIG_TEXT_BYTES;
  // The mobile layout also appears in a narrow desktop window; what can be read depends on the app, not on its size.
  const phoneApp = isNativeMobileShell();
  const termiusSupported = !WEB && !phoneApp && isMac();
  const termiusUnsupported = !WEB && !phoneApp && !isMac();
  // The browser reads no session files. The Android picker hands over single files, not the folder of Xshell or SecureCRT.
  const clientAvailable = (id: SshImportClientSource) => !WEB && !(isAndroidShell() && CLIENT_SOURCES[id].pick === "folder");
  const clientReason = WEB
    ? t("Importing from PuTTY, MobaXterm, Xshell and SecureCRT needs the NexTerm app: the browser cannot read their session files.")
    : isAndroidShell()
      ? t("Xshell and SecureCRT keep their sessions in a folder, which cannot be chosen on Android. PuTTY and MobaXterm files work.")
      : null;
  const client = isClientSource(source) ? CLIENT_SOURCES[source] : null;
  // PuTTY without a file reads the Windows registry.
  const puttyRegistry = source === "putty" && isWindows();
  // ssh-home always scans the default ~/.ssh, without the hidden paths filled in on other source pages
  const effectivePath =
    source === "ssh-home" || textMode
      ? undefined
      : client
        ? clientPath.trim() || undefined
        : path.trim() || undefined;
  // Without a path the backend looks in the client's default session location, where this platform has one.
  const clientDefaultLocation =
    client !== null && source !== "putty" && !phoneApp && (source === "securecrt" || isWindows());
  const clientPathMissing =
    client !== null && !effectivePath && !puttyRegistry && !clientDefaultLocation;
  const canPickConfig = !WEB;
  // The phone pickers hand over a copy of the chosen file. The preview and the import both read it, so it is deleted
  // when another file replaces it or the dialog closes.
  const pickedCopies = useRef(new Set<string>());
  const discardPicked = (path?: string) => {
    for (const copy of path === undefined ? [...pickedCopies.current] : [path]) {
      if (pickedCopies.current.delete(copy)) void discardStaged(copy).catch(() => undefined);
    }
  };
  const discardPickedRef = useRef(discardPicked);
  useEffect(() => {
    const discard = discardPickedRef.current;
    return () => discard();
  }, []);
  const choosePicked = (next: string, previous: string, set: (path: string) => void) => {
    if (previous !== next) discardPicked(previous);
    if (phoneApp) pickedCopies.current.add(next);
    set(next);
  };

  const chooseSource = (next: SshImportSource) => {
    if (isClientSource(next) && next !== source) {
      discardPicked(clientPath);
      setClientPath("");
    }
    setSource(next);
  };

  const pickClientPath = async () => {
    if (!client) return;
    try {
      const picked =
        client.pick === "folder"
          ? await openWailsFolder()
          : await openWailsFile(phoneApp ? undefined : [{ name: client.pathLabel, extensions: client.extensions ?? ["*"] }]);
      if (picked && client.pick === "file") choosePicked(picked, clientPath, setClientPath);
      else if (picked) setClientPath(picked);
    } catch (e) {
      setError(describeError(e));
    }
  };

  const pickConfigPath = async () => {
    try {
      const picked = await openWailsFile();
      if (picked) choosePicked(picked, path, setPath);
    } catch (e) {
      setError(describeError(e));
    }
  };

  const uploadConfig = async (file: File | undefined) => {
    if (!file) return;
    if (file.size > MAX_CONFIG_TEXT_BYTES) {
      setError(t("The file exceeds the 1 MB limit. Import it in batches."));
      return;
    }
    try {
      setConfigText(await file.text());
      setError(null);
    } catch (e) {
      setError(describeError(e));
    }
  };

  // What a preview and its apply read: a path, or the pasted text.
  const sourceArgs = {
    source,
    path: effectivePath,
    ...(textMode ? { text: configText } : {}),
    ...(termius ? { confirmed } : {}),
  };
  const previewBlocked = client
    ? !clientAvailable(source as SshImportClientSource) || clientPathMissing
    : textMode
      ? configText.trim() === "" || configTextTooLarge
      : serverLimited || (termius && !confirmed);

  const runPreview = async () => {
    if (previewBlocked) return;
    if (termius && !termiusSupported) {
      setError(t("Termius import is not supported on this platform: reading the system keychain is currently supported on macOS only."));
      return;
    }
    setPhase("loading");
    setError(null);
    try {
      const result = normalizeSshImportPreview(
        await sshImportApi.preview(sourceArgs),
      );
      setPassphrases({});
      setHostActions(defaultActions(result.hosts));
      setKeyActions(defaultActions(result.keys));
      setPreview(result);
      setPhase("preview");
    } catch (e) {
      setError(describeError(e));
      setPhase("form");
    }
  };

  const canApply =
    preview !== null &&
    [...Object.values(hostActions), ...Object.values(keyActions)].some(
      (action) => action !== "skip",
    );

  const selection = useMemo(
    () => (preview === null ? null : selectionSummary(preview, hostActions, keyActions)),
    [preview, hostActions, keyActions],
  );

  const applySelection = async (
    hosts: { id: string; action: SshImportItemAction }[],
    keys: { id: string; action: SshImportItemAction }[],
  ) => {
    if (!preview) return;
    if (!(await ensureVaultInit())) return;
    setPhase("applying");
    setError(null);
    try {
      const copying = copyKeys && !vaultLocked;
      const applied = await sshImportApi.apply({
        ...sourceArgs,
        ...(copying ? { copyKeys: true, keyPassphrases: keyPassphrasesFor(preview, keyActions, passphrases) } : {}),
        ...(groupId ? { groupId } : {}),
        ...(tags.trim() ? { tags: normalizeAssetTags(tags) } : {}),
        hosts,
        keys,
      });
      const result = { ...applied, warnings: applied.warnings ?? [] };
      setNotImported(notImportedItems(preview, hostActions, keyActions));
      setCopyRequested(copying);
      setPassphrases({});
      setApplyResult(result);
      setPhase("done");
      void qc.invalidateQueries({ queryKey: ["assets"] });
      void qc.invalidateQueries({ queryKey: ["asset-search"] });
      void qc.invalidateQueries({ queryKey: ["credentials"] });
      if (result.groupsCreated) void qc.invalidateQueries({ queryKey: ["groups"] });
      notifyAssetDataChanged();
      pushToast(
        "success",
        t("Import complete · {hosts} / {keys}", { hosts: t("{count} hosts added", { count: result.assetsCreated }), keys: t("{count} keys added", { count: result.credentialsCreated }) }),
      );
    } catch (e) {
      const message = describeError(e);
      setError(t("Import failed: {message}", { message }));
      if (errorSearchText(e).includes("preview again")) {
        setPassphrases({});
        setPreview(null);
        setHostActions({});
        setKeyActions({});
        setApplyResult(null);
        setPhase("form");
      } else {
        setPhase("preview");
      }
    }
  };

  const runApplySelection = () => {
    if (!preview) return;
    void applySelection(
      preview.hosts.map((host) => ({
        id: host.id,
        action: hostActions[host.id] ?? "skip",
      })),
      preview.keys.map((key) => ({
        id: key.id,
        action: keyActions[key.id] ?? "skip",
      })),
    );
  };

  const importAnother = () => {
    setPreview(null);
    setHostActions({});
    setKeyActions({});
    setApplyResult(null);
    setNotImported([]);
    setPassphrases({});
    setError(null);
    setPhase("form");
  };

  const backToForm = () => {
    setPassphrases({});
    setError(null);
    setPhase("form");
  };

  return (
    <>
      <div className="nx-overlay" onClick={phase === "applying" ? undefined : onClose}>
        <div
          ref={modalRef}
          className="nx-modal flex nx-modal-md flex-col"
          role="dialog"
          aria-modal="true"
          aria-labelledby={titleId}
          tabIndex={-1}
          onClick={(e) => e.stopPropagation()}
          onKeyDown={(e) => {
            e.stopPropagation();
            if (!layer.isTopmost()) return;
            if (e.key === "Escape" && !e.repeat && !isImeKeyEvent(e) && phase !== "applying") {
              e.preventDefault();
              onClose();
              return;
            }
            trapOverlayTab(e, modalRef.current);
          }}
        >
          <div className="nx-modal-header shrink-0">
            <span id={titleId} className="text-[13px] font-semibold text-neutral-100">
              {t("Import SSH hosts and keys")}
            </span>
          </div>
          <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
            {error !== null && (
              <div className="mb-3 flex items-start gap-2 rounded-md border border-red-500/25 bg-red-500/10 px-3 py-2 text-[12px] text-red-300" role="alert">
                <IconXCircle size={14} className="mt-0.5 shrink-0" />
                <span className="min-w-0 flex-1">{error}</span>
                <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={backToForm}>
                  {t("Back")}
                </button>
              </div>
            )}

            {phase === "form" && (
              <>
                <div className="nx-form-row">
                  <span className="nx-label">{t("Source")}</span>
                  <div className="nx-segment mb-2 max-w-full flex-wrap">
                    <button
                      type="button"
                      className={`nx-segment-item ${source === "ssh-config" ? "is-active" : ""}`}
                      onClick={() => chooseSource("ssh-config")}
                    >
                      {t("OpenSSH config")}
                    </button>
                    <button
                      type="button"
                      className={`nx-segment-item ${source === "ssh-home" ? "is-active" : ""}`}
                      disabled={serverLimited}
                      title={serverLimited ? serverText.importSshServerPath : undefined}
                      onClick={() => chooseSource("ssh-home")}
                    >
                      {t("~/.ssh directory")}
                    </button>
                    {!WEB && !phoneApp && (
                      <button
                        type="button"
                        className={`nx-segment-item ${source === "termius" ? "is-active" : ""}`}
                        disabled={!termiusSupported}
                        title={termiusSupported ? t("Import from local Termius") : t("Termius import is currently supported on macOS only")}
                        onClick={() => {
                          if (termiusSupported) chooseSource("termius");
                        }}
                      >
                        Termius
                      </button>
                    )}
                  </div>
                  {serverLimited && <ServerRestrictionNote text={serverText.importSshServerPath} />}
                  {serverLimited && (
                    <div className="nx-hint mt-1.5">{t("You can still paste or upload the content of an OpenSSH config to import hosts.")}</div>
                  )}
                  {termiusUnsupported && (
                    <div className="nx-hint mt-1.5" role="note">
                      {t("Termius import is not supported on this platform: reading the system keychain is currently supported on macOS only.")}
                    </div>
                  )}
                </div>

                <div className="nx-form-row">
                  <span className="nx-label">{t("Import from other clients")}</span>
                  <div className="nx-segment mb-2 max-w-full flex-wrap" role="group" aria-label={t("Import from other clients")}>
                    {CLIENT_SOURCE_IDS.map((id) => (
                      <button
                        key={id}
                        type="button"
                        className={`nx-segment-item ${source === id ? "is-active" : ""}`}
                        disabled={!clientAvailable(id)}
                        title={clientAvailable(id) ? t("Import from {client}", { client: CLIENT_SOURCES[id].label }) : clientReason ?? undefined}
                        onClick={() => chooseSource(id)}
                      >
                        {CLIENT_SOURCES[id].label}
                      </button>
                    ))}
                  </div>
                  {clientReason && <div className="nx-hint mt-1.5">{clientReason}</div>}
                </div>

                <div className="nx-form-row">
                  <label className="nx-label" htmlFor="ssh-import-group">{t("Import to group")}</label>
                  <Select
                    id="ssh-import-group"
                    ariaLabel={t("Import to group")}
                    value={groupId}
                    options={[
                      { value: "", label: t("Unspecified (new assets are not grouped; overwriting keeps the original group)") },
                      ...(groups.data ?? []).map((group) => ({ value: group.id, label: group.name })),
                    ]}
                    onChange={setGroupId}
                  />
                </div>
                <div className="nx-form-row">
                  <label className="nx-label" htmlFor="ssh-import-tags">{t("Common tags")}</label>
                  <input
                    key="ssh-import-tags"
                    id="ssh-import-tags"
                    className="nx-input"
                    value={tags}
                    onChange={(e) => setTags(e.target.value)}
                    placeholder={t("Optional, comma-separated")}
                  />
                  <div className="nx-hint mt-1.5">
                    {client
                      ? t("Adds common tags to the hosts of this import only; folders in the source are created as groups of the same name under the selected group.")
                      : t("Adds a common tag only to the hosts imported this time; source group information is not read.")}
                  </div>
                </div>

                {source === "ssh-config" && !serverLimited && (
                  <div className="nx-form-row">
                    <div className="nx-segment max-w-full flex-wrap" role="group" aria-label={t("Config source")}>
                      <button
                        type="button"
                        className={`nx-segment-item ${!textMode ? "is-active" : ""}`}
                        aria-pressed={!textMode}
                        onClick={() => setConfigMode("path")}
                      >
                        {WEB ? t("File on the server") : t("File path")}
                      </button>
                      <button
                        type="button"
                        className={`nx-segment-item ${textMode ? "is-active" : ""}`}
                        aria-pressed={textMode}
                        onClick={() => setConfigMode("text")}
                      >
                        {t("Paste or upload content")}
                      </button>
                    </div>
                  </div>
                )}

                {source === "ssh-config" && textMode && (
                  <div className="nx-form-row">
                    <div className="mb-1 flex flex-wrap items-center gap-2">
                      <label className="nx-label mb-0 min-w-0 flex-1" htmlFor={textId}>
                        {t("OpenSSH config content")}
                      </label>
                      <input
                        ref={uploadRef}
                        type="file"
                        className="hidden"
                        aria-label={t("Upload config file")}
                        onChange={(e) => {
                          void uploadConfig(e.target.files?.[0]);
                          e.target.value = "";
                        }}
                      />
                      <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => uploadRef.current?.click()}>
                        {t("Upload files…")}
                      </button>
                    </div>
                    <textarea
                      id={textId}
                      ref={textInputRef}
                      className="nx-input min-h-40 w-full font-mono text-[12px]"
                      value={configText}
                      onChange={(e) => setConfigText(e.target.value)}
                      placeholder={"Host web\n    HostName web.example.com\n    User deploy"}
                      spellCheck={false}
                      autoCapitalize="off"
                      autoCorrect="off"
                    />
                    {configTextTooLarge && (
                      <span className="mt-1.5 block text-[11.5px] text-red-300" role="alert">
                        {t("The content exceeds the 1 MB limit. Import it in batches.")}
                      </span>
                    )}
                    <span className="nx-hint mt-1.5 block">
                      {t("Paste or upload the content of ~/.ssh/config from your computer. Only this text is read: files referenced by Include and keys that IdentityFile points to are not read. The preview lists each of them, and keys must be bound after the import.")}
                    </span>
                  </div>
                )}

                {source === "ssh-config" && !textMode && (
                  <div className="nx-form-row">
                    <label className="nx-label" htmlFor={pathId}>
                      {WEB ? t("Server SSH config file path") : t("Configuration file path")}
                    </label>
                    <div className="flex gap-2">
                      <input
                        key="ssh-config-path"
                        id={pathId}
                        ref={pathInputRef}
                        className="nx-input min-w-0 flex-1 font-mono text-[12px]"
                        value={path}
                        onChange={(e) => setPath(e.target.value)}
                        placeholder="~/.ssh/config"
                        autoComplete="off"
                      />
                      {canPickConfig && (
                        <button type="button" className="nx-btn nx-btn-ghost shrink-0" onClick={() => void pickConfigPath()}>
                          {t("Choose file…")}
                        </button>
                      )}
                    </div>
                    <span className="nx-hint mt-1.5 block">
                      {WEB
                        ? t("Leave empty to use ~/.ssh/config on the server. Files on the computer running the browser are not read.")
                        : t("Leave empty to use the default path.")}
                    </span>
                  </div>
                )}

                {source === "ssh-home" && (
                  <div className="nx-form-row">
                    <span className="nx-hint block">
                      {t("{value}: automatically discovers supported private keys and links them to Host entries per config. Read-only; no original files are modified.", { value: WEB ? t("~/.ssh on the server will be scanned") : t("~/.ssh will be scanned") })}
                    </span>
                  </div>
                )}

                {client && (
                  <div className="nx-form-row">
                    <label className="nx-label" htmlFor={pathId}>
                      {client.pathLabel}
                    </label>
                    <div className="flex gap-2">
                      <input
                        key={`client-path-${source}`}
                        id={pathId}
                        ref={pathInputRef}
                        className="nx-input min-w-0 flex-1 font-mono text-[12px]"
                        value={clientPath}
                        onChange={(e) => setClientPath(e.target.value)}
                        placeholder={
                          puttyRegistry
                            ? t("Leave empty to read the registry")
                            : clientDefaultLocation
                              ? t("Leave empty to look in the default location automatically")
                              : undefined
                        }
                        autoComplete="off"
                      />
                      <button type="button" className="nx-btn nx-btn-ghost shrink-0" onClick={() => void pickClientPath()}>
                        {client.pick === "folder" ? t("Choose folder…") : t("Choose file…")}
                      </button>
                    </div>
                    <span className="nx-hint mt-1.5 block">
                      {puttyRegistry
                        ? t("Leave empty to read the PuTTY sessions from this computer's registry, or choose a .reg file exported with regedit.")
                        : client.hint}
                    </span>
                    <span className="nx-hint mt-1 block">
                      {t("Passwords are not imported: these clients store them encrypted or obfuscated, so re-enter them after importing. The original files are only read, never modified.")}
                    </span>
                  </div>
                )}

                {termius && (
                  <div className="nx-form-row">
                    <label className="flex items-start gap-2 text-[12px] text-neutral-300" htmlFor={confirmId}>
                      <input
                        id={confirmId}
                        type="checkbox"
                        className="mt-0.5"
                        checked={confirmed}
                        onChange={(e) => setConfirmed(e.target.checked)}
                      />
                      <span>
                        {t("I confirm that NexTerm may read local Termius data during this import (a preview is shown first; no assets or credentials are written until you choose to import)")}
                      </span>
                    </label>
                    <span className="nx-hint mt-1.5 block">
                      {t("The decryption key must be read from the system keychain, which is currently supported on macOS only. Private key and password contents are not shown in the preview.")}
                    </span>
                  </div>
                )}
              </>
            )}

            {(phase === "loading" || phase === "applying") && (
              <div className="nx-empty" role="status">
                <div className="text-[12.5px] text-neutral-400">
                  {phase === "loading" ? t("Reading and generating preview…") : t("Importing…")}
                </div>
                <div className="nx-hint mt-1">
                  {phase === "loading" ? t("Generates a preview only; no assets or credentials are written") : t("Write to asset library and credential vault")}
                </div>
              </div>
            )}

            {phase === "preview" && preview !== null && (
              <PreviewBody
                preview={preview}
                hostActions={hostActions}
                keyActions={keyActions}
                onHostAction={(id, action) =>
                  setHostActions((cur) => ({ ...cur, [id]: action }))
                }
                onKeyAction={(id, action) =>
                  setKeyActions((cur) => ({ ...cur, [id]: action }))
                }
                onHostActions={setHostActions}
                onKeyActions={setKeyActions}
                copyKeys={copyKeys && !vaultLocked}
                onCopyKeys={setCopyKeys}
                vaultLocked={vaultLocked}
                passphrases={passphrases}
                onPassphrase={(id, value) => setPassphrases((cur) => ({ ...cur, [id]: value }))}
              />
            )}

            {phase === "done" && applyResult !== null && (
              <div role="status">
                <div className="mb-3 flex flex-wrap gap-1.5">
                  <span className="nx-badge nx-badge-green">{t("Hosts added {assetsCreated}", { assetsCreated: applyResult.assetsCreated })}</span>
                  <span className="nx-badge">{t("Hosts overwritten {assetsUpdated}", { assetsUpdated: applyResult.assetsUpdated })}</span>
                  <span className="nx-badge nx-badge-green">{t("Keys added {credentialsCreated}", { credentialsCreated: applyResult.credentialsCreated })}</span>
                  <span className="nx-badge">{t("Keys overwritten {credentialsUpdated}", { credentialsUpdated: applyResult.credentialsUpdated })}</span>
                  {(applyResult.groupsCreated ?? 0) > 0 && (
                    <span className="nx-badge nx-badge-green">{t("Groups created {groupsCreated}", { groupsCreated: applyResult.groupsCreated ?? 0 })}</span>
                  )}
                  <span className="nx-badge">{t("Skipped {skipped}", { skipped: applyResult.skipped })}</span>
                </div>
                {applyResult.warnings.length > 0 && (
                  <div className="rounded-md border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-[12px] text-amber-300">
                    {applyResult.warnings.map((warning, index) => (
                      <div key={index}>{translateMessage(warning)}</div>
                    ))}
                  </div>
                )}
                {copyRequested && <KeyResults results={applyResult.keys ?? []} />}
                <NotImportedList items={notImported} />
                {preview !== null && preview.diagnostics.length > 0 && (
                  <div className="mt-3">
                    <Diagnostics diagnostics={preview.diagnostics} />
                  </div>
                )}
                <div className="nx-hint mt-3">
                  {t("You can see the import results in the asset tree and the credential list.")}
                </div>
              </div>
            )}
          </div>
          <div className="nx-modal-footer shrink-0 flex-wrap items-center">
            {phase === "preview" && (
              <button className="nx-btn nx-btn-ghost" onClick={backToForm}>
                {t("Back")}
              </button>
            )}
            {phase === "preview" && selection !== null && (
              <span className="min-w-0 text-[11.5px] text-neutral-500" role="status">
                {joinStats([t("{count} hosts selected", { count: selection.hosts }), t("{count} keys", { count: selection.keys })])}
                {selection.overwrites > 0 && (
                  <span className="text-amber-300">
                    {" · "}
                    {t("{overwrites} of them overwrite existing items", { overwrites: selection.overwrites })}
                  </span>
                )}
              </span>
            )}
            {phase === "done" && (
              <button className="nx-btn nx-btn-ghost" onClick={importAnother}>
                {t("Continue import")}
              </button>
            )}
            <div className="nx-spacer" />
            {phase !== "done" && phase !== "applying" && (
              <button className="nx-btn nx-btn-ghost" onClick={onClose}>
                {t("Cancel")}
              </button>
            )}
            {phase === "form" && (
              <button
                className="nx-btn nx-btn-primary"
                disabled={previewBlocked}
                onClick={() => void runPreview()}
              >
                {t("Preview")}
              </button>
            )}
            {phase === "preview" && (
              <button
                className="nx-btn nx-btn-primary"
                disabled={!canApply}
                onClick={runApplySelection}
              >
                {t("Import selected")}
              </button>
            )}
            {phase === "done" && (
              <button className="nx-btn nx-btn-primary" onClick={onClose}>
                {t("Done")}
              </button>
            )}
          </div>
        </div>
      </div>
      {vaultInitGate}
    </>
  );
}

function PreviewBody({
  preview,
  hostActions,
  keyActions,
  onHostAction,
  onKeyAction,
  onHostActions,
  onKeyActions,
  copyKeys,
  onCopyKeys,
  vaultLocked,
  passphrases,
  onPassphrase,
}: {
  preview: SshImportPreviewDto;
  hostActions: ImportActions;
  keyActions: ImportActions;
  onHostAction: (id: string, action: SshImportItemAction) => void;
  onKeyAction: (id: string, action: SshImportItemAction) => void;
  onHostActions: (actions: ImportActions) => void;
  onKeyActions: (actions: ImportActions) => void;
  copyKeys: boolean;
  onCopyKeys: (copy: boolean) => void;
  vaultLocked: boolean;
  passphrases: Record<string, string>;
  onPassphrase: (id: string, value: string) => void;
}) {
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState<HostFilter>("all");
  const [shown, setShown] = useState(HOST_PAGE);
  const counts = useMemo(() => bucketCounts(preview.hosts), [preview.hosts]);
  const visibleHosts = useMemo(
    () => filterHosts(preview.hosts, query, filter),
    [preview.hosts, query, filter],
  );
  const importableKeys = preview.keys.filter((key) => key.action === "add").length;
  if (preview.hosts.length === 0 && preview.keys.length === 0) {
    return (
      <div>
        <div className="nx-empty">
          <div className="nx-empty-icon">
            <IconServer size={18} />
          </div>
          <div className="text-[12.5px] text-neutral-400">{t("No hosts or keys found to import")}</div>
        </div>
        <Diagnostics diagnostics={preview.diagnostics} />
      </div>
    );
  }
  const filtered = query.trim() !== "" || filter !== "all";
  const hasAliasConflict = visibleHosts.some((host) => host.action === "conflict-alias");
  const selectVisible = () => {
    onHostActions(applyBulkAction(hostActions, "host", visibleHosts, "import", (action) => action === "add"));
    if (!filtered) onKeyActions(applyBulkAction(keyActions, "key", preview.keys, "import"));
  };
  const clearVisible = () => {
    onHostActions(applyBulkAction(hostActions, "host", visibleHosts, "skip"));
    if (!filtered) onKeyActions(applyBulkAction(keyActions, "key", preview.keys, "skip"));
  };
  return (
    <div>
      <div className="mb-2 flex flex-wrap items-center gap-1.5 text-[11.5px] text-neutral-500">
        <span>
          {joinStats([
            t("{count} hosts ({importable} can be added)", { count: preview.hosts.length, importable: counts.add }),
            t("{count} keys ({importable} can be added)", { count: preview.keys.length, importable: importableKeys }),
          ])}
        </span>
        {preview.truncated && (
          <span className="nx-badge nx-badge-amber">{t("Truncated: count limit exceeded")}</span>
        )}
      </div>

      <Diagnostics diagnostics={preview.diagnostics} />

      {preview.hosts.length > 0 && (
        <div className="mb-2 mt-3">
          <div className="mb-1 text-[11.5px] font-medium tracking-wide text-neutral-400">{t("Host")}</div>
          <div className="relative mb-1.5">
            <IconSearch size={12} className="pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-neutral-500" />
            <input
              type="search"
              className="nx-input nx-input-sm w-full pl-7"
              aria-label={t("Filter hosts")}
              placeholder={t("Filter: name, address, user, group")}
              value={query}
              onChange={(e) => {
                setQuery(e.target.value);
                setShown(HOST_PAGE);
              }}
            />
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            <div className="nx-segment max-w-full flex-wrap" role="group" aria-label={t("Filter by status")}>
              {(["all", ...HOST_BUCKETS] as HostFilter[])
                .filter((id) => id === "all" || counts[id] > 0)
                .map((id) => (
                  <button
                    key={id}
                    type="button"
                    className={`nx-segment-item ${filter === id ? "is-active" : ""}`}
                    aria-pressed={filter === id}
                    onClick={() => {
                      setFilter(id);
                      setShown(HOST_PAGE);
                    }}
                  >
                    {FILTER_LABELS[id]} {id === "all" ? preview.hosts.length : counts[id]}
                  </button>
                ))}
            </div>
            <span className="nx-spacer" />
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={selectVisible}>
              {filtered ? t("Select filtered results") : t("Select all")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={clearVisible}>
              {filtered ? t("Deselect filtered results") : t("Deselect all")}
            </button>
            {hasAliasConflict && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                title={t("Set every listed alias conflict to overwrite the asset with the same name")}
                onClick={() =>
                  onHostActions(
                    applyBulkAction(hostActions, "host", visibleHosts, "overwrite", (action) => action === "conflict-alias"),
                  )
                }
              >
                {t("Overwrite all conflicts")}
              </button>
            )}
          </div>
        </div>
      )}
      <div className="mb-3 flex flex-col gap-1.5">
        {visibleHosts.slice(0, shown).map((host) => (
          <HostRow
            key={host.id}
            host={host}
            action={hostActions[host.id] ?? "skip"}
            onAction={(action) => onHostAction(host.id, action)}
          />
        ))}
        {preview.hosts.length > 0 && visibleHosts.length === 0 && (
          <div className="nx-hint px-1 py-2">{t("No hosts match the filter")}</div>
        )}
        {visibleHosts.length > shown && (
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm self-start" onClick={() => setShown(shown + HOST_PAGE)}>
            {t("Show the other {count} hosts", { count: visibleHosts.length - shown })}
          </button>
        )}
      </div>

      {preview.keys.length > 0 && (
        <div className="mb-1 text-[11.5px] font-medium tracking-wide text-neutral-400">{t("Secret key")}</div>
      )}
      {/* Termius keys are always stored by content; the choice is about key files referenced by path. */}
      {preview.keys.some((key) => key.path !== "" && key.source !== "termius") && (
        <div className="mb-2 rounded-md border border-neutral-800/70 bg-neutral-950/40 px-3 py-2">
          <label className="flex items-start gap-2 text-[12px] text-neutral-300">
            <input
              type="checkbox"
              className="mt-0.5 shrink-0"
              checked={copyKeys}
              disabled={vaultLocked}
              onChange={(e) => onCopyKeys(e.target.checked)}
            />
            <span className="min-w-0">{t("Copy the key content into the credential vault so it syncs to other devices")}</span>
          </label>
          <div className="nx-hint mt-1">
            {vaultLocked
              ? t("The credential vault is locked. Unlock it before importing to choose whether to copy keys; if you do not copy them, only the key file paths are saved.")
              : copyKeys
                ? t("Keys protected by a passphrase need the passphrase below. Keys that cannot be copied are still imported by file path, and the results explain each one.")
                : t("If unchecked, only the key file path is saved and the key stays on this computer.")}
          </div>
        </div>
      )}
      <div className="mb-3 flex flex-col gap-1.5">
        {preview.keys.map((key) => (
          <KeyRow
            key={key.id}
            item={key}
            action={keyActions[key.id] ?? "skip"}
            onAction={(action) => onKeyAction(key.id, action)}
            askPassphrase={copyKeys}
            passphrase={passphrases[key.id] ?? ""}
            onPassphrase={(value) => onPassphrase(key.id, value)}
          />
        ))}
      </div>
    </div>
  );
}

// Diagnostics grouped by kind above the list, so what the import left out is not buried under a few hundred rows.
function Diagnostics({ diagnostics }: { diagnostics: SshImportPreviewDto["diagnostics"] }) {
  const groups = useMemo(() => groupDiagnostics(diagnostics), [diagnostics]);
  if (diagnostics.length === 0) return null;
  return (
    <details className="rounded-md border border-neutral-800/70 bg-neutral-950/40 px-3 py-2" open={diagnostics.length <= 4}>
      <summary className="cursor-pointer text-[11.5px] text-neutral-400">
        <IconAlert size={12} className="mr-1.5 inline-block align-[-2px] text-amber-300" />
        {t("Diagnostics")} {diagnostics.length}
        <span className="ml-2 text-neutral-500">
          {groups
            .map((group) => `${DIAGNOSTIC_LABELS[group.code] ?? group.code}${group.items.length > 1 ? ` ×${group.items.length}` : ""}`)
            .join(" · ")}
        </span>
      </summary>
      <div className="mt-1.5 flex flex-col gap-1">
        {groups.flatMap((group) =>
          group.items.map((diagnostic, index) => (
            <div key={`${group.code}-${index}`} className="text-[11.5px] text-neutral-500">
              <span className="text-neutral-400">{DIAGNOSTIC_LABELS[diagnostic.code] ?? diagnostic.code}</span> · {translateMessage(diagnostic.message)}
              {diagnostic.source && (
                <span className="ml-1 break-all font-mono text-[11px] text-neutral-500">{diagnostic.source}</span>
              )}
            </div>
          )),
        )}
      </div>
    </details>
  );
}

// What the import left out and why: the backend result only counts skipped items.
function NotImportedList({ items }: { items: NotImportedItem[] }) {
  if (items.length === 0) return null;
  return (
    <details className="mt-3 rounded-md border border-neutral-800/70 bg-neutral-950/40 px-3 py-2" open={items.length <= 12}>
      <summary className="cursor-pointer text-[11.5px] text-neutral-400">
        {t("{count} items not imported", { count: items.length })}
      </summary>
      <div className="mt-1.5 flex flex-col gap-1">
        {items.map((item) => (
          <div key={`${item.kind}-${item.id}`} className="text-[11.5px] text-neutral-500">
            {item.kind === "key" && <IconKey size={11} className="mr-1 inline-block align-[-1px] text-purple-400" />}
            <span className="break-all font-mono text-neutral-300">{item.name}</span>
            <span className="ml-1.5 break-all">{item.detail}</span>
            <span className="ml-1.5 text-neutral-400">· {NOT_IMPORTED_LABELS[item.reason]}</span>
            {item.reason !== "unselected" && item.reason !== "duplicate" && <Warnings warnings={item.warnings} />}
          </div>
        ))}
      </div>
    </details>
  );
}

// How each imported key was stored when copying into the vault was requested.
function KeyResults({ results }: { results: SshImportKeyResultDto[] }) {
  if (results.length === 0) return null;
  return (
    <div className="mt-3 rounded-md border border-neutral-800/70 bg-neutral-950/40 px-3 py-2">
      <div className="mb-1 text-[11.5px] text-neutral-400">{t("Key import results")}</div>
      <div className="flex flex-col gap-1">
        {results.map((result) => (
          <div key={result.id} className="text-[11.5px] text-neutral-500">
            <IconKey size={11} className="mr-1 inline-block align-[-1px] text-purple-400" />
            <span className="break-all font-mono text-neutral-300">{result.name}</span>
            {result.outcome === "copied" ? (
              <span className="ml-1.5 text-green-300">· {t("Copied to the credential vault")}</span>
            ) : (
              <span className="ml-1.5 break-words text-amber-300">
                · {result.reason ? t("Not copied: {reason}", { reason: translateMessage(result.reason) }) : t("Not copied")}
              </span>
            )}
          </div>
        ))}
      </div>
    </div>
  );
}

function StrategySelect({
  action,
  options,
  onAction,
  label,
}: {
  action: SshImportItemAction;
  options: SshImportItemAction[];
  onAction: (action: SshImportItemAction) => void;
  label: string;
}) {
  const labels: Record<SshImportItemAction, string> = {
    skip: t("Skip"),
    overwrite: t("Overwrite items with the same name"),
    import: t("Import anyway (keep both)"),
  };
  return (
    <Select
      className="shrink-0"
      triggerClassName="nx-input nx-input-sm nx-select-trigger font-mono text-[11.5px]"
      ariaLabel={label}
      value={action}
      options={options.map((value) => ({ value, label: labels[value] }))}
      onChange={(value) => onAction(value as SshImportItemAction)}
    />
  );
}

function ActionBadge({ action }: { action: string }) {
  const tone = action === "add" ? "nx-badge-green" : action === "skip-duplicate" ? "" : "nx-badge-amber";
  return <span className={`nx-badge shrink-0 ${tone}`}>{ACTION_LABELS[action] ?? action}</span>;
}

function Warnings({ warnings }: { warnings: string[] }) {
  if (!warnings || warnings.length === 0) return null;
  return (
    <div className="mt-1 break-words text-[11px] text-amber-300">
      {warnings.map((warning, index) => (
        <div key={index}>{translateMessage(warning)}</div>
      ))}
    </div>
  );
}

function HostRow({
  host,
  action,
  onAction,
}: {
  host: SshImportHostDto;
  action: SshImportItemAction;
  onAction: (action: SshImportItemAction) => void;
}) {
  const selectable = host.action === "add";
  const choices = allowedActions("host", host.action);
  return (
    <div className="rounded-md border border-neutral-800/70 bg-neutral-950/40 px-3 py-2">
      {/* The name and address take the first line; badges and the conflict choice wrap below on a narrow dialog. */}
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        {selectable ? (
          <input
            type="checkbox"
            className="shrink-0"
            aria-label={t("Import host {alias}", { alias: host.alias })}
            checked={action === "import"}
            onChange={(e) => onAction(e.target.checked ? "import" : "skip")}
          />
        ) : (
          <span className="w-4 shrink-0" />
        )}
        <span className="min-w-0 flex-1 basis-40 break-all">
          <span className="mr-2 font-mono text-[12.5px] text-neutral-100">{host.alias}</span>
          <span className="text-[11.5px] text-neutral-500">{hostEndpoint(host)}</span>
        </span>
        <span className="flex min-w-0 flex-wrap items-center gap-1.5">
          {host.group && (
            <span className="nx-badge max-w-full shrink truncate" title={t("Imported into group {group}", { group: host.group })}>
              {host.group}
            </span>
          )}
          {host.proxyJump && (
            <span className="nx-badge max-w-full shrink truncate" title={`ProxyJump ${host.proxyJump}`}>
              {t("Jump {proxyJump}", { proxyJump: host.proxyJump })}
            </span>
          )}
          {host.authMethod && (
            <span className="nx-badge shrink-0">
              {host.authMethod === "key" ? t("Secret key") : host.authMethod === "password" ? t("Password") : "ssh-agent"}
            </span>
          )}
          <ActionBadge action={host.action} />
          {!selectable && choices.length > 1 && (
            <StrategySelect
              action={action}
              options={choices}
              onAction={onAction}
              label={t("Conflict handling for host {alias}", { alias: host.alias })}
            />
          )}
        </span>
      </div>
      <Warnings warnings={host.warnings} />
    </div>
  );
}

function KeyRow({
  item,
  action,
  onAction,
  askPassphrase,
  passphrase,
  onPassphrase,
}: {
  item: SshImportKeyDto;
  action: SshImportItemAction;
  onAction: (action: SshImportItemAction) => void;
  askPassphrase: boolean;
  passphrase: string;
  onPassphrase: (value: string) => void;
}) {
  const selectable = item.action === "add";
  const choices = allowedActions("key", item.action);
  const name = keyName(item);
  return (
    <div className="rounded-md border border-neutral-800/70 bg-neutral-950/40 px-3 py-2">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        {selectable ? (
          <input
            type="checkbox"
            className="shrink-0"
            aria-label={t("Import key {name}", { name })}
            checked={action === "import"}
            onChange={(e) => onAction(e.target.checked ? "import" : "skip")}
          />
        ) : (
          <span className="w-4 shrink-0" />
        )}
        <IconKey size={13} className="shrink-0 text-purple-400" />
        <span className="min-w-0 flex-1 basis-40 break-all">
          <span className="mr-2 font-mono text-[12.5px] text-neutral-100">{name}</span>
          <span className="text-[11.5px] text-neutral-500">
            {item.keyType} · {item.fingerprint}
          </span>
        </span>
        {item.path && (
          <span className="hidden min-w-0 truncate text-[11px] text-neutral-500 min-[460px]:inline" title={item.path}>
            {item.path}
          </span>
        )}
        <ActionBadge action={item.action} />
        {!selectable && choices.length > 1 && (
          <StrategySelect
            action={action}
            options={choices}
            onAction={onAction}
            label={t("Resolve conflict for key {name}", { name })}
          />
        )}
      </div>
      {askPassphrase && item.encrypted === true && action !== "skip" && item.source !== "termius" && (
        <input
          type="password"
          className="nx-input nx-input-sm mt-1.5 w-full"
          aria-label={t("Passphrase for key {name}", { name })}
          placeholder={t("Private key passphrase (leave empty to import by file path)")}
          autoComplete="off"
          value={passphrase}
          onChange={(e) => onPassphrase(e.target.value)}
        />
      )}
      <Warnings warnings={item.warnings} />
    </div>
  );
}
