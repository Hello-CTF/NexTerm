import { useState } from "react";
import { useCompactWidth } from "../../lib/useCompactWidth";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  dockerApi,
  type DockerProductionConfirmation,
  type DockerPruneKind,
  type DockerPrunePreview,
  type DockerPruneResult,
} from "../../ipc/commands";
import { describeError } from "../../ui/errorText";
import { describeDockerError } from "./dockerErrors";
import { IconRefresh, IconTrash } from "../../ui/icons";
import { ProductionConfirmationDialog } from "../execbatch/ProductionConfirmationDialog";
import { dockerConfirmation, getDockerConfirmationChallenge, type DockerConfirmationChallenge } from "./productionGuard";
import { formatDockerBytes } from "./diskFormat";
import { t } from "../../i18n";
import { formatClock } from "../../ui/format";

const CATEGORY_LABELS = {
  images: t("Images"),
  containers: t("Containers"),
  volumes: t("Volumes"),
  buildCache: "Build cache",
} as const;

const PRUNE_LABELS: Record<DockerPruneKind, string> = {
  containers: t("Stopped containers"),
  images: t("Unused dangling images"),
  volumes: t("Volumes not used by any container"),
  networks: t("Empty user networks"),
  buildCache: t("Reclaimable build cache"),
};

const DEFAULT_PRUNE: DockerPruneKind[] = ["containers", "images", "networks", "buildCache"];

type PendingProduction = {
  challenge: DockerConfirmationChallenge;
  preview: DockerPrunePreview;
};

