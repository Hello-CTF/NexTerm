import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { copyText } from "../../ui/clipboard";
import { IconLoader } from "../../ui/icons";
import { t, translateMessage } from "../../i18n";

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
  /** Why a deferred update did not go ahead; absent when the cause is not classified. */
  deferReason?: "busy" | "busy_over_agreed" | "locked" | "unverifiable" | null;
  /** Sessions and background commands the component ran; numbers only when activityKnown is true. */
  activeSessions?: number | null;
  activeExec?: number | null;
  activityKnown?: boolean | null;
}

// helperDeferText says why an update was postponed, for the dialog and for the toast that reports it.
export function helperDeferText(update: HelperUpdatePresentation): string {
  switch (update.deferReason) {
    case "busy": {
      if (update.activityKnown === true && typeof update.activeSessions === "number" && typeof update.activeExec === "number") {
        return t("{sessions} and {commands} still run in the component on this host, so the update was postponed until they end.", {
          sessions: t("{count} sessions", { count: update.activeSessions }),
          commands: t("{count} background commands", { count: update.activeExec }),
        });
      }
      return t("Sessions or background commands still run in the component on this host, so the update was postponed until they end.");
    }
    case "busy_over_agreed":
      return t("More sessions run on this host than you agreed to end, so the update was postponed. Check the new count before interrupting them.");
    case "locked":
      return t("Another update of this host's persistent terminal component is in progress, or an earlier one did not finish, so the update was postponed. An unfinished update stops blocking after 20 minutes.");
    case "unverifiable":
      return t("The persistent terminal component running on this host cannot be verified, so it is not replaced automatically. See the update details.");
    default:
      return t("The update was postponed");
  }
}

// Interrupting running processes helps only when they are what holds the update back.
export function helperUpdateInterruptible(update: HelperUpdatePresentation): boolean {
  return update.status === "available" || (update.status === "deferred" && update.deferReason !== "locked" && update.deferReason !== "unverifiable");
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
  /** A component that runs on the host but answers on no endpoint. */
  unreachable?: HelperUnreachablePresentation | null;
  onEndUnreachable?: () => void;
}

export interface HelperUnreachablePresentation {
  reason: string;
  /** Names the sessions ending it ends, e.g. "2 sessions" or "Sessions of unknown number". */
  sessions: string;
}

const STAGE_LABELS = new Map<string, string>([
  ["discover", t("Detect remote environment")],
  ["probe", t("Find existing persistent terminal component")],
  ["cache", t("Check persistent terminal component cache")],
  ["upload", t("Upload persistent terminal component")],
  ["verify", t("Verify persistent terminal component")],
  ["start", t("Start persistent terminal component")],
  ["ready", t("Persistent terminal ready")],
  ["backoff", t("The connection failed for now; retrying")],
  ["install_update", t("Preparing the persistent terminal component update")],
  ["deferred", t("The update was postponed")],
  ["switch", t("Switch persistent terminal component")],
  ["updated", t("Persistent terminal component updated")],
  ["fallback", t("The persistent terminal component runs from a temporary directory")],
  ["fallback_skipped", t("Skipped an unsafe temporary directory")],
  ["failed", t("Persistent terminal component operation failed")],
  ["update", t("Update persistent terminal component")],
  ["rollback", t("Roll back persistent terminal component")],
]);

export function helperStageText(stage: string): string {
  const value = stage.trim();
  return STAGE_LABELS.get(value) ?? (value || t("Unknown"));
}

// Stages where the helper is up and nothing is pending: attempt counters and deadlines no longer mean anything.
const HEALTHY_STAGES = new Set(["ready", "updated"]);

function textOrUnknown(value: string | null | undefined): string {
  return value?.trim() || t("Unknown");
}

function metadataText(value: string | number | null | undefined): string {
  if (typeof value === "number") return Number.isFinite(value) ? String(value) : t("Unknown");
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
      return t("Protocol compatible; a different release version does not prevent continuing.");
    case "incompatible":
      return t("Protocol incompatible; the running component will not be replaced automatically.");
    case "unknown":
      return t("Compatibility is unknown, so it cannot be assumed safe to continue.");
  }
}

