import { useEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { kubeApi, type HelmPlanObject, type HelmRelease, type HelmUninstallResult } from "../../ipc/kubeApi";
import { useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { joinNames } from "../../ui/listText";
import { t, translateMessage } from "../../i18n";
import { getKubeChallenge, kubeConfirmation } from "./kubeModel";
import { KubeHelmRelease } from "./KubeHelmRelease";
import { YamlModal, type ProductionChallengeHandler } from "./KubeYamlDialogs";

function releaseKey(release: HelmRelease): string {
  return `${release.namespace}/${release.name}`;
}

function objectLabel(item: HelmPlanObject): string {
  return `${item.kind} ${item.namespace ? `${item.namespace}/` : ""}${item.name}`;
}

function planLabel(item: HelmPlanObject): string {
  const notes = [];
  if (item.unserved) notes.push(t("kind no longer served; skipped"));
  else if (item.clusterScoped) notes.push(t("cluster-scoped"));
  else if (item.outsideNamespace) notes.push(t("outside the release namespace"));
  const label = `${item.apiVersion} ${objectLabel(item)}`;
  return notes.length > 0 ? `${label} (${notes.join(", ")})` : label;
}

// KubeHelm lists the Helm releases of the namespace (all namespaces when it is empty) and shows the selected one.
export function KubeHelm({ assetId, namespace, onProductionChallenge }: { assetId: string; namespace: string; onProductionChallenge: ProductionChallengeHandler }) {
  const releases = useQuery({
    queryKey: ["kube-helm-releases", assetId, namespace],
    queryFn: () => kubeApi.helmReleases(assetId, namespace),
    retry: false,
    refetchOnWindowFocus: false,
  });
  const [filter, setFilter] = useState("");
  const [selectedKey, setSelectedKey] = useState<string | null>(null);
  const [uninstalling, setUninstalling] = useState<HelmRelease | null>(null);
  const rows = useMemo(() => {
    const needle = filter.trim().toLowerCase();
    const all = releases.data?.releases ?? [];
    return needle ? all.filter((release) => releaseKey(release).toLowerCase().includes(needle)) : all;
  }, [releases.data, filter]);
  const selected = (releases.data?.releases ?? []).find((release) => releaseKey(release) === selectedKey) ?? null;

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2" data-testid="kube-helm">
      <div className="flex flex-wrap items-center gap-2">
        <input className="nx-input w-48" placeholder={t("Filter by name")} aria-label={t("Filter releases")} value={filter} onChange={(event) => setFilter(event.target.value)} />
        <button type="button" className="nx-btn nx-btn-outline" onClick={() => void releases.refetch()}>{t("Refresh")}</button>
        {releases.isFetching && <span className="text-xs text-neutral-500">{t("Loading…")}</span>}
      </div>
      <div className="text-xs text-neutral-500">
        {t("Releases are read from Helm's storage Secrets (and ConfigMaps), which needs permission to list and get secrets in the release namespaces.")}
      </div>
      {releases.error && <div className="text-xs text-red-300">{describeError(releases.error)}</div>}
      {(releases.data?.warnings ?? []).map((warning) => (
        <div key={warning} className="text-xs text-amber-300">{warning}</div>
      ))}
      {releases.data?.truncated && <div className="text-xs text-amber-300">{t("Only the first releases are shown; choose a namespace to see the rest")}</div>}
      <div className="min-h-0 flex-1 overflow-auto rounded border border-neutral-800">
        <table className="w-full text-left text-xs" data-testid="kube-helm-table">
          <thead className="sticky top-0 bg-neutral-900">
            <tr>
              <th className="px-2 py-1">{t("Name")}</th>
              <th className="px-2 py-1">{t("Namespace")}</th>
              <th className="px-2 py-1">{t("Chart")}</th>
              <th className="px-2 py-1">{t("Chart version")}</th>
              <th className="px-2 py-1">{t("App version")}</th>
              <th className="px-2 py-1">{t("Revision")}</th>
              <th className="px-2 py-1">{t("Status")}</th>
              <th className="px-2 py-1">{t("Updated")}</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((release) => {
              const key = releaseKey(release);
              return (
                <tr
                  key={key}
                  tabIndex={0}
                  aria-selected={key === selectedKey}
                  className={`cursor-pointer border-t border-neutral-800/60 ${key === selectedKey ? "bg-neutral-800" : "hover:bg-neutral-900"}`}
                  onClick={() => setSelectedKey(key)}
                  onKeyDown={(event) => {
                    if (event.key === "Enter") setSelectedKey(key);
                  }}
                >
                  <td className="whitespace-nowrap px-2 py-1">{release.name}</td>
                  <td className="whitespace-nowrap px-2 py-1 text-neutral-400">{release.namespace}</td>
                  <td className="whitespace-nowrap px-2 py-1">{release.error ? <span className="text-red-300">{translateMessage(release.error)}</span> : release.chart}</td>
                  <td className="whitespace-nowrap px-2 py-1">{release.chartVersion}</td>
                  <td className="whitespace-nowrap px-2 py-1">{release.appVersion ?? ""}</td>
                  <td className="px-2 py-1">{release.revision}</td>
                  <td className={`whitespace-nowrap px-2 py-1 ${release.status === "deployed" ? "" : "text-amber-300"}`}>{release.status}</td>
                  <td className="whitespace-nowrap px-2 py-1 text-neutral-400">{release.updated ?? ""}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
        {releases.isSuccess && rows.length === 0 && <div className="p-3 text-xs text-neutral-500">{t("No Helm releases")}</div>}
      </div>
      {selected && (
        <div className="flex h-[50%] min-h-0 flex-col rounded border border-neutral-800 p-2">
          <KubeHelmRelease key={selectedKey} assetId={assetId} release={selected} onUninstall={() => setUninstalling(selected)} />
        </div>
      )}
      {uninstalling && (
        <HelmUninstallDialog
          assetId={assetId}
          release={uninstalling}
          onClose={() => setUninstalling(null)}
          onUninstalled={() => {
            setUninstalling(null);
            setSelectedKey(null);
            void releases.refetch();
          }}
          onProductionChallenge={onProductionChallenge}
        />
      )}
    </div>
  );
}

// HelmUninstallDialog shows what an uninstall deletes, in order, before it runs: the release's objects except those
// Helm keeps, then its storage. The uninstall answers for exactly that plan.
export function HelmUninstallDialog({
  assetId,
  release,
  onClose,
  onUninstalled,
  onProductionChallenge,
}: {
  assetId: string;
  release: HelmRelease;
  onClose: () => void;
  onUninstalled: () => void;
  onProductionChallenge: ProductionChallengeHandler;
}) {
  const pushToast = useUi((state) => state.pushToast);
  const plan = useQuery({
    queryKey: ["kube-helm-plan", assetId, release.namespace, release.name],
    queryFn: () => kubeApi.helmUninstallPlan(assetId, release.namespace, release.name),
    retry: false,
    refetchOnWindowFocus: false,
    gcTime: 0,
  });
  const queryClient = useQueryClient();
  // An uninstall outlives a dialog that is closed meanwhile; its outcome is a toast then.
  const open = useRef(true);
  useEffect(() => {
    open.current = true;
    return () => {
      open.current = false;
    };
  }, []);
  const [running, setRunning] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<HelmUninstallResult | null>(null);
  const [wideConfirmed, setWideConfirmed] = useState(false);
  const denied = plan.data?.denied ?? [];
  const wide = plan.data?.wide ?? false;
  const summary = `helm uninstall ${release.name} -n ${release.namespace}`;

  const attempt = (digest: string, confirmation?: unknown) => {
    setRunning(true);
    setError("");
    kubeApi
      .helmUninstall(assetId, release.namespace, release.name, digest, wide && wideConfirmed, confirmation)
      .then((outcome) => {
        if (outcome.storageDeleted && (outcome.notOwned ?? []).length === 0) {
          pushToast("success", t("Uninstalled {name}", { name: release.name }));
          if (open.current) onUninstalled();
          return;
        }
        if (open.current) {
          setResult(outcome);
          return;
        }
        // A failed object comes as "Kind namespace/name: reason".
        const left = [...(outcome.failed ?? []).map((item) => item.split(": ")[0]!), ...(outcome.notOwned ?? [])];
        pushToast("error", t("The uninstall of {name} did not delete everything. Left: {objects}", { name: release.name, objects: joinNames(left) }), undefined, { persistent: true });
      })
      .catch((cause) => {
        if (!open.current) {
          pushToast("error", t("Uninstalling {name} failed: {error}", { name: release.name, error: describeError(cause) }), undefined, { persistent: true });
          return;
        }
        const challenge = getKubeChallenge(cause);
        if (challenge) {
          onProductionChallenge(challenge, summary, (names) => attempt(digest, kubeConfirmation(challenge, names)));
          return;
        }
        setError(describeError(cause));
      })
      .finally(() => {
        setRunning(false);
        if (!open.current) void queryClient.invalidateQueries({ queryKey: ["kube-helm-releases", assetId] });
      });
  };

  const list = (items: string[], testId: string) => (
    <ol className="list-decimal space-y-0.5 pl-6 font-mono text-[11px]" data-testid={testId}>
      {items.map((item, index) => (
        <li key={`${index}-${item}`}>{item}</li>
      ))}
    </ol>
  );

  // A release that is gone leaves the list whichever way the dialog closes.
  const close = result?.storageDeleted ? onUninstalled : onClose;
  return (
    <YamlModal
      title={t("Uninstall {name}", { name: release.name })}
      onClose={close}
      footer={
        <>
          <button type="button" className="nx-btn nx-btn-ghost" onClick={close}>{result || running ? t("Close") : t("Cancel")}</button>
          <button
            type="button"
            className="nx-btn nx-btn-danger"
            disabled={!plan.data || plan.isFetching || running || denied.length > 0 || (wide && !wideConfirmed) || result?.storageDeleted === true}
            onClick={() => plan.data && attempt(plan.data.digest)}
          >
            {result ? t("Try again") : t("Uninstall")}
          </button>
        </>
      }
    >
      <div className="min-h-0 flex-1 space-y-2 overflow-auto text-xs">
        <div className="text-neutral-400">
          {t("This deletes the release's resources in Helm's uninstall order, then its stored history. Hooks are not run and rollback is not offered; use the helm CLI for those.")}
        </div>
        {plan.isLoading && <div className="text-neutral-500">{t("Reviewing the uninstall…")}</div>}
        {plan.error && <div className="text-red-300">{describeError(plan.error)}</div>}
        {plan.data && (
          <>
            {denied.length > 0 && (
              <div className="text-red-300" data-testid="kube-helm-denied">
                {t("Your cluster permissions do not allow deleting: {objects}", { objects: denied.join(", ") })}
              </div>
            )}
            <div className="font-medium">{t("Deleted, in this order (revision {revision})", { revision: plan.data.revision })}</div>
            {plan.data.delete.length > 0 ? (
              list(plan.data.delete.map(planLabel), "kube-helm-plan-delete")
            ) : (
              <div className="text-neutral-500">{t("No resources")}</div>
            )}
            {plan.data.keep.length > 0 && (
              <>
                <div className="font-medium">{t("Kept (helm.sh/resource-policy: keep)")}</div>
                {list(plan.data.keep.map(objectLabel), "kube-helm-plan-keep")}
              </>
            )}
            {(plan.data.foreign ?? []).length > 0 && (
              <>
                <div className="font-medium text-amber-300">{t("Owned by another release; left, and the release history is kept")}</div>
                {list((plan.data.foreign ?? []).map((item) => `${item.apiVersion} ${objectLabel(item)} (${item.ownedBy ?? ""})`), "kube-helm-plan-foreign")}
              </>
            )}
            <div className="font-medium">{t("Release history deleted afterwards")}</div>
            {list(plan.data.storage, "kube-helm-plan-storage")}
            <div className="text-neutral-500">{t("An object whose Helm annotations name another release is left and reported, and the release history is then kept.")}</div>
            {wide && (
              <label className="flex items-start gap-2 text-amber-300">
                <input type="checkbox" checked={wideConfirmed} onChange={(event) => setWideConfirmed(event.target.checked)} data-testid="kube-helm-confirm-wide" />
                <span>{t("Also delete the cluster-scoped objects and the objects outside namespace {namespace} listed above", { namespace: release.namespace })}</span>
              </label>
            )}
          </>
        )}
        {running && <div role="status" className="text-neutral-400">{t("The uninstall is running. It goes on when you close this dialog, and a notification then shows the result.")}</div>}
        {error && <div className="text-red-300">{error}</div>}
        {result && (
          <div className="space-y-1" data-testid="kube-helm-result">
            {(result.failed ?? []).length > 0 && (
              <>
                <div className="text-amber-300">{t("Some resources or stored revisions could not be deleted; the remaining release history was kept so the uninstall can be run again.")}</div>
                {list(result.failed ?? [], "kube-helm-failed")}
              </>
            )}
            {(result.notOwned ?? []).length > 0 && (
              <>
                <div className="text-amber-300">{t("Left because another release owns them; the release history was kept:")}</div>
                {list(result.notOwned ?? [], "kube-helm-not-owned")}
              </>
            )}
            {result.storageDeleted && <div className="text-neutral-400">{t("The release was uninstalled.")}</div>}
          </div>
        )}
      </div>
    </YamlModal>
  );
}
