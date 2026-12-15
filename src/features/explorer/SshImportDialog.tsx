import { useId, useMemo, useRef, useState } from "react";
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
import { describeError, describeErrorSource } from "../../ui/errorText";
import { notifyAssetDataChanged } from "../../ipc/assetEvents";
import { WEB } from "../../ipc/env";
import { isMac, isWindows } from "../../app/platform";
import { openWailsFile, openWailsFolder } from "../../ipc/wails";
import { useShell } from "../../app/shell";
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

type Phase = "form" | "loading" | "preview" | "applying" | "done";

const ACTION_LABELS: Record<string, string> = {
  add: t("新增"),
  "skip-duplicate": t("重复 · 跳过"),
  "conflict-alias": t("别名冲突"),
  "conflict-endpoint": t("地址冲突"),
  "blocked-jump": t("跳板配置不可导入"),
};

const DIAGNOSTIC_LABELS: Record<string, string> = {
  "host-pattern-skipped": t("通配 Host 不单独导入"),
  "match-skipped": t("Match 块已跳过"),
  "include-not-read": t("Include 未读取"),
  "duplicate-alias": t("重复的 Host 已合并"),
  "invalid-port": t("端口无效"),
  "hostname-token-unsupported": t("HostName 变量未展开"),
  "include-cycle": t("Include 循环引用"),
  "include-depth-exceeded": t("Include 嵌套过深"),
  "include-ignored": t("Include 已忽略"),
  "include-out-of-bounds": t("Include 超出允许目录"),
  "file-too-large": t("文件过大"),
  "unsupported-key-type": t("不支持的密钥类型"),
  "key-unreadable": t("文件无法读取"),
  "symlink-unresolved": t("符号链接无法解析"),
  "symlink-escape": t("符号链接指向扫描目录外"),
  "limit-truncated": t("超出数量上限"),
  "home-missing": t("SSH 目录不存在"),
  "config-unparsed": t("配置文件解析失败"),
  "termius-key-unparsed": t("Termius 密钥无法解析"),
  "unsupported-file": t("不支持的文件类型"),
  "encrypted-key-unreadable": t("加密私钥无法读取"),
  "session-protocol-skipped": t("非 SSH 会话已跳过"),
  "session-host-missing": t("会话缺少主机地址"),
  "template-skipped": t("默认模板已跳过"),
  "password-not-imported": t("密码未导入"),
  "file-unreadable": t("文件无法读取"),
  "encoding-assumed": t("文件编码为推测"),
  "limit-depth": t("目录层级过深"),
};

const FILTER_LABELS: Record<HostFilter, string> = {
  all: t("全部"),
  add: t("新增"),
  conflict: t("冲突"),
  duplicate: t("重复"),
  blocked: t("不可导入"),
};