type VersionField = "release" | "commit" | "protocol" | "sha256";

const VERSION_FIELDS: readonly { key: VersionField; label: string }[] = [
  { key: "release", label: t("Release version") },
  { key: "commit", label: t("Commit") },
  { key: "protocol", label: t("Protocol") },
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
  if (release) parts.push(t("Version {replace}", { replace: release.replace(/^v/i, "") }));
  if (commit) parts.push(t("Commit {value}", { value: shortCommit(commit) }));
  if (protocol) parts.push(t("Protocol {protocol}", { protocol }));
  return parts.join(" · ") || t("Component version");
}

// An incompatible helper is never replaced by the app, so the only way past it is to stop it on the host.
const INCOMPATIBLE_REMEDY =
  t("You can manually end the old persistent terminal component process on the host (terminal sessions running in it end with it), then reconnect, and NexTerm installs the new component.");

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
      const updateAvailable = update?.status === "available" || update?.status === "deferred";
      if (failed) return updateAvailable ? t("Protocol compatible; an update is available.") : t("Protocol compatible.");
      return updateAvailable ? t("Protocol compatible; you can keep using it, and an update is available.") : t("Protocol compatible; you can keep using it.");
    }
    case "incompatible": {
      const localProtocol = versionValue(local, "protocol");
      const runningProtocol = versionValue(running, "protocol");
      return localProtocol && runningProtocol
        ? t("Protocol incompatible (local {localProtocol}, host {runningProtocol}): NexTerm cannot use the persistent terminal component running on the host and will not replace it automatically, so persistent terminals are unavailable for now. {remedy}", { localProtocol, runningProtocol, remedy: INCOMPATIBLE_REMEDY })
        : t("Protocol incompatible: NexTerm cannot use the persistent terminal component running on the host and will not replace it automatically, so persistent terminals are unavailable for now. {remedy}", { remedy: INCOMPATIBLE_REMEDY });
    }
    case "unknown":
      return t("Cannot confirm compatibility, so it cannot be assumed safe to continue.");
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
        aria-label={t("Copy {name}", { name })}
        onClick={() => {
          setState("idle");
          copyText(value).then(() => show("copied"), () => show("failed"));
        }}
      >
        {state === "copied" ? t("Copied") : state === "failed" ? t("Copy failed") : t("Copy")}
      </button>
      <span role="status" aria-live="polite" className="nx-sr-only">
        {state === "copied" ? t("Copied {name}", { name }) : state === "failed" ? t("Failed to copy {name}", { name }) : ""}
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
    <section aria-label={t("Component version")} className="flex flex-col gap-1">
      <p className="text-neutral-300">{t("{value} (local matches host)", { value: versionSummary(version) })}</p>
      {(commit || sha256) && (
        <details>
          <summary tabIndex={0} className="cursor-pointer text-[11px] text-neutral-500">{t("Full commit and SHA-256")}</summary>
          <dl className="mt-1 flex flex-col gap-1">
            {commit && <CopyValue term={t("Commit")} value={commit} />}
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
        <p className="mt-1 text-neutral-500">{t("Cannot confirm (not provided or cannot be verified).")}</p>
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
                <span data-value className={copyable ? "min-w-0 break-all font-mono" : "min-w-0 break-words"}>{value ?? t("Not provided")}</span>
                {differs && <span className="nx-badge nx-badge-amber">{t("Different")}</span>}
                {copyable && <CopyButton name={t("{term} of {label}", { label, term })} value={value} />}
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
          <VersionSection label={deviceAgent ? t("This NexTerm version") : t("Built-in version on this computer")} version={local} other={running} />
          <VersionSection label={deviceAgent ? t("Device agent version") : t("Version running on the host")} version={running} other={local} />
        </div>
      ) : (
        <p className="text-neutral-500">{t("The component versions on this device and on the host cannot be confirmed.")}</p>
      )}
      <p className="text-neutral-400">
        <span className="font-medium">{t("Compatibility:")}</span>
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
  unreachable,
  onEndUnreachable,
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
    ? t("Persistent terminal temporarily unavailable")
    : `${helperStageText(stage)}${plainCurrent ? t(", component is already up to date") : ""}`;

  // Diagnostics list only what applies to this stage: no placeholders for values that do not exist yet or any more.
  const diagnostics: { term: string; value: string }[] = [];
  // The status line already names a non-failed stage; a failure replaces it, so the stage that failed is listed.
  if (failed || busyLabel) diagnostics.push({ term: t("Stage"), value: helperStageText(stage) });
  const reasonText = presentText(reason);
  if (reasonText) diagnostics.push({ term: t("Reason"), value: reasonText });
  const attempts = attemptText(attempt, maxAttempts);
  if (attempts && !healthy && (failed || stage === "backoff" || (attempt ?? 0) > 1)) {
    diagnostics.push({ term: t("Attempts"), value: attempts });
  }
  const deadlineText = presentText(deadline);
  if (deadlineText && !healthy && stage !== "fallback" && stage !== "fallback_skipped") diagnostics.push({ term: t("Deadline"), value: deadlineText });
  const operationText = presentText(operationId);
  if (operationText) diagnostics.push({ term: t("Operation ID"), value: operationText });
  const pathText = presentText(path);
  if (pathText) diagnostics.push({ term: t("Path"), value: pathText });
  const transportText = presentText(transport);
  if (transportText) diagnostics.push({ term: t("Transfers"), value: transportText });
  const showDiagnostics = diagnostics.length > 0 || showVersions;

  return (
    <section
      aria-labelledby={titleId}
      className="flex flex-col gap-3 px-4 py-3 text-xs text-neutral-300"
    >
      <h2 id={titleId} className="font-medium text-neutral-100">
        {t("Persistent terminal component")}
      </h2>

      {busyLabel && <p role="status" className="flex items-center gap-2 text-neutral-300"><IconLoader size={13} className="animate-spin" />{busyLabel}</p>}
      {!busyLabel && <p className={failed ? "text-red-300" : "text-neutral-300"} role={failed ? "alert" : "status"}>
        {statusText}
      </p>}
      {showDiagnostics && (
        // Healthy and in-progress stages keep the details folded; a failure opens them so the cause is visible.
        <details className="text-neutral-400" open={failed}>
          <summary tabIndex={0} className="cursor-pointer text-[11px]">{t("Diagnostic details")}</summary>
          <div className="mt-1 flex flex-col gap-2">
            {diagnostics.length > 0 && (
              <dl aria-label={t("Background operation status")} className={`grid gap-1 sm:grid-cols-2 ${failed ? "text-red-300" : "text-neutral-300"}`}>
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
              {t("You can retry installing the persistent terminal component.")}
            </p>
          )}
          {onContinueOrdinary && (
            <p id={ordinaryWarningId} className="text-[var(--nx-fg-warning)]">
              {restoreFailure
                ? t("A new temporary terminal will open; the original session will not be restored.")
                : t("A temporary terminal ends when disconnected and cannot be moved to the background.")}
            </p>
          )}
          {onCancel && (
            <p id={cancelNoteId} className="text-neutral-500">
              {t("Stop this installation and keep the current connection.")}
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
                {t("Retry installing the component")}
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
                {restoreFailure ? t("New temporary terminal") : t("Keep using the temporary terminal")}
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
                {t("Cancel background operation")}
              </button>
            )}
          </div>
        </div>
      )}

      {offlineTrust && (
        <section
          aria-label={t("Trust offline component file")}
          className="flex flex-col gap-2 rounded border border-neutral-800/70 p-2"
        >
          <h3 className="font-medium text-neutral-200">{t("Trust offline component file")}</h3>
          <p id={offlineTrustNoteId} className="text-[var(--nx-fg-warning)]">
            {t("Trust is allowed only after the SHA-256 is verified and the protocol is compatible; a different release version does not by itself mean incompatibility.")}
          </p>
          <dl className="flex flex-col gap-1">
            <Definition term={t("Files")} value={textOrUnknown(offlineTrust.fileName)} />
            <Definition term="SHA-256" value={metadataText(offlineTrust.sha256)} />
            <Definition term={t("Protocol")} value={metadataText(offlineTrust.protocol)} />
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
                {t("Confirm SHA-256 and trust the offline file")}
              </button>
              {!canConfirmOfflineTrust && (
                <p className="mt-1 text-neutral-500">{t("There is not enough SHA-256 or protocol information to confirm trust.")}</p>
              )}
            </div>
          )}
        </section>
      )}

      {update && !plainCurrent && (
        <section
          aria-label={t("Persistent terminal component update")}
          className="flex flex-col gap-2 rounded border border-neutral-800/70 p-2"
        >
          <h3 className="font-medium text-neutral-200">{t("Persistent terminal component update")}</h3>
          <div role="status" aria-live="polite" aria-atomic="true">
            {update.status === "current" && <p>{t("The persistent terminal component is up to date.")}</p>}
            {update.status === "available" && <p>{t("An update is available for the persistent terminal component.")}</p>}
            {update.status === "deferred" && <p>{helperDeferText(update)}</p>}
            {update.status === "interrupted" && <p>{update.updated ? t("Interrupted the running processes and completed the update.") : t("Active processes were interrupted, and the update has not been confirmed as complete.")}</p>}
            {update.status === "updated" && !update.updated && <p>{t("The persistent terminal component was updated.")}</p>}
            {update.status === "rolled_back" && <p>{t("The update failed and the original version was restored.")}</p>}
            {update.status === "unknown" && (
              <p>
                {compatibility === "incompatible"
                  ? t("The persistent terminal component running on the host uses an incompatible protocol, and NexTerm will not replace it automatically. {INCOMPATIBLE_REMEDY}", { INCOMPATIBLE_REMEDY })
                  : t("Cannot confirm the update status right now.")}
              </p>
            )}
            {update.interrupted && update.status !== "interrupted" && <p>{t("The running process was interrupted.")}</p>}
            {update.updated && update.status !== "interrupted" && <p>{t("The persistent terminal component was updated.")}</p>}
            {update.rolledBack && <p>{t("Restored the pre-update version; processes that ended during the update are not restored.")}</p>}
            {update.detail && <details className="mt-1 text-neutral-400"><summary tabIndex={0} className="cursor-pointer">{t("Update details")}</summary><p>{translateMessage(update.detail)}</p></details>}
            {helperUpdateInterruptible(update) && <p id={updateNoteId} className="mt-1 text-[var(--nx-fg-warning)]">
              {t("Updating keeps running terminals. If processes must be interrupted, you will be asked to confirm again.")}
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
                {t("Update component")}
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
                {t("Update later")}
              </button>
            )}
            {helperUpdateInterruptible(update) && onInterruptAndUpdate && (
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={controlsDisabled}
                aria-describedby={updateNoteId}
                onClick={onInterruptAndUpdate}
                onKeyDown={activateFromKeyboard}
              >
                {t("Interrupt active processes and update")}
              </button>
            )}
          </div>
        </section>
      )}
      {unreachable && (
        <section
          aria-label={t("Unreachable persistent terminal component")}
          className="flex flex-col gap-2 rounded border border-neutral-800/70 p-2"
        >
          <h3 className="font-medium text-neutral-200">{t("Unreachable persistent terminal component")}</h3>
          <p role="status">{translateMessage(unreachable.reason)}</p>
          {onEndUnreachable && (
            <div className="flex flex-wrap gap-2">
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-sm"
                disabled={controlsDisabled}
                onClick={onEndUnreachable}
                onKeyDown={activateFromKeyboard}
              >
                {t("End unreachable persistent terminal component (ends {value})", { value: unreachable.sessions })}
              </button>
            </div>
          )}
        </section>
      )}
    </section>
  );
}
