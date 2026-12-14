import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { copyText } from "../../ui/clipboard";
import { IconLoader } from "../../ui/icons";
import { t } from "../../i18n";

export type HelperCompatibility = "compatible" | "incompatible" | "unknown";

export interface HelperVersionPresentation {
  known: boolean;
  release?: string | null;
  commit?: string | null;
  protocol?: string | number | null;
  sha256?: string | null;
}

export interface HelperOfflineTrustPresentation {
  fileName?: string | null;
  sha256?: string | null;
  protocol?: string | number | null;
  compatibility?: HelperCompatibility;
}

export interface HelperUpdatePresentation {
  status: "current" | "available" | "deferred" | "interrupted" | "updated" | "rolled_back" | "unknown";
  detail?: string | null;
  updated?: boolean;
  interrupted?: boolean;
  rolledBack?: boolean;
}

export interface HelperOperationViewProps {
  stage: string;
  reason?: string | null;
  attempt?: number | null;
  maxAttempts?: number | null;
  deadline?: string | null;
  operationId?: string | null;
  path?: string | null;
  transport?: string | null;
  localVersion?: HelperVersionPresentation | null;
  runningVersion?: HelperVersionPresentation | null;
  compatibility?: HelperCompatibility;
  restoreFailure?: boolean;
  controlsDisabled?: boolean;
  busyLabel?: string;
  offlineTrust?: HelperOfflineTrustPresentation | null;
  update?: HelperUpdatePresentation | null;
  /** A managed device: its agent is the helper, compared with this app's own version rather than a carried copy. */
  deviceAgent?: boolean;
  onRetryPersistent?: () => void;
  onContinueOrdinary?: () => void;
  onCancel?: () => void;
  onConfirmOfflineTrust?: () => void;
  onUpdate?: () => void;
  onDeferUpdate?: () => void;
  onInterruptAndUpdate?: () => void;
}

const STAGE_LABELS = new Map<string, string>([
  ["discover", t("检测远端环境")],
  ["probe", t("查找已有持久终端组件")],
  ["cache", t("检查持久终端组件缓存")],
  ["upload", t("上传持久终端组件")],
  ["verify", t("校验持久终端组件")],
  ["start", t("启动持久终端组件")],
  ["ready", t("持久终端已就绪")],
  ["backoff", t("连接暂时失败，正在重试")],
  ["install_update", t("准备持久终端组件更新")],
  ["deferred", t("当前有进程运行，更新已延后")],
  ["switch", t("切换持久终端组件")],
  ["updated", t("持久终端组件已更新")],
  ["fallback", t("正在使用临时终端")],
  ["failed", t("持久终端组件操作失败")],
  ["update", t("更新持久终端组件")],
  ["rollback", t("回滚持久终端组件")],
]);

export function helperStageText(stage: string): string {
  const value = stage.trim();
  return STAGE_LABELS.get(value) ?? (value || t("未知"));
}

// Stages where the helper is up and nothing is pending: attempt counters and deadlines no longer mean anything.
const HEALTHY_STAGES = new Set(["ready", "updated"]);

function textOrUnknown(value: string | null | undefined): string {
  return value?.trim() || t("未知");
}

function metadataText(value: string | number | null | undefined): string {
  if (typeof value === "number") return Number.isFinite(value) ? String(value) : t("未知");
  return textOrUnknown(value);
}

function presentText(value: string | number | null | undefined): string | null {
  if (typeof value === "number") return Number.isFinite(value) ? String(value) : null;
  return value?.trim() || null;
}

function attemptText(attempt: number | null | undefined, maxAttempts: number | null | undefined): string | null {
  if (attempt === null || attempt === undefined || !Number.isInteger(attempt) || attempt <= 0) return null;
  if (maxAttempts !== null && maxAttempts !== undefined && Number.isInteger(maxAttempts) && maxAttempts > 0) {
    return `${attempt}/${maxAttempts}`;
  }
  return String(attempt);
}

// The offline trust check spells out every value, missing ones included: trusting a file needs all of them.
function offlineCompatibilityText(compatibility: HelperCompatibility): string {
  switch (compatibility) {
    case "compatible":
      return t("协议兼容；发布版本不同不妨碍继续。");
    case "incompatible":
      return t("协议不兼容；正在运行的组件不会被自动替换。");
    case "unknown":
      return t("兼容性未知，不能推断可安全继续。");
  }
}