const NOT_IMPORTED_LABELS: Record<NotImportedReason, string> = {
  unselected: t("未勾选"),
  duplicate: t("已存在，无需导入"),
  "conflict-alias": t("别名冲突，已选择跳过"),
  "conflict-endpoint": t("地址已存在，已选择跳过"),
  "blocked-jump": t("跳板配置不可导入"),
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
    pathLabel: t("PuTTY 会话导出文件（.reg）"),
    hint: t("在 Windows 上用 regedit 导出 HKEY_CURRENT_USER\\Software\\SimonTatham\\PuTTY\\Sessions，然后选择该 .reg 文件。"),
  },
  mobaxterm: {
    label: "MobaXterm",
    pick: "file",
    extensions: ["ini"],
    pathLabel: t("MobaXterm.ini 文件"),
    hint: t("位于 MobaXterm 程序目录（便携版）或 %APPDATA%\\MobaXterm；书签文件夹会映射为分组。"),
  },
  xshell: {
    label: "Xshell",
    pick: "folder",
    pathLabel: t("Xshell 会话文件夹"),
    hint: t("通常位于“文档\\NetSarang Computer\\<版本>\\Xshell\\Sessions”；子文件夹会映射为分组。"),
  },
  securecrt: {
    label: "SecureCRT",
    pick: "folder",
    pathLabel: t("SecureCRT Sessions 文件夹"),
    hint: t("通常位于 %APPDATA%\\VanDyke\\Config\\Sessions；子文件夹会映射为分组。"),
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
  const termiusSupported = !WEB && !mobile && isMac();
  const termiusUnsupported = !WEB && !mobile && !isMac();
  // Other clients' session files live on the user's computer, which only the desktop app can read.
  const clientSupported = !WEB && !mobile;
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
    client !== null && source !== "putty" && (source === "securecrt" || isWindows());
  const clientPathMissing =
    client !== null && !effectivePath && !puttyRegistry && !clientDefaultLocation;
  const canPickConfig = !WEB && !mobile;

  const chooseSource = (next: SshImportSource) => {
    if (isClientSource(next) && next !== source) setClientPath("");
    setSource(next);
  };

  const pickClientPath = async () => {
    if (!client) return;
    try {
      const picked =
        client.pick === "folder"
          ? await openWailsFolder()
          : await openWailsFile([{ name: client.pathLabel, extensions: client.extensions ?? ["*"] }]);
      if (picked) setClientPath(picked);
    } catch (e) {
      setError(describeError(e));
    }
  };

  const pickConfigPath = async () => {
    try {
      const picked = await openWailsFile();
      if (picked) setPath(picked);
    } catch (e) {
      setError(describeError(e));
    }
  };

  const uploadConfig = async (file: File | undefined) => {
    if (!file) return;
    if (file.size > MAX_CONFIG_TEXT_BYTES) {
      setError(t("文件超过 1 MB 上限，请分批导入"));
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
    ? !clientSupported || clientPathMissing
    : textMode
      ? configText.trim() === "" || configTextTooLarge
      : serverLimited || (termius && !confirmed);

  const runPreview = async () => {
    if (previewBlocked) return;
    if (termius && !termiusSupported) {
      setError(t("当前平台不支持 Termius 导入：读取系统钥匙串目前仅支持 macOS。"));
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
        t("导入完成 · 新增 {assetsCreated} 台主机 / {credentialsCreated} 条密钥", { assetsCreated: result.assetsCreated, credentialsCreated: result.credentialsCreated }),
      );
    } catch (e) {
      const message = describeError(e);
      setError(t("导入失败：{message}", { message }));
      if (describeErrorSource(e).includes("重新预览")) {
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
              {t("导入 SSH 主机与密钥")}
            </span>
          </div>
          <div className="nx-modal-body min-h-0 flex-1 overflow-y-auto">
            {error !== null && (
              <div className="mb-3 flex items-start gap-2 rounded-md border border-red-500/25 bg-red-500/10 px-3 py-2 text-[12px] text-red-300" role="alert">
                <IconXCircle size={14} className="mt-0.5 shrink-0" />
                <span className="min-w-0 flex-1">{error}</span>
                <button className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={backToForm}>
                  {t("返回")}
                </button>
              </div>
            )}

            {phase === "form" && (
              <>
                <div className="nx-form-row">
                  <span className="nx-label">{t("来源")}</span>
                  <div className="nx-segment mb-2 max-w-full flex-wrap">
                    <button
                      type="button"
                      className={`nx-segment-item ${source === "ssh-config" ? "is-active" : ""}`}
                      onClick={() => chooseSource("ssh-config")}
                    >
                      {t("OpenSSH 配置")}
                    </button>
                    <button
                      type="button"
                      className={`nx-segment-item ${source === "ssh-home" ? "is-active" : ""}`}
                      disabled={serverLimited}
                      title={serverLimited ? serverText.importSshServerPath : undefined}
                      onClick={() => chooseSource("ssh-home")}
                    >
                      {t("~/.ssh 目录")}
                    </button>
                    {!WEB && !mobile && (
                      <button
                        type="button"
                        className={`nx-segment-item ${source === "termius" ? "is-active" : ""}`}
                        disabled={!termiusSupported}
                        title={termiusSupported ? t("从本机 Termius 导入") : t("Termius 导入目前仅支持 macOS")}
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
                    <div className="nx-hint mt-1.5">{t("仍可粘贴或上传 OpenSSH 配置的内容来导入主机。")}</div>
                  )}
                  {termiusUnsupported && (
                    <div className="nx-hint mt-1.5" role="note">
                      {t("当前平台不支持 Termius 导入：读取系统钥匙串目前仅支持 macOS。")}
                    </div>
                  )}
                </div>

                <div className="nx-form-row">
                  <span className="nx-label">{t("从其他客户端导入")}</span>
                  <div className="nx-segment mb-2 max-w-full flex-wrap" role="group" aria-label={t("从其他客户端导入")}>
                    {CLIENT_SOURCE_IDS.map((id) => (
                      <button
                        key={id}
                        type="button"
                        className={`nx-segment-item ${source === id ? "is-active" : ""}`}
                        disabled={!clientSupported}
                        title={clientSupported ? t("从 {client} 导入", { client: CLIENT_SOURCES[id].label }) : t("从其他客户端导入仅支持桌面版")}
                        onClick={() => chooseSource(id)}
                      >
                        {CLIENT_SOURCES[id].label}
                      </button>
                    ))}
                  </div>
                  {!clientSupported && (
                    <div className="nx-hint mt-1.5">
                      {t("从 PuTTY、MobaXterm、Xshell 和 SecureCRT 导入仅支持桌面版：需要读取本机上的会话文件，浏览器和移动端无法读取。")}
                    </div>
                  )}
                </div>

                <div className="nx-form-row">
                  <label className="nx-label" htmlFor="ssh-import-group">{t("导入到分组")}</label>
                  <Select
                    id="ssh-import-group"
                    ariaLabel={t("导入到分组")}
                    value={groupId}
                    options={[
                      { value: "", label: t("不指定（新资产不分组，覆盖保留原分组）") },
                      ...(groups.data ?? []).map((group) => ({ value: group.id, label: group.name })),
                    ]}
                    onChange={setGroupId}
                  />
                </div>
                <div className="nx-form-row">
                  <label className="nx-label" htmlFor="ssh-import-tags">{t("统一标签")}</label>
                  <input
                    key="ssh-import-tags"
                    id="ssh-import-tags"
                    className="nx-input"
                    value={tags}
                    onChange={(e) => setTags(e.target.value)}
                    placeholder={t("可选，用逗号分隔")}
                  />
                  <div className="nx-hint mt-1.5">
                    {client
                      ? t("仅为本次导入的主机添加统一标签；来源中的文件夹会在所选分组下创建为同名分组。")
                      : t("仅为本次导入的主机添加统一标签；不读取来源分组信息。")}
                  </div>
                </div>

                {source === "ssh-config" && !serverLimited && (
                  <div className="nx-form-row">
                    <div className="nx-segment max-w-full flex-wrap" role="group" aria-label={t("配置来源")}>
                      <button
                        type="button"
                        className={`nx-segment-item ${!textMode ? "is-active" : ""}`}
                        aria-pressed={!textMode}
                        onClick={() => setConfigMode("path")}
                      >
                        {WEB ? t("服务器上的文件") : t("文件路径")}
                      </button>
                      <button
                        type="button"
                        className={`nx-segment-item ${textMode ? "is-active" : ""}`}
                        aria-pressed={textMode}
                        onClick={() => setConfigMode("text")}
                      >
                        {t("粘贴或上传内容")}
                      </button>
                    </div>
                  </div>
                )}

                {source === "ssh-config" && textMode && (
                  <div className="nx-form-row">
                    <div className="mb-1 flex flex-wrap items-center gap-2">
                      <label className="nx-label mb-0 min-w-0 flex-1" htmlFor={textId}>
                        {t("OpenSSH 配置内容")}
                      </label>
                      <input
                        ref={uploadRef}
                        type="file"
                        className="hidden"
                        aria-label={t("上传配置文件")}
                        onChange={(e) => {
                          void uploadConfig(e.target.files?.[0]);
                          e.target.value = "";
                        }}
                      />
                      <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm shrink-0" onClick={() => uploadRef.current?.click()}>
                        {t("上传文件…")}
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
                        {t("内容超过 1 MB 上限，请分批导入")}
                      </span>
                    )}
                    <span className="nx-hint mt-1.5 block">
                      {t("粘贴或上传你电脑上 ~/.ssh/config 的内容。只读取这段文本：Include 引用的文件和 IdentityFile 指向的密钥不会读取，预览中会逐项列出，密钥需在导入后绑定。")}
                    </span>
                  </div>
                )}

                {source === "ssh-config" && !textMode && (
                  <div className="nx-form-row">
                    <label className="nx-label" htmlFor={pathId}>
                      {WEB ? t("服务器 SSH 配置文件路径") : t("配置文件路径")}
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
                          {t("选择文件…")}
                        </button>
                      )}
                    </div>
                    <span className="nx-hint mt-1.5 block">
                      {WEB
                        ? t("留空使用服务器上的 ~/.ssh/config，不会读取浏览器所在电脑的文件。")
                        : t("留空使用默认路径。")}
                    </span>
                  </div>
                )}

                {source === "ssh-home" && (
                  <div className="nx-form-row">
                    <span className="nx-hint block">
                      {t("{value}：自动发现受支持的私钥并按 config 关联到 Host；只读取，不修改任何原始文件。", { value: WEB ? t("将扫描服务器上的 ~/.ssh 目录") : t("将扫描 ~/.ssh 目录") })}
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
                            ? t("留空读取本机注册表")
                            : clientDefaultLocation
                              ? t("留空自动查找默认位置")
                              : undefined
                        }
                        autoComplete="off"
                      />
                      <button type="button" className="nx-btn nx-btn-ghost shrink-0" onClick={() => void pickClientPath()}>
                        {client.pick === "folder" ? t("选择文件夹…") : t("选择文件…")}
                      </button>
                    </div>
                    <span className="nx-hint mt-1.5 block">
                      {puttyRegistry
                        ? t("留空直接读取本机注册表中的 PuTTY 会话，也可选择 regedit 导出的 .reg 文件。")
                        : client.hint}
                    </span>
                    <span className="nx-hint mt-1 block">
                      {t("不会导入密码：这些客户端保存的密码经过加密或混淆，导入后需重新输入；只读取，不修改原始文件。")}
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
                        {t("我确认允许 NexTerm 在本次导入流程中读取本机 Termius 数据（先展示预览；选择导入前不会写入资产或凭据）")}
                      </span>
                    </label>
                    <span className="nx-hint mt-1.5 block">
                      {t("需要从系统钥匙串读取解密密钥，目前仅支持 macOS；私钥与密码内容不会显示在预览中。")}
                    </span>
                  </div>
                )}
              </>
            )}

            {(phase === "loading" || phase === "applying") && (
              <div className="nx-empty" role="status">
                <div className="text-[12.5px] text-neutral-400">
                  {phase === "loading" ? t("正在读取并生成预览…") : t("正在导入…")}
                </div>
                <div className="nx-hint mt-1">
                  {phase === "loading" ? t("仅生成预览，不会写入资产或凭据") : t("写入资产库与凭据库")}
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
                  <span className="nx-badge nx-badge-green">{t("新增主机 {assetsCreated}", { assetsCreated: applyResult.assetsCreated })}</span>
                  <span className="nx-badge">{t("覆盖主机 {assetsUpdated}", { assetsUpdated: applyResult.assetsUpdated })}</span>
                  <span className="nx-badge nx-badge-green">{t("新增密钥 {credentialsCreated}", { credentialsCreated: applyResult.credentialsCreated })}</span>
                  <span className="nx-badge">{t("覆盖密钥 {credentialsUpdated}", { credentialsUpdated: applyResult.credentialsUpdated })}</span>
                  {(applyResult.groupsCreated ?? 0) > 0 && (
                    <span className="nx-badge nx-badge-green">{t("新建分组 {groupsCreated}", { groupsCreated: applyResult.groupsCreated ?? 0 })}</span>
                  )}
                  <span className="nx-badge">{t("跳过 {skipped}", { skipped: applyResult.skipped })}</span>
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
                  {t("可在资产树与凭据列表中查看导入结果。")}
                </div>
              </div>
            )}
          </div>
          <div className="nx-modal-footer shrink-0 flex-wrap items-center">
            {phase === "preview" && (
              <button className="nx-btn nx-btn-ghost" onClick={backToForm}>
                {t("返回")}
              </button>
            )}
            {phase === "preview" && selection !== null && (
              <span className="min-w-0 text-[11.5px] text-neutral-500" role="status">
                {t("已选 {hosts} 台主机 · {keys} 个密钥", { hosts: selection.hosts, keys: selection.keys })}
                {selection.overwrites > 0 && (
                  <span className="text-amber-300">
                    {" · "}
                    {t("其中覆盖 {overwrites} 项", { overwrites: selection.overwrites })}
                  </span>
                )}
              </span>
            )}
            {phase === "done" && (
              <button className="nx-btn nx-btn-ghost" onClick={importAnother}>
                {t("继续导入")}
              </button>
            )}
            <div className="nx-spacer" />
            {phase !== "done" && phase !== "applying" && (
              <button className="nx-btn nx-btn-ghost" onClick={onClose}>
                {t("取消")}
              </button>
            )}
            {phase === "form" && (
              <button
                className="nx-btn nx-btn-primary"
                disabled={previewBlocked}
                onClick={() => void runPreview()}
              >
                {t("预览")}
              </button>
            )}
            {phase === "preview" && (
              <button
                className="nx-btn nx-btn-primary"
                disabled={!canApply}
                onClick={runApplySelection}
              >
                {t("导入选中项")}
              </button>
            )}
            {phase === "done" && (
              <button className="nx-btn nx-btn-primary" onClick={onClose}>
                {t("完成")}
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
          <div className="text-[12.5px] text-neutral-400">{t("没有发现可导入的主机或密钥")}</div>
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
          {t("{length} 台主机（{importableHosts} 台可新增）· {length2} 个密钥（{importableKeys} 个可新增）", { length: preview.hosts.length, importableHosts: counts.add, length2: preview.keys.length, importableKeys })}
        </span>
        {preview.truncated && (
          <span className="nx-badge nx-badge-amber">{t("数量超限已截断")}</span>
        )}
      </div>

      <Diagnostics diagnostics={preview.diagnostics} />

      {preview.hosts.length > 0 && (
        <div className="mb-2 mt-3">
          <div className="mb-1 text-[11.5px] font-medium tracking-wide text-neutral-400">{t("主机")}</div>
          <div className="relative mb-1.5">
            <IconSearch size={12} className="pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-neutral-500" />
            <input
              type="search"
              className="nx-input nx-input-sm w-full pl-7"
              aria-label={t("筛选主机")}
              placeholder={t("筛选：名称、地址、用户、分组")}
              value={query}
              onChange={(e) => {
                setQuery(e.target.value);
                setShown(HOST_PAGE);
              }}
            />
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            <div className="nx-segment max-w-full flex-wrap" role="group" aria-label={t("按状态筛选")}>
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
              {filtered ? t("勾选筛选结果") : t("全选")}
            </button>
            <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={clearVisible}>
              {filtered ? t("取消筛选结果") : t("全不选")}
            </button>
            {hasAliasConflict && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                title={t("把列出的别名冲突全部设为覆盖同名资产")}
                onClick={() =>
                  onHostActions(
                    applyBulkAction(hostActions, "host", visibleHosts, "overwrite", (action) => action === "conflict-alias"),
                  )
                }
              >
                {t("冲突全部覆盖")}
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
          <div className="nx-hint px-1 py-2">{t("没有符合筛选条件的主机")}</div>
        )}
        {visibleHosts.length > shown && (
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm self-start" onClick={() => setShown(shown + HOST_PAGE)}>
            {t("显示其余 {count} 台主机", { count: visibleHosts.length - shown })}
          </button>
        )}
      </div>

      {preview.keys.length > 0 && (
        <div className="mb-1 text-[11.5px] font-medium tracking-wide text-neutral-400">{t("密钥")}</div>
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
            <span className="min-w-0">{t("把密钥内容复制到凭据库，随同步带到其他设备")}</span>
          </label>
          <div className="nx-hint mt-1">
            {vaultLocked
              ? t("凭据库已锁定：导入前需要先解锁，解锁后才能选择复制密钥；不复制时只保存密钥文件的路径。")
              : copyKeys
                ? t("受口令保护的密钥需要在下方填写口令；无法复制的密钥仍按文件路径导入，结果中会逐个说明。")
                : t("不勾选时只保存密钥文件的路径，密钥留在这台电脑上。")}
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
        {t("诊断")} {diagnostics.length}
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
        {t("未导入 {count} 项", { count: items.length })}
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
      <div className="mb-1 text-[11.5px] text-neutral-400">{t("密钥入库结果")}</div>
      <div className="flex flex-col gap-1">
        {results.map((result) => (
          <div key={result.id} className="text-[11.5px] text-neutral-500">
            <IconKey size={11} className="mr-1 inline-block align-[-1px] text-purple-400" />
            <span className="break-all font-mono text-neutral-300">{result.name}</span>
            {result.outcome === "copied" ? (
              <span className="ml-1.5 text-green-300">· {t("已复制到凭据库")}</span>
            ) : (
              <span className="ml-1.5 break-words text-amber-300">
                · {t("未复制")}
                {result.reason ? `：${translateMessage(result.reason)}` : ""}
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
    skip: t("跳过"),
    overwrite: t("覆盖同名项"),
    import: t("仍然导入（保留两者）"),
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
            aria-label={t("导入主机 {alias}", { alias: host.alias })}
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
            <span className="nx-badge max-w-full shrink truncate" title={t("导入到分组 {group}", { group: host.group })}>
              {host.group}
            </span>
          )}
          {host.proxyJump && (
            <span className="nx-badge max-w-full shrink truncate" title={`ProxyJump ${host.proxyJump}`}>
              {t("跳板 {proxyJump}", { proxyJump: host.proxyJump })}
            </span>
          )}
          {host.authMethod && (
            <span className="nx-badge shrink-0">
              {host.authMethod === "key" ? t("密钥") : host.authMethod === "password" ? t("密码") : "ssh-agent"}
            </span>
          )}
          <ActionBadge action={host.action} />
          {!selectable && choices.length > 1 && (
            <StrategySelect
              action={action}
              options={choices}
              onAction={onAction}
              label={t("主机 {alias} 的冲突处理", { alias: host.alias })}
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
            aria-label={t("导入密钥 {name}", { name })}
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
            label={t("密钥 {name} 的冲突处理", { name })}
          />
        )}
      </div>
      {askPassphrase && item.encrypted === true && action !== "skip" && item.source !== "termius" && (
        <input
          type="password"
          className="nx-input nx-input-sm mt-1.5 w-full"
          aria-label={t("密钥 {name} 的口令", { name })}
          placeholder={t("私钥口令（留空则按文件路径导入）")}
          autoComplete="off"
          value={passphrase}
          onChange={(e) => onPassphrase(e.target.value)}
        />
      )}
      <Warnings warnings={item.warnings} />
    </div>
  );
}
