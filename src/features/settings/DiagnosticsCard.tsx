import { useCallback, useEffect, useRef, useState } from "react";
import { diagnosticsApi, type DiagnosticsCapture, type DiagnosticsStatus } from "../../ipc/diagnosticsApi";
import { toAppError } from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import { announceMobileSave, ask, canShareNative, discardStaged, finishSave, isNativeMobileShell, pickSavePath, shareMobileTarget } from "../../ui/dialogs";
import { copyText } from "../../ui/clipboard";
import { formatBytes, formatClock, formatTimestamp } from "../../ui/format";
import { IconActivity, IconArchive, IconCopy, IconDownload, IconFolderOpen, IconLoader, IconShare, IconStop, IconTrash } from "../../ui/icons";
import { t } from "../../i18n";
import { labeled } from "../../ui/listText";

export function DiagnosticsCard() {
  const [status, setStatus] = useState<DiagnosticsStatus | null>(null);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // task names the running action in words; notice reports the last result.
  const [task, setTask] = useState<{ label: string; name?: string } | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const busy = task !== null;
  const [packed, setPacked] = useState<Record<string, string>>({});
  const mounted = useRef(true);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const fail = useCallback((e: unknown) => {
    if (!mounted.current) return;
    if (toAppError(e).code === "forbidden") {
      setForbidden(true);
      return;
    }
    setError(describeError(e));
  }, []);

  useEffect(() => {
    void (async () => {
      try {
        const next = await diagnosticsApi.status();
        if (mounted.current) setStatus(next);
      } catch (e) {
        fail(e);
      }
    })();
  }, [fail]);

  // run keeps one action in flight, names it while it runs and reports the result.
  const run = async (label: string, name: string | undefined, action: () => Promise<string | void>) => {
    if (task) return;
    setTask({ label, name });
    setError(null);
    setNotice(null);
    try {
      const done = await action();
      if (mounted.current && done) setNotice(done);
    } catch (e) {
      fail(e);
    } finally {
      if (mounted.current) setTask(null);
    }
  };

  const toggle = (armed: boolean) =>
    run(armed ? t("Turning on debug mode…") : t("Turning off debug mode…"), undefined, async () => {
      const next = await diagnosticsApi.arm(armed);
      if (mounted.current) setStatus(next);
      return armed ? t("Enabled. Restart the app to start recording (once only).") : t("Canceled. Debug information will not be recorded at the next launch.");
    });

  const openFolder = async (path: string) => {
    setError(null);
    try {
      await diagnosticsApi.openFolder(path);
    } catch (e) {
      fail(e);
    }
  };

  const revealArchive = async (path: string) => {
    setError(null);
    try {
      await diagnosticsApi.revealArchive(path);
    } catch (e) {
      fail(e);
    }
  };

  const copyPath = async (path: string) => {
    setError(null);
    try {
      await copyText(path);
      setNotice(t("Path copied."));
    } catch (e) {
      fail(e);
    }
  };

  const pack = (capture: DiagnosticsCapture) =>
    run(t("Packing…"), capture.name, async () => {
      let result = await diagnosticsApi.pack(capture.path);
      if (!result.path) {
        const question = t("The names of your assets, groups and accounts could not be read, so nothing was packaged. The archive could show these names.\n\nPackage without masking them?");
        if (!(await ask(question, { kind: "warning" }))) return t("Not packaged. Try again later.");
        result = await diagnosticsApi.pack(capture.path, true);
      }
      const gap = result.namesMissing ? " " + t("The names of your assets, groups and accounts are not masked in it.") : "";
      if (mounted.current) setPacked((prev) => ({ ...prev, [capture.name]: result.path }));
      const next = await diagnosticsApi.status();
      if (mounted.current) setStatus(next);
      if (result.recording) {
        return t("Packed up to {time}: {path}. Recording continues; package again to include what happens later.", {
          time: formatClock(result.untilMs),
          path: result.path,
        }) + gap;
      }
      return t("Packed {name}: {path}", { name: capture.name, path: result.path }) + gap;
    });

  const stop = () =>
    run(t("Stopping the debug recording…"), undefined, async () => {
      const next = await diagnosticsApi.stop();
      if (mounted.current) setStatus(next);
      return t("The debug recording has stopped. You can package it now.");
    });

  // A phone, a tablet and the browser have no folder to open, so the archive is handed over as a download.
  const saveArchive = (name: string, archive: string) =>
    run(t("Saving…"), name, async () => {
      const fileName = `nexterm-debug-${name}.zip`;
      const target = await pickSavePath(fileName);
      if (!target) return;
      try {
        await diagnosticsApi.saveArchive(archive, target);
      } catch (e) {
        void discardStaged(target);
        throw e;
      }
      if (isNativeMobileShell()) {
        await announceMobileSave(target, fileName);
        return;
      }
      const saved = await finishSave(target, fileName);
      return saved ? t("Saved to {path}", { path: saved }) : undefined;
    });

  const shareArchive = (name: string, archive: string) =>
    run(t("Saving…"), name, async () => {
      const fileName = `nexterm-debug-${name}.zip`;
      const target = await pickSavePath(fileName);
      if (!target) return;
      try {
        await diagnosticsApi.saveArchive(archive, target);
      } catch (e) {
        void discardStaged(target);
        throw e;
      }
      await shareMobileTarget(target, fileName);
    });

  const remove = async (capture: DiagnosticsCapture) => {
    if (!(await ask(t("Delete debug record {name}?\n\nIts folder and archive are deleted too and cannot be recovered.", { name: capture.name }), { kind: "warning" }))) return;
    await run(t("Deleting…"), capture.name, async () => {
      const next = await diagnosticsApi.remove(capture.path);
      if (mounted.current) setStatus(next);
      return t("Deleted {name}.", { name: capture.name });
    });
  };

  const clearAll = async () => {
    if (!(await ask(t("Clear all debug records?\n\nAll folders and archives will be deleted except the one currently being recorded, and this cannot be undone."), { kind: "warning" }))) return;
    await run(t("Clearing…"), undefined, async () => {
      const next = await diagnosticsApi.clear();
      if (mounted.current) setStatus(next);
      return t("Cleared debug history.");
    });
  };

  // Non-admin accounts on a server cannot use these commands; keep the navigation target but say why it is empty.
  if (forbidden) {
    return (
      <section className="nx-card" aria-label={t("Diagnostics and debugging")}>
        <div className="mb-1 flex flex-wrap items-center gap-2">
          <IconActivity size={15} className="text-neutral-400" />
          <span className="nx-card-title">{t("Diagnostics and debugging")}</span>
        </div>
        <div className="nx-hint">{t("Only super administrators can use debug mode.")}</div>
      </section>
    );
  }

  const captures = status?.captures ?? [];
  const canOpen = status?.canOpenFolder ?? false;
  const canShare = !canOpen && isNativeMobileShell() && canShareNative();
  const activeDir = status?.active ? status.activeDir ?? "" : "";

  return (
    <section className="nx-card" aria-label={t("Diagnostics and debugging")}>
      <div className="mb-1 flex flex-wrap items-center gap-2">
        <IconActivity size={15} className="text-neutral-400" />
        <span className="nx-card-title">{t("Diagnostics and debugging")}</span>
      </div>

      {status?.active && (
        <div className="nx-alert mb-3" role="status">
          <div className="font-medium">{t("Debug information is being recorded for this launch")}</div>
          <div className="mt-1 break-all text-[12px]">{activeDir}</div>
          <div className="mt-2 flex flex-wrap gap-2">
            {canOpen && (
              <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void openFolder(activeDir)}>
                <IconFolderOpen size={12} />
                {t("Open folder")}
              </button>
            )}
            <button
              type="button"
              className="nx-btn nx-btn-outline nx-btn-sm"
              disabled={busy}
              onClick={() => {
                const current = captures.find((c) => c.path === activeDir);
                if (current) void pack(current);
              }}
            >
              <IconArchive size={12} />
              {t("Package")}
            </button>
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={busy} onClick={() => void stop()}>
              <IconStop size={12} />
              {t("Stop debug recording")}
            </button>
          </div>
          <div className="nx-hint mt-2">{t("Packaging does not stop the recording.")}</div>
        </div>
      )}

      <p className="nx-hint">
        {t("Takes effect at the next launch and records for up to 24 hours or 500 MiB; stop it here or restart the app to end it earlier. May slow the app slightly. Captures performance data, debug logs and system info, never terminal input or output. Passwords, tokens and private keys are removed; addresses, host and user names, paths and the names of your assets are replaced with placeholders, also when you package an earlier record. Masking can miss something, so look through the archive before sharing it.")}
      </p>
      <p className="nx-hint mt-2">{t("Share the packaged archive, not the folder: only the archive is fully cleaned.")}</p>
      <div className="mt-3 flex flex-wrap items-center gap-2">
        {status?.armed ? (
          <>
            <span className="text-[12.5px] text-neutral-200">{t("On: recording starts after the app restarts (once only)")}</span>
            <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" disabled={busy} onClick={() => void toggle(false)}>
              {t("Cancel")}
            </button>
          </>
        ) : (
          <button
            type="button"
            className="nx-btn nx-btn-primary nx-btn-sm"
            disabled={status === null || busy}
            onClick={() => void toggle(true)}
          >
            {t("Turn on debug mode for the next launch")}
          </button>
        )}
        {canOpen && (
          <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => void openFolder("")}>
            <IconFolderOpen size={12} />
            {t("Open log folder")}
          </button>
        )}
      </div>

      <div className="nx-hint mt-3 empty:hidden" role="status" aria-busy={busy}>
        {task ? task.label : notice}
      </div>
      {error && (
        <div className="nx-alert nx-alert-danger mt-3" role="alert">
          {t("Failed: {error}", { error })}
        </div>
      )}

      {captures.length > 0 && (
        <div className="mt-4">
          <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
            <span className="text-[12px] text-neutral-400">{t("History")}</span>
            <button
              type="button"
              className="nx-btn nx-btn-ghost nx-btn-sm ml-auto"
              disabled={busy || captures.every((c) => c.path === activeDir)}
              onClick={() => void clearAll()}
            >
              <IconTrash size={12} />
              {t("Clear all records")}
            </button>
          </div>
          <ul className="flex flex-col gap-2">
            {captures.map((capture) => (
              <li key={capture.name} className="rounded border border-neutral-800 px-2 py-1.5 text-[12.5px]">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="min-w-0 flex-1 break-all text-neutral-200">
                    {capture.name} · {formatBytes(capture.sizeBytes)}
                    {capture.timeMs > 0 ? ` · ${formatTimestamp(capture.timeMs)}` : ""}
                  </span>
                  {canOpen && (
                    <button
                      type="button"
                      className="nx-btn nx-btn-outline nx-btn-sm"
                      aria-label={t("Open {name}", { name: capture.name })}
                      onClick={() => void openFolder(capture.path)}
                    >
                      <IconFolderOpen size={12} />
                      {t("Open")}
                    </button>
                  )}
                  <button
                    type="button"
                    className="nx-btn nx-btn-outline nx-btn-sm"
                    aria-label={t("Package {name}", { name: capture.name })}
                    disabled={busy}
                    onClick={() => void pack(capture)}
                  >
                    {task?.name === capture.name && task.label === t("Packing…") ? (
                      <IconLoader size={12} className="animate-spin" />
                    ) : (
                      <IconArchive size={12} />
                    )}
                    {t("Package")}
                  </button>
                  {capture.path !== activeDir && (
                    <button
                      type="button"
                      className="nx-btn nx-btn-outline nx-btn-sm is-danger"
                      aria-label={t("Delete {name}", { name: capture.name })}
                      disabled={busy}
                      onClick={() => void remove(capture)}
                    >
                      <IconTrash size={12} />
                      {t("Delete")}
                    </button>
                  )}
                </div>
                {(packed[capture.name] || capture.archive) && (
                  <div className="mt-1 flex flex-wrap items-center gap-2">
                    <span className="nx-hint min-w-0 flex-1 break-all">{labeled(t("Archive"), packed[capture.name] || capture.archive)}</span>
                    {canOpen && (
                      <button
                        type="button"
                        className="nx-btn nx-btn-outline nx-btn-sm"
                        aria-label={t("Show {name} in folder", { name: capture.name })}
                        onClick={() => void revealArchive(packed[capture.name] || capture.archive || "")}
                      >
                        <IconFolderOpen size={12} />
                        {t("Show in folder")}
                      </button>
                    )}
                    {canShare && (
                      <button
                        type="button"
                        className="nx-btn nx-btn-primary nx-btn-sm"
                        aria-label={t("Share {name}", { name: capture.name })}
                        disabled={busy}
                        onClick={() => void shareArchive(capture.name, packed[capture.name] || capture.archive || "")}
                      >
                        <IconShare size={12} />
                        {t("Share")}
                      </button>
                    )}
                    {!canOpen && (
                      <button
                        type="button"
                        className={`nx-btn ${canShare ? "nx-btn-outline" : "nx-btn-primary"} nx-btn-sm`}
                        aria-label={t("Save {name}", { name: capture.name })}
                        disabled={busy}
                        onClick={() => void saveArchive(capture.name, packed[capture.name] || capture.archive || "")}
                      >
                        <IconDownload size={12} />
                        {t("Save")}
                      </button>
                    )}
                    <button
                      type="button"
                      className="nx-btn nx-btn-outline nx-btn-sm"
                      aria-label={t("Copy path {name}", { name: capture.name })}
                      onClick={() => void copyPath(packed[capture.name] || capture.archive || "")}
                    >
                      <IconCopy size={12} />
                      {t("Copy path")}
                    </button>
                  </div>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
    </section>
  );
}