type VersionField = "release" | "commit" | "protocol" | "sha256";

const VERSION_FIELDS: readonly { key: VersionField; label: string }[] = [
  { key: "release", label: t("发布版本") },
  { key: "commit", label: t("提交") },
  { key: "protocol", label: t("协议") },
  { key: "sha256", label: "SHA-256" },
];

function versionValue(version: HelperVersionPresentation | null | undefined, key: VersionField): string | null {
  return version?.known === true ? presentText(version[key]) : null;
}

function comparableValue(key: VersionField, value: string | null): string | null {
  if (value === null) return null;
  if (key === "release") return value.replace(/^v/i, "");
  if (key === "commit" || key === "sha256") return value.toLowerCase();
  return value;
}

function versionFieldDiffers(
  local: HelperVersionPresentation | null | undefined,
  running: HelperVersionPresentation | null | undefined,
  key: VersionField,
): boolean {
  const localValue = versionValue(local, key);
  const runningValue = versionValue(running, key);
  // A side with no executable to hash (a device agent compared with this app) has no SHA-256; that is not a difference.
  if (key === "sha256" && (localValue === null || runningValue === null)) return false;
  return comparableValue(key, localValue) !== comparableValue(key, runningValue);
}

function versionsIdentical(
  local: HelperVersionPresentation | null | undefined,
  running: HelperVersionPresentation | null | undefined,
): boolean {
  if (local?.known !== true || running?.known !== true) return false;
  if (VERSION_FIELDS.every(({ key }) => versionValue(local, key) === null)) return false;
  return VERSION_FIELDS.every(({ key }) => !versionFieldDiffers(local, running, key));
}

function shortCommit(commit: string): string {
  return /^[0-9a-f]{12,}$/i.test(commit) ? commit.slice(0, 7) : commit;
}

function versionSummary(version: HelperVersionPresentation): string {
  const parts: string[] = [];
  const release = versionValue(version, "release");
  const commit = versionValue(version, "commit");
  const protocol = versionValue(version, "protocol");
  if (release) parts.push(t("版本 {replace}", { replace: release.replace(/^v/i, "") }));
  if (commit) parts.push(t("提交 {value}", { value: shortCommit(commit) }));
  if (protocol) parts.push(t("协议 {protocol}", { protocol }));
  return parts.join(" · ") || t("组件版本");
}

// An incompatible helper is never replaced by the app, so the only way past it is to stop it on the host.
const INCOMPATIBLE_REMEDY =
  t("可在主机上手动结束旧的持久终端组件进程（其中运行的终端会话会随之结束），然后重新连接，NexTerm 会安装新组件。");

function versionCompatibilityText(
  compatibility: HelperCompatibility,
  local: HelperVersionPresentation | null | undefined,
  running: HelperVersionPresentation | null | undefined,
  update: HelperUpdatePresentation | null | undefined,
  failed: boolean,
): string {
  switch (compatibility) {
    case "compatible": {
      // A failed operation cannot be "continued": the protocol matching is all that can be said.
      const base = failed ? t("协议兼容") : t("协议兼容，可继续使用");
      const updateAvailable = update?.status === "available" || update?.status === "deferred";
      return updateAvailable ? t("{base}；有可用更新。", { base }) : `${base}。`;
    }
    case "incompatible": {
      const localProtocol = versionValue(local, "protocol");
      const runningProtocol = versionValue(running, "protocol");
      const protocols = localProtocol && runningProtocol ? t("（本地 {localProtocol}，主机 {runningProtocol}）", { localProtocol, runningProtocol }) : "";
      return t("协议不兼容{protocols}：NexTerm 无法使用主机上正在运行的持久终端组件，也不会自动替换它，持久终端暂不可用。{value}", { protocols, value: INCOMPATIBLE_REMEDY });
    }
    case "unknown":
      return t("无法确认兼容性，不能推断可安全继续。");
  }
}

function activateFromKeyboard(event: KeyboardEvent<HTMLButtonElement | HTMLInputElement>): void {
  const isButton = event.currentTarget.tagName === "BUTTON";
  const isActivation = event.key === " " || (isButton && event.key === "Enter");
  if (
    !isActivation ||
    event.repeat ||
    event.nativeEvent.isComposing ||
    event.altKey ||
    event.ctrlKey ||
    event.metaKey ||
    event.currentTarget.disabled
  ) {
    return;
  }
  event.preventDefault();
  event.currentTarget.click();
}

