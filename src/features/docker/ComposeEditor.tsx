import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { FileEditor, type FileEditorSaveChange } from "../files/FileEditor";
import { bytesToBase64 } from "../files/fileCodec";
import { dockerApi, type ComposeStack, type DockerProductionConfirmation } from "../../ipc/commands";
import { createBinaryChannel, disposeChannel } from "../../ipc/events";
import { describeError } from "../../ui/errorText";
import { IconClose } from "../../ui/icons";
import { isImeKeyEvent, trapOverlayTab, useOverlayFocus } from "../../ui/DialogHost";
import { ProductionConfirmationDialog } from "../execbatch/ProductionConfirmationDialog";
import { dockerConfirmation, getDockerConfirmationChallenge, type DockerConfirmationChallenge } from "./productionGuard";
import { DockerStreamView, type DockerOutputStream } from "./DockerStreamView";
import { dockerTextDiff } from "./textDiff";
import { t } from "../../i18n";

type PendingSave = {
  change: FileEditorSaveChange;
  redactEnv: boolean;
  resolve: (saved: boolean) => void;
};

type ProductionSave = {
  pending: PendingSave;
  challenge: DockerConfirmationChallenge;
};

// The backend reports a changed stack with the compose_changed code; older backends sent bad_param with a message.
const STACK_CHANGED_MESSAGES = ["The stack configuration has changed", "栈配置已变化"];

function isStackChanged(cause: unknown): boolean {
  if (cause && typeof cause === "object" && (cause as { code?: unknown }).code === "compose_changed") return true;
  const message = typeof cause === "string" ? cause : (cause as { message?: unknown } | null)?.message;
  return typeof message === "string" && STACK_CHANGED_MESSAGES.some((text) => message.includes(text));
}

const STACK_CHANGED_HINT = t("The stack configuration has changed. Close and reopen the editor to confirm.");

export function ComposeEditor({
  sessionId,
  stack,
  onClose,
  onChanged,
}: {
  sessionId: string;
  stack: ComposeStack;
  onClose: () => void;
  onChanged: () => void;
}) {
  const files = [...stack.configFiles, ...(stack.envExists ? [stack.envPath] : [])];
  const [activePath, setActivePath] = useState(files[0] ?? "");
  const [pending, setPending] = useState<PendingSave | null>(null);
  const [production, setProduction] = useState<ProductionSave | null>(null);
  const [stream, setStream] = useState<DockerOutputStream | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const modalRef = useRef<HTMLDivElement>(null);
  const finishInFlight = useRef(false);
  const layer = useOverlayFocus(true, modalRef);

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.repeat || isImeKeyEvent(event) || !layer.isTopmost() || pending || production) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      onClose();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [layer, onClose, pending, production]);

  const saveFile = async (change: FileEditorSaveChange): Promise<boolean> => {
    if (busy || pending || production) return false;
    setError(null);
    return new Promise<boolean>((resolve) => {
      setPending({ change, redactEnv: change.path === stack.envPath, resolve });
    });
  };

  const finish = async (pendingSave: PendingSave, confirmation?: DockerProductionConfirmation) => {
    if (finishInFlight.current) return;
    finishInFlight.current = true;
    setBusy(true);
    setError(null);
    // A retry closes the previous challenge: if the backend re-challenges, the
    // dialog remounts for the new identity instead of reusing its typed input.
    setProduction(null);
    const { change } = pendingSave;
    try {
      const bytes = new TextEncoder().encode(change.content);
      const prepared = await dockerApi.composeRedeployPrepare({
        sessionId,
        project: stack.project,
        path: change.path,
        baseContentBase64: change.baseContentBase64,
        contentBase64: bytesToBase64(bytes),
        confirmedCommand: stack.upCommand ?? "",
        ...(confirmation ? { productionConfirmation: confirmation } : {}),
      });
      pendingSave.resolve(true);
      setPending(null);
      setProduction(null);
      onChanged();
      const sink = { onBytes: null as ((bytes: Uint8Array) => void) | null };
      const channel = createBinaryChannel((bytes) => sink.onBytes?.(bytes));
      try {
        const id = await dockerApi.composeRedeployAttach({
          sessionId,
          project: stack.project,
          path: change.path,
          ticket: prepared.ticket,
          channel,
        });
        setStream({ id, sessionId, title: `${stack.project} · ${prepared.command}`, channel, sink });
      } catch (cause) {
        disposeChannel(channel);
        if (isStackChanged(cause)) {
          setError(t("The file was saved, but the stack configuration has changed, so up -d was not run. Close and reopen the editor to confirm."));
          onChanged();
        } else {
          setError(t("The file was saved, but redeployment could not start: {value}", { value: describeError(cause) }));
        }
      }
    } catch (cause) {
      const challenge = getDockerConfirmationChallenge(cause);
      if (challenge) {
        setProduction({ pending: pendingSave, challenge });
        setPending(null);
      } else {
        pendingSave.resolve(false);
        setPending(null);
        setProduction(null);
        if (isStackChanged(cause)) {
          setError(STACK_CHANGED_HINT);
          onChanged();
        } else {
          setError(t("Save or redeploy failed: {value}", { value: describeError(cause) }));
        }
      }
    } finally {
      finishInFlight.current = false;
      setBusy(false);
    }
  };

  const confirmDiff = async () => {
    const current = pending;
    if (!current || busy) return;
    await finish(current);
  };

  const cancelPending = () => {
    pending?.resolve(false);
    production?.pending.resolve(false);
    setPending(null);
    setProduction(null);
  };

  return createPortal(
    <>
      <div className="nx-overlay" onClick={onClose}>
        <div
          ref={modalRef}
          className="nx-modal flex h-[86dvh] max-w-[1200px] flex-col"
          role="dialog"
          aria-modal="true"
          aria-label={t("Edit and redeploy {project}", { project: stack.project })}
          tabIndex={-1}
          onClick={(event) => event.stopPropagation()}
          onKeyDown={(event) => {
            event.stopPropagation();
            if (layer.isTopmost()) trapOverlayTab(event, modalRef.current);
          }}
        >
          <div className="nx-modal-header">
            <span className="min-w-0 truncate" title={stack.project}>{t("Edit and redeploy · {project}", { project: stack.project })}</span>
            <span className="nx-badge shrink-0 max-[560px]:hidden">{t("Review the diff before saving")}</span>
            <div className="nx-spacer" />
            <button type="button" className="nx-icon-btn nx-icon-btn-sm pointer-coarse:h-9 pointer-coarse:w-9" aria-label={t("Close Compose editor")} onClick={onClose}>
              <IconClose size={12} />
            </button>
          </div>
          <div className="flex shrink-0 flex-wrap gap-1 border-b border-neutral-800/70 px-2 py-1.5">
            {files.map((file) => (
              <button
                type="button"
                key={file}
                className={`nx-btn nx-btn-sm font-mono ${activePath === file ? "nx-btn-primary" : "nx-btn-ghost"}`}
                onClick={() => setActivePath(file)}
              >
                {file === stack.envPath ? ".env" : file.split(/[\\/]/).at(-1)}
              </button>
            ))}
            {!stack.envExists && (
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm font-mono" disabled title={t(".env does not exist; only an existing .env can be edited in this flow")}>
                {t(".env (does not exist)")}
              </button>
            )}
          </div>
          {error && <div role="alert" className="shrink-0 border-b border-red-900/60 bg-red-950/30 px-3 py-2 text-xs text-red-300">{error}</div>}
          <div className="min-h-0 flex-1">
            {activePath && <FileEditor key={activePath} sessionId={sessionId} path={activePath} saveFile={saveFile} onClose={onClose} />}
          </div>
          {stream && <DockerStreamView stream={stream} onClose={() => setStream(null)} />}
        </div>
      </div>
      {pending && (
        <DiffSaveDialog
          pending={pending}
          stack={stack}
          busy={busy}
          onCancel={cancelPending}
          onConfirm={() => void confirmDiff()}
        />
      )}
      {production && (
        <ProductionConfirmationDialog
          key={`${production.challenge.targetSetHash}:${production.challenge.commandHash}`}
          challenge={production.challenge}
          contentHash={production.challenge.commandHash}
          command={stack.upCommand
            ? t("Save {path} and run: {upCommand}", { path: production.pending.change.path, upCommand: stack.upCommand })
            : t("Save {path} and run docker compose up -d", { path: production.pending.change.path })}
          onCancel={cancelPending}
          onConfirm={(environmentNames) => void finish(production.pending, dockerConfirmation(production.challenge, environmentNames))}
        />
      )}
    </>,
    document.body,
  );
}

