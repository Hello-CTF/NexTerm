import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { kubeApi, type KubeClusterSummary, type KubeSearchResult } from "../../ipc/kubeApi";
import { assetApi } from "../../ipc/commands";
import { connectAsset, useUi } from "../../app/store";
import { describeError } from "../../ui/errorText";
import { Select } from "../../ui/Select";
import { t, translateMessage } from "../../i18n";
import { ProductionEnvironmentBadge } from "../production/ProductionWarning";
import { useAssetProductionClassification } from "../production/productionSettings";
import { clearKubeFocus, expireKubeFocus, requestKubeFocus, type KubeFocusTarget } from "./kubeFocus";

const INTERVALS = [0, 30_000, 60_000, 300_000];

// openCluster opens a cluster's tab as the asset tree does, connecting its jump host first when it has one. With a
// target, the tab selects that object; the request is dropped when the tab cannot open.
async function openCluster(assetId: string, pushToast: (kind: "error", text: string) => void, target?: KubeFocusTarget) {
  const nonce = target ? requestKubeFocus(assetId, target) : null;
  try {
    const outcome = await connectAsset(await assetApi.get(assetId));
    if (nonce !== null) {
      if (outcome.ok) expireKubeFocus(assetId, nonce);
      else clearKubeFocus(assetId, nonce);
    }
  } catch (cause) {
    if (nonce !== null) clearKubeFocus(assetId, nonce);
    pushToast("error", describeError(cause));
  }
}

function count(value: number | null | undefined, more?: boolean): string {
  if (value === null || value === undefined) return "—";
  return more ? `${value}+` : String(value);
}

function ClusterRow({ row, onOpen }: { row: KubeClusterSummary; onOpen: () => void }) {
  const production = useAssetProductionClassification(row.assetId);
  const nodesBad = row.nodesTotal != null && row.nodesReady != null && row.nodesReady < row.nodesTotal;
  return (
    <tr className="border-t border-neutral-800/60" data-testid={`kube-overview-${row.assetId}`}>
      <td className="whitespace-nowrap px-2 py-1">
        <div className="flex items-center gap-2">
          <button type="button" className="text-left text-sky-300 hover:underline" onClick={onOpen}>{row.name || row.assetId}</button>
          {production && <ProductionEnvironmentBadge environment={production.environment} production={production.production} />}
        </div>
      </td>
      <td className="whitespace-nowrap px-2 py-1">
        {row.reachable ? <span className="text-green-300">{t("Reachable")}</span> : row.unconfirmed ? <span className="text-amber-300">{t("Not read")}</span> : <span className="text-red-300">{t("Unreachable")}</span>}
      </td>
      <td className="whitespace-nowrap px-2 py-1 text-neutral-400">{row.version ?? ""}</td>
      <td className={`whitespace-nowrap px-2 py-1 ${nodesBad ? "text-amber-300" : ""}`}>
        {row.nodesTotal == null ? "—" : `${row.nodesReady ?? 0}/${count(row.nodesTotal, row.nodesMore)}`}
      </td>
      <td className={`whitespace-nowrap px-2 py-1 ${row.podsNotRunning ? "text-amber-300" : ""}`}>{count(row.podsNotRunning, row.podsMore)}</td>
      <td className={`whitespace-nowrap px-2 py-1 ${row.warningEvents ? "text-amber-300" : ""}`}>{count(row.warningEvents, row.warningEventsMore)}</td>
      <td className="px-2 py-1 text-xs">
        {row.error && <div className={`whitespace-pre-wrap break-words ${row.unconfirmed ? "text-amber-300" : "text-red-300"}`}>{translateMessage(row.error)}</div>}
        {row.unconfirmed && <button type="button" className="nx-btn nx-btn-outline nx-btn-xs mt-1" onClick={onOpen}>{t("Connect")}</button>}
        {(row.problems ?? []).map((problem) => (
          <div key={problem} className="text-amber-300">{problem}</div>
        ))}
      </td>
    </tr>
  );
}