function Definition({ term, value }: { term: string; value: string }) {
  return (
    <div className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1">
      <dt className="text-neutral-500">{term}</dt>
      <dd className="min-w-0 break-words text-neutral-300">{value}</dd>
    </div>
  );
}

// CopyButton copies one identifier; the outcome is shown on the button and announced through a live region.
// The copy outcome is cleared again after this long, and at the start of every copy, so a repeated copy of the same
// value changes the live region again and is announced again.
const COPY_STATUS_RESET_MS = 2_000;

function CopyButton({ name, value }: { name: string; value: string }) {
  const [state, setState] = useState<"idle" | "copied" | "failed">("idle");
  const resetTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => () => {
    if (resetTimer.current !== null) clearTimeout(resetTimer.current);
  }, []);
  const show = (next: "copied" | "failed") => {
    setState(next);
    if (resetTimer.current !== null) clearTimeout(resetTimer.current);
    resetTimer.current = setTimeout(() => {
      resetTimer.current = null;
      setState("idle");
    }, COPY_STATUS_RESET_MS);
  };
  return (
    <>
      <button
        type="button"
        className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
        aria-label={t("复制{name}", { name })}
        onClick={() => {
          setState("idle");
          copyText(value).then(() => show("copied"), () => show("failed"));
        }}
      >
        {state === "copied" ? t("已复制") : state === "failed" ? t("复制失败") : t("复制")}
      </button>
      <span role="status" aria-live="polite" className="nx-sr-only">
        {state === "copied" ? t("已复制{name}", { name }) : state === "failed" ? t("复制{name}失败", { name }) : ""}
      </span>
    </>
  );
}

function CopyValue({ term, value }: { term: string; value: string }) {
  return (
    <div className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1">
      <dt className="text-neutral-500">{term}</dt>
      <dd className="flex min-w-0 items-start gap-2 text-neutral-300">
        <span data-value className="min-w-0 break-all font-mono">{value}</span>
        <CopyButton name={term} value={value} />
      </dd>
    </div>
  );
}

// IdenticalVersion states a local bundle and a running helper that match once; the full commit and digest
// stay one click away for anyone comparing them by hand.
function IdenticalVersion({ version }: { version: HelperVersionPresentation }) {
  const commit = versionValue(version, "commit");
  const sha256 = versionValue(version, "sha256");
  return (
    <section aria-label={t("组件版本")} className="flex flex-col gap-1">
      <p className="text-neutral-300">{t("{value}（本地与主机一致）", { value: versionSummary(version) })}</p>
      {(commit || sha256) && (
        <details>
          <summary tabIndex={0} className="cursor-pointer text-[11px] text-neutral-500">{t("完整提交与 SHA-256")}</summary>
          <dl className="mt-1 flex flex-col gap-1">
            {commit && <CopyValue term={t("提交")} value={commit} />}
            {sha256 && <CopyValue term="SHA-256" value={sha256} />}
          </dl>
        </details>
      )}
    </section>
  );
}

function VersionSection({
  label,
  version,
  other,
}: {
  label: string;
  version: HelperVersionPresentation | null | undefined;
  other: HelperVersionPresentation | null | undefined;
}) {
  if (version?.known !== true) {
    return (
      <section aria-label={label} className="min-w-0 rounded border border-neutral-800/70 p-2">
        <h3 className="font-medium text-neutral-200">{label}</h3>
        <p className="mt-1 text-neutral-500">{t("无法确认（未提供或无法验证）。")}</p>
      </section>
    );
  }
  const compare = other?.known === true;
  const rows = VERSION_FIELDS.filter(
    ({ key }) => versionValue(version, key) !== null || (compare && versionValue(other, key) !== null),
  );
  return (
    <section aria-label={label} className="min-w-0 rounded border border-neutral-800/70 p-2">
      <h3 className="font-medium text-neutral-200">{label}</h3>
      <dl className="mt-2 flex flex-col gap-1">
        {rows.map(({ key, label: term }) => {
          const differs = compare && versionFieldDiffers(version, other, key);
          const value = versionValue(version, key);
          const copyable = value !== null && (key === "commit" || key === "sha256");
          return (
            <div
              key={key}
              className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1"
              data-differs={differs ? "true" : undefined}
            >
              <dt className="text-neutral-500">{term}</dt>
              <dd className={`flex min-w-0 flex-wrap items-start gap-x-1.5 gap-y-1 ${differs ? "font-medium text-[var(--nx-fg-warning)]" : "text-neutral-300"}`}>
                <span data-value className={copyable ? "min-w-0 break-all font-mono" : "min-w-0 break-words"}>{value ?? t("未提供")}</span>
                {differs && <span className="nx-badge nx-badge-amber">{t("不同")}</span>}
                {copyable && <CopyButton name={t("{label}的{term}", { label, term })} value={value} />}
              </dd>
            </div>
          );
        })}
      </dl>
    </section>
  );
}