function DiffSaveDialog({ pending, stack, busy, onCancel, onConfirm }: {
  pending: PendingSave;
  stack: ComposeStack;
  busy: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const layer = useOverlayFocus(true, ref);
  const diff = dockerTextDiff(pending.change.previous, pending.change.content, pending.redactEnv);
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.repeat || isImeKeyEvent(event) || !layer.isTopmost()) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      onCancel();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [layer, onCancel]);
  return createPortal(
    <div className="nx-overlay" onClick={onCancel}>
      <div
        ref={ref}
        className="nx-modal flex max-h-[min(80dvh,100%)] max-w-[720px] flex-col"
        role="dialog"
        aria-modal="true"
        aria-label={t("Confirm Compose changes")}
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => {
          event.stopPropagation();
          if (layer.isTopmost()) trapOverlayTab(event, ref.current);
        }}
      >
        <div className="nx-modal-header">{t("Save and redeploy")}</div>
        <div className="nx-modal-body min-h-0 overflow-auto">
          <p className="mb-2 break-all font-mono text-xs text-neutral-400">{pending.change.path}</p>
          <dl className="mb-2 space-y-1 text-xs">
            <div>
              <dt className="text-neutral-500">{t("Working directory")}</dt>
              <dd className="select-text break-all font-mono text-neutral-300">{stack.workingDir}</dd>
            </div>
            <div>
              <dt className="text-neutral-500">{t("Command to run")}</dt>
              <dd className="select-text break-all font-mono text-neutral-300">{stack.upCommand || t("docker compose up -d (command preview unavailable)")}</dd>
            </div>
          </dl>
          {diff.length === 0 ? (
            <p className="text-xs text-amber-300">{t("The file content has not changed; continuing will still run up -d.")}</p>
          ) : (
            <pre className="nx-pre overflow-auto text-[11px] leading-relaxed">{diff.map((line, index) => (
              <div key={index} className={line.kind === "add" ? "text-green-300" : line.kind === "del" ? "text-red-300" : "text-neutral-500"}>
                {line.kind === "add" ? "+ " : line.kind === "del" ? "- " : "  "}{line.text}
              </div>
            ))}</pre>
          )}
        </div>
        <div className="nx-modal-footer [padding-bottom:calc(0.75rem+var(--nx-safe-bottom,0px))]">
          <button type="button" className="nx-btn nx-btn-ghost" disabled={busy} onClick={onCancel}>{t("Cancel")}</button>
          <button type="button" className="nx-btn nx-btn-danger" disabled={busy} onClick={onConfirm}>
            {busy ? t("Running preflight checks…") : t("Save and up -d")}
          </button>
        </div>
      </div>
    </div>,
    document.body,
  );
}