// KubeOverview lists every cluster asset with its health, read only while the tab is visible: on open, on Refresh
// and, when chosen, on an interval. It also searches an object name across the clusters.
export function KubeOverview({ visible }: { visible: boolean }) {
  const pushToast = useUi((state) => state.pushToast);
  const [interval, setIntervalMs] = useState(0);
  const overview = useQuery({
    queryKey: ["kube-overview"],
    queryFn: () => kubeApi.overview(),
    enabled: visible,
    retry: false,
    refetchOnWindowFocus: false,
    refetchInterval: visible && interval > 0 ? interval : false,
  });
  const open = (assetId: string, target?: KubeFocusTarget) => void openCluster(assetId, pushToast, target);
  const rows = overview.data ?? [];
  const intervalOptions = INTERVALS.map((value) => ({
    value: String(value),
    label: value === 0 ? t("Refresh manually") : t("Every {seconds} s", { seconds: value / 1000 }),
  }));

  return (
    <div className="flex h-full min-h-0 flex-col gap-3 overflow-auto p-3 text-sm" data-testid="kube-overview">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium">{t("Kubernetes overview")}</span>
        <button type="button" className="nx-btn nx-btn-outline" disabled={overview.isFetching} onClick={() => void overview.refetch()}>
          {t("Refresh")}
        </button>
        <Select ariaLabel={t("Refresh interval")} value={String(interval)} options={intervalOptions} onChange={(value) => setIntervalMs(Number(value))} />
        {overview.isFetching && <span className="text-xs text-neutral-500">{t("Loading…")}</span>}
        <span className="text-xs text-neutral-500">{t("Warnings count Warning events of the last hour; a + marks a count that stopped at its limit.")}</span>
      </div>
      {overview.error && <div className="text-xs text-red-300">{describeError(overview.error)}</div>}
      <div className="overflow-auto rounded border border-neutral-800">
        <table className="w-full text-left text-xs" data-testid="kube-overview-table">
          <thead className="bg-neutral-900">
            <tr>
              <th className="px-2 py-1">{t("Cluster")}</th>
              <th className="px-2 py-1">{t("Reachability")}</th>
              <th className="px-2 py-1">{t("Version")}</th>
              <th className="px-2 py-1">{t("Nodes ready")}</th>
              <th className="px-2 py-1">{t("Pods not running")}</th>
              <th className="px-2 py-1">{t("Warnings")}</th>
              <th className="px-2 py-1">{t("Problems")}</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => <ClusterRow key={row.assetId} row={row} onOpen={() => open(row.assetId)} />)}
          </tbody>
        </table>
        {overview.isSuccess && rows.length === 0 && <div className="p-3 text-xs text-neutral-500">{t("No Kubernetes cluster assets")}</div>}
      </div>
      <KubeSearch onOpen={open} />
    </div>
  );
}

function KubeSearch({ onOpen }: { onOpen: (assetId: string, target?: KubeFocusTarget) => void }) {
  const [kind, setKind] = useState("pods");
  const [namespace, setNamespace] = useState("");
  const [name, setName] = useState("");
  const [result, setResult] = useState<KubeSearchResult | null>(null);
  const [error, setError] = useState("");
  const [searching, setSearching] = useState(false);
  const search = () => {
    setSearching(true);
    setError("");
    kubeApi
      .search({ kind: kind.trim(), namespace: namespace.trim(), name: name.trim() })
      .then(setResult)
      .catch((cause) => {
        setResult(null);
        setError(describeError(cause));
      })
      .finally(() => setSearching(false));
  };
  const failed = (result?.clusters ?? []).filter((cluster) => cluster.error);
  return (
    <form
      className="flex flex-col gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        search();
      }}
    >
      <div className="font-medium">{t("Search across clusters")}</div>
      <div className="flex flex-wrap items-center gap-2">
        <input className="nx-input w-36" aria-label={t("Kind")} placeholder={t("Kind")} value={kind} onChange={(event) => setKind(event.target.value)} />
        <input className="nx-input w-40" aria-label={t("Namespace")} placeholder={t("All namespaces")} value={namespace} onChange={(event) => setNamespace(event.target.value)} />
        <input className="nx-input w-56" aria-label={t("Name contains")} placeholder={t("Name contains")} value={name} onChange={(event) => setName(event.target.value)} />
        <button type="submit" className="nx-btn nx-btn-primary" disabled={searching || !name.trim() || !kind.trim()}>{t("Search")}</button>
        {searching && <span className="text-xs text-neutral-500">{t("Searching…")}</span>}
      </div>
      {error && <div className="text-xs text-red-300">{error}</div>}
      {result && (
        <>
          {result.truncated && <div className="text-xs text-amber-300">{t("Only the first matches are shown; narrow the name or the namespace")}</div>}
          {failed.map((cluster) => (
            <div key={cluster.assetId} className={`flex flex-wrap items-center gap-2 text-xs ${cluster.unconfirmed ? "text-amber-300" : "text-red-300"}`}>
              {`${cluster.name || cluster.assetId}: ${translateMessage(cluster.error ?? "")}`}
              {cluster.unconfirmed && <button type="button" className="nx-btn nx-btn-outline nx-btn-xs" onClick={() => onOpen(cluster.assetId)}>{t("Connect")}</button>}
            </div>
          ))}
          {result.matches.length === 0 ? (
            <div className="text-xs text-neutral-500">{t("No matches")}</div>
          ) : (
            <table className="w-full text-left text-xs" data-testid="kube-search-results">
              <thead className="bg-neutral-900">
                <tr>
                  <th className="px-2 py-1">{t("Cluster")}</th>
                  <th className="px-2 py-1">{t("Namespace")}</th>
                  <th className="px-2 py-1">{t("Name")}</th>
                </tr>
              </thead>
              <tbody>
                {result.matches.map((match) => (
                  <tr key={`${match.assetId}/${match.namespace ?? ""}/${match.name}`} className="border-t border-neutral-800/60">
                    <td className="px-2 py-1">
                      <button
                        type="button"
                        className="text-left text-sky-300 hover:underline"
                        onClick={() => onOpen(match.assetId, { resource: match.resource, namespace: match.namespace ?? "", name: match.name })}
                      >
                        {match.cluster}
                      </button>
                    </td>
                    <td className="px-2 py-1">{match.namespace ?? ""}</td>
                    <td className="px-2 py-1">{match.name}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </>
      )}
    </form>
  );
}