function VersionComparison({
  local,
  running,
  compatibility,
  update,
  failed,
  deviceAgent,
}: {
  local: HelperVersionPresentation | null | undefined;
  running: HelperVersionPresentation | null | undefined;
  compatibility: HelperCompatibility | undefined;
  update: HelperUpdatePresentation | null | undefined;
  failed: boolean;
  deviceAgent: boolean;
}) {
  if (local?.known === true && versionsIdentical(local, running)) return <IdenticalVersion version={local} />;
  const anyKnown = local?.known === true || running?.known === true;
  return (
    <div className="flex flex-col gap-2">
      {anyKnown ? (
        <div className="grid gap-2 md:grid-cols-2">
          <VersionSection label={deviceAgent ? t("本机 NexTerm 版本") : t("本机内置版本")} version={local} other={running} />
          <VersionSection label={deviceAgent ? t("设备代理版本") : t("主机上运行的版本")} version={running} other={local} />
        </div>
      ) : (
        <p className="text-neutral-500">{t("本地与主机上的组件版本均无法确认。")}</p>
      )}
      <p className="text-neutral-400">
        <span className="font-medium">{t("兼容性：")}</span>
        {versionCompatibilityText(compatibility ?? "unknown", local, running, update, failed)}
      </p>
    </div>
  );
}

// On a healthy stage a plain "already current" result adds nothing beyond the status line, which then says so itself.
function updateIsPlainCurrent(update: HelperUpdatePresentation): boolean {
  return update.status === "current" && !update.detail?.trim() && !update.updated && !update.interrupted && !update.rolledBack;
}

