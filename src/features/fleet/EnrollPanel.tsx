// Guided device enrollment panel: pick a platform, copy one command, then watch for the new device to appear.
// State that must survive closing the panel (the issued code and the device list baseline) is owned by DevicesView;
// this component only renders it and drives the 3s polling while the code is still waiting to be used.

import { useEffect, useRef, useState, type ReactNode } from "react";
import type { FleetBaseURLEntry, FleetDevice } from "../../ipc/fleetApi";
import { isWindows } from "../../app/platform";
import { copyText as copyToClipboard } from "../../ui/clipboard";
import { Select } from "../../ui/Select";
import { IconCheckCircle, IconCopy, IconPlus, IconRefresh, IconTerminal, IconXCircle } from "../../ui/icons";
import { oneLineInstallCommand, oneLineInstallCommandWindows } from "./installCommand";
import { t } from "../../i18n";

export interface IssuedEnrollCode {
  code: string;
  expiresAt: number;
  // Device IDs that already existed when the code was issued; any other active device counts as newly enrolled.
  baselineIds: string[];
}

export const ENROLL_TTL_OPTIONS = [
  { label: t("5 minutes"), ms: 5 * 60_000 },
  { label: t("15 minutes"), ms: 15 * 60_000 },
  { label: t("1 hour"), ms: 60 * 60_000 },
];

const POLL_INTERVAL_MS = 3000;
const CLOCK_INTERVAL_MS = 5000;
const COPIED_FEEDBACK_MS = 2000;

type Platform = "unix" | "windows";

interface CommandRow {
  key: string;
  command: string;
  label: string;
  what: string;
}

export interface EnrollPanelProps {
  baseUrls: FleetBaseURLEntry[];
  baseUrlsStatus: "loading" | "error" | "ready";
  isAdmin: boolean;
  // null when /healthz gave no usable release version: one-line commands are then unavailable.
  serverVersion: string | null;
  devices: FleetDevice[] | null;
  issued: IssuedEnrollCode | null;
  issuing: boolean;
  issueError: string | null;
  ttlMs: number;
  onTtlChange: (ms: number) => void;
  onIssue: () => void;
  onClose: () => void;
  onPoll: () => void;
  onOpenWorkspace: (device: FleetDevice) => void;
  onJumpBaseUrls: () => void;
  onLayoutChange: () => void;
  isOnline: (device: FleetDevice) => boolean;
  outdatedNote: (device: FleetDevice) => string | null;
  manualRows: (code: string) => { enroll: CommandRow[]; install: CommandRow };
}

export function expiryText(expiresAt: number, now: number): string {
  const ms = expiresAt - now;
  if (ms <= 0) return t("Enrollment code expired");
  const minutes = Math.ceil(ms / 60_000);
  if (minutes <= 1) return t("Enrollment code expires in less than 1 minute");
  return t("Enrollment code expires in {minutes} minutes", { minutes });
}

function defaultPlatform(): Platform {
  return isWindows() ? "windows" : "unix";
}