export function DockerDiskPanel({ sessionId, visible }: { sessionId: string; visible: boolean }) {
  const qc = useQueryClient();
  const [rootRef, compact] = useCompactWidth(560);
  const query = useQuery({
    queryKey: ["docker-disk", sessionId],
    queryFn: () => dockerApi.diskUsage(sessionId),
    enabled: visible,
    refetchInterval: false,
  });
  const [selected, setSelected] = useState<Set<DockerPruneKind>>(() => new Set(DEFAULT_PRUNE));
  const [preview, setPreview] = useState<DockerPrunePreview | null>(null);
  const [result, setResult] = useState<DockerPruneResult | null>(null);
  const [production, setProduction] = useState<PendingProduction | null>(null);
  const [busy, setBusy] = useState<"preview" | "prune" | null>(null);
  const [error, setError] = useState<string | null>(null);

  const toggle = (kind: DockerPruneKind) => {
    setSelected((current) => {
      const next = new Set(current);
      if (next.has(kind)) next.delete(kind);
      else next.add(kind);
      return next;
    });
    setPreview(null);
    setResult(null);
    setError(null);
  };

  const createPreview = async () => {
    if (busy || selected.size === 0) return;
    setBusy("preview");
    setError(null);
    setResult(null);
    try {
      setPreview(await dockerApi.prunePreview(sessionId, [...selected]));
    } catch (cause) {
      setPreview(null);
      setError(t("prune preview failed: {value}", { value: describeError(cause) }));
    } finally {
      setBusy(null);
    }
  };

  const execute = async (target: DockerPrunePreview, confirmation?: DockerProductionConfirmation) => {
    if (busy) return;
    setBusy("prune");
    setError(null);
    try {
      const value = await dockerApi.prune(sessionId, target.token, target.digest, confirmation);
      setResult(value);
      setPreview(null);
      await Promise.all([
        qc.invalidateQueries({ queryKey: ["docker-disk", sessionId] }),
        qc.invalidateQueries({ queryKey: ["docker-ps", sessionId] }),
        qc.invalidateQueries({ queryKey: ["docker-images", sessionId] }),
        qc.invalidateQueries({ queryKey: ["docker-compose-stacks", sessionId] }),
      ]);
    } catch (cause) {
      const challenge = getDockerConfirmationChallenge(cause);
      if (challenge) setProduction({ challenge, preview: target });
      else setError(t("prune failed: {value}", { value: describeError(cause) }));
    } finally {
      setBusy(null);
    }
  };

  const data = query.data;
  return (
    <div ref={rootRef} className="min-h-0 flex-1 overflow-auto p-3">
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <span className="text-xs font-medium text-neutral-200">{t("Docker disk and cleanup")}</span>
        <span className="nx-hint">{t("df -v · Manual refresh")}</span>
        <div className="nx-spacer" />
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" onClick={() => {
          setPreview(null);
          setResult(null);
          void query.refetch();
        }}>
          <IconRefresh size={12} />{t("Refresh")}
        </button>
      </div>
      {query.isPending && <div className="nx-hint py-8 text-center">{t("Reading Docker disk usage…")}</div>}
      {query.isError && !data && (
        <div role="alert" className="rounded border border-red-900/60 bg-red-950/20 px-3 py-3 text-xs text-red-300">
          {t("Could not load disk information: {value}", { value: describeDockerError(query.error) })}
          <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm ml-2" onClick={() => void query.refetch()}>{t("Retry")}</button>
        </div>
      )}
      {data && (
        <>
          <div className="mb-4 grid grid-cols-2 gap-2 lg:grid-cols-4">
            {data.categories.map((category) => (
              <div key={category.kind} className="rounded border border-neutral-800/70 bg-neutral-950/30 p-3">
                <div className="text-xs text-neutral-400">{CATEGORY_LABELS[category.kind]}</div>
                <div className="mt-1 text-lg text-neutral-100">{formatDockerBytes(category.sizeBytes)}</div>
                <div className="mt-1 text-[11px] text-neutral-500">{t("{active} active / {total} total", { active: category.active, total: category.total })}</div>
                <div className="mt-1 text-[11px] text-amber-300">{t("{value} reclaimable", { value: formatDockerBytes(category.reclaimableBytes) })}</div>
              </div>
            ))}
          </div>

          <div className="grid gap-3 xl:grid-cols-2">
            <section className="min-w-0">
              <h3 className="mb-1.5 text-xs font-medium text-neutral-300">{t("Volume and container usage")}</h3>
              <table className="nx-table nx-table-fixed">
                <thead><tr><th>{t("Volumes")}</th><th style={{ width: 100 }}>{t("Size")}</th>{!compact && <th style={{ width: 180 }}>{t("Containers")}</th>}</tr></thead>
                <tbody>
                  {data.volumes.length === 0 && <tr><td colSpan={3} className="nx-table-empty">{t("No volumes")}</td></tr>}
                  {data.volumes.map((volume) => (
                    <tr key={volume.name}>
                      <td className="truncate font-mono" title={volume.name}>
                        {volume.name}<span className="ml-1 text-neutral-500">{volume.driver}</span>
                        {compact && <div className="truncate font-sans text-[10.5px] text-neutral-500">{volume.containers.length > 0 ? volume.containers.map((item) => item.name).join(", ") : t("Unused")}</div>}
                      </td>
                      <td>{formatDockerBytes(volume.sizeBytes)}</td>
                      {!compact && (
                        <td className="truncate text-[11px]" title={volume.containers.map((item) => item.name).join(", ")}>
                          {volume.containers.length > 0 ? volume.containers.map((item) => item.name).join(", ") : t("Unused")}
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </section>
            <section className="min-w-0">
              <h3 className="mb-1.5 text-xs font-medium text-neutral-300">{t("Networks and container usage")}</h3>
              <table className="nx-table nx-table-fixed">
                <thead><tr><th>{t("Networks")}</th><th style={{ width: 100 }}>{t("Scope")}</th>{!compact && <th style={{ width: 180 }}>{t("Containers")}</th>}</tr></thead>
                <tbody>
                  {data.networks.length === 0 && <tr><td colSpan={3} className="nx-table-empty">{t("No networks")}</td></tr>}
                  {data.networks.map((network) => (
                    <tr key={network.id || network.name}>
                      <td className="truncate font-mono" title={network.name}>
                        {network.name}{network.builtin && <span className="nx-badge ml-1">{t("Built-in")}</span>}
                        {compact && <div className="truncate font-sans text-[10.5px] text-neutral-500">{network.containers.length > 0 ? network.containers.map((item) => item.name).join(", ") : t("No containers")}</div>}
                      </td>
                      <td className="text-neutral-500">{network.scope}</td>
                      {!compact && (
                        <td className="truncate text-[11px]" title={network.containers.map((item) => item.name).join(", ")}>
                          {network.containers.length > 0 ? network.containers.map((item) => item.name).join(", ") : t("No containers")}
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </section>
          </div>
        </>
      )}

      <section className="mt-4 border-t border-neutral-800/70 pt-3">
        <h3 className="mb-2 text-xs font-medium text-neutral-300">{t("Cleanup preview and confirmation")}</h3>
        <div className="flex flex-wrap gap-x-4 gap-y-2">
          {(Object.keys(PRUNE_LABELS) as DockerPruneKind[]).map((kind) => (
            <label key={kind} className="flex items-center gap-1.5 text-xs text-neutral-300">
              <input type="checkbox" className="nx-check" checked={selected.has(kind)} disabled={busy !== null} onChange={() => toggle(kind)} />
              {PRUNE_LABELS[kind]}
            </label>
          ))}
        </div>
        <p className="mt-2 text-[11px] text-neutral-500">{t("Dangling images and volumes with no containers are generated only from the current read-only snapshot; when run, items are deleted one by one by preview ID without widening the scope. Volumes are not selected by default.")}</p>
        <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm mt-2" disabled={busy !== null || selected.size === 0} onClick={() => void createPreview()}>
          {busy === "preview" ? <IconRefresh size={12} className="animate-spin" /> : <IconTrash size={12} />}
          {t("Generate exact preview")}
        </button>
        {error && <div role="alert" className="mt-2 text-xs text-red-300">{error}</div>}
        {preview && (
          <div className="mt-3 rounded border border-amber-900/60 bg-amber-950/10 p-3">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs font-medium text-amber-300">{t("{length} items will be deleted · frees {value}", { length: preview.items.length, value: formatDockerBytes(preview.totalBytes) })}</span>
              <span className="nx-hint">{t("Preview expires at {toLocaleTimeString}", { toLocaleTimeString: formatClock(preview.expiresAt) })}</span>
              <div className="nx-spacer" />
              <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" disabled={busy !== null} onClick={() => setPreview(null)}>{t("Cancel")}</button>
              <button type="button" className="nx-btn nx-btn-danger nx-btn-sm" disabled={busy !== null || preview.items.length === 0} onClick={() => void execute(preview)}>
                {busy === "prune" ? t("Running…") : t("Confirm deleting previewed items")}
              </button>
            </div>
            {preview.items.length === 0 ? (
              <div className="mt-2 text-xs text-neutral-500">{t("The current selection has nothing to delete.")}</div>
            ) : (
              <ul className="mt-2 max-h-64 overflow-auto">
                {preview.items.map((item) => (
                  <li key={`${item.kind}:${item.id}`} className="flex items-center gap-2 border-b border-amber-900/20 py-1 font-mono text-[11px] last:border-b-0">
                    <span className="nx-badge shrink-0">{PRUNE_LABELS[item.kind]}</span>
                    <span className="min-w-0 flex-1 truncate" title={`${item.name} (${item.id})`}>{item.name}</span>
                    <span className="shrink-0 text-amber-300">{formatDockerBytes(item.bytes)}</span>
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}
        {result && (
          <div className="mt-3 rounded border border-neutral-800/70 p-3" role="status">
            <div className="text-xs text-green-300">{t("{length} items processed · successful items freed {value}", { length: result.items.length, value: formatDockerBytes(result.freedBytes) })}</div>
            <ul className="mt-2 max-h-56 overflow-auto">
              {result.items.map((entry) => (
                <li key={`${entry.item.kind}:${entry.item.id}`} className={`py-1 text-[11px] ${entry.error ? "text-red-300" : "text-neutral-400"}`}>
                  {entry.item.name} · {entry.error ?? t("Deleted")}
                </li>
              ))}
            </ul>
          </div>
        )}
      </section>
      {production && (
        <ProductionConfirmationDialog
          challenge={production.challenge}
          contentHash={production.challenge.commandHash}
          command={t("docker prune · {length} items · {value}", { length: production.preview.items.length, value: formatDockerBytes(production.preview.totalBytes) })}
          onCancel={() => setProduction(null)}
          onConfirm={(environmentNames) => {
            const current = production;
            setProduction(null);
            void execute(current.preview, dockerConfirmation(current.challenge, environmentNames));
          }}
        />
      )}
    </div>
  );
}