export function HelperOperationView({
  stage,
  reason,
  attempt,
  maxAttempts,
  deadline,
  operationId,
  path,
  transport,
  localVersion,
  runningVersion,
  compatibility,
  restoreFailure = false,
  controlsDisabled = false,
  busyLabel,
  offlineTrust,
  update,
  deviceAgent,
  onRetryPersistent,
  onContinueOrdinary,
  onCancel,
  onConfirmOfflineTrust,
  onUpdate,
  onDeferUpdate,
  onInterruptAndUpdate,
}: HelperOperationViewProps) {
  const id = useId();
  const titleId = `${id}-title`;
  const retryNoteId = `${id}-retry-note`;
  const ordinaryWarningId = `${id}-ordinary-warning`;
  const cancelNoteId = `${id}-cancel-note`;
  const offlineTrustNoteId = `${id}-offline-trust-note`;
  const updateNoteId = `${id}-update-note`;
  const failed = stage === "failed" || restoreFailure;
  const healthy = !failed && HEALTHY_STAGES.has(stage.trim());
  const showVersions =
    localVersion !== undefined || runningVersion !== undefined || compatibility !== undefined;
  const showControls =
    onRetryPersistent !== undefined || onContinueOrdinary !== undefined || onCancel !== undefined;
  const offlineCompatibility = offlineTrust?.compatibility ?? "unknown";
  const canConfirmOfflineTrust =
    offlineTrust !== null &&
    offlineTrust !== undefined &&
    /^[0-9a-f]{64}$/i.test(offlineTrust.sha256?.trim() ?? "") &&
    presentText(offlineTrust.protocol) !== null &&
    offlineCompatibility === "compatible";
  const plainCurrent = healthy && update ? updateIsPlainCurrent(update) : false;
  const statusText = failed
    ? t("持久终端暂时不可用")
    : `${helperStageText(stage)}${plainCurrent ? t("，组件已是最新版本") : ""}`;

  // Diagnostics list only what applies to this stage: no placeholders for values that do not exist yet or any more.
  const diagnostics: { term: string; value: string }[] = [];
  // The status line already names a non-failed stage; a failure replaces it, so the stage that failed is listed.
  if (failed || busyLabel) diagnostics.push({ term: t("阶段"), value: helperStageText(stage) });
  const reasonText = presentText(reason);
  if (reasonText) diagnostics.push({ term: t("原因"), value: reasonText });
  const attempts = attemptText(attempt, maxAttempts);
  if (attempts && !healthy && (failed || stage === "backoff" || (attempt ?? 0) > 1)) {
    diagnostics.push({ term: t("尝试次数"), value: attempts });
  }
  const deadlineText = presentText(deadline);
  if (deadlineText && !healthy && stage !== "fallback") diagnostics.push({ term: t("截止时间"), value: deadlineText });
  const operationText = presentText(operationId);
  if (operationText) diagnostics.push({ term: t("操作 ID"), value: operationText });
  const pathText = presentText(path);
  if (pathText) diagnostics.push({ term: t("路径"), value: pathText });
  const transportText = presentText(transport);
  if (transportText) diagnostics.push({ term: t("传输"), value: transportText });
  const showDiagnostics = diagnostics.length > 0 || showVersions;

  return (
    <section
      aria-labelledby={titleId}
      className="flex flex-col gap-3 px-4 py-3 text-xs text-neutral-300"
    >
      <h2 id={titleId} className="font-medium text-neutral-100">
        {t("持久终端组件")}
      </h2>

      {busyLabel && <p role="status" className="flex items-center gap-2 text-neutral-300"><IconLoader size={13} className="animate-spin" />{busyLabel}</p>}
      {!busyLabel && <p className={failed ? "text-red-300" : "text-neutral-300"} role={failed ? "alert" : "status"}>
        {statusText}
      </p>}
      {showDiagnostics && (
        // Healthy and in-progress stages keep the details folded; a failure opens them so the cause is visible.
        <details className="text-neutral-400" open={failed}>
          <summary tabIndex={0} className="cursor-pointer text-[11px]">{t("诊断详情")}</summary>
          <div className="mt-1 flex flex-col gap-2">
            {diagnostics.length > 0 && (
              <dl aria-label={t("后台操作状态")} className={`grid gap-1 sm:grid-cols-2 ${failed ? "text-red-300" : "text-neutral-300"}`}>
                {diagnostics.map((item) => <Definition key={item.term} term={item.term} value={item.value} />)}
              </dl>
            )}
            {showVersions && (
              <VersionComparison
                local={localVersion}
                running={runningVersion}
                compatibility={compatibility}
                update={update}
                failed={failed}
                deviceAgent={Boolean(deviceAgent)}
              />
            )}
          </div>
        </details>
      )}

      {showControls && (
        <div className="flex flex-col gap-2 border-t border-neutral-800/60 pt-2">
          {onRetryPersistent && (
            <p id={retryNoteId} className="text-neutral-500">
              {t("可重试安装持久终端组件。")}
            </p>
          )}
          {onContinueOrdinary && (
            <p id={ordinaryWarningId} className="text-[var(--nx-fg-warning)]">
              {restoreFailure
                ? t("将打开一个新的临时终端；原会话不会被恢复。")
                : t("临时终端在断开连接后结束，无法转到后台。")}
            </p>
          )}
          {onCancel && (
            <p id={cancelNoteId} className="text-neutral-500">
              {t("停止本次安装并保留当前连接。")}
            </p>
          )}
          <div className="flex flex-wrap gap-2">
            {onRetryPersistent && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={controlsDisabled}
                aria-describedby={retryNoteId}
                onClick={onRetryPersistent}
                onKeyDown={activateFromKeyboard}
              >
                {t("重试安装组件")}
              </button>
            )}
            {onContinueOrdinary && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={controlsDisabled}
                aria-describedby={ordinaryWarningId}
                onClick={onContinueOrdinary}
                onKeyDown={activateFromKeyboard}
              >
                {restoreFailure ? t("新建临时终端") : t("继续使用临时终端")}
              </button>
            )}
            {onCancel && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={controlsDisabled}
                aria-describedby={cancelNoteId}
                onClick={onCancel}
                onKeyDown={activateFromKeyboard}
              >
                {t("取消后台操作")}
              </button>
            )}
          </div>
        </div>
      )}

      {offlineTrust && (
        <section
          aria-label={t("信任离线组件文件")}
          className="flex flex-col gap-2 rounded border border-neutral-800/70 p-2"
        >
          <h3 className="font-medium text-neutral-200">{t("信任离线组件文件")}</h3>
          <p id={offlineTrustNoteId} className="text-[var(--nx-fg-warning)]">
            {t("只有核对 SHA-256 且协议兼容后才能信任；发布版本不同本身不代表不兼容。")}
          </p>
          <dl className="flex flex-col gap-1">
            <Definition term={t("文件")} value={textOrUnknown(offlineTrust.fileName)} />
            <Definition term="SHA-256" value={metadataText(offlineTrust.sha256)} />
            <Definition term={t("协议")} value={metadataText(offlineTrust.protocol)} />
          </dl>
          <p className="text-neutral-400">{offlineCompatibilityText(offlineCompatibility)}</p>
          {onConfirmOfflineTrust && (
            <div>
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={controlsDisabled || !canConfirmOfflineTrust}
                aria-describedby={offlineTrustNoteId}
                onClick={onConfirmOfflineTrust}
                onKeyDown={activateFromKeyboard}
              >
                {t("确认 SHA-256 并信任离线文件")}
              </button>
              {!canConfirmOfflineTrust && (
                <p className="mt-1 text-neutral-500">{t("SHA-256 或协议信息不足，不能确认信任。")}</p>
              )}
            </div>
          )}
        </section>
      )}

      {update && !plainCurrent && (
        <section
          aria-label={t("持久终端组件更新")}
          className="flex flex-col gap-2 rounded border border-neutral-800/70 p-2"
        >
          <h3 className="font-medium text-neutral-200">{t("持久终端组件更新")}</h3>
          <div role="status" aria-live="polite" aria-atomic="true">
            {update.status === "current" && <p>{t("持久终端组件已是最新版本。")}</p>}
            {update.status === "available" && <p>{t("持久终端组件有可用更新。")}</p>}
            {update.status === "deferred" && <p>{t("当前仍有进程运行，更新已延后。")}</p>}
            {update.status === "interrupted" && <p>{update.updated ? t("已中断运行中的进程并完成更新。") : t("活动进程已中断，尚未确认更新完成。")}</p>}
            {update.status === "updated" && !update.updated && <p>{t("持久终端组件已更新。")}</p>}
            {update.status === "rolled_back" && <p>{t("更新失败，已恢复为原版本。")}</p>}
            {update.status === "unknown" && (
              <p>
                {compatibility === "incompatible"
                  ? t("主机上运行的持久终端组件协议不兼容，NexTerm 不会自动替换它。{INCOMPATIBLE_REMEDY}", { INCOMPATIBLE_REMEDY })
                  : t("暂时无法确认更新状态。")}
              </p>
            )}
            {update.interrupted && update.status !== "interrupted" && <p>{t("已中断运行中的进程。")}</p>}
            {update.updated && update.status !== "interrupted" && <p>{t("持久终端组件已更新。")}</p>}
            {update.rolledBack && <p>{t("已恢复为更新前的版本；更新时结束的进程不会恢复。")}</p>}
            {update.detail && <details className="mt-1 text-neutral-400"><summary tabIndex={0} className="cursor-pointer">{t("更新详情")}</summary><p>{update.detail}</p></details>}
            {(update.status === "available" || update.status === "deferred") && <p id={updateNoteId} className="mt-1 text-[var(--nx-fg-warning)]">
              {t("更新会保留正在运行的终端；如需中断进程，会再次确认。")}
            </p>}
          </div>
          <div className="flex flex-wrap gap-2">
            {update.status === "available" && onUpdate && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={controlsDisabled}
                onClick={onUpdate}
                onKeyDown={activateFromKeyboard}
              >
                {t("更新组件")}
              </button>
            )}
            {(update.status === "available" || update.status === "deferred") && onDeferUpdate && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={controlsDisabled}
                onClick={onDeferUpdate}
                onKeyDown={activateFromKeyboard}
              >
                {t("稍后更新")}
              </button>
            )}
            {(update.status === "available" || update.status === "deferred") && onInterruptAndUpdate && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={controlsDisabled}
                aria-describedby={updateNoteId}
                onClick={onInterruptAndUpdate}
                onKeyDown={activateFromKeyboard}
              >
                {t("中断活动进程并更新")}
              </button>
            )}
          </div>
        </section>
      )}
    </section>
  );
}