export function EnrollPanel(props: EnrollPanelProps) {
  const {
    baseUrls,
    baseUrlsStatus,
    isAdmin,
    serverVersion,
    devices,
    issued,
    issuing,
    issueError,
    ttlMs,
    onTtlChange,
    onIssue,
    onClose,
    onPoll,
    onOpenWorkspace,
    onJumpBaseUrls,
    onLayoutChange,
    isOnline,
    outdatedNote,
    manualRows,
  } = props;
  const [platform, setPlatform] = useState<Platform>(defaultPlatform);
  const [now, setNow] = useState(() => Date.now());
  const [copied, setCopied] = useState<string | null>(null);
  const [copyFailed, setCopyFailed] = useState(false);
  // The raw code and manual commands are only mounted while the disclosure is open.
  const [manualOpen, setManualOpen] = useState(false);
  const copyTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const headingRef = useRef<HTMLHeadingElement>(null);

  const expired = issued !== null && issued.expiresAt <= now;
  const baseline = issued ? new Set(issued.baselineIds) : null;
  const joined =
    issued && baseline && devices ? (devices.find((d) => d.revoked_at === 0 && !baseline.has(d.id)) ?? null) : null;
  const waiting = issued !== null && !expired && joined === null;

  useEffect(() => {
    headingRef.current?.focus({ preventScroll: true });
  }, []);

  useEffect(() => () => clearTimeout(copyTimer.current), []);

  // Wall clock for the expiry countdown; it only runs while an unexpired code exists.
  useEffect(() => {
    if (!issued || issued.expiresAt <= Date.now()) return;
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), CLOCK_INTERVAL_MS);
    return () => clearInterval(timer);
  }, [issued]);

  // Poll the device list while waiting; hidden tabs skip the request and refresh once when they become visible again.
  useEffect(() => {
    if (!waiting) return;
    const tick = () => {
      if (document.visibilityState === "visible") onPoll();
    };
    const timer = setInterval(tick, POLL_INTERVAL_MS);
    document.addEventListener("visibilitychange", tick);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", tick);
    };
  }, [waiting, onPoll]);

  const copy = (key: string, text: string) => {
    void copyToClipboard(text)
      .then(() => {
        setCopyFailed(false);
        setCopied(key);
        clearTimeout(copyTimer.current);
        copyTimer.current = setTimeout(() => setCopied(null), COPIED_FEEDBACK_MS);
      })
      .catch(() => {
        setCopied(null);
        setCopyFailed(true);
      });
  };

  const codeBox = (command: string) => (
    <code
      className="nx-code block max-w-full overflow-x-auto whitespace-pre px-2 py-1.5 font-mono text-[11.5px]"
      tabIndex={0}
      aria-label={t("Install command")}
    >
      {command}
    </code>
  );

  const smallRow = (row: CommandRow) => (
    <div key={row.key} className="flex flex-col gap-1">
      <div className="text-[11.5px] text-neutral-400">{row.label}</div>
      <div className="flex min-w-0 items-start gap-2">
        <code
          className="nx-code min-w-0 flex-1 overflow-x-auto whitespace-pre px-2 py-1 font-mono text-[11.5px]"
          tabIndex={0}
        >
          {row.command}
        </code>
        <button
          type="button"
          className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
          aria-label={t("Copy {what}", { what: row.what })}
          onClick={() => copy(row.key, row.command)}
        >
          <IconCopy size={11} />
          {copied === row.key ? t("Copied") : t("Copy")}
        </button>
      </div>
    </div>
  );

  const entryRows = (entry: FleetBaseURLEntry, code: string): CommandRow[] => {
    if (!serverVersion) return [];
    const insecure = Boolean(entry.insecure);
    return [
      {
        key: `unix:${entry.url}`,
        label: `${entry.url} - macOS / Linux`,
        what: t("macOS / Linux install command for {url}", { url: entry.url }),
        command: oneLineInstallCommand(entry.url, insecure, code, serverVersion),
      },
      {
        key: `win:${entry.url}`,
        label: `${entry.url} - Windows`,
        what: t("Windows install command for {url}", { url: entry.url }),
        command: oneLineInstallCommandWindows(entry.url, insecure, code, serverVersion),
      },
    ];
  };

  let body: ReactNode;
  if (baseUrlsStatus === "loading") {
    body = <p className="nx-hint">{t("Reading enrollment address…")}</p>;
  } else if (baseUrlsStatus === "error") {
    body = <p className="nx-hint text-amber-300">{t("Cannot read the enrollment address, so an enrollment code cannot be generated yet. Try again in the enrollment address section below.")}</p>;
  } else if (baseUrls.length === 0) {
    body = (
      <div className="flex flex-wrap items-center gap-2 text-[12px] text-amber-300">
        {isAdmin ? (
          <>
            <span>{t("No enrollment address is configured, so devices cannot enroll. Configure an enrollment address first, then generate an enrollment code.")}</span>
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm shrink-0" onClick={onJumpBaseUrls}>
              {t("Configure enrollment address")}
            </button>
          </>
        ) : (
          <span>{t("No enrollment address is configured, so new devices cannot enroll. Ask a super administrator to configure one.")}</span>
        )}
      </div>
    );
  } else if (!issued) {
    body = issueError ? (
      <div className="nx-alert nx-alert-danger flex flex-wrap items-center gap-2" role="alert">
        <IconXCircle size={13} className="shrink-0" />
        <span className="min-w-0 flex-1 break-words">{t("Failed to generate the enrollment code: {issueError}. Check your network and try again.", { issueError })}</span>
        <button type="button" className="nx-btn nx-btn-outline nx-btn-sm shrink-0" disabled={issuing} onClick={onIssue}>
          {t("Retry")}
        </button>
      </div>
    ) : (
      <p className="nx-hint" role="status">
        {t("Generating enrollment code…")}
      </p>
    );
  } else if (joined) {
    const online = isOnline(joined);
    const canOpen = online && joined.agent?.terminal_enabled !== false;
    const note = outdatedNote(joined);
    body = (
      <div className="flex flex-col gap-2">
        <div className="flex items-center gap-2 text-[13px] text-green-300" role="status" aria-live="polite">
          <IconCheckCircle size={14} className="shrink-0" />
          <span className="min-w-0 break-all">{t("Enrolled: {name}", { name: joined.name })}</span>
        </div>
        {!canOpen && (
          <p className="nx-hint">{online ? t("Remote terminal is turned off for this device. Turn it on to open its workspace.") : t("The device is starting. You can open its workspace once it is online.")}</p>
        )}
        {issueError && (
          <p className="text-[12px] text-red-300" role="alert">
            {t("Failed to generate the enrollment code: {issueError}. Please try again.", { issueError })}
          </p>
        )}
        {note && (
          <p className="nx-hint" role="note">
            {note}
          </p>
        )}
        <div className="flex flex-wrap items-center gap-2">
          <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" disabled={!canOpen} onClick={() => onOpenWorkspace(joined)}>
            <IconTerminal size={12} />
            {t("Open workspace")}
          </button>
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={issuing} onClick={onIssue}>
            <IconPlus size={12} />
            {t("Enroll another")}
          </button>
        </div>
      </div>
    );
  } else if (expired) {
    body = (
      <div className="flex flex-col gap-2">
        <div className="flex items-center gap-2 text-[13px] text-amber-300" role="status" aria-live="polite">
          <IconXCircle size={14} className="shrink-0" />
          <span>{t("Enrollment code expired")}</span>
        </div>
        <p className="nx-hint">{t("The enrollment code can no longer be used after it expires. Generate a new one and use the new command.")}</p>
        {issueError && (
          <p className="text-[12px] text-red-300" role="alert">
            {t("Failed to generate the enrollment code: {issueError}. Please try again.", { issueError })}
          </p>
        )}
        <div>
          <button type="button" className="nx-btn nx-btn-primary nx-btn-sm" disabled={issuing} onClick={onIssue}>
            <IconRefresh size={12} className={issuing ? "animate-spin" : ""} />
            {issuing ? t("Generating…") : t("Regenerate")}
          </button>
        </div>
      </div>
    );
  } else {
    const main = entryRows(baseUrls[0], issued.code);
    const active = platform === "windows" ? main[1] : main[0];
    const manual = manualRows(issued.code);
    const others = baseUrls.slice(1).flatMap((entry) => entryRows(entry, issued.code));
    body = (
      <div className="flex flex-col gap-3">
        {active ? (
          <div className="flex flex-col gap-2">
            <div role="group" aria-label={t("Target device OS")} className="flex flex-wrap items-center gap-2">
              {(
                [
                  ["unix", "macOS / Linux"],
                  ["windows", "Windows"],
                ] as const
              ).map(([value, label]) => (
                <button
                  key={value}
                  type="button"
                  aria-pressed={platform === value}
                  className={`nx-btn nx-btn-sm ${platform === value ? "nx-btn-primary" : "nx-btn-outline"}`}
                  onClick={() => setPlatform(value)}
                >
                  {label}
                </button>
              ))}
            </div>
            {codeBox(active.command)}
            <div className="flex flex-wrap items-center gap-2">
              <button
                type="button"
                className="nx-btn nx-btn-outline nx-btn-sm"
                aria-label={copied === "main" ? t("Install command copied") : t("Copy command")}
                onClick={() => copy("main", active.command)}
              >
                <IconCopy size={12} />
                {copied === "main" ? t("Copied") : t("Copy command")}
              </button>
              <span className="text-[12px] text-neutral-300">
                {platform === "windows"
                  ? t("Run in PowerShell on the target device; administrator rights are not needed.")
                  : t("Run as a regular user on the target device; administrator rights are not needed, and running as root is rejected.")}
              </span>
            </div>
          </div>
        ) : (
          <p className="nx-hint text-amber-300">
            {t("Cannot read the server version, so the one-line command is unavailable. Expand \"Manual enrollment\" and run the command on a device where nexterm-agent is installed.")}
          </p>
        )}
        <p className="nx-hint text-[11.5px]">{t("An enrollment code can be used only once, and the device credential is stored only on the device.")}</p>
        <div className="flex flex-col gap-1">
          <div className="flex flex-wrap items-center gap-2" role="status" aria-live="polite">
            <IconRefresh size={12} className="shrink-0 animate-spin text-neutral-400" aria-hidden="true" />
            <span className="text-[13px] text-neutral-100">{t("Waiting for the device to enroll…")}</span>
          </div>
          <div className="text-[11.5px] text-neutral-400">{expiryText(issued.expiresAt, now)}</div>
        </div>
        <details
          className="rounded border border-neutral-800/70 px-2 py-1.5"
          open={!active || undefined}
          onToggle={(e) => {
            setManualOpen(e.currentTarget.open);
            onLayoutChange();
          }}
        >
          <summary className="cursor-pointer text-[12px] text-neutral-300">{t("Manual enrollment")}</summary>
          {(manualOpen || !active) && (
          <div className="mt-2 flex flex-col gap-2">
            <div className="text-[11.5px] text-neutral-400">{t("Enrollment code")}</div>
            <div className="flex min-w-0 items-start gap-2">
              <code className="nx-code min-w-0 flex-1 overflow-x-auto whitespace-pre px-2 py-1 font-mono text-[12px]" tabIndex={0}>
                {issued.code}
              </code>
              <button
                type="button"
                className="nx-btn nx-btn-ghost nx-btn-xs shrink-0"
                aria-label={t("Copy enrollment code")}
                onClick={() => copy("code", issued.code)}
              >
                <IconCopy size={11} />
                {copied === "code" ? t("Copied") : t("Copy")}
              </button>
            </div>
            <div className="text-[11.5px] text-neutral-400">{t("Server address")}</div>
            <code className="nx-code block max-w-full overflow-x-auto whitespace-pre px-2 py-1 font-mono text-[12px]" tabIndex={0}>
              {baseUrls[0].url}
            </code>
            <div className="text-[11.5px] text-neutral-400">{t("If nexterm-agent is already installed on the device, run these two commands in order:")}</div>
            {[...manual.enroll.slice(0, 1), manual.install].map(smallRow)}
          </div>
          )}
        </details>
        <details className="rounded border border-neutral-800/70 px-2 py-1.5" onToggle={onLayoutChange}>
          <summary className="cursor-pointer text-[12px] text-neutral-300">{t("More options")}</summary>
          <div className="mt-2 flex flex-col gap-2">
            <div className="flex flex-wrap items-center gap-2 text-[11.5px] text-neutral-400">
              <span>{t("New enrollment code validity")}</span>
              <Select
                className="w-[120px] shrink-0"
                value={String(ttlMs)}
                ariaLabel={t("Enrollment code validity")}
                onChange={(value) => onTtlChange(Number(value))}
                options={ENROLL_TTL_OPTIONS.map((o) => ({ value: String(o.ms), label: o.label }))}
              />
              <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={issuing} onClick={onIssue}>
                {t("Regenerate")}
              </button>
            </div>
            {others.length > 0 && (
              <>
                <div className="text-[11.5px] text-neutral-400">{t("Fallback enrollment addresses are listed in configured order; the first reachable address is the enrollment point:")}</div>
                {others.map(smallRow)}
              </>
            )}
            {manual.enroll.length > 1 && (
              <>
                <div className="text-[11.5px] text-neutral-400">{t("Manual enrollment command for the fallback address:")}</div>
                {manual.enroll.slice(1).map(smallRow)}
              </>
            )}
            <div className="text-[11.5px] text-neutral-400">
              {t("The install command registers a device agent service that starts automatically at user sign-in (systemd --user on Linux, launchd on macOS, Scheduled Tasks on Windows). The data directory is optional and defaults to ~/.local/share/NexTerm (%LOCALAPPDATA%\\NexTerm on Windows); set it with the NEXTERM_DATA_DIR environment variable or --data-dir.")}
            </div>
          </div>
        </details>
      </div>
    );
  }

  return (
    <section
      className="nx-card"
      aria-labelledby="enroll-panel-title"
      onKeyDown={(e) => {
        if (e.key === "Escape") onClose();
      }}
    >
      <div className="mb-2 flex flex-wrap items-center gap-2">
        <IconPlus size={15} className="text-neutral-400" />
        <h2 id="enroll-panel-title" ref={headingRef} tabIndex={-1} className="nx-card-title m-0 outline-none">
          {t("Enroll a new device")}
        </h2>
        <div className="nx-spacer" />
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={onClose}>
          {t("Close")}
        </button>
      </div>
      {body}
      {copyFailed && (
        <p className="mt-2 text-[12px] text-red-300" role="alert">
          {t("Copy failed. Select the command and copy it manually.")}
        </p>
      )}
    </section>
  );
}
