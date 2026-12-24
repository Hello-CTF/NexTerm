import { useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { kubeApi, type KubeApplyResult, type KubeCreateResult, type KubeResourceRef } from "../../ipc/kubeApi";
import { useUi } from "../../app/store";
import { ask } from "../../ui/dialogs";
import { Modal } from "../../ui/Modal";
import { describeError } from "../../ui/errorText";
import { t } from "../../i18n";
import type { KubeProductionChallenge } from "../production/productionChallenge";
import { getKubeChallenge, kubeConfirmation } from "./kubeModel";
import { CREATE_TEMPLATE, getApplyConflicts, parseChange, type KubeFieldConflict } from "./kubeYaml";
import { KubeYamlEditor } from "./KubeYamlEditor";

// ProductionChallengeHandler opens the typed production confirmation for an action and runs retry once it is confirmed.
export type ProductionChallengeHandler = (
  challenge: KubeProductionChallenge,
  summary: string,
  retry: (environmentNames: string[]) => void,
) => void;

export function YamlModal({ title, onClose, children, footer }: { title: string; onClose: (() => void) | null; children: ReactNode; footer: ReactNode }) {
  return createPortal(
    <Modal className="nx-modal-lg flex h-[80vh] flex-col" aria-label={title} closeOnBackdrop={false} onClose={onClose}>
      <div className="nx-modal-header">
        <span className="truncate">{title}</span>
        <div className="nx-spacer" />
        <button type="button" className="nx-icon-btn nx-icon-btn-sm" aria-label={t("Close")} disabled={!onClose} onClick={onClose ?? undefined}>
          ×
        </button>
      </div>
      <div className="nx-modal-body flex min-h-0 flex-1 flex-col gap-2">{children}</div>
      <div className="nx-modal-footer flex justify-end gap-2">{footer}</div>
    </Modal>,
    document.body,
  );
}

// closeEditor asks before edited YAML is lost, like the other editors of the app.
async function closeEditor(dirty: boolean, onClose: () => void): Promise<void> {
  if (
    dirty &&
    !(await ask(t("The current changes are not saved, and closing the editor will discard them. Continue?"), {
      title: t("Discard unsaved changes"),
      kind: "warning",
    }))
  ) {
    return;
  }
  onClose();
}

function ChangeList({ result }: { result: KubeApplyResult }) {
  if (result.changes.length === 0) return <div className="text-xs text-neutral-400">{t("The server reports no changes")}</div>;
  const marks = { added: "+", removed: "-", changed: "~" } as const;
  const colors = { added: "text-green-300", removed: "text-red-300", changed: "text-amber-300" } as const;
  return (
    <div className="max-h-32 overflow-auto text-xs" data-testid="kube-apply-changes">
      <div className="text-neutral-400">{t("Fields the apply changes:")}</div>
      <ul className="font-mono">
        {result.changes.map((change) => {
          const { kind, path } = parseChange(change);
          return (
            <li key={change} className={colors[kind]}>
              {marks[kind]} {path}
            </li>
          );
        })}
      </ul>
      {result.truncated && <div className="text-neutral-500">{t("More fields changed than are listed")}</div>}
    </div>
  );
}

function ConflictList({ conflicts }: { conflicts: KubeFieldConflict[] }) {
  return (
    <div role="alert" className="max-h-32 overflow-auto rounded border border-amber-900/60 bg-amber-950/20 p-2 text-xs text-amber-300" data-testid="kube-apply-conflicts">
      <div>{t("Other field managers own these fields:")}</div>
      <ul className="font-mono">
        {conflicts.map((conflict) => (
          <li key={conflict.field + conflict.message}>
            {conflict.field} {conflict.message && <span className="text-neutral-400">({conflict.message})</span>}
          </li>
        ))}
      </ul>
    </div>
  );
}

type Review = { text: string; result: KubeApplyResult } | null;

// KubeEditDialog edits the live object's YAML: a server-side dry run reviews the change, and Apply sends it with
// server-side apply. A field manager conflict offers Force conflicts after a confirmation.
export function KubeEditDialog({
  assetId,
  resource,
  namespace,
  name,
  onClose,
  onProductionChallenge,
}: {
  assetId: string;
  resource: KubeResourceRef;
  namespace: string;
  name: string;
  onClose: () => void;
  onProductionChallenge: ProductionChallengeHandler;
}) {
  const pushToast = useUi((state) => state.pushToast);
  const queryClient = useQueryClient();
  const original = useQuery({
    queryKey: ["kube-edit-yaml", assetId, resource.group, resource.version, resource.resource, namespace, name],
    queryFn: () => kubeApi.editYaml(assetId, resource, namespace, name),
    retry: false,
    refetchOnWindowFocus: false,
    gcTime: 0,
  });
  const [text, setText] = useState<string | null>(null);
  const [review, setReview] = useState<Review>(null);
  const [conflicts, setConflicts] = useState<KubeFieldConflict[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const current = text ?? original.data ?? "";
  const request = (dryRun: boolean, force: boolean, productionConfirmation?: unknown) =>
    kubeApi.apply({ assetId, resource, namespace, name, original: original.data ?? "", yaml: current, dryRun, force, productionConfirmation });

  const failed = (cause: unknown) => {
    const found = getApplyConflicts(cause);
    if (found) {
      setConflicts(found);
      return;
    }
    setError(describeError(cause));
  };

  const runReview = () => {
    setBusy(true);
    setError(null);
    setConflicts(null);
    setReview(null);
    const reviewed = current;
    request(true, false)
      .then((result) => setReview({ text: reviewed, result }))
      .catch(failed)
      .finally(() => setBusy(false));
  };

  const runApply = (force: boolean, productionConfirmation?: unknown) => {
    setBusy(true);
    setError(null);
    request(false, force, productionConfirmation)
      .then(() => {
        pushToast("success", t("Applied {name}", { name }));
        void queryClient.invalidateQueries({ queryKey: ["kube-yaml", assetId] });
        onClose();
      })
      .catch((cause) => {
        const challenge = getKubeChallenge(cause);
        if (challenge) {
          onProductionChallenge(challenge, `kubectl apply --server-side${force ? " --force-conflicts" : ""} ${resource.resource}/${name}`, (names) =>
            runApply(force, kubeConfirmation(challenge, names)),
          );
          return;
        }
        failed(cause);
      })
      .finally(() => setBusy(false));
  };

  const force = async () => {
    const confirmed = await ask(t("Take over the conflicting fields from their other managers? They may change them back."), {
      kind: "warning",
      confirmLabel: t("Force conflicts"),
    });
    if (confirmed) runApply(true);
  };

  const requestClose = () => void closeEditor(text !== null && text !== original.data, onClose);
  const reviewed = review !== null && review.text === current;
  return (
    <YamlModal
      title={t("Edit {name}", { name })}
      onClose={requestClose}
      footer={
        <>
          <button type="button" className="nx-btn nx-btn-ghost" onClick={requestClose}>
            {t("Cancel")}
          </button>
          <button type="button" className="nx-btn nx-btn-outline" disabled={busy || !original.data} onClick={runReview}>
            {t("Review changes")}
          </button>
          {conflicts ? (
            <button type="button" className="nx-btn nx-btn-danger" disabled={busy} onClick={() => void force()}>
              {t("Force conflicts")}
            </button>
          ) : (
            <button
              type="button"
              className="nx-btn nx-btn-primary"
              disabled={busy || !reviewed}
              title={reviewed ? undefined : t("Review the changes before applying them")}
              onClick={() => runApply(false)}
            >
              {t("Apply changes")}
            </button>
          )}
        </>
      }
    >
      {original.error ? (
        <div className="text-xs text-red-300">{describeError(original.error)}</div>
      ) : original.data === undefined ? (
        <div className="text-xs text-neutral-400">{t("Loading…")}</div>
      ) : (
        <KubeYamlEditor initial={original.data} label={t("YAML of {name}", { name })} onChange={setText} />
      )}
      {review && !reviewed && <div className="text-xs text-neutral-400">{t("The YAML changed after the review; review it again")}</div>}
      {review && reviewed && (
        <div className="text-xs text-neutral-400">
          {review.result.method === "merge-patch"
            ? t("The server has no server-side apply; the change is sent as a merge patch")
            : t("Server-side apply as field manager nexterm")}
        </div>
      )}
      {review && reviewed && <ChangeList result={review.result} />}
      {conflicts && <ConflictList conflicts={conflicts} />}
      {error && (
        <div role="alert" className="max-h-32 overflow-auto whitespace-pre-wrap text-xs text-red-300">
          {error}
        </div>
      )}
    </YamlModal>
  );
}

function CreateResults({ result }: { result: KubeCreateResult }) {
  return (
    <ul className="max-h-40 overflow-auto font-mono text-xs" data-testid="kube-create-results">
      {result.items.map((item) => {
        const label = `${item.kind} ${item.namespace ? `${item.namespace}/` : ""}${item.name}`;
        const state = item.deferred
          ? t("Checked when it is created, after the documents before it: {error}", { error: item.error ?? "" })
          : item.error
            ? item.error
            : item.created
              ? t("Object created")
              : result.dryRun
                ? t("Valid")
                : t("Not created");
        return (
          <li key={item.index} className={item.deferred ? "text-amber-300" : item.error ? "text-red-300" : item.created ? "text-green-300" : "text-neutral-300"}>
            {label}: {state}
          </li>
        );
      })}
    </ul>
  );
}

// KubeCreateDialog creates the objects of a multi-document YAML in the selected namespace. The server dry-runs every
// document first, and nothing is created while one of them fails; a YAML that creates a namespace or a custom
// resource definition is checked and created one document at a time instead, stopping at the first failure.
export function KubeCreateDialog({
  assetId,
  namespace,
  onClose,
  onProductionChallenge,
}: {
  assetId: string;
  namespace: string;
  onClose: () => void;
  onProductionChallenge: ProductionChallengeHandler;
}) {
  const pushToast = useUi((state) => state.pushToast);
  const [text, setText] = useState(CREATE_TEMPLATE);
  const [result, setResult] = useState<KubeCreateResult | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const run = (dryRun: boolean, productionConfirmation?: unknown) => {
    setBusy(true);
    setError(null);
    kubeApi
      .create({ assetId, namespace, yaml: text, dryRun, productionConfirmation })
      .then((next) => {
        setResult(next);
        if (!next.dryRun && !next.failed) {
          pushToast("success", t("Objects created: {count}", { count: next.items.length }));
          onClose();
        }
      })
      .catch((cause) => {
        const challenge = getKubeChallenge(cause);
        if (challenge) {
          onProductionChallenge(challenge, `kubectl create -n ${namespace || "-"} -f -`, (names) => run(false, kubeConfirmation(challenge, names)));
          return;
        }
        setError(describeError(cause));
      })
      .finally(() => setBusy(false));
  };

  const requestClose = () => void closeEditor(text !== CREATE_TEMPLATE, onClose);

  return (
    <YamlModal
      title={namespace ? t("Create from YAML in {namespace}", { namespace }) : t("Create from YAML")}
      onClose={requestClose}
      footer={
        <>
          <button type="button" className="nx-btn nx-btn-ghost" onClick={requestClose}>
            {t("Cancel")}
          </button>
          <button type="button" className="nx-btn nx-btn-outline" disabled={busy || !text.trim()} onClick={() => run(true)}>
            {t("Validate")}
          </button>
          <button type="button" className="nx-btn nx-btn-primary" disabled={busy || !text.trim()} onClick={() => run(false)}>
            {t("Create")}
          </button>
        </>
      }
    >
      <div className="text-xs text-neutral-400">
        {t("Separate objects with ---. Objects without a namespace are created in the selected namespace; every object is validated by the server before any is created. When the YAML creates a Namespace or a CustomResourceDefinition, the objects are validated and created one at a time in document order, stopping at the first failure.")}
      </div>
      <KubeYamlEditor initial={CREATE_TEMPLATE} label={t("YAML to create")} onChange={(next) => { setText(next); setResult(null); }} />
      {result && result.failed && result.dryRun && <div className="text-xs text-red-300">{t("Validation failed; nothing was created")}</div>}
      {result && result.failed && !result.dryRun && <div className="text-xs text-red-300">{t("Some objects could not be created")}</div>}
      {result && <CreateResults result={result} />}
      {error && (
        <div role="alert" className="whitespace-pre-wrap text-xs text-red-300">
          {error}
        </div>
      )}
    </YamlModal>
  );
}
